package worker

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"os"
	"path/filepath"
	"testing"
)

func TestCAFilesSurviveReload(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "worker-ca.pem")
	keyPath := filepath.Join(dir, "worker-ca-key.pem")
	first, err := LoadOrCreateCA(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(certPath); err != nil {
		t.Fatalf("CA certificate not persisted: %v", err)
	}
	if _, err := os.Stat(keyPath); err != nil {
		t.Fatalf("CA key not persisted: %v", err)
	}

	clientKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: "worker-reload-test"},
	}, clientKey)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		t.Fatal(err)
	}
	clientDER, err := first.IssueClient(csr, "worker-reload-test")
	if err != nil {
		t.Fatal(err)
	}
	clientCert, err := x509.ParseCertificate(clientDER)
	if err != nil {
		t.Fatal(err)
	}

	// Simulated restart: a fresh process loads the persisted CA files.
	reloaded, err := LoadOrCreateCA(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.CertificatePEM(), reloaded.CertificatePEM()) {
		t.Fatal("reloaded CA certificate differs from the persisted one")
	}
	if _, err := clientCert.Verify(x509.VerifyOptions{
		Roots:     reloaded.CertPool(),
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Fatalf("worker certificate issued before restart does not verify under reloaded CA: %v", err)
	}
}

func TestCARequiresBothFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadOrCreateCA(filepath.Join(dir, "cert.pem"), ""); err == nil {
		t.Fatal("CA accepted a certificate path without a key path")
	}
}