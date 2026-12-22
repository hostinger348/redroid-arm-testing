package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/zelodroid/control-plane/internal/audit"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/httpx"
)

type runtimePolicyLimits struct {
	Environment struct {
		AllowedApps []string `json:"allowed_apps"`
	} `json:"environment_config"`
	Retention struct {
		MaxDays int `json:"max_days"`
	} `json:"retention_policy"`
	Evidence struct {
		AllowedModes []string `json:"allowed_modes"`
	} `json:"evidence_policy"`
}

func policyLimitsForProfile(ctx context.Context, conn db.Connection, tenant, profile uuid.UUID) (runtimePolicyLimits, error) {
	var limits runtimePolicyLimits
	var raw []byte
	// Running profiles retain the revision under which their current lease booted.
	// Stopped profiles use the policy that will be selected for their next lease.
	err := conn.QueryRow(ctx, `SELECT ep.document FROM profiles p JOIN environment_policies ep ON ep.tenant_id=p.tenant_id WHERE p.id=$1 AND p.tenant_id=$2 AND ((p.state='running' AND ep.id::text=(SELECT c.payload->>'policy_id' FROM leases l JOIN worker_commands c ON c.payload->>'lease_id'=l.id::text WHERE l.profile_id=p.id AND l.state='active' AND c.type IN ('device.start','device.restart','backup.restore') AND c.state='succeeded' ORDER BY c.completed_at DESC LIMIT 1)) OR (p.state='stopped' AND ep.document->>'target_platform'=p.execution_backend AND (ep.document->>'android_version')::int=p.android_version AND (ep.state='active' OR EXISTS(SELECT 1 FROM environment_policy_trials t WHERE t.policy_id=ep.id AND t.profile_id=p.id AND (t.phase=ep.state OR (ep.state='canary' AND t.phase='staging')))))) ORDER BY (ep.state<>'active') DESC,ep.version DESC LIMIT 1`, profile, tenant).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return limits, nil
	}
	if err != nil {
		return limits, err
	}
	return limits, json.Unmarshal(raw, &limits)
}

func (p runtimePolicyLimits) permitsApp(name string) bool {
	return p.Environment.AllowedApps == nil || slices.Contains(p.Environment.AllowedApps, name)
}

type policyDocument struct {
	TargetPlatform    string          `json:"target_platform"`
	ImageDigest       string          `json:"image_digest"`
	AndroidVersion    int             `json:"android_version"`
	BrowserVersion    string          `json:"browser_version"`
	EnvironmentConfig json.RawMessage `json:"environment_config"`
	NetworkPolicy     json.RawMessage `json:"network_policy"`
	RetentionPolicy   json.RawMessage `json:"retention_policy"`
	EvidencePolicy    json.RawMessage `json:"evidence_policy"`
	EffectiveFrom     time.Time       `json:"effective_from"`
}

