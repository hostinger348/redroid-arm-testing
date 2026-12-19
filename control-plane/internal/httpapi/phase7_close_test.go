package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// enrolledFixtureWorker brings up the mTLS worker fixture and one running
// profile, the shared precondition for backup and script command tests.
func enrolledFixtureWorker(t *testing.T, we *workerEnvironment, adminToken, name string) (workerID, deviceID string, workerClient *http.Client) {
	t.Helper()
	created := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", adminToken, map[string]any{"name": name, "capacity_profiles": 4}, nil)
	requireStatus(t, created, 201)
	code := nestedID(t, created.Body, "enrollment_code")
	keyPEM, csrPEM := generateWorkerCSR(t)
	enrolled := we.mtlsRequest(t, we.client(), http.MethodPost, "/v1/workers/enroll", map[string]any{"enrollment_code": code, "csr": string(csrPEM), "architecture": "arm64"})
	requireStatus(t, enrolled, 201)
	workerID = nestedID(t, enrolled.Body, "worker", "id")
	certPEM := nestedID(t, enrolled.Body, "certificate")
	pair, err := tls.X509KeyPair([]byte(certPEM), keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	workerClient = we.client(pair)
	we.mtlsRequest(t, workerClient, http.MethodPost, "/v1/workers/"+workerID+"/heartbeat", map[string]any{"architecture": "arm64"})
	device := we.env.request(t, http.MethodPost, "/v1/devices", adminToken, map[string]any{"name": name + "-device"}, nil)
	requireStatus(t, device, 201)
	deviceID = nestedID(t, device.Body, "device", "id")
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+deviceID+"/start", adminToken, nil, nil), 200)
	return workerID, deviceID, workerClient
}

func claimCommandOfType(t *testing.T, we *workerEnvironment, workerClient *http.Client, workerID, kind string) string {
	t.Helper()
	dispatch := we.mtlsRequest(t, workerClient, http.MethodGet, "/v1/workers/"+workerID+"/commands", nil)
	requireStatus(t, dispatch, 200)
	for _, raw := range decodeBody(t, dispatch.Body)["commands"].([]any) {
		command := raw.(map[string]any)
		if command["type"] == kind {
			return command["id"].(string)
		}
	}
	t.Fatalf("no %s command dispatched", kind)
	return ""
}

func artifactFixtureStore(t *testing.T) (*minio.Client, string) {
	t.Helper()
	endpoint := os.Getenv("ZELODROID_ARTIFACT_S3_ENDPOINT")
	if endpoint == "" {
		return nil, ""
	}
	parsed, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	client, err := minio.New(parsed.Host, &minio.Options{Creds: credentials.NewStaticV4(os.Getenv("ZELODROID_ARTIFACT_S3_ACCESS_KEY"), os.Getenv("ZELODROID_ARTIFACT_S3_SECRET_KEY"), ""), Secure: parsed.Scheme == "https"})
	if err != nil {
		t.Fatal(err)
	}
	return client, os.Getenv("ZELODROID_ARTIFACT_S3_BUCKET")
}

