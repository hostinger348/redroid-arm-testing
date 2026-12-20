package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/httpx"
	"github.com/zelodroid/control-plane/internal/telemetry"
)

type workflowAssignment struct {
	ProfileID     uuid.UUID `json:"profile_id"`
	WorkflowYAML  string    `json:"workflow_yaml"`
	EvidenceMode  string    `json:"evidence_mode,omitempty"`
	Capture       string    `json:"capture,omitempty"`
	RetentionDays *int      `json:"retention_days,omitempty"`
}

type startWorkflowRequest struct {
	WorkflowYAML          string               `json:"workflow_yaml"`
	Profiles              []uuid.UUID          `json:"profiles"`
	Assignments           []workflowAssignment `json:"assignments"`
	EvidenceMode          string               `json:"evidence_mode"`
	Capture               string               `json:"capture"`
	Selector              string               `json:"selector"`
	Parallel              int                  `json:"parallel"`
	Rolling               bool                 `json:"rolling,omitempty"`
	WarmPool              int                  `json:"warm_pool,omitempty"`
	AppID                 string               `json:"app_id,omitempty"`
	RetentionDays         *int                 `json:"retention_days,omitempty"`
	ScriptName            string               `json:"script_name"`
	ScriptLanguage        string               `json:"script_language"`
	ScriptSource          string               `json:"script_source"`
	ScriptRequiresUnbound bool                 `json:"script_requires_unbound"`
}

type sessionSummary struct {
	ID            uuid.UUID       `json:"id"`
	RunID         uuid.UUID       `json:"run_id"`
	ProfileID     uuid.UUID       `json:"profile_id"`
	State         string          `json:"state"`
	EvidenceMode  string          `json:"evidence_mode"`
	CreatedAt     time.Time       `json:"created_at"`
	CompletedAt   *time.Time      `json:"completed_at,omitempty"`
	Result        json.RawMessage `json:"result,omitempty"`
	FleetState    *string         `json:"fleet_state,omitempty"`
	AttemptNumber int             `json:"attempt_number"`
}

func scanSession(row pgx.Row) (sessionSummary, error) {
	var session sessionSummary
	err := row.Scan(&session.ID, &session.RunID, &session.ProfileID, &session.State, &session.EvidenceMode, &session.CreatedAt, &session.CompletedAt, &session.Result, &session.FleetState, &session.AttemptNumber)
	return session, err
}

const sessionColumns = `s.id,s.run_id,s.profile_id,s.state,s.evidence_mode,s.created_at,s.completed_at,s.result,s.rolling_state,s.attempt_number`

func (a *API) listFleetSelectors(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"capability": []string{"app_testing", "account_management", "general"}, "purpose": []string{"app_testing", "account_management", "general"}, "status": []string{"ready", "running"}})
}

func (a *API) selectWorkflowProfiles(r *http.Request, tenant uuid.UUID, selector string, parallel int) ([]uuid.UUID, error) {
	if parallel == 0 {
		parallel = 1
	}
	if parallel < 1 || parallel > 10 {
		return nil, fmt.Errorf("parallel must be 1-10")
	}
	var capability, purpose string
	seen := map[string]bool{}
	for _, part := range strings.Split(selector, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || seen[key] {
			return nil, fmt.Errorf("invalid selector")
		}
		seen[key] = true
		switch key {
		case "capability", "purpose":
			if value != "app_testing" && value != "account_management" && value != "general" {
				return nil, fmt.Errorf("invalid selector value")
			}
			if key == "capability" {
				capability = value
			} else {
				purpose = value
			}
		case "status":
			if value != "ready" && value != "running" {
				return nil, fmt.Errorf("workflow selector requires ready or running profiles")
			}
		default:
			return nil, fmt.Errorf("unsupported selector field %q", key)
		}
	}
	rows, err := a.pool.Query(r.Context(), `WITH eligible AS (
		SELECT p.id,p.created_at,CASE WHEN w.capabilities @> '{"multi_profile_runtime":true}'::jsonb THEN p.id ELSE w.id END AS execution_slot
		FROM profiles p JOIN leases l ON l.profile_id=p.id AND l.tenant_id=p.tenant_id JOIN workers w ON w.id=l.worker_id
		WHERE p.tenant_id=$1 AND p.state='running' AND l.state='active' AND l.expires_at>now()
		AND ($2='' OR $2=ANY(p.capabilities)) AND ($3='' OR p.purpose=$3)
		AND NOT EXISTS(SELECT 1 FROM workflow_sessions s WHERE s.worker_id=l.worker_id AND s.state IN ('queued','running','cancel_requested')
		AND (NOT COALESCE(w.capabilities @> '{"multi_profile_runtime":true}'::jsonb,false) OR s.profile_id=p.id))
	) SELECT id FROM (SELECT DISTINCT ON(execution_slot) id,created_at FROM eligible ORDER BY execution_slot,created_at,id) choices ORDER BY created_at,id LIMIT $4`, tenant, capability, purpose, parallel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]uuid.UUID, 0)
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("no ready profiles match selector")
	}
	return ids, nil
}

