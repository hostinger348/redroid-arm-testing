package httpapi

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/httpx"
	"github.com/zelodroid/control-plane/internal/provider"
)

// The backend credentials and approved workflow are operator-controlled.
// Tenant admins can enable the approved connection without receiving secrets.
func (a *API) ConfigureGitHubProvider(adapter provider.Adapter, repository, workflow, ref, callback string) {
	a.githubProvider = adapter
	a.providerRepository = repository
	a.providerWorkflow = workflow
	a.providerRef = ref
	a.providerCallbackToken = callback
}

func (a *API) providerConfigured() bool {
	return a.githubProvider != nil && len(a.providerCallbackToken) >= 32 && (provider.Connection{Repository: a.providerRepository, Workflow: a.providerWorkflow, Ref: a.providerRef}).Valid()
}

func (a *API) getProviderConnection(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	item := provider.Connection{Repository: a.providerRepository, Workflow: a.providerWorkflow, Ref: a.providerRef}
	err := a.pool.QueryRow(r.Context(), `SELECT repository,workflow,git_ref,enabled FROM provider_connections WHERE tenant_id=$1`, principal.TenantID).Scan(&item.Repository, &item.Workflow, &item.Ref, &item.Enabled)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"connection": item, "backend_configured": a.providerConfigured()})
}

func (a *API) saveProviderConnection(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	var item provider.Connection
	if err := httpx.DecodeJSON(w, r, &item); err != nil || !item.Valid() || item.Repository != a.providerRepository || item.Workflow != a.providerWorkflow || item.Ref != a.providerRef {
		httpx.Fail(w, r, 400, "invalid_provider", "Select the operator-approved GitHub repository, workflow and ref.")
		return
	}
	if item.Enabled && !a.providerConfigured() {
		httpx.Fail(w, r, 503, "provider_unavailable", "Protected backend provider configuration is required.")
		return
	}
	if _, err := a.pool.Exec(r.Context(), `INSERT INTO provider_connections(tenant_id,repository,workflow,git_ref,enabled) VALUES($1,$2,$3,$4,$5) ON CONFLICT(tenant_id) DO UPDATE SET repository=EXCLUDED.repository,workflow=EXCLUDED.workflow,git_ref=EXCLUDED.git_ref,enabled=EXCLUDED.enabled,updated_at=now()`, principal.TenantID, item.Repository, item.Workflow, item.Ref, item.Enabled); err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "provider.connection_updated", "provider", "github", 200, map[string]any{"repository": item.Repository, "workflow": item.Workflow, "enabled": item.Enabled})
	httpx.WriteJSON(w, 200, map[string]any{"connection": item})
}

func (a *API) listProviderSessions(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	var items json.RawMessage
	if err := a.pool.QueryRow(r.Context(), `SELECT COALESCE(jsonb_agg(to_jsonb(s)-'enrollment_id' ORDER BY created_at DESC),'[]'::jsonb) FROM (SELECT * FROM provider_sessions WHERE tenant_id=$1 ORDER BY created_at DESC LIMIT 100) s`, principal.TenantID).Scan(&items); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"sessions": items})
}

func (a *API) createProviderSession(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	if !a.providerConfigured() {
		httpx.Fail(w, r, 503, "provider_unavailable", "Protected backend provider configuration is required.")
		return
	}
	if !snapshotStorageReady() {
		httpx.Fail(w, r, 503, "snapshot_storage_unavailable", "Encrypted snapshot storage is required for temporary profiles.")
		return
	}
	claims, err := a.issuer.ParseActivation(r.Header.Get(activationHeader))
	var limits struct {
		Minutes int `json:"githubMinutes"`
	}
	if !principal.IsHuman() || err != nil || json.Unmarshal(claims.Limits, &limits) != nil || limits.Minutes < 15 {
		httpx.Fail(w, r, 403, "provider_entitlement_required", "An activated client with available GitHub minutes is required.")
		return
	}
	var request struct {
		ProfileID uuid.UUID `json:"profile_id"`
	}
	if err = httpx.DecodeJSON(w, r, &request); err != nil || request.ProfileID == uuid.Nil {
		httpx.Fail(w, r, 400, "invalid_request", "A profile ID is required.")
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
	var connection provider.Connection
	err = tx.QueryRow(ctx, `SELECT repository,workflow,git_ref,enabled FROM provider_connections WHERE tenant_id=$1`, principal.TenantID).Scan(&connection.Repository, &connection.Workflow, &connection.Ref, &connection.Enabled)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && (!connection.Enabled || connection.Repository != a.providerRepository || connection.Workflow != a.providerWorkflow || connection.Ref != a.providerRef)) {
		httpx.Fail(w, r, 409, "provider_disabled", "The GitHub provider is not enabled for this tenant.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	var usage int
	if err = tx.QueryRow(ctx, `SELECT COALESCE(sum(CASE WHEN status NOT IN ('completed','failed') THEN 15 ELSE usage_minutes END),0)::int FROM provider_sessions WHERE tenant_id=$1 AND created_by=$2 AND (COALESCE(accepted_at,created_at)>=date_trunc('month',now()) OR status NOT IN ('completed','failed'))`, principal.TenantID, principal.SubjectID).Scan(&usage); err != nil {
		a.mapError(w, r, err)
		return
	}
	if usage+15 > limits.Minutes {
		httpx.Fail(w, r, 409, "provider_quota", "GitHub session minutes are exhausted.")
		return
	}
	var state string
	var storage *uuid.UUID
	var busy bool
	err = tx.QueryRow(ctx, `SELECT state,storage_worker_id,EXISTS(SELECT 1 FROM leases l WHERE l.profile_id=p.id AND l.state='active') OR EXISTS(SELECT 1 FROM workflow_sessions s WHERE s.profile_id=p.id AND s.rolling_state<>'done') OR EXISTS(SELECT 1 FROM provider_sessions s WHERE s.profile_id=p.id AND s.status NOT IN ('completed','failed')) FROM profiles p WHERE id=$1 AND tenant_id=$2 FOR UPDATE OF p`, request.ProfileID, principal.TenantID).Scan(&state, &storage, &busy)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Fail(w, r, 404, "not_found", "Profile not found.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if state != "stopped" || busy {
		httpx.Fail(w, r, 409, "profile_busy", "A stopped, unreserved profile is required.")
		return
	}
	var backupID *uuid.UUID
	err = tx.QueryRow(ctx, `SELECT id FROM backups WHERE tenant_id=$1 AND profile_id=$2 AND state='completed' AND snapshot_format IS NOT NULL AND artifact_uploaded AND expires_at>now() ORDER BY completed_at DESC LIMIT 1`, principal.TenantID, request.ProfileID).Scan(&backupID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		a.mapError(w, r, err)
		return
	}
	if storage != nil && backupID == nil {
		httpx.Fail(w, r, 409, "checkpoint_required", "Create a portable checkpoint before allocating an existing profile.")
		return
	}
	var id uuid.UUID
	if err = tx.QueryRow(ctx, `INSERT INTO provider_sessions(tenant_id,profile_id,created_by,repository,workflow,git_ref,restore_backup_id) VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING id`, principal.TenantID, request.ProfileID, principal.SubjectID, connection.Repository, connection.Workflow, connection.Ref, backupID).Scan(&id); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err = tx.Commit(ctx); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, 202, map[string]any{"id": id, "status": "pending"})
}

func (a *API) stopProviderSession(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, 400, "invalid_request", err.Error())
		return
	}
	result, err := a.pool.Exec(r.Context(), `UPDATE provider_sessions SET cancel_requested=true,updated_at=now() WHERE id=$1 AND tenant_id=$2 AND status NOT IN ('completed','failed')`, id, principal.TenantID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if result.RowsAffected() == 0 {
		httpx.Fail(w, r, 404, "not_found", "Active provider session not found.")
		return
	}
	httpx.WriteJSON(w, 202, map[string]any{"id": id, "stop_requested": true})
}