func TestSnapshotExportRoundTrip(t *testing.T) {
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "export-admin", "admin")
	workerID, deviceID, workerClient := enrolledFixtureWorker(t, we, admin.Token, "export-worker")
	backup := we.env.request(t, http.MethodPost, "/v1/devices/"+deviceID+"/backups", admin.Token, nil, nil)
	requireStatus(t, backup, 201)
	backupID := nestedID(t, backup.Body, "backup", "id")
	marker := nestedID(t, backup.Body, "backup", "marker")

	// A running backup cannot be exported.
	requireStatus(t, we.env.request(t, http.MethodGet, "/v1/devices/"+deviceID+"/snapshots/"+backupID+"/export", admin.Token, nil, nil), 409)

	commandID := claimCommandOfType(t, we, workerClient, workerID, "backup.create")
	data := []byte("encrypted-checkpoint-fixture")
	digest := sha256.Sum256(data)
	sha := hex.EncodeToString(digest[:])
	store, bucket := artifactFixtureStore(t)
	key := "fixture/" + backupID + ".zelo"
	ref := "s3://fixture-bucket/backups/" + backupID + ".zelo"
	if store != nil {
		if _, err := store.PutObject(context.Background(), bucket, key, bytes.NewReader(data), int64(len(data)), minio.PutObjectOptions{ContentType: "application/octet-stream"}); err != nil {
			t.Fatal(err)
		}
		ref = "s3://" + bucket + "/" + key
	}
	complete := we.mtlsRequest(t, workerClient, http.MethodPost, "/v1/workers/"+workerID+"/commands/"+commandID+"/result", map[string]any{
		"state":  "succeeded",
		"result": map[string]any{"marker": marker, "marker_verified": true, "storage_ref": ref, "size_bytes": len(data), "sha256": sha},
	})
	requireStatus(t, complete, 200)

	export := we.env.request(t, http.MethodGet, "/v1/devices/"+deviceID+"/snapshots/"+backupID+"/export", admin.Token, nil, nil)
	if store == nil {
		requireStatus(t, export, 503)
		return
	}
	requireStatus(t, export, 200)
	if !bytes.Equal(export.Body, data) {
		t.Fatal("exported bytes differ from the stored checkpoint")
	}
	if export.Headers.Get("X-ZeloDroid-Sha256") != sha {
		t.Fatal("export digest header missing")
	}
	// Tampered object must fail integrity verification.
	if _, err := store.PutObject(context.Background(), bucket, key, bytes.NewReader([]byte("tampered")), 8, minio.PutObjectOptions{ContentType: "application/octet-stream"}); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, we.env.request(t, http.MethodGet, "/v1/devices/"+deviceID+"/backups/"+backupID+"/export", admin.Token, nil, nil), 502)
}

func TestScriptRunContract(t *testing.T) {
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "script-admin", "admin")
	workerID, deviceID, workerClient := enrolledFixtureWorker(t, we, admin.Token, "script-worker")

	bad := we.env.request(t, http.MethodPost, "/v1/tests/run", admin.Token, map[string]any{"script_source": "puts 1", "script_language": "ruby", "profiles": []string{deviceID}}, nil)
	requireStatus(t, bad, 400)
	mixed := we.env.request(t, http.MethodPost, "/v1/tests/run", admin.Token, map[string]any{"script_source": "print(1)", "script_language": "python", "workflow_yaml": "name: x\nsteps:\n  - action: wait\n    duration_ms: 1\n", "profiles": []string{deviceID}}, nil)
	requireStatus(t, mixed, 400)

	queued := we.env.request(t, http.MethodPost, "/v1/tests/run", admin.Token, map[string]any{
		"script_name":     "login.py",
		"script_language": "python",
		"script_source":   "import json\nprint(json.dumps({'step':'boot','status':'passed'}))\n",
		"profiles":        []string{deviceID},
	}, nil)
	requireStatus(t, queued, 202)
	runID := nestedID(t, queued.Body, "run_id")
	commandID := claimCommandOfType(t, we, workerClient, workerID, "script.run")
	complete := we.mtlsRequest(t, workerClient, http.MethodPost, "/v1/workers/"+workerID+"/commands/"+commandID+"/result", map[string]any{
		"state":  "succeeded",
		"result": map[string]any{"state": "passed", "steps": []map[string]any{{"index": 1, "action": "boot", "status": "passed", "duration_ms": 5}}},
	})
	requireStatus(t, complete, 200)
	results := we.env.request(t, http.MethodGet, "/v1/tests/runs/"+runID+"/results", admin.Token, nil, nil)
	requireStatus(t, results, 200)
	if decodeBody(t, results.Body)["state"] != "passed" {
		t.Fatalf("script run state: %s", results.Body)
	}
	artifacts := we.env.request(t, http.MethodGet, "/v1/runs/"+runID+"/artifacts", admin.Token, nil, nil)
	requireStatus(t, artifacts, 200)
	names := map[string]bool{}
	for _, raw := range decodeBody(t, artifacts.Body)["artifacts"].([]any) {
		names[raw.(map[string]any)["name"].(string)] = true
	}
	if !names["report.json"] || !names["junit.xml"] {
		t.Fatalf("script run reports missing: %v", names)
	}
}