func (a *API) startWorkflow(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	var request startWorkflowRequest
	if err := httpx.DecodeJSON(w, r, &request); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if request.Rolling {
		if r.URL.Path != "/v1/fleets/run" || request.Parallel < 1 || request.Parallel > 10 || request.WarmPool < 0 || request.WarmPool > 10 || request.Selector != "" {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Rolling fleet batches require explicit stopped profiles, parallel 1–10 and warm_pool 0–10.")
			return
		}
	} else if request.WarmPool != 0 || request.AppID != "" {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Warm pool requires rolling fleet mode.")
		return
	}
	scriptMode := request.ScriptSource != ""
	if scriptMode && request.WorkflowYAML != "" {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Provide either a workflow YAML or a script, not both.")
		return
	}
	scriptName := request.ScriptName
	if scriptName == "" {
		scriptName = "Script run"
	}
	if request.Selector != "" {
		if len(request.Assignments) > 0 || len(request.Profiles) > 0 {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Selector and explicit profiles are mutually exclusive.")
			return
		}
		profiles, err := a.selectWorkflowProfiles(r, principal.TenantID, request.Selector, request.Parallel)
		if err != nil {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_selector", err.Error())
			return
		}
		request.Profiles = profiles
	}
	if len(request.Assignments) == 0 {
		for _, id := range request.Profiles {
			request.Assignments = append(request.Assignments, workflowAssignment{ProfileID: id, WorkflowYAML: request.WorkflowYAML, EvidenceMode: request.EvidenceMode, Capture: request.Capture, RetentionDays: request.RetentionDays})
		}
	}
	if len(request.Assignments) == 0 || len(request.Assignments) > 10 {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Provide 1-10 workflow assignments.")
		return
	}
	if strings.HasSuffix(r.URL.Path, "/sessions") && len(request.Assignments) != 1 {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "A session requires exactly one profile.")
		return
	}
	type assignment struct {
		workflowAssignment
		Definition workflowDefinition
		Script     *scriptDefinition
		SessionID  uuid.UUID
		WorkerID   uuid.UUID
	}
	assignments := make([]assignment, 0, len(request.Assignments))
	seen := make(map[uuid.UUID]bool)
	for _, item := range request.Assignments {
		if item.ProfileID == uuid.Nil || seen[item.ProfileID] {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Each assignment requires a distinct profile.")
			return
		}
		seen[item.ProfileID] = true
		var definition workflowDefinition
		var script *scriptDefinition
		if scriptMode {
			parsed, err := parseScript(scriptName, request.ScriptLanguage, request.ScriptSource, request.ScriptRequiresUnbound)
			if err != nil {
				httpx.Fail(w, r, http.StatusBadRequest, "invalid_script", err.Error())
				return
			}
			script = &parsed
		} else {
			var err error
			definition, err = parseWorkflow(item.WorkflowYAML)
			if err != nil {
				httpx.Fail(w, r, http.StatusBadRequest, "invalid_workflow", err.Error())
				return
			}
		}
		if item.EvidenceMode == "" {
			item.EvidenceMode = "logs-only"
		}
		if item.EvidenceMode != "logs-only" && item.EvidenceMode != "assigned-capture" && item.EvidenceMode != "failure-capture" {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Invalid evidence mode.")
			return
		}
		if item.EvidenceMode == "assigned-capture" && item.Capture != "screenshots" && item.Capture != "video" && item.Capture != "screenshots+video" {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Assigned capture requires screenshots, video, or both.")
			return
		}
		assignments = append(assignments, assignment{workflowAssignment: item, Definition: definition, Script: script, SessionID: uuid.New()})
	}
	tx, err := db.Begin(r.Context(), a.pool)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	ctx := db.WithTransaction(r.Context(), tx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "workflow:"+principal.TenantID.String()); err != nil {
		a.mapError(w, r, err)
		return
	}
	var active int
	err = tx.QueryRow(ctx, `SELECT count(*) FROM workflow_sessions s JOIN workflow_runs r ON r.id=s.run_id WHERE r.tenant_id=$1 AND s.state IN ('queued','running','cancel_requested')`, principal.TenantID).Scan(&active)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if active+len(assignments) > 10 {
		httpx.Fail(w, r, http.StatusConflict, "concurrency_limit", "Tenant workflow concurrency is exhausted.")
		return
	}
	var tenantRetention int
	var allowRetention bool
	if err := tx.QueryRow(ctx, `SELECT artifact_retention_days,allow_session_retention FROM tenants WHERE id=$1`, principal.TenantID).Scan(&tenantRetention, &allowRetention); err != nil {
		a.mapError(w, r, err)
		return
	}
	for _, item := range assignments {
		if item.RetentionDays != nil && (!allowRetention || *item.RetentionDays < 7 || *item.RetentionDays > tenantRetention) {
			httpx.Fail(w, r, http.StatusUnprocessableEntity, "invalid_retention", "Session retention must be permitted and cannot exceed the tenant policy.")
			return
		}
	}
	workers := make(map[uuid.UUID]bool)
	for i := range assignments {
		item := &assignments[i]
		var multiProfile bool
		if request.Rolling {
			var id uuid.UUID
			err = tx.QueryRow(ctx, `SELECT p.id FROM profiles p WHERE p.id=$1 AND p.tenant_id=$2 AND p.state='stopped' AND NOT EXISTS(SELECT 1 FROM leases l WHERE l.profile_id=p.id AND l.state='active') FOR UPDATE OF p`, item.ProfileID, principal.TenantID).Scan(&id)
		} else {
			err = tx.QueryRow(ctx, `SELECT l.worker_id,COALESCE(w.capabilities @> '{"multi_profile_runtime":true}'::jsonb,false) FROM profiles p JOIN leases l ON l.profile_id=p.id AND l.tenant_id=p.tenant_id JOIN workers w ON w.id=l.worker_id WHERE p.id=$1 AND p.tenant_id=$2 AND p.state='running' AND l.state='active' AND l.expires_at>now() FOR UPDATE OF p`, item.ProfileID, principal.TenantID).Scan(&item.WorkerID, &multiProfile)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Fail(w, r, http.StatusConflict, "state_conflict", "Each profile must be eligible for the requested run mode.")
			return
		}
		if err != nil {
			a.mapError(w, r, err)
			return
		}
		var providerBlocked bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM provider_sessions WHERE profile_id=$1 AND status NOT IN ('completed','failed') AND ($2 OR status<>'running' OR warning_at<=now() OR cancel_requested))`, item.ProfileID, request.Rolling).Scan(&providerBlocked); err != nil {
			a.mapError(w, r, err)
			return
		}
		if providerBlocked {
			httpx.Fail(w, r, 409, "provider_lease_window", "Temporary provider lease does not allow this workflow.")
			return
		}
		limits, err := policyLimitsForProfile(ctx, tx, principal.TenantID, item.ProfileID)
		if err != nil {
			a.mapError(w, r, err)
			return
		}
		if limits.Evidence.AllowedModes != nil && !slices.Contains(limits.Evidence.AllowedModes, item.EvidenceMode) {
			httpx.Fail(w, r, 403, "policy_evidence_denied", "Evidence mode is excluded by the environment policy.")
			return
		}
		if limits.Retention.MaxDays > 0 {
			if item.RetentionDays != nil && *item.RetentionDays > limits.Retention.MaxDays {
				httpx.Fail(w, r, 403, "policy_retention_denied", "Retention exceeds the environment policy.")
				return
			}
			if item.RetentionDays == nil {
				days := min(tenantRetention, limits.Retention.MaxDays)
				item.RetentionDays = &days
			}
		}
		if item.Definition.RequiresUnbound || (item.Script != nil && item.Script.RequiresUnbound) {
			var bound bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM profile_account_bindings WHERE profile_id=$1)`, item.ProfileID).Scan(&bound); err != nil {
				a.mapError(w, r, err)
				return
			}
			if bound {
				httpx.Fail(w, r, http.StatusConflict, "account_bound", "Workflow requires an unbound profile.")
				return
			}
		}
		if request.Rolling || multiProfile {
			// Profile row locking and the exclusive session index enforce
			// one workflow per profile without blocking other runtime slots.
			continue
		}
		if workers[item.WorkerID] {
			httpx.Fail(w, r, http.StatusConflict, "worker_capacity", "Current worker runtime supports one active workflow per worker.")
			return
		}
		workers[item.WorkerID] = true
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "workflow-worker:"+item.WorkerID.String()); err != nil {
			a.mapError(w, r, err)
			return
		}
		var busy bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workflow_sessions WHERE worker_id=$1 AND state IN ('queued','running','cancel_requested'))`, item.WorkerID).Scan(&busy); err != nil {
			a.mapError(w, r, err)
			return
		}
		if busy {
			httpx.Fail(w, r, http.StatusConflict, "worker_capacity", "Worker is already executing a workflow.")
			return
		}
	}
	runID := uuid.New()
	name := assignments[0].Definition.Name
	if assignments[0].Script != nil {
		name = assignments[0].Script.Name
	}
	if len(assignments) > 1 {
		name = "Parallel workflow run"
	}
	var rollingParallel *int
	if request.Rolling {
		rollingParallel = &request.Parallel
	}
	if _, err := tx.Exec(ctx, `INSERT INTO workflow_runs(id,tenant_id,created_by,name,rolling_parallel,warm_pool_per_key) VALUES($1,$2,$3,$4,$5,$6)`, runID, principal.TenantID, principal.SubjectID, name, rollingParallel, request.WarmPool); err != nil {
		a.mapError(w, r, err)
		return
	}
	for position, item := range assignments {
		commandType := "workflow.run"
		payload := map[string]any{"device_id": item.ProfileID, "run_id": runID, "session_id": item.SessionID, "workflow": item.Definition, "evidence_mode": item.EvidenceMode, "capture": item.Capture}
		storedDefinition := any(item.Definition)
		if item.Script != nil {
			commandType = "script.run"
			storedDefinition = item.Script
			payload = map[string]any{"device_id": item.ProfileID, "run_id": runID, "session_id": item.SessionID, "script": item.Script, "evidence_mode": item.EvidenceMode, "capture": item.Capture}
		}
		workflowJSON, _ := json.Marshal(storedDefinition)
		telemetry.Annotate(ctx, payload)
		if request.Rolling {
			encoded, err := json.Marshal(payload)
			if err != nil {
				a.mapError(w, r, err)
				return
			}
			var installJSON json.RawMessage
			if request.AppID != "" {
				install, err := a.appInstallPayload(ctx, tx, principal.TenantID, item.ProfileID, request.AppID)
				if errors.Is(err, errPolicyApp) {
					httpx.Fail(w, r, 403, "policy_app_denied", "Application is excluded by the environment policy.")
					return
				}
				if err != nil {
					httpx.Fail(w, r, http.StatusUnprocessableEntity, "invalid_apk", "The rolling batch app is unavailable or failed verification.")
					return
				}
				installJSON, err = json.Marshal(install)
				if err != nil {
					a.mapError(w, r, err)
					return
				}
			}
			_, err = tx.Exec(ctx, `INSERT INTO workflow_sessions(id,run_id,profile_id,workflow,evidence_mode,retention_days,rolling_state,dispatch_payload,capture_kind,batch_position,install_payload) VALUES($1,$2,$3,$4,$5,$6,'waiting',$7,$8,$9,$10)`, item.SessionID, runID, item.ProfileID, workflowJSON, item.EvidenceMode, item.RetentionDays, encoded, commandType, position, installJSON)
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				httpx.Fail(w, r, http.StatusConflict, "profile_busy", "A profile already has a workflow.")
				return
			}
			if err != nil {
				a.mapError(w, r, err)
				return
			}
			continue
		}
		command, err := a.workers.EnqueueCommandOn(ctx, tx, item.WorkerID, commandType, payload)
		if err != nil {
			a.mapError(w, r, err)
			return
		}
		_, err = tx.Exec(ctx, `INSERT INTO workflow_sessions(id,run_id,profile_id,worker_id,command_id,workflow,evidence_mode,retention_days) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, item.SessionID, runID, item.ProfileID, item.WorkerID, command.ID, workflowJSON, item.EvidenceMode, item.RetentionDays)
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			httpx.Fail(w, r, http.StatusConflict, "profile_busy", "A profile already has a workflow.")
			return
		}
		if err != nil {
			a.mapError(w, r, err)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		a.mapError(w, r, err)
		return
	}
	ids := make([]uuid.UUID, 0, len(assignments))
	for _, item := range assignments {
		ids = append(ids, item.SessionID)
	}
	a.recordPrincipalAudit(r, principal, "workflow.started", "run", runID.String(), http.StatusAccepted, map[string]any{"session_ids": ids})
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"run_id": runID, "session_ids": ids, "state": "queued"})
}

