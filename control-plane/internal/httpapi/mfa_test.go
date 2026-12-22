package httpapi_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/config"
	"github.com/zelodroid/control-plane/internal/httpapi"
)

func totpCode(t *testing.T, secret string) string {
	t.Helper()
	code, err := totp.GenerateCode(secret, time.Now())
	if err != nil {
		t.Fatalf("generate totp code: %v", err)
	}
	return code
}

// TestAdminTOTPMFAEnforcement proves the Spark-compatible TOTP gate end to end:
// administrators are refused until they enroll and present a valid code, while
// non-administrators are unaffected.
func TestAdminTOTPMFAEnforcement(t *testing.T) {
	e := setupEnvironment(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	verifier := auth.NewFirebaseCertVerifier(testProjectID, globalFirebaseURL)
	api := httpapi.New(config.Config{
		AuthRateLimit:     10000,
		TenantRateLimit:   10000,
		DeviceRateLimit:   10000,
		RefreshTokenTTL:   7 * 24 * time.Hour,
		EventPollInterval: 50 * time.Millisecond,
		AdminMFARequired:  true,
	}, e.pool, logger, e.issuer, verifier)
	e.server = httptest.NewServer(api.Router())
	t.Cleanup(e.server.Close)

	admin := e.seedIdentity(t, "mfa-admin", "admin")
	adminFirebase := func() map[string]string {
		return map[string]string{"id_token": e.firebaseToken(t, "mfa-admin")}
	}

	// Before enrollment no TOTP code exists, so login fails closed with 403.
	unenrolled := e.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "", adminFirebase(), nil)
	requireStatus(t, unenrolled, 403)
	if code := decodeBody(t, unenrolled.Body)["error"].(map[string]any)["code"].(string); code != "mfa_required" {
		t.Fatalf("unenrolled error code = %s, want mfa_required", code)
	}

	status := e.request(t, http.MethodGet, "/v1/auth/mfa/status", admin.Token, nil, nil)
	requireStatus(t, status, 200)
	if decodeBody(t, status.Body)["totp_enabled"] != false {
		t.Fatalf("initial totp_enabled should be false: %s", status.Body)
	}

	// Setup returns a one-time secret; confirm rejects a wrong code first.
	setup := e.request(t, http.MethodPost, "/v1/auth/mfa/totp/setup", admin.Token, nil, nil)
	requireStatus(t, setup, 200)
	secret := decodeBody(t, setup.Body)["secret"].(string)
	if secret == "" {
		t.Fatal("setup returned an empty TOTP secret")
	}

	requireStatus(t, e.request(t, http.MethodPost, "/v1/auth/mfa/totp/confirm", admin.Token,
		map[string]string{"code": "000000"}, nil), 401)

	requireStatus(t, e.request(t, http.MethodPost, "/v1/auth/mfa/totp/confirm", admin.Token,
		map[string]string{"code": totpCode(t, secret)}, nil), 200)

	// Enforcement: missing code is mfa_required, wrong code is mfa_invalid, and
	// a fresh valid code completes the exchange.
	missing := e.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "", adminFirebase(), nil)
	requireStatus(t, missing, 403)
	invalid := e.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "",
		map[string]string{"id_token": e.firebaseToken(t, "mfa-admin"), "mfa_code": "000000"}, nil)
	requireStatus(t, invalid, 401)
	ok := e.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "",
		map[string]string{"id_token": e.firebaseToken(t, "mfa-admin"), "mfa_code": totpCode(t, secret)}, nil)
	requireStatus(t, ok, 200)

	// A non-administrator is never subject to the TOTP gate.
	e.seedIdentity(t, "mfa-viewer", "viewer")
	viewerExchange := e.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "",
		map[string]string{"id_token": e.firebaseToken(t, "mfa-viewer")}, nil)
	requireStatus(t, viewerExchange, 200)

	// Disable verifies the current code, then clears the factor.
	requireStatus(t, e.request(t, http.MethodPost, "/v1/auth/mfa/totp/disable", admin.Token,
		map[string]string{"code": totpCode(t, secret)}, nil), 200)
	statusAfter := e.request(t, http.MethodGet, "/v1/auth/mfa/status", admin.Token, nil, nil)
	requireStatus(t, statusAfter, 200)
	if decodeBody(t, statusAfter.Body)["totp_enabled"] != false {
		t.Fatalf("totp_enabled should be false after disable: %s", statusAfter.Body)
	}
	requireStatus(t, e.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "", adminFirebase(), nil), 403)
}
