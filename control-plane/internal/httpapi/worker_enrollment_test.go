package httpapi_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/config"
	"github.com/zelodroid/control-plane/internal/httpapi"
	"github.com/zelodroid/control-plane/internal/worker"
)

type workerEnvironment struct {
	env  *testEnvironment
	api  *httpapi.API
	mtls *httptest.Server
	ca   *worker.CA
}

func setupWorkerEnvironment(t *testing.T) *workerEnvironment {
	return setupWorkerEnvironmentWithTTL(t, time.Hour)
}
func setupWorkerEnvironmentWithTTL(t *testing.T, ttl time.Duration) *workerEnvironment {
	t.Helper()
	env := setupEnvironment(t)

	ca, err := worker.LoadOrCreateCA("", "")
	if err != nil {
		t.Fatalf("worker CA: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	verifier := auth.NewFirebaseCertVerifier(testProjectID, globalFirebaseURL)
	api := httpapi.New(config.Config{
		FirebaseProjectID: testProjectID,
		FirebaseCertsURL:  globalFirebaseURL,
		RefreshTokenTTL:   7 * 24 * time.Hour,
		LeaseTTL:          ttl,
		EventPollInterval: 50 * time.Millisecond,
		TenantRateLimit:   10000,
		AuthRateLimit:     10000,
		DeviceRateLimit:   10000,
		EnrollmentTTL:     15 * time.Minute,
		ShutdownTimeout:   time.Second,
		AccessLogDisabled: true,
		AllowQueryToken:   true,
	}, env.pool, logger, env.issuer, verifier)
	api.SetWorkerCA(ca)

	pair, err := ca.IssueServer("localhost", []string{"localhost"}, []string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("issue server certificate: %v", err)
	}
	mtls := httptest.NewUnstartedServer(api.WorkerRouter())
	mtls.TLS = &tls.Config{
		Certificates: []tls.Certificate{*pair},
		ClientCAs:    ca.CertPool(),
		ClientAuth:   tls.VerifyClientCertIfGiven,
		MinVersion:   tls.VersionTLS12,
	}
	mtls.StartTLS()
	t.Cleanup(mtls.Close)

	return &workerEnvironment{env: env, api: api, mtls: mtls, ca: ca}
}

func (we *workerEnvironment) client(withCert ...tls.Certificate) *http.Client {
	cfg := &tls.Config{RootCAs: we.ca.CertPool(), MinVersion: tls.VersionTLS12}
	if len(withCert) > 0 {
		cfg.Certificates = withCert
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}, Timeout: 15 * time.Second}
}

func (we *workerEnvironment) mtlsRequest(t *testing.T, client *http.Client, method, path string, body any) httpResult {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode mtls request: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, we.mtls.URL+path, reader)
	if err != nil {
		t.Fatalf("build mtls request: %v", err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read mtls response: %v", err)
	}
	return httpResult{Status: response.StatusCode, Body: responseBody, Headers: response.Header}
}

// generateWorkerCSR makes a fresh RSA key and a matching CSR, as the worker
// agent would on first boot.
func generateWorkerCSR(t *testing.T) (keyPEM, csrPEM []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate worker key: %v", err)
	}
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: "test-worker"},
	}, key)
	if err != nil {
		t.Fatalf("create CSR: %v", err)
	}
	csrPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER})
	return keyPEM, csrPEM
}

func nestedID(t *testing.T, body []byte, keys ...string) string {
	t.Helper()
	var value any = decodeBody(t, body)
	for _, key := range keys {
		object, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("expected object at %q in %s", key, body)
		}
		value = object[key]
	}
	id, ok := value.(string)
	if !ok {
		t.Fatalf("expected string id at %v in %s", keys, body)
	}
	return id
}

