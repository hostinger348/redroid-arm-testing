package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

const policyFixtureImage = "redroid/redroid@sha256:a6c464bbedcf1dcb67dbf91f329fbb19bee5b50631f0ca6bda6ed7c41b0e64e2"

func enablePolicyFeature(t *testing.T, e *testEnvironment, admin seededIdentity) {
	t.Helper()
	claims, err := e.issuer.ParseActivation(e.adminActivations[admin.Token])
	if err != nil {
		t.Fatal(err)
	}
	claims.Limits = json.RawMessage(`{"policyManagement":true,"githubProvider":true}`)
	certificate, err := e.issuer.SignActivation(claims)
	if err != nil {
		t.Fatal(err)
	}
	e.adminActivations[admin.Token] = certificate
}

func policyFixtureDocument(android int) map[string]any {
	return map[string]any{"target_platform": "redroid-arm", "image_digest": policyFixtureImage, "android_version": android, "browser_version": "", "environment_config": map[string]any{"gpu_mode": "guest"}, "network_policy": map[string]any{"dns_ip": "192.0.2.53"}, "retention_policy": map[string]any{"max_days": 7}, "evidence_policy": map[string]any{"allowed_modes": []string{"logs-only"}}, "effective_from": time.Now().Add(-time.Minute)}
}

func TestPhase8PolicyContracts(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedIdentity(t, "policy-admin", "admin")
	requireStatus(t, e.request(t, http.MethodGet, "/v1/policies", admin.Token, nil, nil), 403)
	enablePolicyFeature(t, e, admin)
	doc := policyFixtureDocument(14)
	bad := policyFixtureDocument(14)
	bad["image_digest"] = "redroid:latest"
	requireStatus(t, e.request(t, http.MethodPost, "/v1/policies", admin.Token, bad, nil), 400)
	created := e.request(t, http.MethodPost, "/v1/policies", admin.Token, doc, nil)
	requireStatus(t, created, 201)
	id := nestedID(t, created.Body, "id")
	transition := func(action string, profile string, status int) {
		t.Helper()
		body := map[string]any{"action": action}
		if profile != "" {
			body["profile_id"] = profile
		}
		requireStatus(t, e.request(t, http.MethodPost, "/v1/policies/"+id+"/transition", admin.Token, body, nil), status)
	}
	transition("publish", "", 409)
	transition("sign", "", 409)
	transition("review", "", 200)
	transition("sign", "", 200)
	device := e.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "staging", "android_version": 14}, nil)
	requireStatus(t, device, 201)
	transition("stage", nestedID(t, device.Body, "device", "id"), 200)
	transition("canary", nestedID(t, device.Body, "device", "id"), 409)
	other := e.seedIdentity(t, "policy-other", "admin")
	enablePolicyFeature(t, e, other)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/policies/"+id+"/transition", other.Token, map[string]any{"action": "rollback"}, nil), 404)
	transition("rollback", "", 200)
}

