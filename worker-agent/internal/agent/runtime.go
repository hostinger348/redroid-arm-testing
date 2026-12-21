package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// RuntimeConfig describes the local Redroid runtime the agent drives.
type RuntimeConfig struct {
	// ADBSerial is the adb target, e.g. 127.0.0.1:5555.
	ADBSerial string
	// ADBBinary is the adb executable (default "adb").
	ADBBinary string
	// DockerBinary is the docker executable (default "docker").
	DockerBinary string
	// RedroidImage is the container image device.start boots.
	RedroidImage string
	// RedroidPort is the host port published for the device's adb.
	RedroidPort int
	// MultiProfileCapacity enables isolated runtime slots on a provisioned host.
	MultiProfileCapacity int
	BinderRoot           string
	SlotDiskGiB          int
	SnapshotRegistry     string
	SnapshotHelperImage  string
	GatewayImage         string
	GatewayConfigDir     string
	DataTemplate         string
	DataTemplateSHA256   string
	WorkerLivenessDir    string
	WorkerLivenessTTL    time.Duration
}

// runCommand is replaceable in tests.
var runCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// RegisterRuntime installs the screen and input executors. Device lifecycle
// (device.start/stop) stays with the host provisioner; these commands assume
// the Redroid container is already reachable on ADBSerial.
func RegisterRuntime(a *Agent, cfg RuntimeConfig) {
	a.cfg.Capabilities["multi_profile_runtime"] = false
	a.cfg.Capabilities["snapshot_runtime"] = false
	delete(a.cfg.Capabilities, "runtime_capacity")
	if cfg.ADBBinary == "" {
		cfg.ADBBinary = "adb"
	}
	if cfg.DockerBinary == "" {
		cfg.DockerBinary = "docker"
	}
	if cfg.RedroidImage == "" {
		cfg.RedroidImage = "redroid/redroid@sha256:a6c464bbedcf1dcb67dbf91f329fbb19bee5b50631f0ca6bda6ed7c41b0e64e2"
	}
	if cfg.RedroidPort == 0 {
		cfg.RedroidPort = 5555
	}
	if cfg.ADBSerial == "" {
		cfg.ADBSerial = fmt.Sprintf("127.0.0.1:%d", cfg.RedroidPort)
	}
	adb := func(ctx context.Context, args ...string) ([]byte, error) {
		full := append([]string{"-s", runtimeSerial(ctx, cfg)}, args...)
		return runCommand(ctx, cfg.ADBBinary, full...)
	}
	registerAppExecutors(a, cfg, adb)
	registerWorkflowExecutor(a, cfg, adb)
	registerScriptExecutor(a, cfg, adb)
	a.RegisterExecutor("device.logs", func(ctx context.Context, command Command) (map[string]any, error) {
		var payload struct {
			DeviceID string `json:"device_id"`
		}
		if err := json.Unmarshal(command.Payload, &payload); err != nil {
			return nil, err
		}
		if err := checkRuntimeTarget(ctx, cfg, payload.DeviceID); err != nil {
			return nil, err
		}
		out, err := adb(ctx, "logcat", "-d", "-t", "100", "-v", "threadtime")
		if err != nil {
			return nil, err
		}
		if len(out) > 128<<10 {
			out = out[len(out)-(128<<10):]
		}
		return map[string]any{"text": string(sensitiveLogValue.ReplaceAll(out, []byte("$1=[REDACTED]")))}, nil
	})

	a.RegisterExecutor("device.start", func(ctx context.Context, command Command) (map[string]any, error) {
		var payload struct {
			DeviceID string `json:"device_id"`
		}
		if err := json.Unmarshal(command.Payload, &payload); err != nil {
			return nil, fmt.Errorf("device.start payload: %w", err)
		}
		if payload.DeviceID == "" {
			return nil, fmt.Errorf("device.start requires device_id")
		}
		name := containerName(payload.DeviceID)
		args := []string{
			"run", "-d", "--privileged", "--name", name,
			"-p", fmt.Sprintf("127.0.0.1:%d:5555", cfg.RedroidPort),
		}
		if _, err := os.Stat("/dev/binderfs/binder"); err == nil {
			args = append(args,
				"-v", "/dev/binderfs:/dev/binderfs",
				"-v", "/dev/binderfs/binder:/dev/binder",
				"-v", "/dev/binderfs/hwbinder:/dev/hwbinder",
				"-v", "/dev/binderfs/vndbinder:/dev/vndbinder",
			)
		}
		args = append(args, cfg.RedroidImage,
			"androidboot.use_memfd=true",
			"androidboot.redroid_gpu_mode=guest",
			"androidboot.redroid_width=1080",
			"androidboot.redroid_height=2400",
			"androidboot.redroid_fps=15",
		)
		if _, err := runCommand(ctx, cfg.DockerBinary, args...); err != nil {
			return nil, err
		}
		if err := waitForBoot(ctx, cfg.ADBBinary, cfg.ADBSerial); err != nil {
			return nil, err
		}
		return map[string]any{"container": name, "serial": cfg.ADBSerial, "ready": true}, nil
	})

	a.RegisterExecutor("device.stop", func(ctx context.Context, command Command) (map[string]any, error) {
		var payload struct {
			DeviceID string `json:"device_id"`
		}
		if err := json.Unmarshal(command.Payload, &payload); err != nil {
			return nil, fmt.Errorf("device.stop payload: %w", err)
		}
		if payload.DeviceID == "" {
			return nil, fmt.Errorf("device.stop requires device_id")
		}
		name := containerName(payload.DeviceID)
		if _, err := runCommand(ctx, cfg.DockerBinary, "rm", "-f", name); err != nil {
			return nil, err
		}
		return map[string]any{"container": name, "stopped": true}, nil
	})

	a.RegisterExecutor("screen.frame", func(ctx context.Context, command Command) (map[string]any, error) {
		raw, err := adb(ctx, "exec-out", "screencap", "-p")
		if err != nil {
			return nil, err
		}
		width, height, err := pngSize(raw)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"format": "png",
			"width":  width,
			"height": height,
			"image":  base64.StdEncoding.EncodeToString(raw),
		}, nil
	})

	a.RegisterExecutor("input.tap", func(ctx context.Context, command Command) (map[string]any, error) {
		var payload struct {
			X int `json:"x"`
			Y int `json:"y"`
		}
		if err := json.Unmarshal(command.Payload, &payload); err != nil {
			return nil, fmt.Errorf("input.tap payload: %w", err)
		}
		if payload.X < 0 || payload.Y < 0 {
			return nil, fmt.Errorf("input.tap coordinates must be non-negative")
		}
		if _, err := adb(ctx, "shell", "input", "tap",
			strconv.Itoa(payload.X), strconv.Itoa(payload.Y)); err != nil {
			return nil, err
		}
		return map[string]any{"tap": true, "x": payload.X, "y": payload.Y}, nil
	})

	a.RegisterExecutor("input.swipe", func(ctx context.Context, command Command) (map[string]any, error) {
		var payload struct {
			X1         int `json:"x1"`
			Y1         int `json:"y1"`
			X2         int `json:"x2"`
			Y2         int `json:"y2"`
			DurationMS int `json:"duration_ms"`
		}
		if err := json.Unmarshal(command.Payload, &payload); err != nil {
			return nil, fmt.Errorf("input.swipe payload: %w", err)
		}
		if payload.DurationMS <= 0 {
			payload.DurationMS = 300
		}
		if _, err := adb(ctx, "shell", "input", "swipe",
			strconv.Itoa(payload.X1), strconv.Itoa(payload.Y1),
			strconv.Itoa(payload.X2), strconv.Itoa(payload.Y2),
			strconv.Itoa(payload.DurationMS)); err != nil {
			return nil, err
		}
		return map[string]any{"swipe": true}, nil
	})

	a.RegisterExecutor("input.text", func(ctx context.Context, command Command) (map[string]any, error) {
		var payload struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(command.Payload, &payload); err != nil {
			return nil, fmt.Errorf("input.text payload: %w", err)
		}
		if payload.Text == "" {
			return nil, fmt.Errorf("input.text requires text")
		}
		// adb's input text uses %s for a literal space.
		escaped := strings.ReplaceAll(payload.Text, " ", "%s")
		if _, err := adb(ctx, "shell", "input", "text", escaped); err != nil {
			return nil, err
		}
		return map[string]any{"text": true, "length": len(payload.Text)}, nil
	})

	a.RegisterExecutor("input.key", func(ctx context.Context, command Command) (map[string]any, error) {
		var payload struct {
			KeyCode int `json:"keycode"`
		}
		if err := json.Unmarshal(command.Payload, &payload); err != nil {
			return nil, fmt.Errorf("input.key payload: %w", err)
		}
		if payload.KeyCode <= 0 {
			return nil, fmt.Errorf("input.key requires a positive keycode")
		}
		if _, err := adb(ctx, "shell", "input", "keyevent",
			strconv.Itoa(payload.KeyCode)); err != nil {
			return nil, err
		}
		return map[string]any{"key": true, "keycode": payload.KeyCode}, nil
	})
	if cfg.MultiProfileCapacity > 0 {
		registerMultiProfileRuntime(a, cfg)
	}
}