var pinnedPolicyImage = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9./:_-]*@sha256:[a-f0-9]{64}$`)

func (p policyDocument) valid() bool {
	if p.TargetPlatform != "redroid-arm" || !pinnedPolicyImage.MatchString(p.ImageDigest) || p.AndroidVersion < 8 || p.AndroidVersion > 16 || p.EffectiveFrom.IsZero() || len(p.BrowserVersion) > 128 {
		return false
	}
	var environment struct {
		GPUMode     string            `json:"gpu_mode"`
		Locale      string            `json:"locale"`
		Timezone    string            `json:"timezone"`
		Properties  map[string]string `json:"properties"`
		AllowedApps []string          `json:"allowed_apps"`
	}
	var network struct {
		Country      string `json:"country_code"`
		DNSIP        string `json:"dns_ip"`
		RetryEnabled *bool  `json:"retry_enabled"`
	}
	var retention struct {
		MaxDays int `json:"max_days"`
	}
	var evidence struct {
		AllowedModes []string `json:"allowed_modes"`
	}
	if !decodePolicyObject(p.EnvironmentConfig, &environment) || !decodePolicyObject(p.NetworkPolicy, &network) || !decodePolicyObject(p.RetentionPolicy, &retention) || !decodePolicyObject(p.EvidencePolicy, &evidence) {
		return false
	}
	if environment.GPUMode != "" && environment.GPUMode != "guest" {
		return false
	}
	if network.Country != "" && !regexp.MustCompile(`^[A-Z]{2}$`).MatchString(network.Country) {
		return false
	}
	if network.DNSIP != "" && net.ParseIP(network.DNSIP).To4() == nil {
		return false
	}
	if retention.MaxDays != 0 && (retention.MaxDays < 7 || retention.MaxDays > 90) {
		return false
	}
	for _, mode := range evidence.AllowedModes {
		if mode != "logs-only" && mode != "assigned-capture" && mode != "failure-capture" {
			return false
		}
	}
	for _, app := range environment.AllowedApps {
		if !appPackagePattern.MatchString(app) {
			return false
		}
	}
	for key, value := range environment.Properties {
		if !regexp.MustCompile(`^ro\.[A-Za-z0-9_.-]{1,100}$`).MatchString(key) || len(value) > 256 {
			return false
		}
	}
	return len(environment.Locale) <= 64 && len(environment.Timezone) <= 128
}

func decodePolicyObject(raw json.RawMessage, out any) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(raw) > 16384 || len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(out) == nil
}

func (a *API) listPolicies(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	var policies, history json.RawMessage
	if err := a.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_agg(to_jsonb(p) ORDER BY version DESC),'[]'::jsonb) FROM environment_policies p WHERE tenant_id=$1`, principal.TenantID).Scan(&policies); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err := a.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_agg(to_jsonb(h) ORDER BY id DESC),'[]'::jsonb) FROM (SELECT * FROM environment_policy_history WHERE tenant_id=$1 ORDER BY id DESC LIMIT 200) h`, principal.TenantID).Scan(&history); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"policies": policies, "history": history})
}

func (a *API) createPolicy(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	var doc policyDocument
	if err := httpx.DecodeJSON(w, r, &doc); err != nil || !doc.valid() {
		httpx.Fail(w, r, 400, "invalid_policy", "Provide a digest-pinned Redroid image, Android version, effective time and configuration objects.")
		return
	}
	ctx := r.Context()
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	// Serialize version allocation within a tenant.
	if _, err = tx.Exec(ctx, `SELECT id FROM tenants WHERE id=$1 FOR UPDATE`, principal.TenantID); err != nil {
		a.mapError(w, r, err)
		return
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	var id uuid.UUID
	var version int
	if err = tx.QueryRow(ctx, `INSERT INTO environment_policies(tenant_id,version,document,created_by) SELECT $1,COALESCE(MAX(version),0)+1,$2,$3 FROM environment_policies WHERE tenant_id=$1 RETURNING id,version`, principal.TenantID, encoded, principal.SubjectID).Scan(&id, &version); err != nil {
		a.mapError(w, r, err)
		return
	}
	if _, err = tx.Exec(ctx, `INSERT INTO environment_policy_history(tenant_id,policy_id,actor_id,action) VALUES($1,$2,$3,'draft')`, principal.TenantID, id, principal.SubjectID); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err = a.audit.Record(db.WithTransaction(ctx, tx), audit.Entry{
		TenantID: uuidPtr(principal.TenantID), ActorType: "user", ActorID: principal.SubjectID.String(),
		Action: "policy.created", TargetType: "policy", TargetID: id.String(),
		RequestID: httpx.RequestIDFrom(ctx), IP: remoteIP(r), UserAgent: r.UserAgent(),
		StatusCode: http.StatusCreated, Metadata: map[string]any{"version": version},
	}); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err = tx.Commit(ctx); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 201, map[string]any{"id": id, "version": version, "state": "draft"})
}

func policySigningBytes(tenant, id uuid.UUID, version int, doc string) []byte {
	return []byte(fmt.Sprintf("%s\n%s\n%d\n%s", tenant, id, version, doc))
}

func (a *API) transitionPolicy(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, 400, "invalid_request", err.Error())
		return
	}
	var request struct {
		Action    string     `json:"action"`
		ProfileID *uuid.UUID `json:"profile_id,omitempty"`
	}
	if err = httpx.DecodeJSON(w, r, &request); err != nil {
		httpx.Fail(w, r, 400, "invalid_request", err.Error())
		return
	}
	ctx := r.Context()
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT id FROM tenants WHERE id=$1 FOR UPDATE`, principal.TenantID); err != nil {
		a.mapError(w, r, err)
		return
	}
	var state, doc string
	var signature *string
	var version int
	err = tx.QueryRow(ctx, `SELECT state,document::text,signature,version FROM environment_policies WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, principal.TenantID, id).Scan(&state, &doc, &signature, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Fail(w, r, 404, "not_found", "Policy not found.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	next := ""
	conflict := func(message string) { httpx.Fail(w, r, 409, "policy_transition_conflict", message) }
	var document policyDocument
	if err = json.Unmarshal([]byte(doc), &document); err != nil {
		a.mapError(w, r, err)
		return
	}
	if state != "draft" && state != "reviewed" && (signature == nil || !a.issuer.VerifyPolicy(policySigningBytes(principal.TenantID, id, version, doc), *signature)) {
		conflict("Policy signature is invalid.")
		return
	}
	trialPassed := func(phase string) (bool, error) {
		var passed bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM environment_policy_trials t CROSS JOIN LATERAL (SELECT state,result FROM worker_commands c WHERE c.payload->>'device_id'=t.profile_id::text AND c.payload->>'policy_id'=t.policy_id::text AND c.created_at>=t.assigned_at AND c.type IN ('device.start','device.restart') ORDER BY c.created_at DESC LIMIT 1) c WHERE t.policy_id=$1 AND t.phase=$2 AND c.state='succeeded' AND c.result->>'policy_id'=t.policy_id::text AND c.result->>'ready'='true')`, id, phase).Scan(&passed)
		return passed, err
	}
	assign := func(phase string) bool {
		if request.ProfileID == nil {
			conflict("Select a stopped trial profile.")
			return false
		}
		var profileState string
		err := tx.QueryRow(ctx, `SELECT state FROM profiles WHERE tenant_id=$1 AND id=$2 AND execution_backend=$3 AND android_version=$4 FOR UPDATE`, principal.TenantID, *request.ProfileID, document.TargetPlatform, document.AndroidVersion).Scan(&profileState)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && profileState != "stopped") {
			conflict("Trial profile must be stopped and match the policy platform and Android version.")
			return false
		}
		if err != nil {
			a.mapError(w, r, err)
			return false
		}
		var occupied bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM environment_policy_trials t JOIN environment_policies p ON p.id=t.policy_id WHERE t.profile_id=$1 AND p.state IN ('staging','canary')) OR EXISTS(SELECT 1 FROM workflow_sessions WHERE profile_id=$1 AND rolling_state<>'done')`, *request.ProfileID).Scan(&occupied); err != nil {
			a.mapError(w, r, err)
			return false
		}
		if occupied {
			conflict("Profile is already reserved for a policy trial or fleet operation.")
			return false
		}
		if _, err = tx.Exec(ctx, `INSERT INTO environment_policy_trials(tenant_id,policy_id,profile_id,phase) VALUES($1,$2,$3,$4)`, principal.TenantID, id, *request.ProfileID, phase); err != nil {
			a.mapError(w, r, err)
			return false
		}
		return true
	}
	switch request.Action {
	case "review":
		if state == "draft" {
			next = "reviewed"
		}
	case "sign":
		if state == "reviewed" {
			signed, e := a.issuer.SignPolicy(policySigningBytes(principal.TenantID, id, version, doc))
			if e != nil {
				a.mapError(w, r, e)
				return
			}
			signature = &signed
			next = "signed"
		}
	case "stage":
		if state == "signed" {
			if !assign("staging") {
				return
			}
			next = "staging"
		}
	case "canary":
		if state == "staging" {
			passed, e := trialPassed("staging")
			if e != nil {
				a.mapError(w, r, e)
				return
			}
			if !passed {
				conflict("A successful staging profile boot is required.")
				return
			}
			if !assign("canary") {
				return
			}
			next = "canary"
		}
	case "publish":
		if state == "canary" {
			var frozen bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM operations_incidents WHERE resolved_at IS NULL) OR EXISTS(SELECT 1 FROM operations_alerts WHERE resolved_at IS NULL)`).Scan(&frozen); err != nil {
				a.mapError(w, r, err)
				return
			}
			if frozen {
				conflict("Fleet reliability gate is frozen.")
				return
			}
			passed, e := trialPassed("canary")
			if e != nil {
				a.mapError(w, r, e)
				return
			}
			if !passed || document.EffectiveFrom.After(a.now()) {
				conflict("A successful canary profile boot and effective time are required.")
				return
			}
			if _, e = tx.Exec(ctx, `UPDATE environment_policies SET state='superseded',updated_at=now() WHERE tenant_id=$1 AND state='active' AND document->>'target_platform'=$2 AND (document->>'android_version')::int=$3`, principal.TenantID, document.TargetPlatform, document.AndroidVersion); e != nil {
				a.mapError(w, r, e)
				return
			}
			next = "active"
		}
	case "rollback":
		if state == "active" || state == "staging" || state == "canary" {
			next = "rolled_back"
			if state == "active" {
				if _, err = tx.Exec(ctx, `UPDATE environment_policies SET state='rolled_back',updated_at=now() WHERE id=$1`, id); err != nil {
					a.mapError(w, r, err)
					return
				}
				if _, err = tx.Exec(ctx, `UPDATE environment_policies SET state='active',updated_at=now() WHERE id=(SELECT id FROM environment_policies WHERE tenant_id=$1 AND state='superseded' AND document->>'target_platform'=$2 AND (document->>'android_version')::int=$3 ORDER BY updated_at DESC LIMIT 1)`, principal.TenantID, document.TargetPlatform, document.AndroidVersion); err != nil {
					a.mapError(w, r, err)
					return
				}
			}
		}
	}
	if next == "" {
		conflict("Action is not valid for the current policy state.")
		return
	}
	if _, err = tx.Exec(ctx, `UPDATE environment_policies SET state=$3,signature=$4,updated_at=now() WHERE tenant_id=$1 AND id=$2`, principal.TenantID, id, next, signature); err != nil {
		a.mapError(w, r, err)
		return
	}
	if _, err = tx.Exec(ctx, `INSERT INTO environment_policy_history(tenant_id,policy_id,actor_id,action,details) VALUES($1,$2,$3,$4,jsonb_build_object('previous_state',$5::text,'state',$6::text,'profile_id',$7::uuid))`, principal.TenantID, id, principal.SubjectID, request.Action, state, next, request.ProfileID); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err = a.audit.Record(db.WithTransaction(ctx, tx), audit.Entry{
		TenantID: uuidPtr(principal.TenantID), ActorType: "user", ActorID: principal.SubjectID.String(),
		Action: "policy." + request.Action, TargetType: "policy", TargetID: id.String(),
		RequestID: httpx.RequestIDFrom(ctx), IP: remoteIP(r), UserAgent: r.UserAgent(),
		StatusCode: http.StatusOK, Metadata: map[string]any{"previous_state": state, "state": next},
	}); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err = tx.Commit(ctx); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"id": id, "state": next})
}
