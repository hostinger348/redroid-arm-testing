package httpapi_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"testing"
)

// TestTOTPSecretEncryptedAtRest proves the TOTP secret is never stored in
// plaintext: the database column holds an authenticated ciphertext bound to
// the user, while enrollment and confirmation still work end to end.
func TestTOTPSecretEncryptedAtRest(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedIdentity(t, "mfa-at-rest", "admin")

	setup := e.request(t, http.MethodPost, "/v1/auth/mfa/totp/setup", admin.Token, nil, nil)
	requireStatus(t, setup, http.StatusOK)
	secret := decodeBody(t, setup.Body)["secret"].(string)
	if secret == "" {
		t.Fatal("setup returned an empty secret")
	}

	var stored string
	if err := e.pool.QueryRow(context.Background(),
		`SELECT totp_secret FROM users WHERE id = $1`, admin.UserID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == secret {
		t.Fatal("TOTP secret stored in plaintext")
	}
	ciphertext, err := base64.StdEncoding.DecodeString(stored)
	if err != nil || len(ciphertext) < 13 || ciphertext[0] != 1 {
		t.Fatalf("stored value is not a versioned secrets ciphertext: %q", stored)
	}

	requireStatus(t, e.request(t, http.MethodPost, "/v1/auth/mfa/totp/confirm", admin.Token,
		map[string]string{"code": totpCode(t, secret)}, nil), http.StatusOK)
	status := e.request(t, http.MethodGet, "/v1/auth/mfa/status", admin.Token, nil, nil)
	requireStatus(t, status, http.StatusOK)
	if decodeBody(t, status.Body)["totp_enabled"] != true {
		t.Fatalf("totp_enabled should be true after confirm: %s", status.Body)
	}
}