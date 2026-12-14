package httpapi_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/license"
)

func TestLegacyImportDryRunAndRevisionRules(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedIdentity(t, "legacy-snapshot-owner", "admin")
	other := e.seedIdentity(t, "legacy-other-tenant", "admin")
	ctx := context.Background()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keyID := sha256.Sum256([]byte(base64.RawURLEncoding.EncodeToString(public)))
	id := uuid.New()
	createdAt := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	repo := license.NewRepository(e.pool)
	opts := license.LegacyImport{TenantID: admin.TenantID, ProjectID: "demo-zelodroid", Environment: "staging", PublicKey: public}
	grant := func(id uuid.UUID, status string, revision int) string {
		t.Helper()
		token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
			"iss": "zelodroid-local-issuer", "aud": "zelodroid-provisioning-grant", "kind": "provisioning-grant",
			"version": 1, "activation": "not-activated", "machineBinding": nil,
			"projectId": "demo-zelodroid", "environment": "staging", "licenseId": id, "commandId": uuid.New(),
			"customerUid": "legacy-snapshot-owner", "product": "zelodroid-client", "status": status, "revision": revision,
			"createdAt": createdAt, "nbf": createdAt.Unix(), "iat": createdAt.Add(time.Duration(revision) * time.Second).Unix(),
			"exp":    createdAt.Add(time.Hour).Unix(),
			"limits": map[string]int{"maxProfiles": 1, "privateWorkerLimit": 0, "githubMinutes": 0},
		})
		token.Header["typ"], token.Header["kid"] = "ZD-GRANT+JWT", fmt.Sprintf("%x", keyID[:12])
		signed, err := token.SignedString(private)
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	issued, revoked := grant(id, "issued", 1), grant(id, "revoked", 2)
	importGrants := func(options license.LegacyImport, raw string) (license.LegacyImportResult, error) {
		return repo.ImportLegacy(ctx, options, strings.NewReader(raw+"\n"))
	}
	dry, err := importGrants(opts, issued)
	if err != nil || dry.Applied || dry.Written != 1 {
		t.Fatalf("dry run = %+v, %v", dry, err)
	}
	if _, err := repo.Get(ctx, admin.TenantID, id); err != license.ErrNotFound {
		t.Fatalf("dry run persisted a license: %v", err)
	}
	opts.Apply = true
	wrongTenant := opts
	wrongTenant.TenantID = other.TenantID
	if _, err := importGrants(wrongTenant, issued); err == nil {
		t.Fatal("cross-tenant import accepted a customer without membership")
	}
	otherID := uuid.New()
	if _, err := importGrants(opts, grant(otherID, "issued", 1)+"\n"+issued+"x"); err == nil {
		t.Fatal("invalid signature did not fail the batch")
	}
	if _, err := repo.Get(ctx, admin.TenantID, otherID); err != license.ErrNotFound {
		t.Fatal("failed batch persisted a partial import")
	}
	for _, token := range []string{issued, revoked} {
		if result, err := importGrants(opts, token); err != nil || !result.Applied || result.Written != 1 {
			t.Fatalf("apply = %+v, %v", result, err)
		}
	}
	if result, err := importGrants(opts, revoked); err != nil || result.Unchanged != 1 || result.Written != 0 {
		t.Fatalf("repeat = %+v, %v", result, err)
	}
	if _, err := importGrants(opts, issued); err == nil {
		t.Fatal("stale issued token replaced the revocation")
	}
	if _, err := importGrants(opts, grant(id, "issued", 3)); err == nil {
		t.Fatal("later signed issuance resurrected the revocation")
	}
	item, err := repo.Get(ctx, admin.TenantID, id)
	if err != nil || item.Status != "revoked" || item.Revision != 2 || item.Source != "local-issuer" || item.RevokedAt == nil || item.MachineID != "" {
		t.Fatalf("bad historical snapshot: %+v, %v", item, err)
	}
	var count int
	err = e.pool.QueryRow(ctx, `SELECT count(*) FROM audit_entries WHERE action='license.legacy_imported' AND target_id=$1`,
		id.String()).Scan(&count)
	if err != nil || count != 2 {
		t.Fatalf("legacy import audits = %d, %v", count, err)
	}
}
