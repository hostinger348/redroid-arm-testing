package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

// RuntimeConfig describes the local Redroid runtime the agent drives.
type RuntimeConfig struct {
	// ADBSerial is the adb target, e.g. 127.0.0.1:5555.
	ADBSerial string
	// ADBBinary is the adb executable (default "adb").
	ADBBinary string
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
	if cfg.ADBSerial == "" {
		cfg.ADBSerial = "127.0.0.1:5555"
	}
	if cfg.ADBBinary == "" {
		cfg.ADBBinary = "adb"
	}
	adb := func(ctx context.Context, args ...string) ([]byte, error) {
		full := append([]string{"-s", cfg.ADBSerial}, args...)
		return runCommand(ctx, cfg.ADBBinary, full...)
	}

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