func TestWorkerEnrollmentHeartbeatAndCommandDispatch(t *testing.T) {
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "worker-admin", "admin")

	// Step 1: admin generates a one-time enrollment code.
	created := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", admin.Token, map[string]any{
		"name": "redroid-01", "capacity_profiles": 2,
	}, nil)
	requireStatus(t, created, 201)
	enrollmentCode := decodeBody(t, created.Body)["enrollment_code"].(string)

	// Step 2: the agent enrolls over TLS (server-auth only, no client cert yet).
	keyPEM, csrPEM := generateWorkerCSR(t)
	enrolled := we.mtlsRequest(t, we.client(), http.MethodPost, "/v1/workers/enroll", map[string]any{
		"enrollment_code": enrollmentCode,
		"csr":             string(csrPEM),
		"endpoint":        "https://redroid-01:8787",
		"capabilities":    map[string]any{"images": []string{"redroid:11", "redroid:14"}},
		"agent_version":   "0.1.0",
		"architecture":    "arm64",
	})
	requireStatus(t, enrolled, 201)
	certPEM := nestedID(t, enrolled.Body, "certificate")
	workerID := nestedID(t, enrolled.Body, "worker", "id")

	// The issued certificate validates as a client-auth cert chained to the CA.
	block, _ := pem.Decode([]byte(certPEM))
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse issued certificate: %v", err)
	}
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots:     we.ca.CertPool(),
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Fatalf("issued certificate does not chain to the CA: %v", err)
	}

	// The enrollment code is single-use.
	replay := we.mtlsRequest(t, we.client(), http.MethodPost, "/v1/workers/enroll", map[string]any{
		"enrollment_code": enrollmentCode, "csr": string(csrPEM),
	})
	requireStatus(t, replay, 401)

	// Step 3: heartbeat over mTLS brings the worker online.
	certPair, err := tls.X509KeyPair([]byte(certPEM), keyPEM)
	if err != nil {
		t.Fatalf("worker key pair: %v", err)
	}
	workerClient := we.client(certPair)
	heartbeatBody := map[string]any{
		"capabilities":  map[string]any{"images": []string{"redroid:11", "redroid:12", "redroid:14"}},
		"agent_version": "0.1.0",
		"architecture":  "arm64",
	}
	heartbeat := we.mtlsRequest(t, workerClient, http.MethodPost, "/v1/workers/"+workerID+"/heartbeat", heartbeatBody)
	requireStatus(t, heartbeat, 200)
	if got := decodeBody(t, heartbeat.Body)["worker"].(map[string]any)["status"]; got != "online" {
		t.Fatalf("worker status after heartbeat = %v, want online", got)
	}

	// Step 4: the worker appears online in the registry aggregate.
	listed := we.env.request(t, http.MethodGet, "/v1/health/workers", admin.Token, nil, nil)
	requireStatus(t, listed, 200)
	health := decodeBody(t, listed.Body)
	if got := health["online"]; got != float64(1) {
		t.Fatalf("worker health online = %v, want 1 (%s)", got, listed.Body)
	}

	// Step 5: an enqueued command is dispatched on the next heartbeat.
	svc := worker.NewService(we.env.pool)
	if _, err := svc.EnqueueCommand(context.Background(), uuid.MustParse(workerID), "device.start", map[string]any{
		"device_id": uuid.Nil.String(),
	}); err != nil {
		t.Fatalf("enqueue command: %v", err)
	}
	heartbeat2 := we.mtlsRequest(t, workerClient, http.MethodPost, "/v1/workers/"+workerID+"/heartbeat", heartbeatBody)
	requireStatus(t, heartbeat2, 200)
	commands := decodeBody(t, heartbeat2.Body)["commands"].([]any)
	if len(commands) != 1 {
		t.Fatalf("heartbeat dispatched %d commands, want 1", len(commands))
	}

	// Step 6: the agent reports the result.
	commandID := commands[0].(map[string]any)["id"].(string)
	result := we.mtlsRequest(t, workerClient, http.MethodPost,
		"/v1/workers/"+workerID+"/commands/"+commandID+"/result", map[string]any{
			"state": "succeeded", "result": map[string]any{"ok": true},
		})
	requireStatus(t, result, 200)

	// Step 7: a certificate chained to the CA but not issued to this worker is
	// rejected even though the TLS handshake succeeds.
	otherKeyPEM, otherCSRPEM := generateWorkerCSR(t)
	otherCSRBlock, _ := pem.Decode(otherCSRPEM)
	otherCSR, _ := x509.ParseCertificateRequest(otherCSRBlock.Bytes)
	otherDER, err := we.ca.IssueClient(otherCSR, "other-worker")
	if err != nil {
		t.Fatalf("issue other cert: %v", err)
	}
	otherCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: otherDER})
	otherPair, err := tls.X509KeyPair(otherCertPEM, otherKeyPEM)
	if err != nil {
		t.Fatalf("other key pair: %v", err)
	}
	forbidden := we.mtlsRequest(t, we.client(otherPair), http.MethodPost, "/v1/workers/"+workerID+"/heartbeat", map[string]any{})
	requireStatus(t, forbidden, 401)
}

func TestWorkerEnrollmentRequiresValidCode(t *testing.T) {
	we := setupWorkerEnvironment(t)
	_, csrPEM := generateWorkerCSR(t)
	result := we.mtlsRequest(t, we.client(), http.MethodPost, "/v1/workers/enroll", map[string]any{
		"enrollment_code": "zwe_not-a-valid-code", "csr": string(csrPEM),
	})
	requireStatus(t, result, 401)
}

