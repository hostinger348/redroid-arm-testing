package httpapi_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/config"
	"github.com/zelodroid/control-plane/internal/httpapi"
)

// TestMFARecoveryCodesAndMutationGate proves recovery codes are single-use,
// TOTP keeps working after enrollment, and sensitive admin mutations fail
// closed for an admin JWT whose account has no active factor.
func TestMFARecoveryCodesAndMutationGate(t *testing.T) {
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

	admin := e.seedIdentity(t, "mfa-recovery", "admin")
	firebase := func(code string) map[string]string {
		return map[string]string{"id_token": e.firebaseToken(t, "mfa-recovery"), "mfa_code": code}
	}

	setup := e.request(t, http.MethodPost, "/v1/auth/mfa/totp/setup", admin.Token, nil, nil)
	requireStatus(t, setup, http.StatusOK)
	secret := decodeBody(t, setup.Body)["secret"].(string)

	confirm := e.request(t, http.MethodPost, "/v1/auth/mfa/totp/confirm", admin.Token,
		map[string]string{"code": totpCode(t, secret)}, nil)
	requireStatus(t, confirm, http.StatusOK)
	codes, ok := decodeBody(t, confirm.Body)["recovery_codes"].([]any)
	if !ok || len(codes) != 8 {
		t.Fatalf("expected 8 recovery codes, got %v", decodeBody(t, confirm.Body)["recovery_codes"])
	}

	recovery := codes[0].(string)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "", firebase(recovery), nil), http.StatusOK)
	replay := e.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "", firebase(recovery), nil)
	requireStatus(t, replay, http.StatusUnauthorized)
	requireActivationCode(t, replay, "mfa_invalid")
	requireStatus(t, e.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "", firebase(totpCode(t, secret)), nil), http.StatusOK)

	// An admin JWT issued before enrollment must not open sensitive mutations.
	unenrolled := e.seedIdentity(t, "mfa-unenrolled", "admin")
	scopes, _ := auth.ScopesForRole("admin")
	bareToken, _, err := e.issuer.Issue(unenrolled.UserID, unenrolled.TenantID, "admin", scopes)
	if err != nil {
		t.Fatal(err)
	}
	e.adminActivations[bareToken] = e.adminActivations[unenrolled.Token]
	issueBody := map[string]any{
		"customer_firebase_uid": "mfa-unenrolled", "product": "zelodroid-admin", "environment": "staging",
		"expires_at": time.Now().Add(time.Hour).UTC(), "reason": "MFA mutation gate verification",
		"limits": map[string]any{"allowedServerCount": 0, "allowedWorkerCount": 0,
			"policyManagement": false, "backupRestore": false, "githubProvider": false},
		"machine_public_key": newTestMachine(t).encoded(),
	}
	blocked := e.request(t, http.MethodPost, "/v1/licenses", bareToken, issueBody, nil)
	requireStatus(t, blocked, http.StatusForbidden)
	requireActivationCode(t, blocked, "mfa_required")

	setup2 := e.request(t, http.MethodPost, "/v1/auth/mfa/totp/setup", unenrolled.Token, nil, nil)
	requireStatus(t, setup2, http.StatusOK)
	secret2 := decodeBody(t, setup2.Body)["secret"].(string)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/auth/mfa/totp/confirm", unenrolled.Token,
		map[string]string{"code": totpCode(t, secret2)}, nil), http.StatusOK)

	allowed := e.request(t, http.MethodPost, "/v1/licenses", bareToken, issueBody, nil)
	if allowed.Status == http.StatusForbidden || allowed.Status == http.StatusUnauthorized {
		t.Fatalf("enrolled admin still refused: %d %s", allowed.Status, allowed.Body)
	}
}