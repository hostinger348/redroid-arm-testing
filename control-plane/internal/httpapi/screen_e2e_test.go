//go:build e2e

package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/worker"
)

// TestScreenFrameAndInputE2E drives the real path: control-plane screen
// endpoint -> worker_commands -> a worker that runs adb against a live Redroid
// container. It requires ZELODROID_E2E_ADB (e.g. 127.0.0.1:5555) and a booted
// device; without them the test skips instead of faking a result.
func TestScreenFrameAndInputE2E(t *testing.T) {
	serial := os.Getenv("ZELODROID_E2E_ADB")
	if serial == "" {
		t.Skip("ZELODROID_E2E_ADB is not set; live screen E2E requires a booted Redroid")
	}
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "screen-admin", "admin")

	created := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", admin.Token, map[string]any{
		"name": "screen-worker", "capacity_profiles": 2,
	}, nil)
	requireStatus(t, created, 201)
	enrollmentCode := decodeBody(t, created.Body)["enrollment_code"].(string)

	keyPEM, csrPEM := generateWorkerCSR(t)
	enrolled := we.mtlsRequest(t, we.client(), http.MethodPost, "/v1/workers/enroll", map[string]any{
		"enrollment_code": enrollmentCode,
		"csr":             string(csrPEM),
		"capabilities":    map[string]any{"images": []string{"redroid:14"}},
		"agent_version":   "0.1.0",
		"architecture":    "arm64",
	})
	requireStatus(t, enrolled, 201)
	workerID := nestedID(t, enrolled.Body, "worker", "id")
	certPEM := nestedID(t, enrolled.Body, "certificate")
	certPair, err := tls.X509KeyPair([]byte(certPEM), keyPEM)
	if err != nil {
		t.Fatalf("worker key pair: %v", err)
	}
	workerClient := we.client(certPair)

	heartbeat := we.mtlsRequest(t, workerClient, http.MethodPost, "/v1/workers/"+workerID+"/heartbeat", map[string]any{
		"capabilities": map[string]any{"images": []string{"redroid:14"}}, "agent_version": "0.1.0", "architecture": "arm64",
	})
	requireStatus(t, heartbeat, 200)

	stop := make(chan struct{})
	defer close(stop)
	go runWorkerLoop(t, we, workerID, serial, stop)

	device := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{
		"name": "screen-e2e",
	}, nil)
	requireStatus(t, device, 201)
	deviceID := nestedID(t, device.Body, "device", "id")

	started := we.env.request(t, http.MethodPost, "/v1/devices/"+deviceID+"/start", admin.Token, nil, nil)
	requireStatus(t, started, 200)

	// device.start runs on the worker; the first frame commands queue behind it
	// until the container has booted.
	var first httpResult
	deadline := time.Now().Add(120 * time.Second)
	for {
		first = we.env.request(t, http.MethodGet, "/v1/devices/"+deviceID+"/screen/frame", admin.Token, nil, nil)
		if first.Status == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("device did not boot and return a frame: %s", first.Body)
		}
		time.Sleep(2 * time.Second)
	}
	frameOne := decodeFrame(t, first.Body)
	if frameOne.width <= 0 || frameOne.height <= 0 {
		t.Fatalf("frame dimensions = %dx%d", frameOne.width, frameOne.height)
	}

	// Establish a known visible fixture activity before testing BACK. POWER
	// toggles a virtual display whose initial state varies across CI runners.
	wake := we.env.request(t, http.MethodPost, "/v1/devices/"+deviceID+"/input", admin.Token,
		map[string]any{"type": "key", "keycode": 224}, map[string]string{"Idempotency-Key": uuid.NewString()})
	requireStatus(t, wake, 202)
	time.Sleep(2 * time.Second)
	if output, err := exec.Command("adb", "-s", serial, "shell", "am", "start", "-W", "-a", "android.settings.SETTINGS").CombinedOutput(); err != nil {
		t.Fatalf("prepare Settings fixture: %v (%s)", err, output)
	}
	awake := we.env.request(t, http.MethodGet, "/v1/devices/"+deviceID+"/screen/frame", admin.Token, nil, nil)
	requireStatus(t, awake, 200)
	frameOne = decodeFrame(t, awake.Body)
	back := we.env.request(t, http.MethodPost, "/v1/devices/"+deviceID+"/input", admin.Token,
		map[string]any{"type": "key", "keycode": 4}, map[string]string{"Idempotency-Key": uuid.NewString()})
	requireStatus(t, back, 202)
	for deadline := time.Now().Add(12 * time.Second); ; {
		second := we.env.request(t, http.MethodGet, "/v1/devices/"+deviceID+"/screen/frame", admin.Token, nil, nil)
		requireStatus(t, second, 200)
		if !bytes.Equal(sha(frameOne.image), sha(frameFromBody(t, second.Body).image)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("screen did not change after BACK input")
		}
		time.Sleep(500 * time.Millisecond)
	}

	stopped := we.env.request(t, http.MethodPost, "/v1/devices/"+deviceID+"/stop", admin.Token, nil, nil)
	requireStatus(t, stopped, 200)
	container := "zelodroid-" + deviceID[:12]
	stopDeadline := time.Now().Add(20 * time.Second)
	for {
		err := exec.Command("docker", "inspect", container).Run()
		if err != nil {
			break
		}
		if time.Now().After(stopDeadline) {
			t.Fatalf("container %s still exists after device.stop", container)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

type framePayload struct {
	image  []byte
	width  int
	height int
}

func decodeFrame(t *testing.T, body []byte) framePayload {
	t.Helper()
	return frameFromBody(t, body)
}

func frameFromBody(t *testing.T, body []byte) framePayload {
	t.Helper()
	var decoded struct {
		Image  string `json:"image"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode frame: %v (%s)", err, body)
	}
	raw, err := base64.StdEncoding.DecodeString(decoded.Image)
	if err != nil {
		t.Fatalf("decode frame image: %v", err)
	}
	if len(raw) < 24 || string(raw[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatalf("frame is not a PNG (%d bytes)", len(raw))
	}
	return framePayload{image: raw, width: decoded.Width, height: decoded.Height}
}

func sha(data []byte) []byte {
	sum := sha256.Sum256(data)
	return sum[:]
}

// runWorkerLoop is the worker side of the command channel: claim, execute with
// real adb, complete. It stops when stop closes.
func runWorkerLoop(t *testing.T, we *workerEnvironment, workerID, serial string, stop <-chan struct{}) {
	t.Helper()
	service := worker.NewService(we.env.pool)
	id := uuid.MustParse(workerID)
	for {
		select {
		case <-stop:
			return
		default:
		}
		commands, err := service.ClaimCommands(context.Background(), id, 20)
		if err != nil {
			t.Errorf("claim commands: %v", err)
			time.Sleep(200 * time.Millisecond)
			continue
		}
		for _, command := range commands {
			result, runErr := executeCommand(serial, command)
			state := "succeeded"
			failure := ""
			if runErr != nil {
				state = "failed"
				failure = runErr.Error()
			}
			encoded, _ := json.Marshal(result)
			if _, err := service.CompleteCommand(context.Background(), id, command.ID, state, encoded, failure); err != nil {
				t.Errorf("complete command: %v", err)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func executeCommand(serial string, command worker.Command) (map[string]any, error) {
	switch command.Type {
	case "device.start":
		var payload struct {
			DeviceID string `json:"device_id"`
		}
		_ = json.Unmarshal(command.Payload, &payload)
		if payload.DeviceID == "" {
			return nil, fmt.Errorf("device.start payload has no device_id")
		}
		name := "zelodroid-" + payload.DeviceID[:12]
		args := []string{"run", "-d", "--privileged", "--name", name,
			"-p", "127.0.0.1:5555:5555"}
		if _, err := os.Stat("/dev/binderfs/binder"); err == nil {
			args = append(args,
				"-v", "/dev/binderfs:/dev/binderfs",
				"-v", "/dev/binderfs/binder:/dev/binder",
				"-v", "/dev/binderfs/hwbinder:/dev/hwbinder",
				"-v", "/dev/binderfs/vndbinder:/dev/vndbinder")
		}
		args = append(args, "redroid/redroid@sha256:a6c464bbedcf1dcb67dbf91f329fbb19bee5b50631f0ca6bda6ed7c41b0e64e2",
			"androidboot.use_memfd=true", "androidboot.redroid_gpu_mode=guest",
			"androidboot.redroid_width=1080", "androidboot.redroid_height=2400",
			"androidboot.redroid_fps=15")
		if _, err := exec.Command("docker", args...).Output(); err != nil {
			return nil, fmt.Errorf("docker run: %w", err)
		}
		deadline := time.Now().Add(120 * time.Second)
		for {
			_, _ = exec.Command("adb", "connect", serial).Output()
			out, err := adb(serial, "shell", "getprop", "sys.boot_completed")
			if err == nil && string(bytes.TrimSpace(out)) == "1" {
				return map[string]any{"container": name, "serial": serial, "ready": true}, nil
			}
			if time.Now().After(deadline) {
				return nil, fmt.Errorf("device %s did not boot", serial)
			}
			time.Sleep(2 * time.Second)
		}
	case "device.stop":
		var payload struct {
			DeviceID string `json:"device_id"`
		}
		_ = json.Unmarshal(command.Payload, &payload)
		if len(payload.DeviceID) >= 12 {
			_, _ = exec.Command("docker", "rm", "-f", "zelodroid-"+payload.DeviceID[:12]).Output()
		}
		return map[string]any{"stopped": true}, nil
	case "screen.frame":
		raw, err := adb(serial, "exec-out", "screencap", "-p")
		if err != nil {
			return nil, err
		}
		width := int(binary.BigEndian.Uint32(raw[16:20]))
		height := int(binary.BigEndian.Uint32(raw[20:24]))
		return map[string]any{
			"format": "png", "width": width, "height": height,
			"image": base64.StdEncoding.EncodeToString(raw),
		}, nil
	case "input.key":
		var payload struct {
			KeyCode int `json:"keycode"`
		}
		_ = json.Unmarshal(command.Payload, &payload)
		_, err := adb(serial, "shell", "input", "keyevent", fmt.Sprint(payload.KeyCode))
		return map[string]any{"key": true}, err
	case "input.tap":
		var payload struct {
			X int `json:"x"`
			Y int `json:"y"`
		}
		_ = json.Unmarshal(command.Payload, &payload)
		_, err := adb(serial, "shell", "input", "tap", fmt.Sprint(payload.X), fmt.Sprint(payload.Y))
		return map[string]any{"tap": true}, err
	default:
		return nil, fmt.Errorf("unsupported command %q", command.Type)
	}
}

func adb(serial string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	full := append([]string{"-s", serial}, args...)
	cmd := exec.CommandContext(ctx, "adb", full...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("adb %v: %w: %s", args, err, stderr.String())
	}
	return out, nil
}