func TestBackupOrchestrationWithWorkerRoundTrip(t *testing.T) {
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "backup-admin", "admin")

	created := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", admin.Token, map[string]any{
		"name": "backup-01", "capacity_profiles": 4,
	}, nil)
	requireStatus(t, created, 201)
	enrollmentCode := decodeBody(t, created.Body)["enrollment_code"].(string)
	keyPEM, csrPEM := generateWorkerCSR(t)
	enrolled := we.mtlsRequest(t, we.client(), http.MethodPost, "/v1/workers/enroll", map[string]any{
		"enrollment_code": enrollmentCode, "csr": string(csrPEM), "architecture": "arm64",
	})
	requireStatus(t, enrolled, 201)
	workerID := nestedID(t, enrolled.Body, "worker", "id")
	certPEM := nestedID(t, enrolled.Body, "certificate")
	certPair, err := tls.X509KeyPair([]byte(certPEM), keyPEM)
	if err != nil {
		t.Fatalf("worker key pair: %v", err)
	}
	workerClient := we.client(certPair)
	we.mtlsRequest(t, workerClient, http.MethodPost, "/v1/workers/"+workerID+"/heartbeat", map[string]any{"architecture": "arm64"})

	// A running device has an active lease on the enrolled worker.
	deviceCreated := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "backup-device"}, nil)
	requireStatus(t, deviceCreated, 201)
	deviceID := nestedID(t, deviceCreated.Body, "device", "id")
	started := we.env.request(t, http.MethodPost, "/v1/devices/"+deviceID+"/start", admin.Token, nil, nil)
	requireStatus(t, started, 200)

	// Trigger a backup: a running job plus a worker command.
	backupCreated := we.env.request(t, http.MethodPost, "/v1/devices/"+deviceID+"/backups", admin.Token, nil, nil)
	requireStatus(t, backupCreated, 201)
	backupID := nestedID(t, backupCreated.Body, "backup", "id")
	marker := decodeBody(t, backupCreated.Body)["backup"].(map[string]any)["marker"].(string)

	// The worker claims the command and reports a matching marker.
	dispatch := we.mtlsRequest(t, workerClient, http.MethodGet, "/v1/workers/"+workerID+"/commands", nil)
	requireStatus(t, dispatch, 200)
	commands := decodeBody(t, dispatch.Body)["commands"].([]any)
	var backupCommand map[string]any
	for _, raw := range commands {
		command := raw.(map[string]any)
		if command["type"] == "backup.create" {
			backupCommand = command
		}
	}
	if backupCommand == nil {
		t.Fatalf("expected one backup command, got %d", len(commands))
	}
	commandID := backupCommand["id"].(string)
	complete := we.mtlsRequest(t, workerClient, http.MethodPost,
		"/v1/workers/"+workerID+"/commands/"+commandID+"/result", map[string]any{
			"state": "succeeded",
			"result": map[string]any{
				"marker":          marker,
				"marker_verified": true,
				"storage_ref":     "s3://artifact-store/backups/" + backupID,
				"size_bytes":      4096,
			},
		})
	requireStatus(t, complete, 200)

	backups := we.env.request(t, http.MethodGet, "/v1/devices/"+deviceID+"/backups", admin.Token, nil, nil)
	requireStatus(t, backups, 200)
	backupList := decodeBody(t, backups.Body)["backups"].([]any)
	if len(backupList) != 1 || backupList[0].(map[string]any)["state"] != "completed" {
		t.Fatalf("backup did not complete: %s", backups.Body)
	}

	// Restore the completed backup; the worker verifies the marker again.
	restored := we.env.request(t, http.MethodPost, "/v1/devices/"+deviceID+"/backups/"+backupID+"/restore", admin.Token, nil, nil)
	requireStatus(t, restored, 201)

	dispatch2 := we.mtlsRequest(t, workerClient, http.MethodGet, "/v1/workers/"+workerID+"/commands", nil)
	requireStatus(t, dispatch2, 200)
	restoreCommands := decodeBody(t, dispatch2.Body)["commands"].([]any)
	if len(restoreCommands) != 1 {
		t.Fatalf("expected one restore command, got %d", len(restoreCommands))
	}
	restoreCommandID := restoreCommands[0].(map[string]any)["id"].(string)
	completeRestore := we.mtlsRequest(t, workerClient, http.MethodPost,
		"/v1/workers/"+workerID+"/commands/"+restoreCommandID+"/result", map[string]any{
			"state": "succeeded", "result": map[string]any{"marker": marker, "marker_verified": true},
		})
	requireStatus(t, completeRestore, 200)

	restores := we.env.request(t, http.MethodGet, "/v1/devices/"+deviceID+"/restores", admin.Token, nil, nil)
	requireStatus(t, restores, 200)
	restoreList := decodeBody(t, restores.Body)["restores"].([]any)
	if len(restoreList) != 1 || restoreList[0].(map[string]any)["state"] != "completed" {
		t.Fatalf("restore did not complete: %s", restores.Body)
	}
}
