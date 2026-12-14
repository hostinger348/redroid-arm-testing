package agent

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// testCA is a self-contained certificate authority for the fake control plane.
type testCA struct {
	cert    *x509.Certificate
	key     *rsa.PrivateKey
	certPEM []byte
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "test-worker-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("self-sign CA: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse CA: %v", err)
	}
	return &testCA{cert: cert, key: key, certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (ca *testCA) pool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca.certPEM)
	return pool
}

func (ca *testCA) issueServer() tls.Certificate {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, _ := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	pair, _ := tls.X509KeyPair(certPEM, keyPEM)
	return pair
}

func (ca *testCA) issueClient(csrDER []byte) []byte {
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return nil
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      csr.Subject,
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, _ := x509.CreateCertificate(rand.Reader, template, ca.cert, csr.PublicKey, ca.key)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestAgentEnrollsHeartbeatsAndReportsCommands(t *testing.T) {
	ca := newTestCA(t)

	var (
		mu                sync.Mutex
		enrollCount       int
		commandResult     map[string]any
		commandDispatched bool
	)
	const workerID = "00000000-0000-0000-0000-000000000001"

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/workers/enroll", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			EnrollmentCode string `json:"enrollment_code"`
			CSR            string `json:"csr"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.EnrollmentCode != "test-code" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		block, _ := pem.Decode([]byte(body.CSR))
		certPEM := ca.issueClient(block.Bytes)
		mu.Lock()
		enrollCount++
		mu.Unlock()
		writeJSON(t, w, 201, map[string]any{
			"worker":         map[string]any{"id": workerID},
			"certificate":    string(certPEM),
			"ca_certificate": string(ca.certPEM),
		})
	})
	mux.HandleFunc("/v1/workers/"+workerID+"/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "client cert required", http.StatusUnauthorized)
			return
		}
		commands := []map[string]any{}
		mu.Lock()
		if !commandDispatched {
			commandDispatched = true
			commands = append(commands, map[string]any{
				"id": "cmd-1", "type": "device.start", "payload": map[string]any{"device_id": workerID},
			})
		}
		mu.Unlock()
		writeJSON(t, w, 200, map[string]any{"worker": map[string]any{"id": workerID}, "commands": commands})
	})
	mux.HandleFunc("/v1/workers/"+workerID+"/commands/cmd-1/result", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		commandResult = body
		mu.Unlock()
		writeJSON(t, w, 200, map[string]any{"command": map[string]any{"id": "cmd-1"}})
	})

	pair := ca.issueServer()
	server := httptest.NewUnstartedServer(mux)
	server.TLS = &tls.Config{
		Certificates: []tls.Certificate{pair},
		ClientCAs:    ca.pool(),
		ClientAuth:   tls.VerifyClientCertIfGiven,
		MinVersion:   tls.VersionTLS12,
	}
	server.StartTLS()
	t.Cleanup(server.Close)

	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, ca.certPEM, 0o600); err != nil {
		t.Fatalf("write bootstrap CA: %v", err)
	}

	agent := New(Config{
		ControlPlaneURL:   server.URL,
		EnrollmentCode:    "test-code",
		StateDir:          t.TempDir(),
		Endpoint:          "https://worker:8787",
		CACertFile:        caFile,
		Capabilities:      map[string]any{"images": []string{"redroid:14"}},
		AgentVersion:      "0.1.0",
		HeartbeatInterval: time.Hour,
		RequestTimeout:    5 * time.Second,
	})
	agent.RegisterExecutor("device.start", func(_ context.Context, _ Command) (map[string]any, error) {
		return map[string]any{"booted": true}, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	errCh := make(chan error, 1)
	go func() { errCh <- agent.Run(ctx) }()

	// Wait until the command result was received by the fake control plane.
	deadline := time.After(8 * time.Second)
	for {
		mu.Lock()
		got := commandResult != nil && enrollCount > 0
		mu.Unlock()
		if got {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for command result (enroll=%d result=%v)", enrollCount, commandResult)
		case <-time.After(20 * time.Millisecond):
		}
	}
	cancel()
	if err := <-errCh; err != nil && err != context.Canceled && err != context.DeadlineExceeded {
		t.Fatalf("agent run returned: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if commandResult["state"] != "succeeded" {
		t.Fatalf("command result state = %v (%v)", commandResult["state"], commandResult)
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, status int, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
