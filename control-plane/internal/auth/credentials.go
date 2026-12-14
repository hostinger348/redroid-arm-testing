package auth

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/google/uuid"
)

const (
	// ServiceKeyPrefix is mandated by File 5 Part 7.5.
	ServiceKeyPrefix = "fleet_sa_"
	// RefreshTokenPrefix distinguishes refresh tokens from access tokens.
	RefreshTokenPrefix = "frt_"

	serviceSecretBytes = 32
	refreshSecretBytes = 32
)

// GenerateServiceKey creates an opaque key of the form
// fleet_sa_<key-id>_<secret>. The key id is stored in clear so verification is
// one indexed lookup followed by a constant-time Argon2id comparison; the
// secret itself is never persisted. The part after the prefix contains 256 bits
// of randomness.
func GenerateServiceKey(keyID uuid.UUID) (string, error) {
	secret, err := randomToken(serviceSecretBytes)
	if err != nil {
		return "", err
	}
	return ServiceKeyPrefix + keyID.String() + "_" + secret, nil
}

// ParseServiceKey validates the key envelope. It does not prove the secret.
func ParseServiceKey(raw string) (uuid.UUID, string, error) {
	if !strings.HasPrefix(raw, ServiceKeyPrefix) {
		return uuid.Nil, "", errors.New("service key has the wrong prefix")
	}
	rest := strings.TrimPrefix(raw, ServiceKeyPrefix)
	separator := strings.IndexByte(rest, '_')
	if separator <= 0 || separator == len(rest)-1 {
		return uuid.Nil, "", errors.New("service key is malformed")
	}
	keyID, err := uuid.Parse(rest[:separator])
	if err != nil {
		return uuid.Nil, "", errors.New("service key id is malformed")
	}
	secret := rest[separator+1:]
	if decoded, err := base64.RawURLEncoding.Strict().DecodeString(secret); err != nil || len(decoded) != serviceSecretBytes {
		return uuid.Nil, "", errors.New("service key secret is malformed")
	}
	return keyID, secret, nil
}

// GenerateRefreshToken creates frt_<row-id>_<secret>. The row id allows a
// single indexed lookup; the secret is verified against a bcrypt hash.
func GenerateRefreshToken(rowID uuid.UUID) (string, error) {
	secret, err := randomToken(refreshSecretBytes)
	if err != nil {
		return "", err
	}
	return RefreshTokenPrefix + rowID.String() + "_" + secret, nil
}

// ParseRefreshToken validates the refresh-token envelope.
func ParseRefreshToken(raw string) (uuid.UUID, string, error) {
	if !strings.HasPrefix(raw, RefreshTokenPrefix) {
		return uuid.Nil, "", errors.New("refresh token has the wrong prefix")
	}
	rest := strings.TrimPrefix(raw, RefreshTokenPrefix)
	separator := strings.IndexByte(rest, '_')
	if separator <= 0 || separator == len(rest)-1 {
		return uuid.Nil, "", errors.New("refresh token is malformed")
	}
	rowID, err := uuid.Parse(rest[:separator])
	if err != nil {
		return uuid.Nil, "", errors.New("refresh token id is malformed")
	}
	secret := rest[separator+1:]
	if decoded, err := base64.RawURLEncoding.Strict().DecodeString(secret); err != nil || len(decoded) != refreshSecretBytes {
		return uuid.Nil, "", errors.New("refresh token secret is malformed")
	}
	return rowID, secret, nil
}

func randomToken(size int) (string, error) {
	buffer := make([]byte, size)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}

// LoadPrivateKeyFile reads an RSA private key in PKCS#1 or PKCS#8 PEM format.
// The file must not be a directory; callers are responsible for restricting
// filesystem permissions (see cmd/keygen and docs/phase-02-control-plane).
func LoadPrivateKeyFile(path string) (*rsa.PrivateKey, []byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, fmt.Errorf("stat private key: %w", err)
	}
	if info.IsDir() {
		return nil, nil, errors.New("private key path is a directory")
	}
	if info.Size() > 1<<20 {
		return nil, nil, errors.New("private key file is unreasonably large")
	}
	pemBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("read private key: %w", err)
	}
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, nil, errors.New("private key file contains no PEM block")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, pemBytes, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse private key: %w", err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, nil, errors.New("private key is not RSA")
	}
	return key, pemBytes, nil
}
