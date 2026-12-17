package agent

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"
)

func pngFixture(width, height uint32) []byte {
	data := make([]byte, 24)
	copy(data, []byte("\x89PNG\r\n\x1a\n"))
	binary.BigEndian.PutUint32(data[16:20], width)
	binary.BigEndian.PutUint32(data[20:24], height)
	return data
}

func withFakeRun(t *testing.T, output []byte, calls *[][]string) {
	t.Helper()
	previous := runCommand
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		*calls = append(*calls, append([]string{name}, args...))
		return output, nil
	}
	t.Cleanup(func() { runCommand = previous })
}

func TestScreenFrameReturnsPNGAndDimensions(t *testing.T) {
	var calls [][]string
	frame := pngFixture(1080, 2400)
	withFakeRun(t, frame, &calls)

	agent := New(Config{})
	RegisterRuntime(agent, RuntimeConfig{ADBSerial: "127.0.0.1:5555"})
	result, err := agent.executors.Execute(context.Background(), Command{Type: "screen.frame"})
	if err != nil {
		t.Fatalf("screen.frame: %v", err)
	}
	if result["width"] != 1080 || result["height"] != 2400 {
		t.Fatalf("dimensions = %v x %v", result["width"], result["height"])
	}
	encoded, _ := result["image"].(string)
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || string(decoded) != string(frame) {
		t.Fatalf("image base64 did not round-trip")
	}
	if len(calls) != 1 || !strings.Contains(strings.Join(calls[0], " "), "exec-out screencap -p") {
		t.Fatalf("unexpected adb call: %v", calls)
	}
}

func TestInputTapBuildsCoordinates(t *testing.T) {
	var calls [][]string
	withFakeRun(t, nil, &calls)
	agent := New(Config{})
	RegisterRuntime(agent, RuntimeConfig{})

	payload, _ := json.Marshal(map[string]int{"x": 120, "y": 640})
	if _, err := agent.executors.Execute(context.Background(),
		Command{Type: "input.tap", Payload: payload}); err != nil {
		t.Fatalf("input.tap: %v", err)
	}
	joined := strings.Join(calls[0], " ")
	if !strings.Contains(joined, "input tap 120 640") {
		t.Fatalf("unexpected tap call: %s", joined)
	}
}

func TestInputTextEscapesSpaces(t *testing.T) {
	var calls [][]string
	withFakeRun(t, nil, &calls)
	agent := New(Config{})
	RegisterRuntime(agent, RuntimeConfig{})

	payload, _ := json.Marshal(map[string]string{"text": "hello world"})
	if _, err := agent.executors.Execute(context.Background(),
		Command{Type: "input.text", Payload: payload}); err != nil {
		t.Fatalf("input.text: %v", err)
	}
	joined := strings.Join(calls[0], " ")
	if !strings.Contains(joined, "input text hello%sworld") {
		t.Fatalf("unexpected text call: %s", joined)
	}
}

func TestUnknownCommandStillFailsClosed(t *testing.T) {
	agent := New(Config{})
	RegisterRuntime(agent, RuntimeConfig{})
	if _, err := agent.executors.Execute(context.Background(),
		Command{Type: "device.erase"}); err == nil {
		t.Fatal("unexpected success for an unregistered command")
	}
}

func TestDeviceStartBootsAndWaits(t *testing.T) {
	var calls [][]string
	previous := runCommand
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		joined := strings.Join(args, " ")
		switch {
		case name == "adb" && strings.Contains(joined, "getprop"):
			return []byte("1\r\n"), nil
		case name == "docker" && len(args) > 0 && args[0] == "run":
			return []byte("container-id\n"), nil
		default:
			return nil, nil
		}
	}
	t.Cleanup(func() { runCommand = previous })

	agent := New(Config{})
	RegisterRuntime(agent, RuntimeConfig{RedroidPort: 5555})
	payload, _ := json.Marshal(map[string]string{
		"device_id": "d1439398-d3f3-426f-a4e9-43c65994d43c",
	})
	result, err := agent.executors.Execute(context.Background(),
		Command{Type: "device.start", Payload: payload})
	if err != nil {
		t.Fatalf("device.start: %v", err)
	}
	if result["ready"] != true || result["serial"] != "127.0.0.1:5555" {
		t.Fatalf("unexpected device.start result: %v", result)
	}
	var dockerRun bool
	for _, call := range calls {
		if call[0] == "docker" && len(call) > 3 && call[1] == "run" {
			dockerRun = strings.Contains(strings.Join(call, " "), "zelodroid-d1439398-d3")
			if !dockerRun {
				t.Fatalf("container name missing from docker run: %v", call)
			}
		}
	}
	if !dockerRun {
		t.Fatal("device.start did not invoke docker run")
	}
}

func TestDeviceStopRemovesContainer(t *testing.T) {
	var calls [][]string
	withFakeRun(t, nil, &calls)
	agent := New(Config{})
	RegisterRuntime(agent, RuntimeConfig{})
	payload, _ := json.Marshal(map[string]string{"device_id": "abc-123"})
	if _, err := agent.executors.Execute(context.Background(),
		Command{Type: "device.stop", Payload: payload}); err != nil {
		t.Fatalf("device.stop: %v", err)
	}
	joined := strings.Join(calls[0], " ")
	if !strings.Contains(joined, "rm -f zelodroid-abc-123") {
		t.Fatalf("unexpected stop call: %s", joined)
	}
}