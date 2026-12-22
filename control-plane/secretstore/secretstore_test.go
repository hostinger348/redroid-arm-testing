package secretstore_test

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/zelodroid/control-plane/secretstore"
)

func testKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	return key
}

func TestProtectUnprotectRoundTrip(t *testing.T) {
	p, err := secretstore.NewLocalProvider(testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	plaintext := []byte("fleet_sa_super_secret_value")
	ct, err := p.Protect(plaintext, "service_account_key")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(ct, plaintext) || bytes.Contains(ct, plaintext) {
		t.Fatal("ciphertext leaks plaintext")
	}
	got, err := p.Unprotect(ct, "service_account_key")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("round trip mismatch: %q", got)
	}
}

func TestNonceIsUnique(t *testing.T) {
	p, err := secretstore.NewLocalProvider(testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := p.Protect([]byte("same"), "purpose")
	b, _ := p.Protect([]byte("same"), "purpose")
	if bytes.Equal(a, b) {
		t.Fatal("two protections of the same value must differ (random nonce)")
	}
}

func TestTamperedCiphertextRejected(t *testing.T) {
	p, err := secretstore.NewLocalProvider(testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	ct, _ := p.Protect([]byte("value"), "purpose")
	ct[len(ct)-1] ^= 0xFF
	if _, err := p.Unprotect(ct, "purpose"); err == nil {
		t.Fatal("tampered ciphertext accepted")
	}
}

func TestWrongKeyRejected(t *testing.T) {
	a, _ := secretstore.NewLocalProvider(testKey(t))
	other := testKey(t)
	other[0] ^= 0xFF
	b, _ := secretstore.NewLocalProvider(other)
	ct, _ := a.Protect([]byte("value"), "purpose")
	if _, err := b.Unprotect(ct, "purpose"); err == nil {
		t.Fatal("wrong key accepted")
	}
}

func TestWrongPurposeRejected(t *testing.T) {
	p, _ := secretstore.NewLocalProvider(testKey(t))
	ct, _ := p.Protect([]byte("value"), "totp:user-a")
	if _, err := p.Unprotect(ct, "totp:user-b"); err == nil {
		t.Fatal("ciphertext replayed under a different purpose accepted")
	}
}

func TestRotationBetweenProviders(t *testing.T) {
	old, _ := secretstore.NewLocalProvider(testKey(t))
	newKey := testKey(t)
	newKey[31] ^= 0xFF
	next, _ := secretstore.NewLocalProvider(newKey)

	ct, _ := old.Protect([]byte("rotating-secret"), "proxy_credentials")
	plain, err := old.Unprotect(ct, "proxy_credentials")
	if err != nil {
		t.Fatal(err)
	}
	reprotected, err := next.Protect(plain, "proxy_credentials")
	if err != nil {
		t.Fatal(err)
	}
	got, err := next.Unprotect(reprotected, "proxy_credentials")
	if err != nil || string(got) != "rotating-secret" {
		t.Fatalf("rotation lost value: %q %v", got, err)
	}
	if _, err := old.Unprotect(reprotected, "proxy_credentials"); err == nil {
		t.Fatal("old key must not read reprotected value")
	}
}

func TestInvalidKeyLength(t *testing.T) {
	if _, err := secretstore.NewLocalProvider(make([]byte, 16)); err == nil {
		t.Fatal("16-byte key accepted")
	}
}

func TestKeyFilePermissions(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "key")
	if err := os.WriteFile(keyFile, testKey(t), 0644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if _, err := secretstore.NewLocalFileProvider(keyFile); err == nil {
			t.Fatal("world-readable key file accepted")
		}
		if err := os.Chmod(keyFile, 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := secretstore.NewLocalFileProvider(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	ct, _ := p.Protect([]byte("v"), "p")
	if _, err := p.Unprotect(ct, "p"); err != nil {
		t.Fatal(err)
	}
}

func TestKeyFileSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "key")
	if err := os.WriteFile(keyFile, testKey(t), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := secretstore.NewLocalFileProvider(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := before.Protect([]byte("totp-secret"), "totp:user-1")
	if err != nil {
		t.Fatal(err)
	}
	// A new process reads the same key file: the ciphertext must still open.
	after, err := secretstore.NewLocalFileProvider(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := after.Unprotect(ct, "totp:user-1")
	if err != nil {
		t.Fatalf("ciphertext did not survive restart: %v", err)
	}
	if string(pt) != "totp-secret" {
		t.Fatalf("unexpected plaintext %q", pt)
	}
	// A different key file (simulated lost custody) must fail closed.
	otherKey := testKey(t)
	for i := range otherKey {
		otherKey[i] += 1
	}
	otherFile := filepath.Join(dir, "other")
	if err := os.WriteFile(otherFile, otherKey, 0600); err != nil {
		t.Fatal(err)
	}
	other, err := secretstore.NewLocalFileProvider(otherFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Unprotect(ct, "totp:user-1"); err == nil {
		t.Fatal("ciphertext opened under a different key file")
	}
}

func TestTruncatedCiphertextRejected(t *testing.T) {
	p, _ := secretstore.NewLocalProvider(testKey(t))
	if _, err := p.Unprotect([]byte{1, 2, 3}, "p"); err == nil {
		t.Fatal("truncated ciphertext accepted")
	}
}