func TestAABUploadFailsClosedWithoutConversion(t *testing.T) {
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "aab-admin", "admin")
	request, err := http.NewRequest(http.MethodPost, we.env.server.URL+"/v1/apps/custom", bytes.NewReader([]byte("not-a-real-bundle")))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+admin.Token)
	request.Header.Set("X-ZeloDroid-Activation", admin.Certificate)
	request.Header.Set("Content-Type", "application/vnd.android.aab")
	response, err := we.env.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("ZELODROID_BUNDLETOOL_JAR") == "" {
		requireStatus(t, httpResult{Status: response.StatusCode, Body: body}, 503)
		return
	}
	requireStatus(t, httpResult{Status: response.StatusCode, Body: body}, 422)
}

// TestAABUploadConverts uploads a real bundle built by bundletool in CI and
// expects the control plane to convert, sign and register it like an APK.
func TestAABUploadConverts(t *testing.T) {
	path := os.Getenv("ZELODROID_E2E_AAB")
	if path == "" || os.Getenv("ZELODROID_BUNDLETOOL_JAR") == "" {
		t.Skip("bundletool configuration and ZELODROID_E2E_AAB required")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "aab-e2e-admin", "admin")
	request, err := http.NewRequest(http.MethodPost, we.env.server.URL+"/v1/apps/custom", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+admin.Token)
	request.Header.Set("X-ZeloDroid-Activation", admin.Certificate)
	request.Header.Set("Content-Type", "application/vnd.android.aab")
	response, err := we.env.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 201 {
		t.Logf("aab upload body: %s", body)
	}
	requireStatus(t, httpResult{Status: response.StatusCode, Body: body}, 201)
	if nestedID(t, body, "app", "package_name") != "com.zelodroid.phase7fixture" {
		t.Fatalf("converted AAB package: %s", body)
	}
}

