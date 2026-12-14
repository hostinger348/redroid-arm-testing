package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/license"
)

func TestNativeStagingLicenseLifecycle(t *testing.T) {
	e := setupEnvironment(t)
	ctx := context.Background()
	admin := e.seedIdentity(t, "license-admin", "admin")
	customer := e.seedIdentity(t, "license-customer", "viewer")
	other := e.seedIdentity(t, "license-other-admin", "admin")
	if _, err := e.pool.Exec(ctx, `INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, 'viewer')`,
		admin.TenantID, customer.UserID); err != nil {
		t.Fatal(err)
	}
	url := "/v1/licenses"
	request := license.IssueInput{
		CustomerFirebaseUID: "license-customer",
		Product:             license.ProductClient,
		Environment:         "staging",
		ExpiresAt:           time.Now().Add(time.Hour).UTC(),
		Limits:              json.RawMessage(`{"maxProfiles":2,"privateWorkerLimit":0,"githubMinutes":0}`),
		Reason:              "Phase 3 integration verification",
		MachinePublicKey:    newTestMachine(t).encoded(),
	}
	requireStatus(t, e.request(t, http.MethodPost, url, customer.Token, request, nil), 403)
	requireStatus(t, e.request(t, http.MethodPost, url, other.Token, request, nil), 404)
	invalid := request
	invalid.Environment = "production"
	requireStatus(t, e.request(t, http.MethodPost, url, admin.Token, invalid, nil), 400)
	invalid = request
	invalid.Product = license.ProductAdmin
	requireStatus(t, e.request(t, http.MethodPost, url, admin.Token, invalid, nil), 400)

	issue := func(input license.IssueInput, idempotencyKey string) license.Issued {
		t.Helper()
		headers := map[string]string{"Idempotency-Key": idempotencyKey}
		result := e.request(t, http.MethodPost, url, admin.Token, input, headers)
		requireStatus(t, result, 201)
		var issued license.Issued
		if err := json.Unmarshal(result.Body, &issued); err != nil {
			t.Fatal(err)
		}
		secret, err := base64.RawURLEncoding.Strict().DecodeString(issued.Key)
		if err != nil || len(secret) != 32 || issued.License.Product != input.Product ||
			issued.License.Status != "issued" || issued.License.Revision != 1 || issued.License.TenantID != admin.TenantID {
			t.Fatal("issuance did not produce a scoped license and a 256-bit credential")
		}
		hash := sha256.Sum256([]byte(issued.Key))
		var stored []byte
		if err := e.pool.QueryRow(ctx, `SELECT key_hash FROM licenses WHERE id = $1`, issued.License.ID).Scan(&stored); err != nil || !bytes.Equal(stored, hash[:]) {
			t.Fatal("database did not store the expected key digest")
		}
		replay := e.request(t, http.MethodPost, url, admin.Token, input, headers)
		requireStatus(t, replay, 201)
		replayed := decodeBody(t, replay.Body)
		if replay.Headers.Get("Idempotent-Replayed") != "true" || replayed["key"] != nil ||
			replayed["key_redacted"] != true || replayed["license"].(map[string]any)["id"] != issued.License.ID.String() {
			t.Fatal("idempotency replay did not return the same license with its key redacted")
		}
		return issued
	}
	client := issue(request, "issue-phase3-client")
	request.Product = license.ProductAdmin
	request.Limits = json.RawMessage(`{"allowedServerCount":0,"allowedWorkerCount":1,"policyManagement":false,"backupRestore":false,"githubProvider":false}`)
	infrastructure := issue(request, "issue-phase3-infrastructure")
	if client.Key == infrastructure.Key || client.License.ID == infrastructure.License.ID {
		t.Fatal("different products shared a license or key")
	}

	path := url + "/" + client.License.ID.String()
	read := e.request(t, http.MethodGet, path, admin.Token, nil, nil)
	requireStatus(t, read, 200)
	if bytes.Contains(read.Body, []byte(client.Key)) {
		t.Fatal("license lookup returned its key")
	}
	requireStatus(t, e.request(t, http.MethodGet, path, other.Token, nil, nil), 404)
	transition := license.StatusInput{ExpectedRevision: 1, Reason: "Controlled suspension test"}
	requireStatus(t, e.request(t, http.MethodPost, path+"/suspend", admin.Token, transition, nil), 200)
	requireStatus(t, e.request(t, http.MethodPost, path+"/revoke", admin.Token, transition, nil), 409)
	transition.ExpectedRevision = 2
	requireStatus(t, e.request(t, http.MethodPost, path+"/revoke", other.Token, transition, nil), 404)
	revoked := e.request(t, http.MethodPost, path+"/revoke", admin.Token, transition, nil)
	requireStatus(t, revoked, 200)
	var result struct {
		License license.License `json:"license"`
	}
	if err := json.Unmarshal(revoked.Body, &result); err != nil || result.License.Status != "revoked" ||
		result.License.Revision != 3 || result.License.RevokedAt == nil {
		t.Fatal("revocation did not persist revision, terminal status and revocation timestamp")
	}
	transition.ExpectedRevision = 3
	requireStatus(t, e.request(t, http.MethodPost, path+"/suspend", admin.Token, transition, nil), 409)
	var auditCount int
	err := e.pool.QueryRow(ctx, `
		SELECT count(*) FROM audit_entries
		WHERE tenant_id = $1 AND actor_id = $2 AND target_type = 'license'
		  AND action IN ('license.issued', 'license.suspended', 'license.revoked')`,
		admin.TenantID, admin.UserID.String()).Scan(&auditCount)
	if err != nil || auditCount != 4 {
		t.Fatalf("license audit records = %d, err = %v", auditCount, err)
	}
}

func TestLegacyStagingLicenseCannotBeMutatedByControlPlane(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedIdentity(t, "legacy-license-admin", "admin")
	id := uuid.New()
	if _, err := e.pool.Exec(context.Background(), `
		INSERT INTO licenses (id, tenant_id, customer_firebase_uid, product, environment, expires_at)
		VALUES ($1, $2, 'existing-customer', 'zelodroid-client', 'staging', now() + interval '1 day')`,
		id, admin.TenantID); err != nil {
		t.Fatal(err)
	}
	path := "/v1/licenses/" + id.String()
	requireStatus(t, e.request(t, http.MethodGet, path, admin.Token, nil, nil), 200)
	response := e.request(t, http.MethodPost, path+"/revoke", admin.Token,
		license.StatusInput{ExpectedRevision: 1, Reason: "Do not mutate legacy license"}, nil)
	requireStatus(t, response, 409)
	if decodeBody(t, response.Body)["error"].(map[string]any)["code"] != "external_issuer" {
		t.Fatal("legacy license lost its original management boundary")
	}
}
