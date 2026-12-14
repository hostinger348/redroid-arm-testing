package httpapi_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/config"
	"github.com/zelodroid/control-plane/internal/httpapi"
	"github.com/zelodroid/control-plane/internal/license"
)

type testMachine struct{ key *ecdsa.PrivateKey }

func newTestMachine(t *testing.T) testMachine {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return testMachine{key: key}
}

func (m testMachine) encoded() string {
	return base64.RawURLEncoding.EncodeToString(elliptic.Marshal(m.key.Curve, m.key.X, m.key.Y))
}

func (m testMachine) proof(t *testing.T, challenge uuid.UUID, purpose, credential string) license.MachineProof {
	t.Helper()
	credentialDigest := sha256.Sum256([]byte(credential))
	message := fmt.Sprintf("zelodroid-machine-v1\n%s\n%s\n%x", purpose, challenge, credentialDigest)
	digest := sha256.Sum256([]byte(message))
	signature, err := ecdsa.SignASN1(rand.Reader, m.key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return license.MachineProof{ChallengeID: challenge, MachinePublicKey: m.encoded(), Signature: base64.RawURLEncoding.EncodeToString(signature)}
}

func TestMachineActivationAndOwnerReplacement(t *testing.T) {
	e := setupEnvironment(t)
	owner := e.seedIdentity(t, "machine-owner", "admin")
	dashboard := e.request(t, http.MethodGet, "/owner/licenses/machines", "", nil, nil)
	requireStatus(t, dashboard, 200)
	if dashboard.Headers.Get("Content-Security-Policy") == "" {
		t.Fatal("dashboard is missing its content security policy")
	}
	requireStatus(t, e.request(t, http.MethodGet, "/owner/licenses/machines.js", "", nil, nil), 200)
	admin := e.seedIdentity(t, "other-machine-admin", "admin")
	if _, err := e.pool.Exec(context.Background(), `INSERT INTO memberships (tenant_id,user_id,role) VALUES ($1,$2,'admin')`,
		owner.TenantID, admin.UserID); err != nil {
		t.Fatal(err)
	}
	scopes := []string{"device:read"}
	adminToken, _, err := e.issuer.Issue(admin.UserID, owner.TenantID, "admin", scopes)
	if err != nil {
		t.Fatal(err)
	}
	original, replacement, unapproved := newTestMachine(t), newTestMachine(t), newTestMachine(t)
	const product = license.ProductClient
	input := license.IssueInput{
		CustomerFirebaseUID: "machine-owner", Product: product, Environment: "staging",
		ExpiresAt: time.Now().Add(time.Hour).UTC(), Reason: "Machine activation integration verification",
		Limits: json.RawMessage(`{"maxProfiles":1,"privateWorkerLimit":0,"githubMinutes":0}`),
	}
	requireStatus(t, e.request(t, http.MethodPost, "/v1/licenses", owner.Token, input, nil), 400)
	input.MachinePublicKey = original.encoded()
	issued := e.request(t, http.MethodPost, "/v1/licenses", owner.Token, input, nil)
	requireStatus(t, issued, 201)
	var entitlement license.Issued
	if err := json.Unmarshal(issued.Body, &entitlement); err != nil {
		t.Fatal(err)
	}
	challenge := func() uuid.UUID {
		t.Helper()
		response := e.request(t, http.MethodPost, "/v1/activation/challenge", "", nil, nil)
		requireStatus(t, response, 201)
		var result license.Challenge
		if err := json.Unmarshal(response.Body, &result); err != nil || result.ID == uuid.Nil || !result.ExpiresAt.After(time.Now()) {
			t.Fatalf("invalid challenge: %v", err)
		}
		return result.ID
	}
	activate := func(m testMachine, kind string, status int, code string) license.Activation {
		t.Helper()
		proof := m.proof(t, challenge(), "activate:"+kind, entitlement.Key)
		response := e.request(t, http.MethodPost, "/v1/activation/submit", "",
			license.ActivateInput{Key: entitlement.Key, Product: kind, MachineProof: proof}, nil)
		requireStatus(t, response, status)
		if status != 200 {
			requireActivationCode(t, response, code)
			return license.Activation{}
		}
		var result license.Activation
		if err := json.Unmarshal(response.Body, &result); err != nil || result.Certificate == "" || result.License.MachineBindingID == nil {
			t.Fatal("missing activation certificate or binding")
		}
		return result
	}
	verify := func(m testMachine, cert, kind string, status int, code string) {
		t.Helper()
		proof := m.proof(t, challenge(), "verify:"+kind, cert)
		body := license.VerifyInput{Certificate: cert, Product: kind, MachineProof: proof}
		response := e.request(t, http.MethodPost, "/v1/activation/verify", "", body, nil)
		requireStatus(t, response, status)
		if status == 200 {
			replay := e.request(t, http.MethodPost, "/v1/activation/verify", "", body, nil)
			requireStatus(t, replay, 409)
			requireActivationCode(t, replay, "invalid_challenge")
		} else {
			requireActivationCode(t, response, code)
		}
	}
	activate(unapproved, product, 409, "machine_not_approved")
	activate(original, license.ProductAdmin, 403, "incorrect_product")
	invalidKey := e.request(t, http.MethodPost, "/v1/activation/submit", "", license.ActivateInput{Key: "invalid"}, nil)
	requireStatus(t, invalidKey, 401)
	requireActivationCode(t, invalidKey, "invalid_key")
	stale := challenge()
	if _, err := e.pool.Exec(context.Background(), `UPDATE machine_challenges SET expires_at = now() - interval '1 minute' WHERE id = $1`, stale); err != nil {
		t.Fatal(err)
	}
	staleResponse := e.request(t, http.MethodPost, "/v1/activation/submit", "", license.ActivateInput{
		Key: entitlement.Key, Product: product, MachineProof: original.proof(t, stale, "activate:"+product, entitlement.Key),
	}, nil)
	requireStatus(t, staleResponse, 409)
	requireActivationCode(t, staleResponse, "invalid_challenge")
	initial := activate(original, product, 200, "")
	activate(unapproved, product, 409, "machine_limit")
	again := activate(original, product, 200, "")
	if *initial.License.MachineBindingID != *again.License.MachineBindingID {
		t.Fatal("same-machine activation created a second binding")
	}
	if _, err := e.issuer.Parse(initial.Certificate); err == nil {
		t.Fatal("activation certificate accepted as an API access token")
	}
	verify(original, initial.Certificate, product, 200, "")
	verify(unapproved, initial.Certificate, product, 401, "invalid_machine_proof")

	path := "/v1/licenses/" + entitlement.License.ID.String()
	request := license.TransferInput{
		StatusInput:      license.StatusInput{ExpectedRevision: 1, Reason: "Owner approved hardware replacement"},
		MachinePublicKey: replacement.encoded(),
	}
	requireStatus(t, e.request(t, http.MethodPost, path+"/machine-transfer", adminToken, request, nil), 403)
	requireStatus(t, e.request(t, http.MethodPost, path+"/machine-transfer", owner.Token, request, nil), 200)
	verify(original, initial.Certificate, product, 401, "invalid_certificate")
	activate(original, product, 409, "machine_not_approved")
	activate(unapproved, product, 409, "machine_not_approved")
	next := activate(replacement, product, 200, "")
	if *next.License.MachineBindingID == *initial.License.MachineBindingID || !next.License.MachineTransferred {
		t.Fatal("replacement reused the original binding or did not consume the transfer")
	}
	verify(replacement, next.Certificate, product, 200, "")
	verify(replacement, next.Certificate+"x", product, 401, "invalid_certificate")
	request.ExpectedRevision = 2
	request.MachinePublicKey = unapproved.encoded()
	denied := e.request(t, http.MethodPost, path+"/machine-transfer", owner.Token, request, nil)
	requireStatus(t, denied, 409)
	requireActivationCode(t, denied, "transfer_used")
	requireStatus(t, e.request(t, http.MethodPost, path+"/revoke", owner.Token,
		license.StatusInput{ExpectedRevision: 2, Reason: "Revoke the replacement test grant"}, nil), 200)
	verify(replacement, next.Certificate, product, 403, "license_revoked")
	activate(replacement, product, 403, "license_revoked")
	var audited int
	if err := e.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM audit_entries WHERE target_id = $1
		AND action IN ('license.activated','license.machine_transfer_approved','license.revoked')`,
		entitlement.License.ID.String()).Scan(&audited); err != nil || audited != 5 {
		t.Fatalf("activation/transfer/revocation audit count = %d, err = %v", audited, err)
	}
}

func requireActivationCode(t *testing.T, response httpResult, code string) {
	t.Helper()
	if decodeBody(t, response.Body)["error"].(map[string]any)["code"] != code {
		t.Fatalf("want %s, got %s", code, response.Body)
	}
}

func TestActivationReleaseAllowlist(t *testing.T) {
	e := setupEnvironment(t)
	api := httpapi.New(config.Config{AuthRateLimit: 20, ActivationVersions: []string{"2.1.0-rc.1"}},
		e.pool, slog.New(slog.NewTextHandler(io.Discard, nil)), e.issuer, nil)
	e.server = httptest.NewServer(api.Router())
	t.Cleanup(e.server.Close)
	for _, path := range []string{"/v1/activation/submit", "/v1/activation/verify"} {
		for _, version := range []string{"", "2.0.0"} {
			result := e.request(t, http.MethodPost, path, "", map[string]string{"client_version": version}, nil)
			requireStatus(t, result, 403)
			requireActivationCode(t, result, "client_version_unsupported")
		}
		bad := e.request(t, http.MethodPost, path, "", map[string]string{"client_version": "2.1.0\nfake"}, nil)
		requireStatus(t, bad, 400)
		requireActivationCode(t, bad, "invalid_client_version")
		ok := e.request(t, http.MethodPost, path, "", map[string]string{"client_version": "2.1.0-rc.1"}, nil)
		requireStatus(t, ok, 401) // The allowlist passed; key or certificate is missing.
	}
}

func TestActivationDeniesSuspendedAndExpiredLicenses(t *testing.T) {
	e := setupEnvironment(t)
	owner := e.seedIdentity(t, "machine-owner", "admin")
	machine := newTestMachine(t)
	const product = license.ProductAdmin
	for _, state := range []string{"suspended", "expired"} {
		t.Run(state, func(t *testing.T) {
			created := e.request(t, http.MethodPost, "/v1/licenses", owner.Token, license.IssueInput{
				CustomerFirebaseUID: "machine-owner", Product: product, Environment: "staging",
				ExpiresAt: time.Now().Add(time.Hour).UTC(), Reason: "Verify restricted license activation",
				Limits:           json.RawMessage(`{"allowedServerCount":0,"allowedWorkerCount":0,"policyManagement":false,"backupRestore":false,"githubProvider":false}`),
				MachinePublicKey: machine.encoded(),
			}, nil)
			requireStatus(t, created, 201)
			var entitlement license.Issued
			if err := json.Unmarshal(created.Body, &entitlement); err != nil {
				t.Fatal(err)
			}
			if state == "suspended" {
				requireStatus(t, e.request(t, http.MethodPost, "/v1/licenses/"+entitlement.License.ID.String()+"/suspend",
					owner.Token, license.StatusInput{ExpectedRevision: 1, Reason: "Suspend the activation test grant"}, nil), 200)
			} else if _, err := e.pool.Exec(context.Background(), `UPDATE licenses SET expires_at = now() - interval '1 second' WHERE id = $1`, entitlement.License.ID); err != nil {
				t.Fatal(err)
			}
			response := e.request(t, http.MethodPost, "/v1/activation/challenge", "", nil, nil)
			requireStatus(t, response, 201)
			var challenge license.Challenge
			if err := json.Unmarshal(response.Body, &challenge); err != nil {
				t.Fatal(err)
			}
			proof := machine.proof(t, challenge.ID, "activate:"+product, entitlement.Key)
			rejected := e.request(t, http.MethodPost, "/v1/activation/submit", "", license.ActivateInput{
				Key: entitlement.Key, Product: product, MachineProof: proof,
			}, nil)
			requireStatus(t, rejected, 403)
			requireActivationCode(t, rejected, "license_"+state)
		})
	}
}
