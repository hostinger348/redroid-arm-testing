package httpapi_test

import (
	"context"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/auth"
)

// seedFeatureAdmin seeds an admin whose admin activation enables the
// policyManagement and githubProvider feature flags, so feature-gated admin
// routes can be exercised past the feature gate.
func (e *testEnvironment) seedFeatureAdmin(t *testing.T, uid string) seededIdentity {
	t.Helper()
	identity := e.seedIdentity(t, uid, "admin")
	machine := newTestMachine(t)
	raw := elliptic.Marshal(machine.key.Curve, machine.key.X, machine.key.Y)
	digest := sha256.Sum256(raw)
	binding, licenseID := uuid.New(), uuid.New()
	expires := time.Now().Add(time.Hour).UTC()
	_, err := e.pool.Exec(context.Background(), `INSERT INTO licenses
		(id, tenant_id, customer_firebase_uid, product, environment, source, expires_at,
		 approved_machine_key, machine_binding_id)
		VALUES ($1,$2,$3,'zelodroid-admin','staging','control-plane',$4,$5,$6)`,
		licenseID, identity.TenantID, uid, expires, raw, binding)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := e.issuer.SignActivation(auth.ActivationClaims{
		TenantID: identity.TenantID, LicenseID: licenseID, BindingID: binding,
		Product: "zelodroid-admin", Environment: "staging", Revision: 1,
		Limits: json.RawMessage(`{"policyManagement":true,"githubProvider":true}`),
		RegisteredClaims: jwt.RegisteredClaims{
			Subject: fmt.Sprintf("%x", digest), IssuedAt: jwt.NewNumericDate(time.Now()),
			NotBefore: jwt.NewNumericDate(time.Now()), ExpiresAt: jwt.NewNumericDate(expires),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.adminActivations[identity.Token] = certificate
	return identity
}

// seedTenantMember adds a user to an existing tenant, unlike seedIdentity
// which always creates a fresh tenant.
func (e *testEnvironment) seedTenantMember(t *testing.T, tenantID uuid.UUID, uid, role string) seededIdentity {
	t.Helper()
	ctx := context.Background()
	var userID uuid.UUID
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO users (firebase_uid, email, display_name)
		VALUES ($1, $2, $3) RETURNING id`, uid, uid+"@example.test", "Test "+uid).Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := e.pool.Exec(ctx, `
		INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, $3)`,
		tenantID, userID, role); err != nil {
		t.Fatalf("seed membership: %v", err)
	}
	scopes, ok := auth.ScopesForRole(role)
	if !ok {
		t.Fatalf("unknown role %q", role)
	}
	token, _, err := e.issuer.Issue(userID, tenantID, role, scopes)
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}
	identity := seededIdentity{TenantID: tenantID, UserID: userID, Role: role, Token: token}
	identity.Certificate, identity.LicenseID = e.seedClientActivation(t, identity, uid, time.Hour)
	e.activations[token] = identity.Certificate
	return identity
}

// TestRBACRouteMatrix exercises every authenticated route class against the
// three human roles. Authorization must reject before handler logic: a denied
// request is 401/403; an authorized request may still fail validation or
// lookup (400/404/409/503), which proves the role gate passed.
func TestRBACRouteMatrix(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedFeatureAdmin(t, "rbac-admin")
	tester := e.seedIdentity(t, "rbac-tester", "tester")
	viewer := e.seedIdentity(t, "rbac-viewer", "viewer")

	id := uuid.NewString()
	routes := []struct {
		method string
		path   string
		class  string
	}{
		// Admin-only: human admin plus separate admin entitlement.
		{http.MethodGet, "/v1/auth/service-accounts", "admin"},
		{http.MethodPost, "/v1/auth/service-accounts", "admin"},
		{http.MethodPost, "/v1/auth/service-accounts/" + id + "/rotate", "admin"},
		{http.MethodDelete, "/v1/auth/service-accounts/" + id, "admin"},
		{http.MethodGet, "/v1/auth/mfa/status", "admin"},
		{http.MethodPost, "/v1/auth/mfa/totp/setup", "admin"},
		{http.MethodGet, "/v1/workers/enrollments", "admin"},
		{http.MethodPost, "/v1/workers/enrollments", "admin"},
		{http.MethodGet, "/v1/operations/status", "admin"},
		{http.MethodPost, "/v1/operations/incidents/" + id + "/triage", "admin"},
		{http.MethodGet, "/v1/policies", "admin"},
		{http.MethodPost, "/v1/policies", "admin"},
		{http.MethodPost, "/v1/policies/" + id + "/transition", "admin"},
		{http.MethodGet, "/v1/providers/github", "admin"},
		{http.MethodPost, "/v1/providers/github", "admin"},
		{http.MethodPost, "/v1/licenses", "admin"},
		{http.MethodGet, "/v1/licenses/" + id, "admin"},
		{http.MethodPost, "/v1/licenses/" + id + "/suspend", "admin"},
		{http.MethodPost, "/v1/licenses/" + id + "/revoke", "admin"},

		// Write: device:write or session:run.
		{http.MethodPost, "/v1/devices", "write"},
		{http.MethodPost, "/v1/devices/" + id + "/start", "write"},
		{http.MethodPost, "/v1/devices/" + id + "/stop", "write"},
		{http.MethodPost, "/v1/devices/" + id + "/restart", "write"},
		{http.MethodDelete, "/v1/devices/" + id, "write"},
		{http.MethodPost, "/v1/devices/" + id + "/input", "write"},
		{http.MethodPost, "/v1/devices/" + id + "/apps/install", "write"},
		{http.MethodDelete, "/v1/devices/" + id + "/apps/someapp", "write"},
		{http.MethodPost, "/v1/devices/" + id + "/account", "write"},
		{http.MethodDelete, "/v1/devices/" + id + "/account", "write"},
		{http.MethodPost, "/v1/devices/" + id + "/backups", "write"},
		{http.MethodPost, "/v1/devices/" + id + "/snapshots", "write"},
		{http.MethodPost, "/v1/devices/" + id + "/snapshots/" + id + "/restore", "write"},
		{http.MethodDelete, "/v1/devices/" + id + "/snapshots/" + id, "write"},
		{http.MethodPost, "/v1/apps/custom", "write"},
		{http.MethodPost, "/v1/apps/custom/preview", "write"},
		{http.MethodDelete, "/v1/apps/custom/" + id, "write"},
		{http.MethodPost, "/v1/tests/run", "write"},
		{http.MethodPost, "/v1/fleets/run", "write"},
		{http.MethodPost, "/v1/sessions", "write"},
		{http.MethodDelete, "/v1/sessions/" + id, "write"},
		{http.MethodDelete, "/v1/tests/runs/" + id, "write"},
		{http.MethodPost, "/v1/provider-sessions", "write"},
		{http.MethodPost, "/v1/provider-sessions/" + id + "/stop", "write"},

		// Read: device:read, session:read or artifact:read.
		{http.MethodGet, "/v1/devices", "read"},
		{http.MethodGet, "/v1/devices/" + id, "read"},
		{http.MethodGet, "/v1/devices/" + id + "/state", "read"},
		{http.MethodGet, "/v1/devices/" + id + "/observability", "read"},
		{http.MethodGet, "/v1/devices/" + id + "/logs", "read"},
		{http.MethodGet, "/v1/devices/" + id + "/apps", "read"},
		{http.MethodGet, "/v1/devices/" + id + "/account", "read"},
		{http.MethodGet, "/v1/devices/" + id + "/backups", "read"},
		{http.MethodGet, "/v1/devices/" + id + "/snapshots", "read"},
		{http.MethodGet, "/v1/apps", "read"},
		{http.MethodGet, "/v1/apps/custom", "read"},
		{http.MethodGet, "/v1/accounts", "read"},
		{http.MethodGet, "/v1/sessions", "read"},
		{http.MethodGet, "/v1/tests/runs/" + id, "read"},
		{http.MethodGet, "/v1/fleets/selectors", "read"},
		{http.MethodGet, "/v1/runs/" + id + "/artifacts", "read"},
		{http.MethodGet, "/v1/provider-sessions", "read"},
		{http.MethodGet, "/v1/health/workers", "read"},
		{http.MethodGet, "/v1/health/devices", "read"},
	}

	identities := []struct {
		name  string
		token string
	}{
		{"admin", admin.Token},
		{"tester", tester.Token},
		{"viewer", viewer.Token},
	}

	for _, route := range routes {
		for _, identity := range identities {
			t.Run(route.method+" "+route.path+" as "+identity.name, func(t *testing.T) {
				var body any
				if route.method == http.MethodPost {
					body = map[string]any{}
				}
				result := e.request(t, route.method, route.path, identity.token, body, nil)
				denied := result.Status == http.StatusUnauthorized || result.Status == http.StatusForbidden
				wantDenied := false
				switch route.class {
				case "admin":
					wantDenied = identity.name != "admin"
				case "write":
					wantDenied = identity.name == "viewer"
				}
				if denied != wantDenied {
					t.Fatalf("%s %s as %s: status %d, want denied=%v (body %s)",
						route.method, route.path, identity.name, result.Status, wantDenied, result.Body)
				}
			})
		}
	}
}

// TestRBACUnauthenticatedDenied proves protected routes reject missing tokens.
func TestRBACUnauthenticatedDenied(t *testing.T) {
	e := setupEnvironment(t)
	for _, path := range []string{"/v1/devices", "/v1/auth/me", "/v1/auth/service-accounts", "/v1/sessions"} {
		result := e.request(t, http.MethodGet, path, "", nil, nil)
		requireStatus(t, result, http.StatusUnauthorized)
	}
	result := e.request(t, http.MethodPost, "/v1/devices", "", map[string]any{"name": "x"}, nil)
	requireStatus(t, result, http.StatusUnauthorized)
}

// TestRBACTenantIsolation proves one tenant's principals cannot see or mutate
// another tenant's device, even with a valid role and entitlement.
func TestRBACTenantIsolation(t *testing.T) {
	e := setupEnvironment(t)
	adminA := e.seedIdentity(t, "rbac-iso-admin-a", "admin")
	viewerA := e.seedTenantMember(t, adminA.TenantID, "rbac-iso-viewer-a", "viewer")
	viewerB := e.seedIdentity(t, "rbac-iso-viewer-b", "viewer")
	testerB := e.seedIdentity(t, "rbac-iso-tester-b", "tester")

	created := e.request(t, http.MethodPost, "/v1/devices", adminA.Token, map[string]any{"name": "iso-device"}, nil)
	requireStatus(t, created, http.StatusCreated)
	deviceID := decodeBody(t, created.Body)["device"].(map[string]any)["id"].(string)

	own := e.request(t, http.MethodGet, "/v1/devices/"+deviceID, viewerA.Token, nil, nil)
	requireStatus(t, own, http.StatusOK)

	for _, identity := range []struct {
		name       string
		token      string
		writeStatus int
	}{
		// viewer lacks device:write, so the scope gate rejects before lookup.
		{"viewerB", viewerB.Token, http.StatusForbidden},
		// tester has the scope; cross-tenant lookup must still 404.
		{"testerB", testerB.Token, http.StatusNotFound},
	} {
		get := e.request(t, http.MethodGet, "/v1/devices/"+deviceID, identity.token, nil, nil)
		requireStatus(t, get, http.StatusNotFound)
		stop := e.request(t, http.MethodPost, "/v1/devices/"+deviceID+"/stop", identity.token, nil, nil)
		requireStatus(t, stop, identity.writeStatus)
		destroy := e.request(t, http.MethodDelete, "/v1/devices/"+deviceID, identity.token, nil, nil)
		requireStatus(t, destroy, identity.writeStatus)
	}
}

// TestRBACServiceAccountScopes proves API keys are bounded by their declared
// scopes, never inherit human admin rights, and need no client activation.
func TestRBACServiceAccountScopes(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedIdentity(t, "rbac-sa-admin", "admin")

	readOnly := e.request(t, http.MethodPost, "/v1/auth/service-accounts", admin.Token,
		map[string]any{"name": "read-only", "scopes": []string{"device:read"}}, nil)
	requireStatus(t, readOnly, http.StatusCreated)
	readKey := decodeBody(t, readOnly.Body)["key"].(string)

	list := e.request(t, http.MethodGet, "/v1/devices", readKey, nil, nil)
	requireStatus(t, list, http.StatusOK)
	write := e.request(t, http.MethodPost, "/v1/devices", readKey, map[string]any{"name": "x"}, nil)
	requireStatus(t, write, http.StatusForbidden)
	adminRoute := e.request(t, http.MethodGet, "/v1/auth/service-accounts", readKey, nil, nil)
	requireStatus(t, adminRoute, http.StatusForbidden)
	licenseRoute := e.request(t, http.MethodPost, "/v1/licenses", readKey, map[string]any{}, nil)
	requireStatus(t, licenseRoute, http.StatusForbidden)
	sessions := e.request(t, http.MethodGet, "/v1/sessions", readKey, nil, nil)
	requireStatus(t, sessions, http.StatusForbidden)

	runner := e.request(t, http.MethodPost, "/v1/auth/service-accounts", admin.Token,
		map[string]any{"name": "runner", "scopes": []string{"session:read", "session:run"}}, nil)
	requireStatus(t, runner, http.StatusCreated)
	runKey := decodeBody(t, runner.Body)["key"].(string)

	run := e.request(t, http.MethodPost, "/v1/tests/run", runKey, map[string]any{}, nil)
	if run.Status == http.StatusUnauthorized || run.Status == http.StatusForbidden {
		t.Fatalf("session:run key rejected on tests/run: %d %s", run.Status, run.Body)
	}
	devices := e.request(t, http.MethodGet, "/v1/devices", runKey, nil, nil)
	requireStatus(t, devices, http.StatusForbidden)
}