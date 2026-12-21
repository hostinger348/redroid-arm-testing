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
	"github.com/zelodroid/control-plane/internal/auth"
)

// seedAdminActivation inserts a zelodroid-admin license plus a signed activation
// for one identity, mirroring seedClientActivation for the separate admin gate.
func (e *testEnvironment) seedAdminActivation(t *testing.T, identity seededIdentity, uid string, activationTTL time.Duration) (string, uuid.UUID) {
	t.Helper()
	machine := newTestMachine(t)
	raw := elliptic.Marshal(machine.key.Curve, machine.key.X, machine.key.Y)
	digest := sha256.Sum256(raw)
	binding, id := uuid.New(), uuid.New()
	expires := time.Now().Add(activationTTL).UTC()
	_, err := e.pool.Exec(context.Background(), `INSERT INTO licenses
		(id, tenant_id, customer_firebase_uid, product, environment, source, expires_at,
		 approved_machine_key, machine_binding_id)
		VALUES ($1,$2,$3,'zelodroid-admin','staging','control-plane',$4,$5,$6)`,
		id, identity.TenantID, uid, expires, raw, binding)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := e.issuer.SignActivation(auth.ActivationClaims{
		TenantID: identity.TenantID, LicenseID: id, BindingID: binding,
		Product: "zelodroid-admin", Environment: "staging", Revision: 1,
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

// TestAdminRoutesRequireSeparateAdminEntitlement proves the admin console is
// gated on a distinct, current zelodroid-admin activation — the operator client
// activation never opens it, and non-admins stay refused.
func TestAdminRoutesRequireSeparateAdminEntitlement(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedIdentity(t, "admin-entitlement", "admin")

	// A fresh admin JWT with no admin activation in the harness maps must fail
	// closed with admin_entitlement_required.
	scopes, _ := auth.ScopesForRole("admin")
	bareToken, _, err := e.issuer.Issue(admin.UserID, admin.TenantID, "admin", scopes)
	if err != nil {
		t.Fatal(err)
	}
	missing := e.request(t, http.MethodGet, "/v1/auth/service-accounts", bareToken, nil, nil)
	requireStatus(t, missing, 403)
	requireActivationCode(t, missing, "admin_entitlement_required")

	// A client certificate placed in the admin header is still denied.
	clientInAdmin := e.request(t, http.MethodGet, "/v1/auth/service-accounts", admin.Token, nil,
		map[string]string{"X-ZeloDroid-Admin-Activation": admin.Certificate})
	requireStatus(t, clientInAdmin, 403)
	requireActivationCode(t, clientInAdmin, "admin_entitlement_required")

	// The current admin activation (auto-sent by the harness) authorizes it.
	allowed := e.request(t, http.MethodGet, "/v1/auth/service-accounts", admin.Token, nil, nil)
	requireStatus(t, allowed, 200)

	// A non-admin is still refused by role, regardless of the admin activation.
	viewer := e.seedIdentity(t, "admin-entitlement-viewer", "viewer")
	viewerResult := e.request(t, http.MethodGet, "/v1/auth/service-accounts", viewer.Token, nil,
		map[string]string{"X-ZeloDroid-Admin-Activation": e.adminActivations[admin.Token]})
	requireStatus(t, viewerResult, 403)
}