func (a *API) allowManualProviderLifecycle(w http.ResponseWriter, r *http.Request, tenant, profile uuid.UUID) bool {
	var reserved bool
	if err := a.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM provider_sessions WHERE tenant_id=$1 AND profile_id=$2 AND status NOT IN ('completed','failed'))`, tenant, profile).Scan(&reserved); err != nil {
		a.mapError(w, r, err)
		return false
	}
	if reserved {
		httpx.Fail(w, r, 409, "provider_session_managed", "Use the provider session controls for this profile lifecycle.")
		return false
	}
	return true
}

func (a *API) claimProviderSession(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !a.providerConfigured() || subtle.ConstantTimeCompare([]byte(token), []byte(a.providerCallbackToken)) != 1 {
		httpx.Fail(w, r, 401, "unauthenticated", "Provider authentication required.")
		return
	}
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, 400, "invalid_request", err.Error())
		return
	}
	var request struct {
		RunID int64 `json:"run_id"`
	}
	if err = httpx.DecodeJSON(w, r, &request); err != nil || request.RunID <= 0 {
		httpx.Fail(w, r, 400, "invalid_request", "A GitHub run ID is required.")
		return
	}
	ctx := r.Context()
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	var actor, profile, tenant uuid.UUID
	var state string
	var runID *int64
	var enrollmentID *uuid.UUID
	var expires *time.Time
	var canceled bool
	err = tx.QueryRow(ctx, `SELECT created_by,profile_id,tenant_id,status,run_id,enrollment_id,expires_at,cancel_requested FROM provider_sessions WHERE id=$1 FOR UPDATE`, id).Scan(&actor, &profile, &tenant, &state, &runID, &enrollmentID, &expires, &canceled)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Fail(w, r, 404, "not_found", "Provider session not found.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if canceled || runID == nil || *runID != request.RunID || (state != "dispatched" && state != "claimed") || (expires != nil && !expires.After(a.now())) {
		httpx.Fail(w, r, 409, "provider_claim_conflict", "Session is not available to this runner.")
		return
	}
	if enrollmentID != nil {
		httpx.Fail(w, r, 409, "provider_claim_conflict", "Runner enrollment has already been issued.")
		return
	}
	if expires == nil {
		deadline := a.now().Add(15 * time.Minute)
		expires = &deadline
	}
	remaining := time.Until(*expires)
	if remaining <= 0 {
		httpx.Fail(w, r, 409, "provider_claim_conflict", "Lease expired.")
		return
	}
	item, code, err := a.workers.CreateEnrollment(db.WithTransaction(ctx, tx), "github-"+id.String()+"-"+uuid.NewString()[:8], 1, tenant, actor, remaining)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if _, err = tx.Exec(ctx, `UPDATE provider_sessions SET status='claimed',enrollment_id=$2,accepted_at=COALESCE(accepted_at,now()),warning_at=COALESCE(warning_at,$3::timestamptz-interval '4 minutes'),expires_at=$3,cleanup_deadline=$3::timestamptz+interval '2 minutes',usage_minutes=15,updated_at=now() WHERE id=$1`, id, item.ID, *expires); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err = tx.Commit(ctx); err != nil {
		a.mapError(w, r, err)
		return
	}
	w.Header().Set("X-ZeloDroid-One-Time-Secret", "true")
	httpx.WriteJSON(w, 200, map[string]any{"profile_id": profile, "enrollment_code": code, "expires_at": expires})
}
