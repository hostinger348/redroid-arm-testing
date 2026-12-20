package httpapi_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/provider"
)

const providerFixtureCallback = "provider-fixture-callback-secret-32-bytes"

type providerFixture struct {
	session             uuid.UUID
	dispatches, cancels int
	completed           bool
	attempt             int
}

func (p *providerFixture) Dispatch(_ context.Context, _ provider.Connection, id uuid.UUID) (int64, error) {
	p.session = id
	p.dispatches++
	return 777, nil
}
func (p *providerFixture) Find(context.Context, provider.Connection, uuid.UUID) (int64, error) {
	return 777, nil
}
func (p *providerFixture) Status(_ context.Context, _ provider.Connection, id int64) (provider.Run, error) {
	state := "in_progress"
	if p.completed {
		state = "completed"
	}
	return provider.Run{ID: id, Status: state, Title: "ZeloDroid session " + p.session.String(), Event: "workflow_dispatch", Attempt: max(1, p.attempt)}, nil
}
func (p *providerFixture) Cancel(context.Context, provider.Connection, int64) error {
	p.cancels++
	p.completed = true
	return nil
}

func prepareProviderFixture(t *testing.T, we *workerEnvironment, admin seededIdentity) (*providerFixture, string) {
	t.Helper()
	fixture := &providerFixture{}
	we.api.ConfigureGitHubProvider(fixture, "fixture/repo", "zelodroid-provider.yml", "main", providerFixtureCallback)
	server := httptest.NewServer(we.api.Router())
	t.Cleanup(server.Close)
	we.env.server = server
	enablePolicyFeature(t, we.env, admin)
	claims, err := we.env.issuer.ParseActivation(we.env.activations[admin.Token])
	if err != nil {
		t.Fatal(err)
	}
	claims.Limits = json.RawMessage(`{"githubMinutes":30}`)
	cert, err := we.env.issuer.SignActivation(claims)
	if err != nil {
		t.Fatal(err)
	}
	we.env.activations[admin.Token] = cert
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/providers/github", admin.Token, map[string]any{"repository": "fixture/repo", "workflow": "zelodroid-provider.yml", "ref": "main", "enabled": true}, nil), 200)
	device := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "temporary-profile", "purpose": "app_testing", "capabilities": []string{"app_testing"}}, nil)
	requireStatus(t, device, 201)
	profile := nestedID(t, device.Body, "device", "id")
	return fixture, profile
}

func claimProviderFixture(t *testing.T, we *workerEnvironment, session, token string, run int64) httpResult {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"run_id": run})
	request, err := http.NewRequest(http.MethodPost, we.mtls.URL+"/v1/providers/github/"+session+"/claim", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	response, err := we.client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return httpResult{Status: response.StatusCode, Body: raw}
}

