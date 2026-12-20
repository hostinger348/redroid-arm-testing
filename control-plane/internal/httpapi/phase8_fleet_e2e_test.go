package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// This test is deliberately opt-in: it boots five real Android containers on
// an ARM64 lab host with independently provisioned binderfs mounts.
func TestPhase8FiveProfileE2E(t *testing.T) {
	binary, root, apkPath := os.Getenv("ZELODROID_E2E_WORKER_BINARY"), os.Getenv("ZELODROID_E2E_BINDER_ROOT"), os.Getenv("ZELODROID_E2E_APK")
	gatewayImage := os.Getenv("ZELODROID_E2E_GATEWAY_IMAGE")
	if binary == "" || root == "" || apkPath == "" || gatewayImage == "" {
		t.Skip("real worker, binderfs slots and signed APK required")
	}
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "phase8-fleet-admin", "admin")
	created := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", admin.Token, map[string]any{"name": "phase8-fleet-worker", "capacity_profiles": 5}, nil)
	requireStatus(t, created, 201)
	stateDir := t.TempDir()
	configDir := t.TempDir()
	proxyIP, proxyPort, _ := networkFixture(t, "192.0.2.53")
	caPath := filepath.Join(stateDir, "ca.pem")
	if err := os.WriteFile(caPath, we.ca.CertificatePEM(), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	worker := exec.CommandContext(ctx, binary, "--control-plane", we.mtls.URL, "--enroll-code", nestedID(t, created.Body, "enrollment_code"), "--ca-cert", caPath, "--state-dir", stateDir, "--heartbeat-interval", "1s", "--runtime-slots", "5", "--binder-root", root, "--gateway-image", gatewayImage, "--gateway-config-dir", configDir)
	worker.Stdout, worker.Stderr = os.Stdout, os.Stderr
	if err := worker.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	workerDone := make(chan struct{})
	var workerErr error
	go func() { workerErr = worker.Wait(); close(workerDone) }()
	t.Cleanup(func() { cancel(); <-workerDone })
	for deadline := time.Now().Add(30 * time.Second); ; {
		select {
		case <-workerDone:
			t.Fatalf("worker exited: %v", workerErr)
		default:
		}
		var online int
		if err := we.env.pool.QueryRow(context.Background(), `SELECT count(*) FROM workers WHERE name='phase8-fleet-worker' AND status='online' AND capabilities @> '{"multi_profile_runtime":true,"runtime_capacity":5}'::jsonb`).Scan(&online); err != nil {
			t.Fatal(err)
		}
		if online == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("isolated worker did not enroll")
		}
		time.Sleep(time.Second)
	}
	var ids []string
	for i := 0; i < 5; i++ {
		device := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": fmt.Sprintf("fleet-profile-%d", i+1), "purpose": "app_testing", "capabilities": []string{"app_testing"}}, nil)
		requireStatus(t, device, 201)
		id := nestedID(t, device.Body, "device", "id")
		writeGatewayFixture(t, configDir, id, proxyIP, proxyPort)
		ids = append(ids, id)
		t.Cleanup(func() {
			result, err := we.env.doRequest(http.MethodGet, "/v1/devices/"+id, admin.Token, nil, nil)
			if err == nil && result.Status == 200 && nestedID(t, result.Body, "device", "state") != "stopped" {
				_, _ = we.env.doRequest(http.MethodPost, "/v1/devices/"+id+"/stop", admin.Token, nil, nil)
				_ = waitDeviceCommand(t, we, id, "device.stop", 30*time.Second, workerDone)
			}
			_ = exec.Command("docker", "rm", "-f", "zelodroid-"+id+"-gateway", "zelodroid-"+id).Run()
			_ = exec.Command("docker", "volume", "rm", "zelodroid-"+id+"-data").Run()
		})
	}
	start := func(id string) {
		var result httpResult
		for deadline := time.Now().Add(3 * time.Second); ; {
			result = we.env.request(t, http.MethodPost, "/v1/devices/"+id+"/start", admin.Token, nil, nil)
			if result.Status != 503 || time.Now().After(deadline) {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
		requireStatus(t, result, 200)
		if nestedID(t, result.Body, "device", "state") != "starting" {
			t.Fatal("boot was not asynchronous")
		}
	}
	wait := func(id, kind string) {
		if err := waitDeviceCommand(t, we, id, kind, 150*time.Second, workerDone); err != nil {
			t.Fatal(err)
		}
	}
	bootStarted := time.Now()
	for _, id := range ids {
		start(id)
	}
	for _, id := range ids {
		wait(id, "device.start")
	}
	bootSeconds := time.Since(bootStarted).Seconds()
	t.Logf("five-profile cold boot batch complete in %.2fs", bootSeconds)
	if bootSeconds >= 90 {
		t.Fatalf("cold boot batch exceeded 90 seconds: %.2f", bootSeconds)
	}
	serials := map[string]string{}
	inspect := func(id string) {
		var raw []byte
		if err := we.env.pool.QueryRow(context.Background(), `SELECT result FROM worker_commands WHERE type='device.start' AND payload->>'device_id'=$1 AND state='succeeded' ORDER BY created_at DESC LIMIT 1`, id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var target struct {
			Serial string `json:"serial"`
			Slot   int    `json:"slot"`
		}
		if err := json.Unmarshal(raw, &target); err != nil || !strings.HasPrefix(target.Serial, "127.0.0.1:") || target.Slot < 1 || target.Slot > 5 {
			t.Fatalf("bad runtime target %s", raw)
		}
		for other, serial := range serials {
			if other != id && serial == target.Serial {
				t.Fatal("two profiles share an ADB port")
			}
		}
		serials[id] = target.Serial
	}
	for _, id := range ids {
		inspect(id)
	}
	checkScreen := func(id string) {
		frame := we.env.request(t, http.MethodGet, "/v1/devices/"+id+"/screen/frame", admin.Token, nil, nil)
		requireStatus(t, frame, 200)
		if image, ok := decodeBody(t, frame.Body)["image"].(string); !ok || len(image) < 100 {
			t.Fatal("empty screen frame")
		}
	}
	for _, id := range ids {
		checkScreen(id)
		requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+id+"/input", admin.Token, map[string]any{"type": "key", "keycode": 3}, nil), 202)
		wait(id, "input.key")
	}
	// Custom APK goes through the ordinary upload and install APIs. Installing
	// one profile first proves the other four receive no app state from it.
	data, err := os.ReadFile(apkPath)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, we.env.server.URL+"/v1/apps/custom", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+admin.Token)
	req.Header.Set("X-ZeloDroid-Activation", admin.Certificate)
	req.Header.Set("Content-Type", "application/vnd.android.package-archive")
	resp, err := we.env.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, httpResult{Status: resp.StatusCode, Body: body}, 201)
	appID, packageName := nestedID(t, body, "app", "id"), nestedID(t, body, "app", "package_name")
	install := func(id string) {
		requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+id+"/apps/install", admin.Token, map[string]any{"app_id": appID}, nil), 202)
		wait(id, "apps.install")
	}
	appPresent := func(id string, want bool) {
		result := we.env.request(t, http.MethodGet, "/v1/devices/"+id+"/apps", admin.Token, nil, nil)
		requireStatus(t, result, 200)
		var apps struct {
			Packages []string `json:"packages"`
		}
		if err := json.Unmarshal(result.Body, &apps); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(apps.Packages, packageName) != want {
			t.Fatalf("profile %s unexpected application state", id)
		}
	}
	install(ids[0])
	appPresent(ids[0], true)
	for _, id := range ids[1:] {
		appPresent(id, false)
		install(id)
		appPresent(id, true)
	}
	awaitRun := func(result httpResult, n int) {
		requireStatus(t, result, 202)
		runID := nestedID(t, result.Body, "run_id")
		if len(decodeBody(t, result.Body)["session_ids"].([]any)) != n {
			t.Fatal("wrong number of parallel sessions")
		}
		for deadline := time.Now().Add(3 * time.Minute); ; {
			status := we.env.request(t, http.MethodGet, "/v1/tests/runs/"+runID+"/results", admin.Token, nil, nil)
			requireStatus(t, status, 200)
			value := decodeBody(t, status.Body)
			if value["state"] == "passed" {
				return
			}
			if value["state"] == "failed" || value["state"] == "cancelled" || time.Now().After(deadline) {
				t.Fatalf("parallel automation failed: %s", status.Body)
			}
			time.Sleep(time.Second)
		}
	}
	source := `import json, os, subprocess
device = os.environ['ZELODROID_DEVICE_ID']
serial = os.environ['ZELODROID_ADB_SERIAL']
def adb(*args):
    return subprocess.check_output(['adb','-s',serial,*args], text=True, timeout=10).strip()
assert adb('shell','getprop','sys.boot_completed') == '1'
adb('shell', 'echo ' + device + ' > /data/local/tmp/zelodroid-phase8-marker')
assert adb('shell','cat','/data/local/tmp/zelodroid-phase8-marker') == device
print(json.dumps({'step':'private-device-marker','status':'passed'}))`
	awaitRun(we.env.request(t, http.MethodPost, "/v1/tests/run", admin.Token, map[string]any{"profiles": ids, "script_name": "multi.py", "script_language": "python", "script_source": source}, nil), 5)
	t.Log("five parallel developer scripts passed")
	yaml := `name: independent Appium sessions
app_package: com.zelodroid.phase7fixture
app_activity: .MainActivity
steps:
  - action: assert
    using: accessibility id
    locator: phase7-label
    text: ZeloDroid Phase 7
  - action: wait
    duration_ms: 500
`
	awaitRun(we.env.request(t, http.MethodPost, "/v1/tests/run", admin.Token, map[string]any{"profiles": ids[:2], "workflow_yaml": yaml}, nil), 2)
	t.Log("two parallel Appium sessions on the same worker passed")
	marker := func(id string) {
		out, err := exec.Command("adb", "-s", serials[id], "shell", "cat", "/data/local/tmp/zelodroid-phase8-marker").Output()
		if err != nil || strings.TrimSpace(string(out)) != id {
			t.Fatalf("private profile marker mismatch %s: %v", id, err)
		}
	}
	for _, id := range ids {
		marker(id)
	}
	churnStart := time.Now()
	cycles := 0
	for time.Since(churnStart) < 10*time.Minute || cycles < 5 {
		id := ids[cycles%len(ids)]
		requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+id+"/stop", admin.Token, nil, nil), 200)
		wait(id, "device.stop")
		delete(serials, id)
		start(id)
		wait(id, "device.start")
		inspect(id)
		for _, profile := range ids {
			marker(profile)
			checkScreen(profile)
			appPresent(profile, true)
		}
		cycles++
		t.Logf("churn cycle %d: five profiles healthy, elapsed %s", cycles, time.Since(churnStart).Round(time.Second))
		if time.Since(churnStart) < 10*time.Minute {
			time.Sleep(15 * time.Second)
		}
	}
	for _, id := range ids {
		requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+id+"/stop", admin.Token, nil, nil), 200)
	}
	for _, id := range ids {
		wait(id, "device.stop")
	}
	var active int
	if err := we.env.pool.QueryRow(context.Background(), `SELECT active_profiles FROM workers WHERE name='phase8-fleet-worker'`).Scan(&active); err != nil || active != 0 {
		t.Fatalf("worker did not release all leases: %d, %v", active, err)
	}
	out, err := exec.Command("docker", "ps", "-a", "--filter", "label=com.zelodroid.runtime-slot", "--format", "{{.Names}}").Output()
	if err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("orphan runtime containers: %s %v", out, err)
	}
	t.Logf("five-profile churn passed: %d cycles, %s, all leases and runtime slots reclaimed", cycles, time.Since(churnStart).Round(time.Second))
}
