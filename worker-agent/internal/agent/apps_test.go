package agent

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestAppExecutors(t *testing.T) {
	previous := runCommand
	defer func() { runCommand = previous }()
	var calls []string
	port := "127.0.0.1:5555"
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		call := name + " " + strings.Join(args, " ")
		calls = append(calls, call)
		if name == "docker" {
			return []byte(port + "\n"), nil
		}
		if strings.Contains(call, "pm list packages") {
			return []byte("package:com.example.z\r\npackage:com.example.a\n"), nil
		}
		return []byte("Success\n"), nil
	}
	a := New(Config{})
	RegisterRuntime(a, RuntimeConfig{})
	payload := []byte(`{"device_id":"d1439398-d3f3-426f-a4e9-43c65994d43c","package_name":"com.example.a"}`)
	result, err := a.executors.Execute(context.Background(), Command{Type: "apps.list", Payload: payload})
	if err != nil || !reflect.DeepEqual(result["packages"], []string{"com.example.a", "com.example.z"}) {
		t.Fatalf("list packages: %v, %v", result, err)
	}
	result, err = a.executors.Execute(context.Background(), Command{Type: "apps.uninstall", Payload: payload})
	if err != nil || result["uninstalled"] != true {
		t.Fatalf("uninstall package: %v, %v", result, err)
	}
	if calls[3] != "adb -s 127.0.0.1:5555 uninstall com.example.a" {
		t.Fatalf("unexpected uninstall call %q", calls[3])
	}
	port = "127.0.0.1:5556"
	if _, err := a.executors.Execute(context.Background(), Command{Type: "apps.list", Payload: payload}); err == nil {
		t.Fatal("command reached a different profile endpoint")
	}
	if len(calls) != 5 {
		t.Fatalf("unexpected ADB invocation: %v", calls)
	}
}