func configureProviderStorageContract(t *testing.T) {
	t.Helper()
	key := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(key, []byte(strings.Repeat("ab", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZELODROID_SNAPSHOT_KEY_FILE", key)
	t.Setenv("ZELODROID_ARTIFACT_S3_ENDPOINT", "http://127.0.0.1:9000")
	t.Setenv("ZELODROID_ARTIFACT_S3_BUCKET", "provider-fixture")
	t.Setenv("ZELODROID_ARTIFACT_S3_ACCESS_KEY", "fixture-access")
	t.Setenv("ZELODROID_ARTIFACT_S3_SECRET_KEY", "fixture-secret")
}

func TestPhase8ProviderContracts(t *testing.T) {
	configureProviderStorageContract(t)
	we := setupWorkerEnvironment(t)
	ctx := context.Background()
	admin := we.env.seedIdentity(t, "provider-admin", "admin")
	fixture, profile := prepareProviderFixture(t, we, admin)
	create := we.env.request(t, http.MethodPost, "/v1/provider-sessions", admin.Token, map[string]any{"profile_id": profile}, nil)
	requireStatus(t, create, 202)
	session := nestedID(t, create.Body, "id")
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/provider-sessions", admin.Token, map[string]any{"profile_id": profile}, nil), 409)
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+profile+"/start", admin.Token, nil, nil), 409)
	for i := 0; i < 2; i++ {
		if err := we.api.AdvanceProviderSessions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if fixture.dispatches != 1 {
		t.Fatal("duplicate workflow dispatch")
	}
	requireStatus(t, claimProviderFixture(t, we, session, "bad-secret", 777), 401)
	requireStatus(t, claimProviderFixture(t, we, session, providerFixtureCallback, 778), 409)
	claim := claimProviderFixture(t, we, session, providerFixtureCallback, 777)
	requireStatus(t, claim, 200)
	requireStatus(t, claimProviderFixture(t, we, session, providerFixtureCallback, 777), 409)
	code := nestedID(t, claim.Body, "enrollment_code")
	key, csr := generateWorkerCSR(t)
	caps := map[string]any{"multi_profile_runtime": true, "runtime_capacity": 1, "scheduler_capacity": 1, "snapshot_runtime": true, "network_isolation": true}
	enrollment := we.mtlsRequest(t, we.client(), http.MethodPost, "/v1/workers/enroll", map[string]any{"enrollment_code": code, "csr": string(csr), "capabilities": caps, "architecture": "arm64"})
	requireStatus(t, enrollment, 201)
	pair, err := tls.X509KeyPair([]byte(nestedID(t, enrollment.Body, "certificate")), key)
	if err != nil {
		t.Fatal(err)
	}
	client := we.client(pair)
	workerID := nestedID(t, enrollment.Body, "worker", "id")
	base := "/v1/workers/" + workerID
	requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/heartbeat", map[string]any{"capabilities": caps, "architecture": "arm64"}), 200)
	if err = we.api.AdvanceProviderSessions(ctx); err != nil {
		t.Fatal(err)
	}
	var command, leaseWorker string
	var leaseSeconds float64
	if err = we.env.pool.QueryRow(ctx, `SELECT c.id::text,l.worker_id::text,EXTRACT(EPOCH FROM l.expires_at-l.starts_at)::float8 FROM worker_commands c JOIN leases l ON c.payload->>'lease_id'=l.id::text WHERE l.profile_id=$1 AND c.type='device.start'`, profile).Scan(&command, &leaseWorker, &leaseSeconds); err != nil || leaseWorker != workerID || leaseSeconds > 900 {
		t.Fatalf("wrong lease %s %.2f %v", leaseWorker, leaseSeconds, err)
	}
	requireStatus(t, we.mtlsRequest(t, client, http.MethodGet, base+"/commands", nil), 200)
	requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/commands/"+command+"/result", map[string]any{"state": "succeeded", "result": map[string]any{"ready": true}}), 200)
	if err = we.api.AdvanceProviderSessions(ctx); err != nil {
		t.Fatal(err)
	}
	other := we.env.seedIdentity(t, "provider-other", "admin")
	otherDevice := we.env.request(t, http.MethodPost, "/v1/devices", other.Token, map[string]any{"name": "other"}, nil)
	requireStatus(t, otherDevice, 201)
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+nestedID(t, otherDevice.Body, "device", "id")+"/start", other.Token, nil, nil), 503)
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/provider-sessions/"+session+"/stop", other.Token, map[string]any{}, nil), 404)
	if _, err = we.env.pool.Exec(ctx, `UPDATE provider_sessions SET warning_at=now()-interval '1 minute',expires_at=now()-interval '1 second',cleanup_deadline=now()+interval '2 minutes' WHERE id=$1`, session); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = we.api.AdvanceProviderSessions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var status, workerStatus string
	var active, usage int
	if err = we.env.pool.QueryRow(ctx, `SELECT s.status,w.status,s.usage_minutes,(SELECT count(*) FROM leases WHERE profile_id=s.profile_id AND state='active') FROM provider_sessions s JOIN workers w ON w.id=s.worker_id WHERE s.id=$1`, session).Scan(&status, &workerStatus, &usage, &active); err != nil || status != "failed" || workerStatus != "disabled" || active != 0 || usage > 15 || fixture.cancels != 1 {
		t.Fatalf("cleanup status=%s worker=%s active=%d usage=%d cancel=%d err=%v", status, workerStatus, active, usage, fixture.cancels, err)
	}
	requireStatus(t, we.mtlsRequest(t, client, http.MethodGet, base+"/commands", nil), 401)
	t.Log(fmt.Sprintf("provider dispatch, claim, bounded lease %.1fs, tenant isolation and expiry cleanup verified", leaseSeconds))
}

