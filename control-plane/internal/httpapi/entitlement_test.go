package httpapi_test

import (
	"context"
	"crypto/elliptic"
	"crypto/sha256"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/zelodroid/control-plane/internal/auth"
)

// Existing runtime regressions now explicitly have an activated-client fixture.
// Raw insertion isolates these fixtures from issuance audit/event counts; the
// actual challenge/activation protocol has its own integration tests.
func (e *testEnvironment) seedClientActivation(t *testing.T, identity seededIdentity, uid string, activationTTL time.Duration) (string, uuid.UUID) {
	t.Helper()
	machine := newTestMachine(t)
	raw := elliptic.Marshal(machine.key.Curve, machine.key.X, machine.key.Y)
	digest := sha256.Sum256(raw)
	binding, id := uuid.New(), uuid.New()
	expires := time.Now().Add(activationTTL).UTC()
	_, err := e.pool.Exec(context.Background(), `INSERT INTO licenses
		(id, tenant_id, customer_firebase_uid, product, environment, source, expires_at,
		 approved_machine_key, machine_binding_id)
		VALUES ($1,$2,$3,'zelodroid-client','staging','control-plane',$4,$5,$6)`,
		id, identity.TenantID, uid, expires, raw, binding)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := e.issuer.SignActivation(auth.ActivationClaims{
		TenantID: identity.TenantID, LicenseID: id, BindingID: binding,
		Product: "zelodroid-client", Environment: "staging", Revision: 1,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject: fmt.Sprintf("%x", digest), IssuedAt: jwt.NewNumericDate(time.Now()),
			NotBefore: jwt.NewNumericDate(time.Now()), ExpiresAt: jwt.NewNumericDate(expires),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return certificate, id
}

func TestRuntimeRequiresCurrentCustomerActivation(t *testing.T) {
	e := setupEnvironment(t)
	owner := e.seedIdentity(t, "entitlement-owner", "admin")
	foreign := e.seedIdentity(t, "entitlement-foreign", "admin")
	headers := func(certificate string) map[string]string {
		return map[string]string{"X-ZeloDroid-Activation": certificate}
	}
	requireStatus(t, e.request(t, "GET", "/v1/devices", owner.Token, nil, nil), 200)
	for _, certificate := range []string{"", "malformed", foreign.Certificate} {
		response := e.request(t, "GET", "/v1/devices", owner.Token, nil, headers(certificate))
		requireStatus(t, response, 403)
		requireActivationCode(t, response, "activation_required")
	}
	// Same tenant is not sufficient: another customer's certificate is rejected.
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO memberships (tenant_id,user_id,role) VALUES ($1,$2,'admin')`, owner.TenantID, foreign.UserID); err != nil {
		t.Fatal(err)
	}
	scopes, _ := auth.ScopesForRole("admin")
	otherToken, _, err := e.issuer.Issue(foreign.UserID, owner.TenantID, "admin", scopes)
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, e.request(t, "GET", "/v1/auth/me", otherToken, nil, headers(owner.Certificate)), 403)
	requireStatus(t, e.request(t, "GET", "/v1/devices", otherToken, nil, headers(owner.Certificate)), 403)
	// User introspection without a desktop certificate is still available.
	requireStatus(t, e.request(t, "GET", "/v1/auth/me", otherToken, nil, nil), 200)
	requireStatus(t, e.request(t, "GET", "/v1/devices", otherToken, nil, nil), 403)
	unlicensedStream, response, err := websocket.DefaultDialer.Dial(websocketURL(e.server),
		http.Header{"Authorization": {"Bearer " + owner.Token}})
	if unlicensedStream != nil {
		_ = unlicensedStream.Close()
	}
	if response != nil {
		defer response.Body.Close()
	}
	if err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatal("stream without client activation must fail before upgrade")
	}
	createBody := map[string]string{"name": "created-before-revoke"}
	idempotency := map[string]string{"Idempotency-Key": "entitlement-replay-regression"}
	requireStatus(t, e.request(t, "POST", "/v1/devices", owner.Token, createBody, idempotency), 201)
	requireStatus(t, e.request(t, "POST", "/v1/licenses/"+owner.LicenseID.String()+"/revoke", owner.Token,
		map[string]any{"expected_revision": 1, "reason": "Verify immediate runtime license revocation"}, nil), 200)
	for _, path := range []string{"/v1/devices", "/v1/health/devices", "/v1/health/workers", "/v1/auth/me"} {
		requireStatus(t, e.request(t, "GET", path, owner.Token, nil, nil), 403)
	}
	requireStatus(t, e.request(t, "POST", "/v1/devices", owner.Token, map[string]string{"name": "denied-after-revoke"}, nil), 403)
	// A cached success must not bypass a newly revoked entitlement.
	requireStatus(t, e.request(t, "POST", "/v1/devices", owner.Token, createBody, idempotency), 403)
}

func TestAdminActivationCannotAuthorizeClientRuntime(t *testing.T) {
	e := setupEnvironment(t)
	owner := e.seedIdentity(t, "admin-certificate", "admin")
	claims, err := e.issuer.ParseActivation(owner.Certificate)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(context.Background(), `UPDATE licenses SET product='zelodroid-admin' WHERE id=$1`, owner.LicenseID); err != nil {
		t.Fatal(err)
	}
	claims.Product = "zelodroid-admin"
	adminCertificate, err := e.issuer.SignActivation(claims)
	if err != nil {
		t.Fatal(err)
	}
	result := e.request(t, "GET", "/v1/devices", owner.Token, nil,
		map[string]string{"X-ZeloDroid-Activation": adminCertificate})
	requireStatus(t, result, 403)
	requireActivationCode(t, result, "activation_required")
}

func TestRuntimeActivationInvalidationClosesStream(t *testing.T) {
	for _, mutation := range []string{
		`UPDATE licenses SET status='revoked', revoked_at=now(), revision=revision+1 WHERE id=$1`,
		`UPDATE licenses SET status='suspended', revision=revision+1 WHERE id=$1`,
		`UPDATE licenses SET expires_at=now()-interval '1 second' WHERE id=$1`,
		`UPDATE licenses SET machine_binding_id=gen_random_uuid(), revision=revision+1 WHERE id=$1`,
		`UPDATE licenses SET revision=revision+1 WHERE id=$1`,
		`UPDATE licenses SET product='zelodroid-admin' WHERE id=$1`,
	} {
		t.Run(mutation, func(t *testing.T) {
			e := setupEnvironment(t)
			owner := e.seedIdentity(t, "stream-entitlement", "admin")
			header := http.Header{"Authorization": {"Bearer " + owner.Token}, "X-Zelodroid-Activation": {owner.Certificate}}
			connection, _, err := websocket.DefaultDialer.Dial(websocketURL(e.server)+"?since=0", header)
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Close()
			if _, err := e.pool.Exec(context.Background(), mutation, owner.LicenseID); err != nil {
				t.Fatal(err)
			}
			_ = connection.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, _, err := connection.ReadMessage(); !websocket.IsCloseError(err, websocket.ClosePolicyViolation) {
				t.Fatalf("expected entitlement policy close, got %v", err)
			}
			requireStatus(t, e.request(t, "GET", "/v1/devices", owner.Token, nil, nil), 403)
		})
	}
}
