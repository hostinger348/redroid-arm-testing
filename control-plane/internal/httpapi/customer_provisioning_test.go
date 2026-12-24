package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/zelodroid/control-plane/internal/license"
)

// The owner provisions an approved portal customer from the web console and
// then issues their license: issuance answers 404 customer_not_found before
// provisioning and succeeds afterwards.
func TestOwnerProvisionCustomerThenIssueLicense(t *testing.T) {
	e := setupEnvironment(t)
	owner := e.seedIdentity(t, "machine-owner", "admin")
	ctx := context.Background()
	const customerUID = "portal-customer-uid"
	issue := func() httpResult {
		t.Helper()
		return e.request(t, http.MethodPost, "/v1/licenses", owner.Token, license.IssueInput{
			CustomerFirebaseUID: customerUID, Product: license.ProductClient, Environment: "staging",
			ExpiresAt: time.Now().Add(24 * time.Hour).UTC(), Reason: "Provisioned customer license verification",
			Limits:           json.RawMessage(`{"maxProfiles":1,"privateWorkerLimit":0,"githubMinutes":0}`),
			MachinePublicKey: newTestMachine(t).encoded(),
		}, nil)
	}
	before := issue()
	requireStatus(t, before, 404)
	requireActivationCode(t, before, "customer_not_found")

	provisioned := e.request(t, http.MethodPost, "/v1/customers", owner.Token, map[string]string{"firebase_uid": customerUID}, nil)
	requireStatus(t, provisioned, 201)
	var result struct {
		Customer license.Customer `json:"customer"`
	}
	if err := json.Unmarshal(provisioned.Body, &result); err != nil || result.Customer.FirebaseUID != customerUID ||
		result.Customer.Role != "tester" || result.Customer.Status != "active" {
		t.Fatalf("unexpected provision response: %s", provisioned.Body)
	}
	requireStatus(t, issue(), 201)

	// Re-provisioning is idempotent and an existing admin membership keeps its role.
	requireStatus(t, e.request(t, http.MethodPost, "/v1/customers", owner.Token, map[string]string{"firebase_uid": customerUID}, nil), 201)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/customers", owner.Token, map[string]string{"firebase_uid": "machine-owner"}, nil), 201)
	var role string
	if err := e.pool.QueryRow(ctx, `
		SELECT m.role FROM memberships m JOIN users u ON u.id = m.user_id
		WHERE m.tenant_id = $1 AND u.firebase_uid = 'machine-owner'`, owner.TenantID).Scan(&role); err != nil || role != "admin" {
		t.Fatalf("owner membership role = %q, err = %v; provisioning must not change roles", role, err)
	}

	requireStatus(t, e.request(t, http.MethodPost, "/v1/customers", owner.Token, map[string]string{"firebase_uid": ""}, nil), 400)

	tester := e.seedIdentity(t, "provision-tester", "tester")
	requireStatus(t, e.request(t, http.MethodPost, "/v1/customers", tester.Token, map[string]string{"firebase_uid": "someone"}, nil), 403)

	var audited int
	if err := e.pool.QueryRow(ctx, `
		SELECT count(*) FROM audit_entries
		WHERE tenant_id = $1 AND action = 'customer.provisioned' AND target_id = $2
		  AND actor_type = 'user' AND actor_id = $3`, owner.TenantID, customerUID, owner.UserID).Scan(&audited); err != nil || audited != 2 {
		t.Fatalf("provision audit count = %d, err = %v", audited, err)
	}
}