func TestPhase8ProviderE2E(t *testing.T) {
	binary, root, gateway := os.Getenv("ZELODROID_E2E_WORKER_BINARY"), os.Getenv("ZELODROID_E2E_BINDER_ROOT"), os.Getenv("ZELODROID_E2E_GATEWAY_IMAGE")
	if binary == "" || root == "" || gateway == "" || os.Getenv("ZELODROID_ARTIFACT_S3_ENDPOINT") == "" {
		t.Skip("real ARM64 worker, gateway and S3 fixture required")
	}
	key := filepath.Join(t.TempDir(), "snapshot-key")
	if err := os.WriteFile(key, []byte(strings.Repeat("ac", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZELODROID_SNAPSHOT_KEY_FILE", key)
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "provider-real-admin", "admin")
	fixture, profile := prepareProviderFixture(t, we, admin)
	ctx := context.Background()
	configDir := t.TempDir()
	proxyIP, proxyPort, _ := networkFixture(t, "192.0.2.53")
	writeGatewayFixture(t, configDir, profile, proxyIP, proxyPort)
	name := "zelodroid-" + profile
	clean := func() {
		_ = exec.Command("docker", "rm", "-f", name+"-gateway", name).Run()
		raw, _ := exec.Command("docker", "volume", "ls", "--format", "{{.Name}}").Output()
		for _, volume := range strings.Fields(string(raw)) {
			if volume == name+"-data" || strings.HasPrefix(volume, name+"-data-") {
				_ = exec.Command("docker", "volume", "rm", volume).Run()
			}
		}
	}
	t.Cleanup(clean)
	// A harmless sanitized data template exercises digest-pinned fresh volume seeding.
	var data bytes.Buffer
	archive := tar.NewWriter(&data)
	marker := "provider-template-fixture"
	for _, dir := range []string{"local", "local/tmp"} {
		if err := archive.WriteHeader(&tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0777}); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.WriteHeader(&tar.Header{Name: "local/tmp/zelodroid-template-marker", Mode: 0644, Size: int64(len(marker))}); err != nil {
		t.Fatal(err)
	}
	if _, err := archive.Write([]byte(marker)); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	template := filepath.Join(t.TempDir(), "data.tar")
	if err := os.WriteFile(template, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data.Bytes())
	startWorker := func(code string, seed bool) (context.CancelFunc, <-chan struct{}) {
		t.Helper()
		state := t.TempDir()
		ca := filepath.Join(state, "ca.pem")
		if err := os.WriteFile(ca, we.ca.CertificatePEM(), 0600); err != nil {
			t.Fatal(err)
		}
		workerCtx, cancel := context.WithCancel(ctx)
		args := []string{"--control-plane", we.mtls.URL, "--enroll-code", code, "--ca-cert", ca, "--state-dir", state, "--heartbeat-interval", "1s", "--runtime-slots", "1", "--binder-root", root, "--slot-disk-gib", "1", "--snapshot-registry", "127.0.0.1:5000", "--gateway-image", gateway, "--gateway-config-dir", configDir, "--redroid-image", policyFixtureImage}
		if seed {
			args = append(args, "--data-template", template, "--data-template-sha256", hex.EncodeToString(digest[:]))
		}
		command := exec.CommandContext(workerCtx, binary, args...)
		command.Stdout, command.Stderr = os.Stdout, os.Stderr
		if err := command.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() { _ = command.Wait(); close(done) }()
		t.Cleanup(func() { cancel(); <-done })
		return cancel, done
	}
	allocation := we.env.request(t, http.MethodPost, "/v1/provider-sessions", admin.Token, map[string]any{"profile_id": profile}, nil)
	requireStatus(t, allocation, 202)
	session := nestedID(t, allocation.Body, "id")
	if err := we.api.AdvanceProviderSessions(ctx); err != nil {
		t.Fatal(err)
	}
	claim := claimProviderFixture(t, we, session, providerFixtureCallback, 777)
	requireStatus(t, claim, 200)
	cancel, done := startWorker(nestedID(t, claim.Body, "enrollment_code"), true)
	waitStatus := func(expected string, timeout time.Duration) {
		t.Helper()
		deadline := time.Now().Add(timeout)
		for {
			if err := we.api.AdvanceProviderSessions(ctx); err != nil {
				t.Logf("provider reconciliation: %v", err)
			}
			var state string
			if err := we.env.pool.QueryRow(ctx, `SELECT status FROM provider_sessions WHERE id=$1`, session).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if state == expected {
				return
			}
			if state == "failed" || state == "orphaned" || time.Now().After(deadline) {
				t.Fatalf("provider session remained %s instead of %s", state, expected)
			}
			time.Sleep(time.Second)
		}
	}
	waitStatus("running", 2*time.Minute)
	raw, err := exec.Command("docker", "exec", name, "cat", "/data/local/tmp/zelodroid-template-marker").Output()
	if err != nil || string(raw) != marker {
		t.Fatalf("template not applied: %q %v", raw, err)
	}
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/provider-sessions/"+session+"/stop", admin.Token, map[string]any{}, nil), 202)
	waitStatus("completed", 5*time.Minute)
	var backupID string
	var active int
	if err := we.env.pool.QueryRow(ctx, `SELECT s.checkpoint_id::text,(SELECT count(*) FROM leases WHERE profile_id=s.profile_id AND state='active') FROM provider_sessions s WHERE s.id=$1`, session).Scan(&backupID, &active); err != nil || active != 0 || fixture.cancels != 1 {
		t.Fatalf("provider completion %s active %d cancel %d %v", backupID, active, fixture.cancels, err)
	}
	cancel()
	<-done
	clean()
	// A separately enrolled private worker restores the canonical checkpoint after
	// the temporary worker's local runtime and data volume are gone.
	enrolled := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", admin.Token, map[string]any{"name": "private-restore-worker", "capacity_profiles": 1}, nil)
	requireStatus(t, enrolled, 201)
	_, privateDone := startWorker(nestedID(t, enrolled.Body, "enrollment_code"), false)
	for deadline := time.Now().Add(45 * time.Second); ; {
		var ready bool
		err := we.env.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workers WHERE name='private-restore-worker' AND status='online' AND capabilities @> '{"snapshot_runtime":true}'::jsonb)`).Scan(&ready)
		if err != nil {
			t.Fatal(err)
		}
		if ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("private worker not ready")
		}
		time.Sleep(time.Second)
	}
	restored := we.env.request(t, http.MethodPost, "/v1/devices/"+profile+"/snapshots/"+backupID+"/restore", admin.Token, nil, nil)
	requireStatus(t, restored, 201)
	if err := waitDeviceCommand(t, we, profile, "backup.restore", 5*time.Minute, privateDone); err != nil {
		t.Fatal(err)
	}
	raw, err = exec.Command("docker", "exec", name, "cat", "/data/local/tmp/zelodroid-template-marker").Output()
	if err != nil || string(raw) != marker {
		t.Fatalf("portable provider marker lost: %q %v", raw, err)
	}
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+profile+"/stop", admin.Token, nil, nil), 200)
	if err := waitDeviceCommand(t, we, profile, "device.stop", 30*time.Second, privateDone); err != nil {
		t.Fatal(err)
	}
	t.Log("provider adapter fixture allocated real ARM64 profile, seeded pinned data template, checkpointed, stopped and restored canonical state on separately enrolled private worker")
}

func TestPhase8ProviderRerunCleanup(t *testing.T) {
	configureProviderStorageContract(t)
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "provider-rerun-admin", "admin")
	fixture, profile := prepareProviderFixture(t, we, admin)
	allocation := we.env.request(t, http.MethodPost, "/v1/provider-sessions", admin.Token, map[string]any{"profile_id": profile}, nil)
	requireStatus(t, allocation, 202)
	id := nestedID(t, allocation.Body, "id")
	ctx := context.Background()
	if err := we.api.AdvanceProviderSessions(ctx); err != nil {
		t.Fatal(err)
	}
	fixture.attempt = 2
	for i := 0; i < 2; i++ {
		if err := we.api.AdvanceProviderSessions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var state string
	if err := we.env.pool.QueryRow(ctx, `SELECT status FROM provider_sessions WHERE id=$1`, id).Scan(&state); err != nil || state != "failed" || fixture.cancels != 1 {
		t.Fatalf("rerun remained reserved: %s cancels=%d %v", state, fixture.cancels, err)
	}
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/provider-sessions", admin.Token, map[string]any{"profile_id": profile}, nil), 202)
}
