package httpapi_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/zelodroid/control-plane/internal/auth"
)

func TestOperatorBridgeRotationAndFamilyLogout(t *testing.T) {
	e := setupEnvironment(t)
	operator := e.seedIdentity(t, "desktop-operator-session", "viewer")
	activation := map[string]string{"X-ZeloDroid-Activation": operator.Certificate}
	readSession := func(result httpResult) auth.Session {
		t.Helper()
		requireStatus(t, result, http.StatusOK)
		var session auth.Session
		if err := json.Unmarshal(result.Body, &session); err != nil || session.AccessToken == "" || session.RefreshToken == "" {
			t.Fatal("missing session credentials")
		}
		return session
	}
	first := readSession(e.request(t, "POST", "/v1/auth/firebase/exchange", "", map[string]string{
		"id_token": e.firebaseToken(t, "desktop-operator-session"), "tenant_id": operator.TenantID.String(),
	}, activation))
	requireStatus(t, e.request(t, "GET", "/v1/auth/me", first.AccessToken, nil, activation), 200)
	second := readSession(e.request(t, "POST", "/v1/auth/refresh", "", map[string]string{"refresh_token": first.RefreshToken}, activation))
	if second.AccessToken == first.AccessToken || second.RefreshToken == first.RefreshToken {
		t.Fatal("rotation must replace both credentials")
	}
	// Retiring the old access token must not accidentally revoke the live family.
	requireStatus(t, e.request(t, "POST", "/v1/auth/logout", first.AccessToken, nil, nil), 204)
	requireStatus(t, e.request(t, "GET", "/v1/auth/me", first.AccessToken, nil, activation), 401)
	requireStatus(t, e.request(t, "GET", "/v1/auth/me", second.AccessToken, nil, activation), 200)
	third := readSession(e.request(t, "POST", "/v1/auth/refresh", "", map[string]string{"refresh_token": second.RefreshToken}, activation))
	requireStatus(t, e.request(t, "POST", "/v1/auth/logout", third.AccessToken,
		map[string]string{"refresh_token": third.RefreshToken}, nil), 204)
	requireStatus(t, e.request(t, "GET", "/v1/auth/me", third.AccessToken, nil, activation), 401)
	requireStatus(t, e.request(t, "POST", "/v1/auth/refresh", "",
		map[string]string{"refresh_token": third.RefreshToken}, activation), 401)
}
