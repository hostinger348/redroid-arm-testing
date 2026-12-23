package httpapi_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/audit"
	"github.com/zelodroid/control-plane/internal/license"
)

// The configured license owner may move an admin activation between machines
// (browser profiles) at activation time; client licenses stay strictly bound.
func TestOwnerAdminActivationRebindsAcrossMachines(t *testing.T) {
	e := setupEnvironment(t)
	ctx := context.Background()
	e.seedIdentity(t, "rebind-owner", "admin")
	repo := license.NewRepository(e.pool)
	repo.OwnerUID = "rebind-owner"

	issue := func(product, uid string) license.Issued {
		t.Helper()
		var tenantID uuid.UUID
		if err := e.pool.QueryRow(ctx, `
			SELECT m.tenant_id FROM memberships m JOIN users u ON u.id = m.user_id
			WHERE u.firebase_uid = $1 LIMIT 1`, uid).Scan(&tenantID); err != nil {
			t.Fatal(err)
		}
		limits := `{"maxProfiles":1,"privateWorkerLimit":0,"githubMinutes":0}`
		if product == license.ProductAdmin {
			limits = `{"allowedServerCount":1,"allowedWorkerCount":1,"policyManagement":true,"backupRestore":true,"githubProvider":false}`
		}
		issued, err := repo.Issue(ctx, tenantID, license.IssueInput{
			CustomerFirebaseUID: uid, Product: product, Environment: "staging",
			ExpiresAt: time.Now().Add(time.Hour).UTC(), Reason: "Owner admin rebind regression",
			Limits: json.RawMessage(limits), MachinePublicKey: newTestMachine(t).encoded(),
		}, audit.Entry{ActorType: "system", ActorID: "test", RequestID: "rebind-test"})
		if err != nil {
			t.Fatal(err)
		}
		return issued
	}
	activate := func(issued license.Issued, product string, m testMachine) error {
		t.Helper()
		challenge, err := repo.Challenge(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = repo.Activate(ctx, e.issuer, license.ActivateInput{
			Key: issued.Key, Product: product, MachineProof: m.proof(t, challenge.ID, "activate:"+product, issued.Key),
		}, audit.Entry{ActorType: "user", ActorID: "rebind-owner", RequestID: "rebind-test"})
		return err
	}

	admin := issue(license.ProductAdmin, "rebind-owner")
	first, second := newTestMachine(t), newTestMachine(t)
	if err := activate(admin, license.ProductAdmin, first); err != nil {
		t.Fatalf("first admin activation: %v", err)
	}
	if err := activate(admin, license.ProductAdmin, second); err != nil {
		t.Fatalf("owner admin activation must rebind to a new machine: %v", err)
	}
	var rebound bool
	if err := e.pool.QueryRow(ctx, `SELECT machine_transferred FROM licenses WHERE id = $1`, admin.License.ID).Scan(&rebound); err != nil || !rebound {
		t.Fatalf("rebind not recorded: %v %v", rebound, err)
	}
	var actions int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM audit_entries WHERE action = 'license.admin_rebind' AND target_id = $1`, admin.License.ID.String()).Scan(&actions); err != nil || actions != 2 {
		t.Fatalf("rebind audit missing: %v %v", actions, err)
	}

	// A non-owner customer's admin license and any client license stay bound.
	e.seedIdentity(t, "rebind-other", "admin")
	otherAdmin := issue(license.ProductAdmin, "rebind-other")
	if err := activate(otherAdmin, license.ProductAdmin, newTestMachine(t)); err == nil {
		t.Fatal("non-owner admin activation must not rebind")
	}
	client := issue(license.ProductClient, "rebind-owner")
	if err := activate(client, license.ProductClient, newTestMachine(t)); err == nil {
		t.Fatal("owner client license must stay machine-bound")
	}
}