// This runs in the existing real isolated-network E2E, using its approved fixture gateway.
func verifyRealPolicyLifecycle(t *testing.T, we *workerEnvironment, admin seededIdentity, ids []string, configDir, proxyIP string, proxyPort int, done <-chan struct{}) {
	t.Helper()
	raw, err := exec.Command("docker", "exec", "zelodroid-"+ids[0], "getprop", "ro.build.version.release").Output()
	if err != nil {
		t.Fatal(err)
	}
	android, err := strconv.Atoi(strings.Split(strings.TrimSpace(string(raw)), ".")[0])
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path string, body any, status int) httpResult {
		t.Helper()
		result := we.env.request(t, method, path, admin.Token, body, nil)
		requireStatus(t, result, status)
		return result
	}
	for _, id := range ids {
		request(http.MethodPost, "/v1/devices/"+id+"/stop", nil, 200)
		if err := waitDeviceCommand(t, we, id, "device.stop", 30*time.Second, done); err != nil {
			t.Fatal(err)
		}
	}
	enablePolicyFeature(t, we.env, admin)
	policy := request(http.MethodPost, "/v1/policies", policyFixtureDocument(android), 201)
	id := nestedID(t, policy.Body, "id")
	transition := func(action, profile string, status int) {
		t.Helper()
		body := map[string]any{"action": action}
		if profile != "" {
			body["profile_id"] = profile
		}
		request(http.MethodPost, "/v1/policies/"+id+"/transition", body, status)
	}
	transition("review", "", 200)
	transition("sign", "", 200)
	for _, phase := range []string{"stage", "canary"} {
		device := request(http.MethodPost, "/v1/devices", map[string]any{"name": "policy-" + phase, "android_version": android}, 201)
		profile := nestedID(t, device.Body, "device", "id")
		writeGatewayFixture(t, configDir, profile, proxyIP, proxyPort)
		t.Cleanup(func() {
			_ = exec.Command("docker", "rm", "-f", "zelodroid-"+profile+"-gateway", "zelodroid-"+profile).Run()
			_ = exec.Command("docker", "volume", "rm", "zelodroid-"+profile+"-data").Run()
		})
		transition(phase, profile, 200)
		if phase == "canary" {
			transition("publish", "", 409)
		}
		request(http.MethodPost, "/v1/devices/"+profile+"/start", nil, 200)
		if err := waitDeviceCommand(t, we, profile, "device.start", 150*time.Second, done); err != nil {
			t.Fatal(err)
		}
		request(http.MethodPost, "/v1/tests/run", map[string]any{"profiles": []string{profile}, "script_name": "policy-denied.py", "script_language": "python", "script_source": "print(1)", "evidence_mode": "assigned-capture", "capture": "screenshots"}, 403)
		request(http.MethodPost, "/v1/devices/"+profile+"/stop", nil, 200)
		if err := waitDeviceCommand(t, we, profile, "device.stop", 30*time.Second, done); err != nil {
			t.Fatal(err)
		}
	}
	// Queue under the old rules, then activate the stricter policy before boot.
	queuedDevice := request(http.MethodPost, "/v1/devices", map[string]any{"name": "policy-queued", "android_version": android, "purpose": "app_testing", "capabilities": []string{"app_testing"}}, 201)
	queuedProfile := nestedID(t, queuedDevice.Body, "device", "id")
	writeGatewayFixture(t, configDir, queuedProfile, proxyIP, proxyPort)
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", "zelodroid-"+queuedProfile+"-gateway", "zelodroid-"+queuedProfile).Run()
		_ = exec.Command("docker", "volume", "rm", "zelodroid-"+queuedProfile+"-data").Run()
	})
	queued := request(http.MethodPost, "/v1/fleets/run", map[string]any{"rolling": true, "parallel": 1, "warm_pool": 0, "profiles": []string{queuedProfile}, "script_name": "queued-denied.py", "script_language": "python", "script_source": "print(1)", "evidence_mode": "assigned-capture", "capture": "screenshots"}, 202)
	runID := nestedID(t, queued.Body, "run_id")
	transition("publish", "", 200)
	for deadline := time.Now().Add(90 * time.Second); ; {
		if err := we.api.AdvanceFleetScheduler(context.Background()); err != nil {
			t.Fatal(err)
		}
		var state, stage string
		var days int
		var dispatched bool
		if err := we.env.pool.QueryRow(context.Background(), `SELECT state,rolling_state,COALESCE(retention_days,0),command_id IS NOT NULL FROM workflow_sessions WHERE run_id=$1`, runID).Scan(&state, &stage, &days, &dispatched); err != nil {
			t.Fatal(err)
		}
		if stage == "done" {
			if state != "failed" || dispatched || days != 7 {
				t.Fatalf("queued policy enforcement: state=%s dispatched=%t retention=%d", state, dispatched, days)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("queued policy workflow did not finish: %s %s", state, stage)
		}
		time.Sleep(time.Second)
	}
	t.Log("queued workflow rejected by newly applied policy before execution; retention capped")
	transition("rollback", "", 200)
	t.Log("signed environment policy staging and canary boots verified; published and rolled back")
	for _, id := range ids {
		request(http.MethodPost, "/v1/devices/"+id+"/start", nil, 200)
		if err := waitDeviceCommand(t, we, id, "device.start", 150*time.Second, done); err != nil {
			t.Fatal(err)
		}
	}
}