// pngSize reads width and height from the IHDR chunk of a PNG stream.
func pngSize(data []byte) (int, int, error) {
	const signature = "\x89PNG\r\n\x1a\n"
	if len(data) < 24 || string(data[:8]) != signature {
		return 0, 0, fmt.Errorf("screencap did not return a PNG")
	}
	width := int(binary.BigEndian.Uint32(data[16:20]))
	height := int(binary.BigEndian.Uint32(data[20:24]))
	if width <= 0 || height <= 0 {
		return 0, 0, fmt.Errorf("PNG has invalid dimensions %dx%d", width, height)
	}
	return width, height, nil
}

func containerName(deviceID string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			return r
		default:
			return -1
		}
	}, strings.ToLower(deviceID))
	if len(cleaned) > 12 {
		cleaned = cleaned[:12]
	}
	if cleaned == "" {
		cleaned = "device"
	}
	return "zelodroid-" + cleaned
}

func waitForBoot(ctx context.Context, adbBinary, serial string) error {
	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	for {
		_, _ = runCommand(ctx, adbBinary, "connect", serial)
		out, err := runCommand(ctx, adbBinary, "-s", serial, "shell", "getprop", "sys.boot_completed")
		if err == nil && strings.TrimSpace(string(out)) == "1" {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("device %s did not finish booting: %w", serial, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}