func (a *API) listWorkflowSessions(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	rows, err := a.pool.Query(r.Context(), `SELECT `+sessionColumns+` FROM workflow_sessions s JOIN workflow_runs r ON r.id=s.run_id WHERE r.tenant_id=$1 ORDER BY s.created_at DESC LIMIT 200`, principal.TenantID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer rows.Close()
	sessions := make([]sessionSummary, 0)
	for rows.Next() {
		item, err := scanSession(rows)
		if err != nil {
			a.mapError(w, r, err)
			return
		}
		sessions = append(sessions, item)
	}
	if err := rows.Err(); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"sessions": sessions})
}

func (a *API) getWorkflowRun(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var name, state string
	var created time.Time
	var completed *time.Time
	err = a.pool.QueryRow(r.Context(), `SELECT name,state,created_at,completed_at FROM workflow_runs WHERE id=$1 AND tenant_id=$2`, id, principal.TenantID).Scan(&name, &state, &created, &completed)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "Workflow run not found.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	rows, err := a.pool.Query(r.Context(), `SELECT `+sessionColumns+` FROM workflow_sessions s WHERE s.run_id=$1 ORDER BY s.created_at,s.id`, id)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer rows.Close()
	sessions := make([]sessionSummary, 0)
	for rows.Next() {
		item, err := scanSession(rows)
		if err != nil {
			a.mapError(w, r, err)
			return
		}
		sessions = append(sessions, item)
	}
	if err := rows.Err(); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"run_id": id, "name": name, "state": state, "created_at": created, "completed_at": completed, "sessions": sessions})
}

func (a *API) cancelWorkflow(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	bySession := strings.HasPrefix(r.URL.Path, "/v1/sessions/")
	conn := db.Conn(r.Context(), a.pool)
	filter := "r.id=$1"
	if bySession {
		filter = "s.id=$1"
	}
	tag, err := conn.Exec(r.Context(), `UPDATE workflow_sessions s SET state='cancel_requested' FROM workflow_runs r WHERE r.id=s.run_id AND r.tenant_id=$2 AND `+filter+` AND s.state IN ('queued','running','cancel_requested')`, id, principal.TenantID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		httpx.Fail(w, r, http.StatusConflict, "state_conflict", "No active workflow matched.")
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]string{"state": "cancel_requested"})
}
