package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func TestIsolatedProfilesRouteAndReuseSlots(t *testing.T) {
	const first = "d1439398-d3f3-426f-a4e9-43c65994d43c"
	const second = "d1439398-d3f3-426f-a4e9-43c65994d43d"
	const third = "d1439398-d3f3-426f-a4e9-43c65994d43e"
	containers := map[string]int{}
	var inputTargets []string
	previous := runCommand
	t.Cleanup(func() { runCommand = previous })
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		switch name {
		case "mountpoint", "test":
			return nil, nil
		case "docker":
			switch args[0] {
			case "ps":
				var lines []string
				for n, slot := range containers {
					if strings.Contains(args[3], "name=") && !strings.Contains(args[3], n) {
						continue
					}
					lines = append(lines, fmt.Sprintf("%s %d", n, slot))
				}
				return []byte(strings.Join(lines, "\n")), nil
			case "run":
				var n string
				var slot int
				for i, arg := range args {
					if arg == "--name" {
						n = args[i+1]
					}
					if arg == "--label" {
						slot, _ = strconv.Atoi(strings.TrimPrefix(args[i+1], slotLabel+"="))
					}
				}
				if n == "" || slot == 0 || containers[n] != 0 {
					return nil, fmt.Errorf("invalid container allocation")
				}
				if !strings.Contains(strings.Join(args, " "), "127.0.0.1::5555") || !strings.Contains(strings.Join(args, " "), n+"-data:/data") {
					return nil, fmt.Errorf("missing private endpoint or data volume")
				}
				containers[n] = slot
				return []byte(n), nil
			case "inspect":
				slot := containers[args[len(args)-1]]
				if slot == 0 {
					return nil, fmt.Errorf("missing container")
				}
				return []byte(fmt.Sprintf("%d true", slot)), nil
			case "port":
				return []byte(fmt.Sprintf("127.0.0.1:%d", 45000+containers[args[1]])), nil
			case "rm":
				delete(containers, args[len(args)-1])
				return nil, nil
			}
		case "adb":
			if strings.Contains(strings.Join(args, " "), "getprop sys.boot_completed") {
				return []byte("1"), nil
			}
			if strings.Contains(strings.Join(args, " "), "input tap") {
				inputTargets = append(inputTargets, args[1])
				return nil, nil
			}
			if strings.Contains(strings.Join(args, " "), "screencap") {
				port, _ := strconv.Atoi(strings.TrimPrefix(args[1], "127.0.0.1:"))
				return pngFixture(uint32(port-45000), 2400), nil
			}
			return nil, nil
		}
		return nil, fmt.Errorf("unexpected command %s %v", name, args)
	}
	a := New(Config{})
	RegisterRuntime(a, RuntimeConfig{MultiProfileCapacity: 2, BinderRoot: "/slots"})
	call := func(kind, id string) (map[string]any, error) {
		payload, _ := json.Marshal(map[string]any{"device_id": id, "x": 1, "y": 2})
		return a.executors.Execute(context.Background(), Command{Type: kind, Payload: payload})
	}
	for _, id := range []string{first, second} {
		if _, err := call("device.start", id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := call("device.start", third); err == nil {
		t.Fatal("overbooked host slots")
	}
	for i, id := range []string{first, second} {
		result, err := call("screen.frame", id)
		if err != nil || result["width"] != i+1 {
			t.Fatalf("profile %s screen: %v %v", id, result, err)
		}
		if _, err := call("input.tap", id); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(inputTargets, ",") != "127.0.0.1:45001,127.0.0.1:45002" {
		t.Fatalf("input targets %v", inputTargets)
	}
	if _, err := call("screen.frame", third); err == nil {
		t.Fatal("missing profile fell back to another device")
	}
	if _, err := call("screen.frame", ""); err == nil {
		t.Fatal("missing UUID was accepted")
	}
	if _, err := call("device.stop", first); err != nil {
		t.Fatal(err)
	}
	if _, err := call("device.stop", first); err != nil {
		t.Fatal("stop is not idempotent", err)
	}
	if _, err := call("device.start", third); err != nil {
		t.Fatal(err)
	}
	if containers[multiContainerName(third)] != 1 || containers[multiContainerName(second)] != 2 {
		t.Fatalf("slot reuse disturbed another profile: %v", containers)
	}
	if _, err := call("device.restart", second); err != nil {
		t.Fatal(err)
	}
	if containers[multiContainerName(second)] != 2 {
		t.Fatal("restart did not preserve isolated slot")
	}
}
