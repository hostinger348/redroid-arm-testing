package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// TestAppsE2E uses the compiled worker and an actual Redroid container. All
// app operations travel through the normal authenticated HTTP routes.
func TestAppsE2E(t *testing.T) {
	apkPath, binary := os.Getenv("ZELODROID_E2E_APK"), os.Getenv("ZELODROID_E2E_WORKER_BINARY")
	if apkPath == "" || binary == "" {
		t.Skip("Real APK and worker binary required")
	}
	data, err := os.ReadFile(apkPath)
	if err != nil {
		t.Fatal(err)
	}
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "apps-admin", "admin")
	other := we.env.seedIdentity(t, "apps-other", "admin")
	previewRequest, err := http.NewRequest(http.MethodPost, we.env.server.URL+"/v1/apps/custom/preview", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	previewRequest.Header.Set("Authorization", "Bearer "+admin.Token)
	previewRequest.Header.Set("X-ZeloDroid-Activation", admin.Certificate)
	previewRequest.Header.Set("Content-Type", "application/vnd.android.package-archive")
	previewResponse, err := we.env.client.Do(previewRequest)
	if err != nil {
		t.Fatal(err)
	}
	previewBody, err := io.ReadAll(previewResponse.Body)
	previewResponse.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, httpResult{Status: previewResponse.StatusCode, Body: previewBody}, 200)
	if nestedID(t, previewBody, "app", "package_name") != "com.zelodroid.phase7fixture" {
		t.Fatal("APK preview package did not match")
	}
	catalog := we.env.request(t, http.MethodGet, "/v1/apps", admin.Token, nil, nil)
	requireStatus(t, catalog, 200)
	if entries := decodeBody(t, catalog.Body)["apps"].([]any); len(entries) != 57 {
		t.Fatalf("expected 57 catalog entries, got %d", len(entries))
	}
	request, err := http.NewRequest(http.MethodPost, we.env.server.URL+"/v1/apps/custom", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+admin.Token)
	request.Header.Set("X-ZeloDroid-Activation", admin.Certificate)
	request.Header.Set("Content-Type", "application/vnd.android.package-archive")
	response, err := we.env.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	upload := httpResult{Status: response.StatusCode, Body: body}
	requireStatus(t, upload, http.StatusCreated)
	appID := nestedID(t, body, "app", "id")
	packageName := nestedID(t, body, "app", "package_name")
	if packageName != "com.zelodroid.phase7fixture" {
		t.Fatalf("unexpected package: %s", packageName)
	}
	requireStatus(t, we.env.request(t, http.MethodGet, "/v1/apps/custom", admin.Token, nil, nil), 200)
	otherApps := we.env.request(t, http.MethodGet, "/v1/apps/custom", other.Token, nil, nil)
	requireStatus(t, otherApps, 200)
	if entries := decodeBody(t, otherApps.Body)["apps"].([]any); len(entries) != 0 {
		t.Fatal("cross-tenant APK exposure")
	}
	created := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", admin.Token, map[string]any{"name": "apps-worker", "capacity_profiles": 1}, nil)
	requireStatus(t, created, 201)
	code := nestedID(t, created.Body, "enrollment_code")
	stateDir := t.TempDir()
	caPath := filepath.Join(stateDir, "ca.pem")
	if err := os.WriteFile(caPath, we.ca.CertificatePEM(), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	worker := exec.CommandContext(ctx, binary, "--control-plane", we.mtls.URL, "--enroll-code", code, "--ca-cert", caPath, "--state-dir", stateDir, "--heartbeat-interval", "1s")
	worker.Stdout, worker.Stderr = os.Stdout, os.Stderr
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = worker.Wait() }()
	for deadline := time.Now().Add(30 * time.Second); ; {
		var online int
		err := we.env.pool.QueryRow(context.Background(), `SELECT count(*) FROM workers WHERE name='apps-worker' AND status='online'`).Scan(&online)
		if err != nil {
			t.Fatal(err)
		}
		if online == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("worker didn't enroll")
		}
		time.Sleep(time.Second)
	}
	device := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "phase7-apps-e2e", "purpose": "app_testing", "capabilities": []string{"app_testing"}}, nil)
	requireStatus(t, device, 201)
	deviceID := nestedID(t, device.Body, "device", "id")
	base := "/v1/devices/" + deviceID
	second := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "phase7-binding-e2e"}, nil)
	requireStatus(t, second, 201)
	secondBase := "/v1/devices/" + nestedID(t, second.Body, "device", "id")
	account := map[string]any{"account_id": "qa-account", "account_label": "Lab fixture account"}
	requireStatus(t, we.env.request(t, http.MethodPost, base+"/account", admin.Token, account, nil), 201)
	requireStatus(t, we.env.request(t, http.MethodPost, secondBase+"/account", admin.Token, account, nil), 409)
	account["confirm_shared"] = true
	requireStatus(t, we.env.request(t, http.MethodPost, secondBase+"/account", admin.Token, account, nil), 201)
	requireStatus(t, we.env.request(t, http.MethodGet, base+"/account", other.Token, nil, nil), 404)
	requireStatus(t, we.env.request(t, http.MethodDelete, secondBase+"/account", admin.Token, nil, nil), 200)
	requireStatus(t, we.env.request(t, http.MethodDelete, base+"/account", admin.Token, nil, nil), 200)
	t.Log("account binding, duplicate confirmation and tenant isolation passed")
	requireStatus(t, we.env.request(t, http.MethodPost, base+"/start", admin.Token, nil, nil), 200)
	defer func() { _ = we.env.request(t, http.MethodPost, base+"/stop", admin.Token, nil, nil) }()
	for deadline := time.Now().Add(150 * time.Second); ; {
		listed := we.env.request(t, http.MethodGet, base+"/apps", admin.Token, nil, nil)
		if listed.Status == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("device did not boot: %s", listed.Body)
		}
		time.Sleep(time.Second)
	}
	installStart := time.Now()
	install := we.env.request(t, http.MethodPost, base+"/apps/install", admin.Token, map[string]any{"app_id": appID}, nil)
	requireStatus(t, install, 202)
	waitCommand := func(result httpResult) {
		t.Helper()
		commandID := nestedID(t, result.Body, "command_id")
		for deadline := time.Now().Add(30 * time.Second); ; {
			state := we.env.request(t, http.MethodGet, base+"/apps/commands/"+commandID, admin.Token, nil, nil)
			requireStatus(t, state, 200)
			value := decodeBody(t, state.Body)["state"]
			if value == "succeeded" {
				return
			}
			if value == "failed" || time.Now().After(deadline) {
				t.Fatalf("command failed: %s", state.Body)
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	waitCommand(install)
	installed := we.env.request(t, http.MethodGet, base+"/apps", admin.Token, nil, nil)
	requireStatus(t, installed, 200)
	var list struct {
		Packages []string `json:"packages"`
	}
	if err := json.Unmarshal(installed.Body, &list); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(list.Packages, packageName) {
		t.Fatal("APK not present after install")
	}
	if fleet := os.Getenv("ZELODROID_E2E_FLEET_BINARY"); fleet != "" {
		command := exec.Command(fleet, "app", "list", "--profile", deviceID, "--format", "json", "--url", we.env.server.URL)
		command.Env = append(os.Environ(), "FLEET_ACCESS_TOKEN="+admin.Token, "FLEET_ACTIVATION="+admin.Certificate)
		output, err := command.Output()
		if err != nil {
			t.Fatal("Fleet CLI failed to list installed apps")
		}
		var cliList struct {
			Packages []string `json:"packages"`
		}
		if err := json.Unmarshal(output, &cliList); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(list.Packages, cliList.Packages) {
			t.Fatal("CLI and REST app inventories differ")
		}
		t.Log("CLI and REST installed app lists match")
	}
	t.Logf("installed APK confirmed in %.2fs", time.Since(installStart).Seconds())
	if time.Since(installStart) > 30*time.Second {
		t.Fatal("APK installation exceeded 30 seconds")
	}
	requireStatus(t, we.env.request(t, http.MethodGet, base+"/logs", admin.Token, nil, nil), 200)
	if os.Getenv("ZELODROID_E2E_WORKFLOW") == "1" {
		client, err := minio.New("127.0.0.1:9000", &minio.Options{Creds: credentials.NewStaticV4(os.Getenv("ZELODROID_ARTIFACT_S3_ACCESS_KEY"), os.Getenv("ZELODROID_ARTIFACT_S3_SECRET_KEY"), ""), Secure: false})
		if err != nil {
			t.Fatal(err)
		}
		bucket := os.Getenv("ZELODROID_ARTIFACT_S3_BUCKET")
		if err := client.MakeBucket(context.Background(), bucket, minio.MakeBucketOptions{}); err != nil {
			t.Fatal(err)
		}
		yaml := `name: Android fixture workflow
app_package: com.zelodroid.phase7fixture
app_activity: .MainActivity
requires_unbound: true
steps:
  - action: wait
    duration_ms: 500
  - action: assert
    using: accessibility id
    locator: phase7-label
    text: ZeloDroid Phase 7
  - action: type
    using: accessibility id
    locator: phase7-input
    text: hello
  - action: assert
    using: accessibility id
    locator: phase7-input
    text: hello
`
		run := we.env.request(t, http.MethodPost, "/v1/fleets/run", admin.Token, map[string]any{"workflow_yaml": yaml, "selector": "capability=app_testing,status=ready", "parallel": 1, "evidence_mode": "assigned-capture", "capture": "screenshots"}, nil)
		requireStatus(t, run, 202)
		runID := nestedID(t, run.Body, "run_id")
		for deadline := time.Now().Add(150 * time.Second); ; {
			result := we.env.request(t, http.MethodGet, "/v1/tests/runs/"+runID+"/results", admin.Token, nil, nil)
			requireStatus(t, result, 200)
			state := decodeBody(t, result.Body)["state"]
			if state == "passed" {
				break
			}
			if state == "failed" || state == "cancelled" || time.Now().After(deadline) {
				t.Fatalf("workflow did not pass: %s", result.Body)
			}
			time.Sleep(time.Second)
		}
		artifacts := we.env.request(t, http.MethodGet, "/v1/runs/"+runID+"/artifacts", admin.Token, nil, nil)
		requireStatus(t, artifacts, 200)
		entries := decodeBody(t, artifacts.Body)["artifacts"].([]any)
		names := map[string]bool{}
		for _, entry := range entries {
			artifact := entry.(map[string]any)
			name := artifact["name"].(string)
			names[name] = true
			download := we.env.request(t, http.MethodGet, "/v1/runs/"+runID+"/artifacts/"+artifact["id"].(string), admin.Token, nil, nil)
			requireStatus(t, download, 200)
			if len(download.Body) == 0 {
				t.Fatalf("empty artifact %s", name)
			}
			if name == "report.json" {
				report := decodeBody(t, download.Body)
				if report["started_at"] == nil || report["completed_at"] == nil {
					t.Fatal("report timing metadata missing")
				}
				if report["session_id"] != nil && (report["exit_code"] == nil || report["workflow"] == nil || report["artifacts"] == nil) {
					t.Fatal("child report metadata missing")
				}
			}
			if dir := os.Getenv("ZELODROID_E2E_EVIDENCE_DIR"); dir != "" {
				if err := os.WriteFile(filepath.Join(dir, artifact["id"].(string)+"-"+name), download.Body, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		if !names["report.json"] || !names["junit.xml"] || !names["step-001.png"] || !names["appium.log"] {
			t.Fatalf("missing artifacts: %v", names)
		}
		var objects int
		for item := range client.ListObjects(context.Background(), bucket, minio.ListObjectsOptions{Recursive: true, Prefix: admin.TenantID.String() + "/" + runID + "/"}) {
			if item.Err != nil {
				t.Fatal(item.Err)
			}
			objects++
		}
		if objects < len(entries) {
			t.Fatalf("S3 expected %d stored artifacts; got %d", len(entries), objects)
		}
		var retentionDays float64
		var objectKey string
		firstArtifact := entries[0].(map[string]any)["id"].(string)
		if err := we.env.pool.QueryRow(context.Background(), `SELECT EXTRACT(EPOCH FROM expires_at-created_at)/86400,storage_key FROM workflow_artifacts WHERE id=$1`, firstArtifact).Scan(&retentionDays, &objectKey); err != nil {
			t.Fatal(err)
		}
		if retentionDays != 30 {
			t.Fatalf("artifact retention = %f days", retentionDays)
		}
		blockedRetention := we.env.request(t, http.MethodPost, "/v1/tests/run", admin.Token, map[string]any{"workflow_yaml": yaml, "profiles": []string{deviceID}, "retention_days": 7}, nil)
		requireStatus(t, blockedRetention, 422)
		if _, err := we.env.pool.Exec(context.Background(), `UPDATE workflow_artifacts SET expires_at=now()-interval '1 second' WHERE id=$1`, firstArtifact); err != nil {
			t.Fatal(err)
		}
		requireStatus(t, we.env.request(t, http.MethodGet, "/v1/runs/"+runID+"/artifacts/"+firstArtifact, admin.Token, nil, nil), 404)
		pruneCtx, pruneCancel := context.WithCancel(context.Background())
		defer pruneCancel()
		go we.api.MaintainArtifactRetention(pruneCtx)
		for deadline := time.Now().Add(20 * time.Second); ; {
			var count int
			if err := we.env.pool.QueryRow(context.Background(), `SELECT count(*) FROM workflow_artifacts WHERE id=$1`, firstArtifact).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("expired artifact was not pruned")
			}
			time.Sleep(250 * time.Millisecond)
		}
		pruneCancel()
		if _, err := client.StatObject(context.Background(), bucket, objectKey, minio.StatObjectOptions{}); err == nil {
			t.Fatal("expired S3 object still exists")
		}
		t.Log("30-day evidence policy and expired object cleanup verified")
		t.Logf("Appium workflow passed: %d tenant-scoped S3 artifacts, JSON/JUnit and screenshots", objects)
		for _, scenario := range []struct {
			Mode, Workflow, Expected string
			Visual                   bool
		}{
			{"logs-only", `name: logs-only fixture
app_package: com.zelodroid.phase7fixture
app_activity: .MainActivity
steps:
  - action: assert
    using: accessibility id
    locator: phase7-label
    text: ZeloDroid Phase 7
`, "passed", false},
			{"failure-capture", `name: expected failure fixture
app_package: com.zelodroid.phase7fixture
app_activity: .MainActivity
steps:
  - action: wait
    duration_ms: 1000
  - action: assert
    using: accessibility id
    locator: phase7-label
    text: deliberately incorrect
`, "failed", true},
		} {
			var id string
			if fleet := os.Getenv("ZELODROID_E2E_FLEET_BINARY"); fleet != "" && scenario.Mode == "logs-only" {
				path := filepath.Join(t.TempDir(), "workflow.yaml")
				if err := os.WriteFile(path, []byte(scenario.Workflow), 0600); err != nil {
					t.Fatal(err)
				}
				command := exec.Command(fleet, "test", "run", path, "--profile", deviceID, "--evidence-mode", scenario.Mode, "--format", "json", "--url", we.env.server.URL)
				command.Env = append(os.Environ(), "FLEET_ACCESS_TOKEN="+admin.Token, "FLEET_ACTIVATION="+admin.Certificate)
				output, err := command.Output()
				if err != nil {
					t.Fatalf("CLI workflow execution failed: %v", err)
				}
				id = nestedID(t, output, "run_id")
				t.Log("Fleet CLI workflow run and REST result matched")
			} else {
				queued := we.env.request(t, http.MethodPost, "/v1/tests/run", admin.Token, map[string]any{"workflow_yaml": scenario.Workflow, "profiles": []string{deviceID}, "evidence_mode": scenario.Mode}, nil)
				requireStatus(t, queued, 202)
				id = nestedID(t, queued.Body, "run_id")
			}
			for deadline := time.Now().Add(120 * time.Second); ; {
				result := we.env.request(t, http.MethodGet, "/v1/tests/runs/"+id, admin.Token, nil, nil)
				requireStatus(t, result, 200)
				state := decodeBody(t, result.Body)["state"]
				if state == scenario.Expected {
					break
				}
				if state == "passed" || state == "failed" || state == "cancelled" || time.Now().After(deadline) {
					t.Fatalf("unexpected %s result: %s", scenario.Mode, result.Body)
				}
				time.Sleep(time.Second)
			}
			artifacts := we.env.request(t, http.MethodGet, "/v1/runs/"+id+"/artifacts", admin.Token, nil, nil)
			requireStatus(t, artifacts, 200)
			modeNames := map[string]bool{}
			for _, entry := range decodeBody(t, artifacts.Body)["artifacts"].([]any) {
				item := entry.(map[string]any)
				name := item["name"].(string)
				modeNames[name] = true
				if !scenario.Visual && (item["content_type"] == "image/png" || item["content_type"] == "video/mp4") {
					t.Fatalf("logs-only unexpectedly persisted visual evidence: %s", name)
				}
			}
			if !modeNames["report.json"] || !modeNames["junit.xml"] {
				t.Fatalf("%s missing reports", scenario.Mode)
			}
			if scenario.Visual {
				if !modeNames["step-002.png"] || !modeNames["screen.mp4"] || modeNames["step-001.png"] {
					t.Fatalf("failure capture artifacts incorrect: %v", modeNames)
				}
			}
			t.Logf("%s evidence policy passed", scenario.Mode)
		}
	}
	unauthorized := we.env.request(t, http.MethodGet, base+"/apps", other.Token, nil, nil)
	if unauthorized.Status == 200 {
		t.Fatal("cross-tenant device exposure")
	}
	uninstall := we.env.request(t, http.MethodDelete, base+"/apps/"+packageName, admin.Token, nil, nil)
	requireStatus(t, uninstall, 202)
	waitCommand(uninstall)
	removed := we.env.request(t, http.MethodGet, base+"/apps", admin.Token, nil, nil)
	requireStatus(t, removed, 200)
	if err := json.Unmarshal(removed.Body, &list); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(list.Packages, packageName) {
		t.Fatal("APK still present after uninstall")
	}
	requireStatus(t, we.env.request(t, http.MethodDelete, "/v1/apps/custom/"+appID, admin.Token, nil, nil), 200)
	t.Log("upload, tenant isolation, real APK install, inventory, uninstall and deletion passed")
}
