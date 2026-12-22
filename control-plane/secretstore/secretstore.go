// Package secrets provides the pluggable secret-management layer. The default
// provider encrypts with AES-256-GCM using a 32-byte key from an
// ACL-restricted file; a KMS-backed provider can replace it without changing
// callers. Ciphertext format: version byte (1), 12-byte nonce, GCM payload.
// The associated-data string binds each ciphertext to its purpose so a value
// protected for one column cannot be replayed into another.
package secretstore

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"runtime"
)

const (
	version1   = byte(1)
	keyBytes   = 32
	nonceBytes = 12
)

// Provider protects and unprotects secret values at rest.
type Provider interface {
	Protect(plaintext []byte, purpose string) ([]byte, error)
	Unprotect(ciphertext []byte, purpose string) ([]byte, error)
}

// LocalFileProvider is the default provider backed by a raw 32-byte key file.
type LocalFileProvider struct {
	aead cipher.AEAD
}

// NewLocalFileProvider reads exactly 32 bytes from keyFile. The file must not
// be group- or world-readable.
func NewLocalFileProvider(keyFile string) (*LocalFileProvider, error) {
	info, err := os.Stat(keyFile)
	if err != nil {
		return nil, fmt.Errorf("secrets key file: %w", err)
	}
	// Windows expresses protection through ACLs on the secrets directory, not
	// POSIX mode bits; the mode check applies to Unix deployments.
	if runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("secrets key file must not be group- or world-readable")
	}
	key, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("secrets key file: %w", err)
	}
	return NewLocalProvider(key)
}

// NewLocalProvider builds a provider from a raw 32-byte key.
func NewLocalProvider(key []byte) (*LocalFileProvider, error) {
	if len(key) != keyBytes {
		return nil, fmt.Errorf("secrets key must be exactly %d bytes", keyBytes)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &LocalFileProvider{aead: aead}, nil
}

// NewEphemeralProvider generates a random key for development and tests.
// Values protected with it cannot survive a process restart.
func NewEphemeralProvider() (*LocalFileProvider, error) {
	key := make([]byte, keyBytes)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return NewLocalProvider(key)
}

func (p *LocalFileProvider) Protect(plaintext []byte, purpose string) ([]byte, error) {
	nonce := make([]byte, nonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := make([]byte, 0, 1+nonceBytes+len(plaintext)+p.aead.Overhead())
	out = append(out, version1)
	out = append(out, nonce...)
	return p.aead.Seal(out, nonce, plaintext, []byte(purpose)), nil
}

func (p *LocalFileProvider) Unprotect(ciphertext []byte, purpose string) ([]byte, error) {
	if len(ciphertext) < 1+nonceBytes+p.aead.Overhead() || ciphertext[0] != version1 {
		return nil, errors.New("invalid secrets ciphertext")
	}
	nonce := ciphertext[1 : 1+nonceBytes]
	plaintext, err := p.aead.Open(nil, nonce, ciphertext[1+nonceBytes:], []byte(purpose))
	if err != nil {
		return nil, errors.New("secrets ciphertext failed authentication")
	}
	return plaintext, nil
}