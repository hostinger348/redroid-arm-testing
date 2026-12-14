package worker

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"time"
)

const (
	// Client certificate lifetime matches the one-year mTLS lifetime in the
	// Fleet Engineering Addendum Part 7.5.
	clientCertTTL = 365 * 24 * time.Hour
	// A worker CA far outlives any single client certificate.
	caCertTTL = 10 * 365 * 24 * time.Hour
	// Server certificates are re-issued at process start; one year is ample.
	serverCertTTL = 365 * 24 * time.Hour
)

// CA is the in-process certificate authority that signs worker client
// identities and the mTLS listener's server certificate. The key persists to
// disk when configured so enrolled workers survive a restart.
type CA struct {
	key     *rsa.PrivateKey
	cert    *x509.Certificate
	certPEM []byte
	keyPEM  []byte
}

// LoadOrCreateCA reads an existing CA from keyPath/certPath, or generates and
// persists a new one. When both paths are empty it returns an ephemeral,
// in-memory CA (development only: enrolled certificates do not survive a
// restart). Callers may pass a nil logger.
func LoadOrCreateCA(certPath, keyPath string) (*CA, error) {
	if certPath == "" && keyPath == "" {
		return generateCA()
	}
	if certPath == "" || keyPath == "" {
		return nil, fmt.Errorf("worker CA requires both a certificate and key file")
	}
	if _, certErr := os.Stat(certPath); os.IsNotExist(certErr) {
		ca, err := generateCA()
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(certPath, ca.certPEM, 0o644); err != nil {
			return nil, fmt.Errorf("write worker CA certificate: %w", err)
		}
		if err := os.WriteFile(keyPath, ca.keyPEM, 0o600); err != nil {
			return nil, fmt.Errorf("write worker CA key: %w", err)
		}
		return ca, nil
	}
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("read worker CA certificate: %w", err)
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("read worker CA key: %w", err)
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, fmt.Errorf("worker CA key contains no PEM block")
	}
	key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		parsed, pkcs8Err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if pkcs8Err != nil {
			return nil, fmt.Errorf("parse worker CA key: %w", err)
		}
		rsaKey, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, fmt.Errorf("worker CA key is not RSA")
		}
		key = rsaKey
	}
	certBlock, _ := pem.Decode(certPEM)
	if certBlock == nil {
		return nil, fmt.Errorf("worker CA certificate contains no PEM block")
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse worker CA certificate: %w", err)
	}
	if !cert.IsCA {
		return nil, fmt.Errorf("worker CA certificate is not a CA")
	}
	return &CA{key: key, cert: cert, certPEM: trimPEM(certPEM), keyPEM: keyPEM}, nil
}

func generateCA() (*CA, error) {
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		return nil, fmt.Errorf("generate worker CA key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "ZeloDroid Worker CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(caCertTTL),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("self-sign worker CA: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse generated worker CA: %w", err)
	}
	return &CA{
		key:     key,
		cert:    cert,
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		keyPEM:  pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}),
	}, nil
}

// CertificatePEM returns the CA certificate the worker uses to verify the
// control plane's server certificate and, during enrollment, is handed to the
// worker to install.
func (ca *CA) CertificatePEM() []byte { return ca.certPEM }

// CertPool returns a new pool containing only this CA certificate.
func (ca *CA) CertPool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca.certPEM)
	return pool
}

// IssueClient verifies a certificate-signing request and returns a one-year
// client certificate for the named worker. The worker's private key stays on
// its host; only the public key is consumed here.
func (ca *CA) IssueClient(csr *x509.CertificateRequest, commonName string) ([]byte, error) {
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("worker CSR signature is invalid: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(clientCertTTL),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	return x509.CreateCertificate(rand.Reader, template, ca.cert, csr.PublicKey, ca.key)
}

// IssueServer returns a server certificate for the mTLS listener, signed by the
// worker CA so the worker agent can verify it with the same trust anchor.
func (ca *CA) IssueServer(commonName string, dnsNames []string, ipAddresses []string) (*tls.Certificate, error) {
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		return nil, fmt.Errorf("generate server key: %w", err)
	}
	ips := make([]net.IP, 0, len(ipAddresses))
	for _, address := range ipAddresses {
		if parsed := net.ParseIP(address); parsed != nil {
			ips = append(ips, parsed)
		}
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(serverCertTTL),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
		IPAddresses:  ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, fmt.Errorf("sign server certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse server certificate: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("assemble server key pair: %w", err)
	}
	pair.Leaf = leaf
	return &pair, nil
}

// Fingerprint returns the lowercase SHA-256 hex digest of a DER certificate,
// used as the stable worker identity index.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("generate certificate serial: %w", err)
	}
	return serial, nil
}

func trimPEM(raw []byte) []byte {
	block, _ := pem.Decode(raw)
	if block == nil {
		return raw
	}
	return pem.EncodeToMemory(block)
}
