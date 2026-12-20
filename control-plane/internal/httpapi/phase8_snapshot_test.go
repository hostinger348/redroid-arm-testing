package httpapi_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/zelodroid/control-plane/internal/worker"
)

func TestPhase8SnapshotLifecycleE2E(t *testing.T) {
	binary, root, apk, fleet := os.Getenv("ZELODROID_E2E_WORKER_BINARY"), os.Getenv("ZELODROID_E2E_BINDER_ROOT"), os.Getenv("ZELODROID_E2E_APK"), os.Getenv("ZELODROID_E2E_FLEET_BINARY")
	gatewayImage := os.Getenv("ZELODROID_E2E_GATEWAY_IMAGE")
	if binary == "" || root == "" || apk == "" || fleet == "" || gatewayImage == "" || os.Getenv("ZELODROID_ARTIFACT_S3_ENDPOINT") == "" {
		t.Skip("real worker, OCI registry, fixture, CLI and S3 required")
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "snapshot-key")
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(key)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZELODROID_SNAPSHOT_KEY_FILE", keyPath)
	store, err := minio.New("127.0.0.1:9000", &minio.Options{Creds: credentials.NewStaticV4(os.Getenv("ZELODROID_ARTIFACT_S3_ACCESS_KEY"), os.Getenv("ZELODROID_ARTIFACT_S3_SECRET_KEY"), ""), Secure: false})
	if err != nil {
		t.Fatal(err)
	}
	bucket := os.Getenv("ZELODROID_ARTIFACT_S3_BUCKET")
	exists, err := store.BucketExists(context.Background(), bucket)
	if err != nil {
		t.Fatal(err)
	}
	if !exists {
		if err := store.MakeBucket(context.Background(), bucket, minio.MakeBucketOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "snapshot-admin", "admin")
	other := we.env.seedIdentity(t, "snapshot-other", "admin")
	configDir := t.TempDir()
	proxyIP, proxyPort, _ := networkFixture(t, "192.0.2.53")
	startWorker := func(name string) string {
		created := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", admin.Token, map[string]any{"name": name, "capacity_profiles": 5}, nil)
		requireStatus(t, created, 201)
		stateDir := t.TempDir()
		caPath := filepath.Join(stateDir, "ca.pem")
		if err := os.WriteFile(caPath, we.ca.CertificatePEM(), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		worker := exec.CommandContext(ctx, binary, "--control-plane", we.mtls.URL, "--enroll-code", nestedID(t, created.Body, "enrollment_code"), "--ca-cert", caPath, "--state-dir", stateDir, "--heartbeat-interval", "1s", "--runtime-slots", "5", "--binder-root", root, "--slot-disk-gib", "1", "--snapshot-registry", "127.0.0.1:5000", "--gateway-image", gatewayImage, "--gateway-config-dir", configDir)
		worker.Stdout, worker.Stderr = os.Stdout, os.Stderr
		if err := worker.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		done := make(chan struct{})
		var workerErr error
		go func() { workerErr = worker.Wait(); close(done) }()
		t.Cleanup(func() { cancel(); <-done })
		for deadline := time.Now().Add(45 * time.Second); ; {
			select {
			case <-done:
				t.Fatalf("worker exited: %v", workerErr)
			default:
			}
			var id string
			err := we.env.pool.QueryRow(context.Background(), `SELECT id::text FROM workers WHERE name=$1 AND status='online' AND capabilities @> '{"snapshot_runtime":true}'::jsonb AND (capabilities->>'scheduler_capacity')::int>=1`, name).Scan(&id)
			if err == nil {
				return id
			}
			if time.Now().After(deadline) {
				t.Fatalf("snapshot worker did not enroll: %v", err)
			}
			time.Sleep(time.Second)
		}
	}
	firstWorker := startWorker("snapshot-source")
	created := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "snapshot-device", "android_version": 14}, nil)
	requireStatus(t, created, 201)
	id := nestedID(t, created.Body, "device", "id")
	writeGatewayFixture(t, configDir, id, proxyIP, proxyPort)
	base := "/v1/devices/" + id
	name := "zelodroid-" + id
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", name+"-gateway", name).Run()
		out, _ := exec.Command("docker", "volume", "ls", "--filter", "name="+name+"-data", "--format", "{{.Name}}").Output()
		for _, volume := range strings.Fields(string(out)) {
			if volume == name+"-data" || strings.HasPrefix(volume, name+"-data-") {
				_ = exec.Command("docker", "volume", "rm", volume).Run()
			}
		}
	})
	wait := func(kind string, timeout time.Duration) {
		if err := waitDeviceCommand(t, we, id, kind, timeout, nil); err != nil {
			t.Fatal(err)
		}
	}
	call := func(method, path string, body any, status int) httpResult {
		result := we.env.request(t, method, path, admin.Token, body, nil)
		if result.Status != status {
			t.Fatalf("%s %s returned %d, expected %d: %s", method, path, result.Status, status, result.Body)
		}
		return result
	}
	serial := func() string {
		out, err := exec.Command("docker", "port", name+"-gateway", "5555/tcp").Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	adb := func(args ...string) string {
		out, err := exec.Command("adb", append([]string{"-s", serial()}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("adb %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	call(http.MethodPost, base+"/start", nil, 200)
	wait("device.start", 150*time.Second)
	data, err := os.ReadFile(apk)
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
	response, err := we.env.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, httpResult{Status: response.StatusCode, Body: body}, 201)
	appID := nestedID(t, body, "app", "id")
	packageName := nestedID(t, body, "app", "package_name")
	call(http.MethodPost, base+"/apps/install", map[string]any{"app_id": appID}, 202)
	wait("apps.install", 60*time.Second)
	adb("shell", "echo before-checkpoint > /data/local/tmp/phase8-user-data")
	started := time.Now()
	createdBackup := call(http.MethodPost, base+"/snapshots", nil, 201)
	backupID := nestedID(t, createdBackup.Body, "backup", "id")
	wait("backup.create", 8*time.Minute)
	list := call(http.MethodGet, base+"/snapshots", nil, 200)
	var backupList struct {
		Backups []struct {
			ID, State  string
			StorageRef string `json:"storage_ref"`
			SHA256     string `json:"sha256"`
			Size       int64  `json:"size_bytes"`
		} `json:"backups"`
	}
	if err := json.Unmarshal(list.Body, &backupList); err != nil {
		t.Fatal(err)
	}
	if len(backupList.Backups) != 1 || backupList.Backups[0].State != "completed" {
		t.Fatalf("snapshot creation failed: %s", list.Body)
	}
	snapshot := backupList.Backups[0]
	objectKey := strings.TrimPrefix(snapshot.StorageRef, "s3://"+bucket+"/")
	t.Logf("snapshot capture completed in %.2fs, encrypted artifact %d bytes", time.Since(started).Seconds(), snapshot.Size)
	requireStatus(t, we.env.request(t, http.MethodGet, base+"/snapshots/"+backupID+"/export", other.Token, nil, nil), 404)
	archive := filepath.Join(t.TempDir(), "checkpoint.zelo")
	command := exec.Command(fleet, "snapshot", "export", id, "--snapshot", backupID, "--output", archive, "--url", we.env.server.URL)
	command.Env = append(os.Environ(), "FLEET_ACCESS_TOKEN="+admin.Token, "FLEET_ACTIVATION="+admin.Certificate)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("CLI snapshot export failed: %v %s", err, out)
	}
	file, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	magic := make([]byte, 8)
	if _, err := io.ReadFull(file, magic); err != nil || string(magic) != "ZELSNAP1" {
		t.Fatal("export is not an authenticated encrypted archive")
	}
	_, _ = file.Seek(0, io.SeekStart)
	hash := sha256.New()
	size, err := io.Copy(hash, file)
	file.Close()
	if err != nil || size != snapshot.Size || hex.EncodeToString(hash.Sum(nil)) != snapshot.SHA256 {
		t.Fatal("export digest and size mismatch")
	}
	call(http.MethodPost, base+"/snapshots/"+backupID+"/restore", nil, 409)
	adb("shell", "echo after-checkpoint > /data/local/tmp/phase8-user-data")
	call(http.MethodDelete, base+"/apps/"+packageName, nil, 202)
	wait("apps.uninstall", 60*time.Second)
	call(http.MethodPost, base+"/stop", nil, 200)
	wait("device.stop", 60*time.Second)
	restore := func(expectCache bool) string {
		begin := time.Now()
		result := call(http.MethodPost, base+"/snapshots/"+backupID+"/restore", nil, 201)
		restoreID := nestedID(t, result.Body, "restore", "id")
		wait("backup.restore", 8*time.Minute)
		if adb("shell", "cat", "/data/local/tmp/phase8-user-data") != "before-checkpoint" {
			t.Fatal("snapshot did not recover profile data")
		}
		apps := call(http.MethodGet, base+"/apps", nil, 200)
		var packages struct {
			Packages []string `json:"packages"`
		}
		if err := json.Unmarshal(apps.Body, &packages); err != nil || !slices.Contains(packages.Packages, packageName) {
			t.Fatal("snapshot did not recover installed APK")
		}
		var raw []byte
		if err := we.env.pool.QueryRow(context.Background(), `SELECT result FROM worker_commands WHERE type='backup.restore' AND payload->>'restore_id'=$1`, restoreID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var timing struct {
			CacheHit       bool    `json:"cache_hit"`
			BootSeconds    float64 `json:"boot_seconds"`
			RestoreSeconds float64 `json:"restore_seconds"`
		}
		if err := json.Unmarshal(raw, &timing); err != nil || timing.CacheHit != expectCache || timing.BootSeconds <= 0 {
			t.Fatalf("unexpected restore cache/timing evidence: %s", raw)
		}
		t.Logf("snapshot restore verified in %.2fs, worker %.2fs, boot %.2fs, cache hit=%t", time.Since(begin).Seconds(), timing.RestoreSeconds, timing.BootSeconds, timing.CacheHit)
		return restoreID
	}
	firstRestore := restore(true)
	call(http.MethodPost, base+"/stop", nil, 200)
	wait("device.stop", 60*time.Second)
	// A corrupt canonical object must fail before the existing volume is changed.
	if _, err := store.PutObject(context.Background(), bucket, objectKey, bytes.NewReader([]byte("corrupt fixture")), 15, minio.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, base+"/snapshots/"+backupID+"/restore", nil, 201)
	if err := waitDeviceCommand(t, we, id, "backup.restore", 2*time.Minute, nil); err == nil {
		t.Fatal("corrupt snapshot was restored")
	}
	if _, err := exec.Command("docker", "volume", "inspect", name+"-data-"+firstRestore).Output(); err != nil {
		t.Fatal("corruption changed the previous profile volume")
	}
	call(http.MethodPost, base+"/stop", nil, 200)
	wait("device.stop", 60*time.Second)
	file, err = os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.PutObject(context.Background(), bucket, objectKey, file, snapshot.Size, minio.PutObjectOptions{ContentType: "application/octet-stream"})
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a new host by clearing only this fixture's named image and volume,
	// using a distinct enrolled worker and its independent state directory.
	if _, err := worker.NewService(we.env.pool).Drain(context.Background(), uuid.MustParse(firstWorker)); err != nil {
		t.Fatal(err)
	}
	tag := "127.0.0.1:5000/zelodroid/" + backupID + ":v1"
	imageID, err := exec.Command("docker", "image", "inspect", "--format", "{{.Id}}", tag).Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, image := range []string{"zelodroid-restored:" + id + "-" + firstRestore, tag, strings.TrimSpace(string(imageID))} {
		_ = exec.Command("docker", "image", "rm", "-f", image).Run()
	}
	if _, err := exec.Command("docker", "image", "inspect", strings.TrimSpace(string(imageID))).Output(); err == nil {
		t.Fatal("snapshot image still present in clean-cache test")
	}
	if err := exec.Command("docker", "volume", "rm", name+"-data-"+firstRestore).Run(); err != nil {
		t.Fatal(err)
	}
	secondWorker := startWorker("snapshot-target")
	_ = restore(false)
	var storageWorker string
	if err := we.env.pool.QueryRow(context.Background(), `SELECT storage_worker_id::text FROM profiles WHERE id=$1`, id).Scan(&storageWorker); err != nil || storageWorker != secondWorker {
		t.Fatalf("portable restore did not move storage affinity: %s %v", storageWorker, err)
	}
	call(http.MethodPost, base+"/stop", nil, 200)
	wait("device.stop", 60*time.Second)
	if _, err := we.env.pool.Exec(context.Background(), `UPDATE backups SET expires_at=now()-interval '1 minute' WHERE id=$1`, backupID); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(2 * time.Minute); ; {
		if err := we.api.AdvanceSnapshotRetention(context.Background()); err != nil {
			t.Fatal(err)
		}
		var state string
		if err := we.env.pool.QueryRow(context.Background(), `SELECT state FROM backups WHERE id=$1`, backupID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state == "deleted" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("snapshot retention stuck in %s", state)
		}
		time.Sleep(time.Second)
	}
	if _, err := store.StatObject(context.Background(), bucket, objectKey, minio.StatObjectOptions{}); err == nil {
		t.Fatal("expired snapshot object remains")
	}
	call(http.MethodDelete, base, nil, 200)
	for deadline := time.Now().Add(time.Minute); ; {
		var total, pending int
		if err := we.env.pool.QueryRow(context.Background(), `SELECT count(*),count(*) FILTER(WHERE state<>'succeeded') FROM worker_commands WHERE type='device.purge' AND payload->>'device_id'=$1`, id).Scan(&total, &pending); err != nil {
			t.Fatal(err)
		}
		if total == 2 && pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("profile storage purge incomplete")
		}
		time.Sleep(time.Second)
	}
	remaining, err := exec.Command("docker", "volume", "ls", "--filter", "name="+name+"-data", "--format", "{{.Name}}").Output()
	if err != nil || strings.TrimSpace(string(remaining)) != "" {
		t.Fatalf("profile volumes remained after acknowledged purge: %s %v", remaining, err)
	}
	t.Log("snapshot lifecycle passed: encrypted S3 and CLI export, local restore, corrupt-object rejection, fresh-worker portable restore, expiry and profile volume cleanup")
	if err := we.api.ComputeSLO(context.Background()); err != nil {
		t.Fatal(err)
	}
	var measured float64
	if err := we.env.pool.QueryRow(context.Background(), `SELECT value FROM operations_slo WHERE indicator='snapshot_boot_p95'`).Scan(&measured); err != nil || measured <= 0 || measured >= 15 {
		t.Fatalf("measured snapshot boot SLO %g %v", measured, err)
	}
	t.Logf("measured snapshot boot p95 %.2fs", measured)
}