// realWorkerDevice spins the compiled worker binary against the mTLS fixture
// and boots one Redroid profile, returning the running device ID.
func realWorkerDevice(t *testing.T, we *workerEnvironment, adminToken, name string) string {
	t.Helper()
	created := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", adminToken, map[string]any{"name": name + "-worker", "capacity_profiles": 1}, nil)
	requireStatus(t, created, 201)
	code := nestedID(t, created.Body, "enrollment_code")
	stateDir := t.TempDir()
	caPath := filepath.Join(stateDir, "ca.pem")
	if err := os.WriteFile(caPath, we.ca.CertificatePEM(), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	binary := os.Getenv("ZELODROID_E2E_WORKER_BINARY")
	worker := exec.CommandContext(ctx, binary, "--control-plane", we.mtls.URL, "--enroll-code", code, "--ca-cert", caPath, "--state-dir", stateDir, "--heartbeat-interval", "1s")
	worker.Stdout, worker.Stderr = os.Stdout, os.Stderr
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	workerDone := make(chan struct{})
	var workerErr error
	go func() { workerErr = worker.Wait(); close(workerDone) }()
	t.Cleanup(func() { cancel(); <-workerDone })
	for deadline := time.Now().Add(30 * time.Second); ; {
		select {
		case <-workerDone:
			t.Fatalf("worker exited before enrollment: %v", workerErr)
		default:
		}
		var online int
		if err := we.env.pool.QueryRow(context.Background(), `SELECT count(*) FROM workers WHERE name=$1 AND status='online'`, name+"-worker").Scan(&online); err != nil {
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
	device := we.env.request(t, http.MethodPost, "/v1/devices", adminToken, map[string]any{"name": name + "-device", "purpose": "app_testing", "capabilities": []string{"app_testing"}}, nil)
	requireStatus(t, device, 201)
	deviceID := nestedID(t, device.Body, "device", "id")
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+deviceID+"/start", adminToken, nil, nil), 200)
	t.Cleanup(func() { stopRealWorkerDevice(t, we, adminToken, deviceID) })
	if err := waitDeviceCommand(t, we, deviceID, "device.start", 150*time.Second, workerDone); err != nil {
		t.Fatal(err)
	}
	return deviceID
}

// Wait for the worker's actual command result rather than the control plane's
// optimistic profile state. This also keeps boot time outside install timings.
func waitDeviceCommand(t *testing.T, we *workerEnvironment, deviceID, kind string, timeout time.Duration, workerDone <-chan struct{}) error {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		select {
		case <-workerDone:
			return fmt.Errorf("worker exited before completing %s", kind)
		default:
		}
		var state, detail string
		err := we.env.pool.QueryRow(context.Background(), `SELECT state, COALESCE(last_error,'') FROM worker_commands WHERE payload->>'device_id'=$1 AND type=$2 ORDER BY created_at DESC LIMIT 1`, deviceID, kind).Scan(&state, &detail)
		if err != nil {
			return err
		}
		switch state {
		case "succeeded":
			return nil
		case "failed", "expired":
			return fmt.Errorf("%s %s: %s", kind, state, detail)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s remained %s after %s", kind, state, timeout)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// Each test owns one container on the single fixed ADB port. Complete its stop
// before killing the agent or starting the next test's worker.
func stopRealWorkerDevice(t *testing.T, we *workerEnvironment, adminToken, deviceID string) {
	t.Helper()
	result, err := we.env.doRequest(http.MethodPost, "/v1/devices/"+deviceID+"/stop", adminToken, nil, nil)
	if err == nil && result.Status == http.StatusOK {
		err = waitDeviceCommand(t, we, deviceID, "device.stop", 20*time.Second, nil)
	} else if err == nil {
		err = fmt.Errorf("stop returned HTTP %d", result.Status)
	}
	if err == nil {
		return
	}
	t.Errorf("could not stop fixture %s through worker: %v", deviceID, err)
	// Only remove this test's own container so a failed test cannot poison the
	// next one. The test still fails if the normal stop command failed.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "docker", "rm", "-f", "zelodroid-"+deviceID[:12]).Run()
}

// TestScriptE2E drives a real Python script through the compiled worker on a
// real Redroid profile, then checks CLI/REST parity with the fleet binary.
func TestScriptE2E(t *testing.T) {
	binary := os.Getenv("ZELODROID_E2E_WORKER_BINARY")
	if binary == "" || os.Getenv("ZELODROID_E2E_SCRIPT") != "1" {
		t.Skip("worker binary and ZELODROID_E2E_SCRIPT=1 required")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 required on the worker host")
	}
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "script-e2e-admin", "admin")
	deviceID := realWorkerDevice(t, we, admin.Token, "script-e2e")
	source := "import json, os, subprocess\nprint(json.dumps({'step':'env','status':'passed','message':os.environ['ZELODROID_DEVICE_ID']}))\nboot = subprocess.check_output(['adb','-s',os.environ['ZELODROID_ADB_SERIAL'],'shell','getprop','sys.boot_completed'], text=True, timeout=10).strip()\nassert boot == '1', 'device is not booted'\nprint(json.dumps({'step':'device-boot','status':'passed'}))\n"
	queued := we.env.request(t, http.MethodPost, "/v1/tests/run", admin.Token, map[string]any{"script_name": "e2e.py", "script_language": "python", "script_source": source, "profiles": []string{deviceID}}, nil)
	requireStatus(t, queued, 202)
	runID := nestedID(t, queued.Body, "run_id")
	var state string
	for deadline := time.Now().Add(3 * time.Minute); ; {
		results := we.env.request(t, http.MethodGet, "/v1/tests/runs/"+runID+"/results", admin.Token, nil, nil)
		requireStatus(t, results, 200)
		state, _ = decodeBody(t, results.Body)["state"].(string)
		if state == "passed" || state == "failed" || state == "cancelled" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("script run did not finish")
		}
		time.Sleep(2 * time.Second)
	}
	if state != "passed" {
		results := we.env.request(t, http.MethodGet, "/v1/tests/runs/"+runID+"/results", admin.Token, nil, nil)
		t.Fatalf("script e2e state: %s: %s", state, results.Body)
	}
	artifacts := we.env.request(t, http.MethodGet, "/v1/runs/"+runID+"/artifacts", admin.Token, nil, nil)
	requireStatus(t, artifacts, 200)
	names := map[string]bool{}
	for _, raw := range decodeBody(t, artifacts.Body)["artifacts"].([]any) {
		names[raw.(map[string]any)["name"].(string)] = true
	}
	if !names["script-stdout.log"] || !names["report.json"] || !names["junit.xml"] {
		t.Fatalf("script e2e evidence missing: %v", names)
	}
	if fleet := os.Getenv("ZELODROID_E2E_FLEET_BINARY"); fleet != "" {
		scriptPath := filepath.Join(t.TempDir(), "parity.py")
		if err := os.WriteFile(scriptPath, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		command := exec.Command(fleet, "script", "run", scriptPath, "--profile", deviceID, "--format", "json", "--url", we.env.server.URL)
		command.Env = append(os.Environ(), "FLEET_ACCESS_TOKEN="+admin.Token, "FLEET_ACTIVATION="+admin.Certificate)
		out, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("fleet script run: %v: %s", err, out)
		}
		var report map[string]any
		if err := json.Unmarshal(out, &report); err != nil {
			t.Fatalf("fleet script report: %v: %s", err, out)
		}
		if report["state"] != "passed" {
			t.Fatalf("fleet script parity state: %v", report["state"])
		}
	}
}

// TestCatalogInstallE2E pins a real signed APK as a catalog asset and proves a
// catalog install lands on a running Redroid profile within thirty seconds.
func TestCatalogInstallE2E(t *testing.T) {
	binary := os.Getenv("ZELODROID_E2E_WORKER_BINARY")
	if binary == "" || os.Getenv("ZELODROID_E2E_CATALOG") != "1" {
		t.Skip("worker binary and ZELODROID_E2E_CATALOG=1 required")
	}
	if _, err := exec.LookPath("aapt"); err != nil {
		t.Skip("aapt required to pin catalog metadata")
	}
	// Pin the already-downloaded signed fixture APK as a catalog asset so the
	// catalog install path (lookup, signer/file verification, worker install)
	// is proven on a real device without depending on external mirror egress.
	file := os.Getenv("ZELODROID_E2E_APK")
	if file == "" {
		t.Skip("ZELODROID_E2E_APK required")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	badging, err := exec.Command("aapt", "dump", "badging", file).Output()
	if err != nil {
		t.Fatal(err)
	}
	pkg := regexp.MustCompile(`(?m)^package: name='([^']+)' versionCode='[^']+' versionName='([^']*)'`).FindStringSubmatch(string(badging))
	certs, err := exec.Command("apksigner", "verify", "--print-certs", file).Output()
	if err != nil || len(pkg) != 3 {
		t.Fatal("fixture metadata unreadable")
	}
	signer := regexp.MustCompile(`(?m)certificate SHA-256 digest: ([0-9a-fA-F]{64})`).FindStringSubmatch(string(certs))
	if len(signer) != 2 {
		t.Fatal("fixture signer unreadable")
	}
	digest := sha256.Sum256(data)
	manifest := map[string]any{"telegram": map[string]string{"package_name": pkg[1], "version": pkg[2], "signature_sha256": strings.ToLower(signer[1]), "file_sha256": hex.EncodeToString(digest[:]), "file": file}}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(manifestPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZELODROID_CATALOG_MANIFEST", manifestPath)
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "catalog-e2e-admin", "admin")
	deviceID := realWorkerDevice(t, we, admin.Token, "catalog-e2e")
	catalog := we.env.request(t, http.MethodGet, "/v1/apps", admin.Token, nil, nil)
	requireStatus(t, catalog, 200)
	appID, packageName := "", ""
	for _, rawEntry := range decodeBody(t, catalog.Body)["apps"].([]any) {
		entry := rawEntry.(map[string]any)
		if entry["available"] == true {
			appID, _ = entry["app_id"].(string)
			packageName, _ = entry["package_name"].(string)
			if appID == "telegram" {
				break
			}
		}
	}
	if appID == "" {
		t.Fatal("no catalog entry available after pinning")
	}
	started := time.Now()
	install := we.env.request(t, http.MethodPost, "/v1/devices/"+deviceID+"/apps/install", admin.Token, map[string]string{"app_id": appID}, nil)
	requireStatus(t, install, 202)
	if err := waitDeviceCommand(t, we, deviceID, "apps.install", 30*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	for {
		apps := we.env.request(t, http.MethodGet, "/v1/devices/"+deviceID+"/apps", admin.Token, nil, nil)
		requireStatus(t, apps, 200)
		found := false
		for _, rawApp := range decodeBody(t, apps.Body)["packages"].([]any) {
			if rawApp == packageName {
				found = true
			}
		}
		if found {
			if elapsed := time.Since(started); elapsed > 30*time.Second {
				t.Fatalf("catalog install took %s", elapsed)
			}
			t.Logf("catalog install of %s confirmed in %s", appID, time.Since(started))
			return
		}
		if time.Since(started) > 90*time.Second {
			t.Fatalf("catalog install of %s never appeared", appID)
		}
		time.Sleep(2 * time.Second)
	}
}
