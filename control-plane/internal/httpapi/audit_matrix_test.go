package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zelodroid/control-plane/internal/license"
)

// TestAuditActionCoverage proves every principal administrative action class
// produces an append-only audit row attributed to the acting tenant/user.
func TestAuditActionCoverage(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedFeatureAdmin(t, "audit-admin")
	ctx := context.Background()

	login := e.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "",
		map[string]any{"id_token": e.firebaseToken(t, "audit-admin")}, nil)
	requireStatus(t, login, http.StatusOK)

	device := e.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "audit-device"}, nil)
	requireStatus(t, device, http.StatusCreated)
	deviceID := decodeBody(t, device.Body)["device"].(map[string]any)["id"].(string)
	requireStatus(t, e.request(t, http.MethodDelete, "/v1/devices/"+deviceID, admin.Token, nil, nil), http.StatusOK)

	machine := newTestMachine(t)
	issued := e.request(t, http.MethodPost, "/v1/licenses", admin.Token, license.IssueInput{
		CustomerFirebaseUID: "audit-admin", Product: license.ProductAdmin, Environment: "staging",
		ExpiresAt: time.Now().Add(time.Hour).UTC(), Reason: "Audit coverage verification license",
		Limits:           json.RawMessage(`{"allowedServerCount":0,"allowedWorkerCount":0,"policyManagement":true,"backupRestore":false,"githubProvider":false}`),
		MachinePublicKey: machine.encoded(),
	}, nil)
	requireStatus(t, issued, http.StatusCreated)
	licenseID := decodeBody(t, issued.Body)["license"].(map[string]any)["id"].(string)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/licenses/"+licenseID+"/suspend", admin.Token,
		map[string]any{"expected_revision": 1, "reason": "Audit coverage suspension"}, nil), http.StatusOK)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/licenses/"+licenseID+"/revoke", admin.Token,
		map[string]any{"expected_revision": 2, "reason": "Audit coverage revocation"}, nil), http.StatusOK)

	sa := e.request(t, http.MethodPost, "/v1/auth/service-accounts", admin.Token,
		map[string]any{"name": "audit-sa", "scopes": []string{"device:read"}}, nil)
	requireStatus(t, sa, http.StatusCreated)
	saID := decodeBody(t, sa.Body)["service_account"].(map[string]any)["id"].(string)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/auth/service-accounts/"+saID+"/rotate", admin.Token, nil, nil), http.StatusOK)
	requireStatus(t, e.request(t, http.MethodDelete, "/v1/auth/service-accounts/"+saID, admin.Token, nil, nil), http.StatusOK)

	doc := map[string]any{
		"target_platform": "redroid-arm", "image_digest": "redroid/redroid@sha256:" + strings.Repeat("ab", 32),
		"android_version": 14, "browser_version": "",
		"environment_config": map[string]any{"gpu_mode": "guest"},
		"network_policy":     map[string]any{"dns_ip": "192.0.2.53"},
		"retention_policy":   map[string]any{"max_days": 7},
		"evidence_policy":    map[string]any{"allowed_modes": []string{"logs-only"}},
		"effective_from":     time.Now().Add(-time.Minute),
	}
	policy := e.request(t, http.MethodPost, "/v1/policies", admin.Token, doc, nil)
	requireStatus(t, policy, http.StatusCreated)
	policyID := decodeBody(t, policy.Body)["id"].(string)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/policies/"+policyID+"/transition", admin.Token,
		map[string]any{"action": "review"}, nil), http.StatusOK)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/policies/"+policyID+"/transition", admin.Token,
		map[string]any{"action": "sign"}, nil), http.StatusOK)

	for _, action := range []string{
		"auth.login", "device.created", "device.destroyed",
		"license.issued", "license.suspended", "license.revoked",
		"service_account.created", "service_account.key_rotated", "service_account.revoked",
		"policy.created", "policy.review", "policy.sign",
	} {
		var count int
		if err := e.pool.QueryRow(ctx, `
			SELECT count(*) FROM audit_entries
			WHERE tenant_id = $1 AND action = $2 AND actor_type = 'user' AND actor_id = $3`,
			admin.TenantID, action, admin.UserID).Scan(&count); err != nil {
			t.Fatalf("audit query %s: %v", action, err)
		}
		if count == 0 {
			t.Fatalf("missing audit row for %s", action)
		}
	}
}

// TestAuditAppendOnly proves the database rejects every mutation path on both
// audit trails, independent of application code.
func TestAuditAppendOnly(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedFeatureAdmin(t, "audit-immutable")

	created := e.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "immutable"}, nil)
	requireStatus(t, created, http.StatusCreated)

	policy := e.request(t, http.MethodPost, "/v1/policies", admin.Token, map[string]any{
		"target_platform": "redroid-arm", "image_digest": "redroid/redroid@sha256:" + strings.Repeat("cd", 32),
		"android_version": 14, "browser_version": "",
		"environment_config": map[string]any{"gpu_mode": "guest"},
		"network_policy":     map[string]any{"dns_ip": "192.0.2.53"},
		"retention_policy":   map[string]any{"max_days": 7},
		"evidence_policy":    map[string]any{"allowed_modes": []string{"logs-only"}},
		"effective_from":     time.Now().Add(-time.Minute),
	}, nil)
	requireStatus(t, policy, http.StatusCreated)

	ctx := context.Background()
	for _, statement := range []string{
		`UPDATE audit_entries SET action = 'tampered'`,
		`DELETE FROM audit_entries`,
		`TRUNCATE audit_entries`,
		`UPDATE environment_policy_history SET action = 'tampered'`,
		`DELETE FROM environment_policy_history`,
		`TRUNCATE environment_policy_history`,
	} {
		if _, err := e.pool.Exec(ctx, statement); err == nil {
			t.Fatalf("append-only violation accepted: %s", statement)
		}
	}
}