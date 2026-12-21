package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/httpx"
	"github.com/zelodroid/control-plane/internal/worker"
)

type workflowOutcome struct {
	State string `json:"state"`
	Steps []struct {
		Index      int    `json:"index"`
		Action     string `json:"action"`
		Status     string `json:"status"`
		DurationMS int64  `json:"duration_ms"`
		Error      string `json:"error,omitempty"`
	} `json:"steps"`
}

type junitCase struct {
	Name    string  `xml:"name,attr"`
	Time    string  `xml:"time,attr"`
	Failure *string `xml:"failure,omitempty"`
	Skipped *string `xml:"skipped,omitempty"`
}
type junitSuite struct {
	XMLName  xml.Name    `xml:"testsuite"`
	Name     string      `xml:"name,attr"`
	Tests    int         `xml:"tests,attr"`
	Failures int         `xml:"failures,attr"`
	Cases    []junitCase `xml:"testcase"`
}

func storeWorkflowArtifact(ctx context.Context, conn db.Connection, runID uuid.UUID, sessionID *uuid.UUID, name, contentType string, data []byte) error {
	digest := sha256.Sum256(data)
	sha := hex.EncodeToString(digest[:])
	size := len(data)
	artifactIdentity := runID.String() + ":" + name
	attempt := 1
	if sessionID != nil {
		if err := conn.QueryRow(ctx, `SELECT attempt_number FROM workflow_sessions WHERE id=$1`, *sessionID).Scan(&attempt); err != nil {
			return err
		}
		artifactIdentity += ":" + sessionID.String()
		artifactIdentity += fmt.Sprintf(":%d", attempt)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, artifactIdentity); err != nil {
		return err
	}
	var existing string
	err := conn.QueryRow(ctx, `SELECT sha256 FROM workflow_artifacts WHERE run_id=$1 AND session_id IS NOT DISTINCT FROM $2 AND name=$3 AND attempt_number=$4`, runID, sessionID, name, attempt).Scan(&existing)
	if err == nil {
		if existing != sha {
			return fmt.Errorf("artifact name already contains different evidence")
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var key *string
	var tenantID uuid.UUID
	var retention int
	if err := conn.QueryRow(ctx, `SELECT r.tenant_id,LEAST(30,t.artifact_retention_days,COALESCE(s.retention_days,(SELECT min(child.retention_days) FROM workflow_sessions child WHERE child.run_id=r.id AND $2 IS NULL),30)) FROM workflow_runs r JOIN tenants t ON t.id=r.tenant_id LEFT JOIN workflow_sessions s ON s.id=$2 AND s.run_id=r.id WHERE r.id=$1`, runID, sessionID).Scan(&tenantID, &retention); err != nil {
		return err
	}
	store, err := configuredArtifactStore()
	if err != nil {
		return err
	}
	if store != nil {
		prefix := tenantID.String() + "/" + runID.String() + "/"
		if sessionID != nil {
			prefix += sessionID.String() + fmt.Sprintf("/attempts/%d/", attempt)
		}
		object := prefix + sha + "-" + name
		if err := store.put(ctx, object, contentType, data); err != nil {
			return err
		}
		key = &object
		data = nil
	}
	_, err = conn.Exec(ctx, `INSERT INTO workflow_artifacts(run_id,session_id,name,content_type,content,storage_key,size_bytes,sha256,expires_at,attempt_number) VALUES($1,$2,$3,$4,$5,$6,$7,$8,now()+$9::int*interval '1 day',$10)`, runID, sessionID, name, contentType, data, key, size, sha, retention, attempt)
	return err
}

func (a *API) applyWorkflowResult(ctx context.Context, command worker.Command) error {
	if command.Type != "workflow.run" && command.Type != "script.run" {
		return nil
	}
	tx, err := db.Begin(ctx, a.pool)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var sessionID, runID, profileID uuid.UUID
	var prior, workflowName, evidenceMode string
	var attempt int
	err = tx.QueryRow(ctx, `SELECT id,run_id,profile_id,state,workflow->>'name',evidence_mode,attempt_number FROM workflow_sessions WHERE command_id=$1 AND worker_id=$2 FOR UPDATE`, command.ID, command.WorkerID).Scan(&sessionID, &runID, &profileID, &prior, &workflowName, &evidenceMode, &attempt)
	if err != nil {
		return err
	}
	if prior == "passed" || prior == "failed" || prior == "cancelled" {
		return tx.Commit(ctx)
	}
	var outcome workflowOutcome
	if command.State == "failed" {
		outcome.State = "failed"
	} else if json.Unmarshal(command.Result, &outcome) != nil {
		return fmt.Errorf("invalid workflow result")
	}
	if outcome.State != "passed" && outcome.State != "failed" && outcome.State != "cancelled" {
		return fmt.Errorf("invalid workflow status")
	}
	if prior == "cancel_requested" {
		outcome.State = "cancelled"
	}
	var artifacts json.RawMessage
	if err := tx.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(jsonb_build_object('artifact_id',id,'name',name,'content_type',content_type,'sha256',sha256,'attempt_number',attempt_number) ORDER BY attempt_number,name),'[]'::jsonb) FROM workflow_artifacts WHERE session_id=$1`, sessionID).Scan(&artifacts); err != nil {
		return err
	}
	exitCode := 0
	if outcome.State == "failed" {
		exitCode = 1
	} else if outcome.State == "cancelled" {
		exitCode = 2
	}
	started := command.CreatedAt
	if command.DispatchedAt != nil {
		started = *command.DispatchedAt
	}
	report := map[string]any{"run_id": runID, "session_id": sessionID, "profile_id": profileID, "workflow": workflowName, "evidence_mode": evidenceMode, "state": outcome.State, "exit_code": exitCode, "steps": outcome.Steps, "started_at": started, "completed_at": command.CompletedAt, "artifacts": artifacts}
	report["attempt_number"] = attempt
	if outcome.State == "passed" {
		report["artifact_status"] = "complete"
	}
	if attempt == 2 && outcome.State == "failed" {
		report["failure_reason"] = "failed_after_retry"
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return err
	}
	suite := junitSuite{Name: sessionID.String(), Tests: len(outcome.Steps)}
	for _, step := range outcome.Steps {
		item := junitCase{Name: fmt.Sprintf("%d %s", step.Index, step.Action), Time: fmt.Sprintf("%.3f", float64(step.DurationMS)/1000)}
		if step.Status == "failed" {
			message := step.Error
			item.Failure = &message
			suite.Failures++
		}
		if step.Status == "skipped" {
			message := "Skipped"
			item.Skipped = &message
		}
		suite.Cases = append(suite.Cases, item)
	}
	if suite.Tests == 0 && outcome.State != "passed" {
		message := "Workflow did not complete"
		suite.Tests = 1
		suite.Failures = 1
		suite.Cases = append(suite.Cases, junitCase{Name: "workflow", Failure: &message, Time: "0"})
	}
	junit, err := xml.MarshalIndent(suite, "", "  ")
	if err != nil {
		return err
	}
	if err := storeWorkflowArtifact(ctx, tx, runID, &sessionID, "report.json", "application/json", raw); err != nil {
		return err
	}
	if err := storeWorkflowArtifact(ctx, tx, runID, &sessionID, "junit.xml", "application/xml", junit); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE workflow_sessions SET state=$2,result=$3,completed_at=now() WHERE id=$1`, sessionID, outcome.State, raw); err != nil {
		return err
	}
	if err := a.aggregateWorkflowRun(ctx, tx, runID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (a *API) aggregateWorkflowRun(ctx context.Context, tx pgx.Tx, runID uuid.UUID) error {
	// Child artifact inserts hold foreign-key KEY SHARE locks on the run.
	// Serialize aggregation without upgrading those locks to FOR UPDATE;
	// concurrent child completions otherwise deadlock each other.
	if _, err := tx.Exec(ctx, `SELECT id FROM workflow_runs WHERE id=$1 FOR NO KEY UPDATE`, runID); err != nil {
		return err
	}
	var active, failed, cancelled int
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE state IN ('queued','running','cancel_requested') OR rolling_state<>'done'),count(*) FILTER(WHERE state='failed'),count(*) FILTER(WHERE state='cancelled') FROM workflow_sessions WHERE run_id=$1`, runID).Scan(&active, &failed, &cancelled); err != nil {
		return err
	}
	state := "running"
	if active == 0 {
		state = "passed"
		if failed > 0 {
			state = "failed"
		} else if cancelled > 0 {
			state = "cancelled"
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE workflow_runs SET state=$2,completed_at=CASE WHEN $2='running' THEN NULL ELSE now() END WHERE id=$1`, runID, state); err != nil {
		return err
	}
	if active == 0 {
		var reports json.RawMessage
		if err := tx.QueryRow(ctx, `SELECT jsonb_agg(result ORDER BY id) FROM workflow_sessions WHERE run_id=$1`, runID).Scan(&reports); err != nil {
			return err
		}
		var created, completed time.Time
		if err := tx.QueryRow(ctx, `SELECT created_at,completed_at FROM workflow_runs WHERE id=$1`, runID).Scan(&created, &completed); err != nil {
			return err
		}
		aggregate, err := json.Marshal(map[string]any{"run_id": runID, "state": state, "started_at": created, "completed_at": completed, "sessions": reports})
		if err != nil {
			return err
		}
		if err := storeWorkflowArtifact(ctx, tx, runID, nil, "report.json", "application/json", aggregate); err != nil {
			return err
		}
		var childReports []struct {
			SessionID uuid.UUID `json:"session_id"`
			State     string    `json:"state"`
			Steps     []struct {
				Index      int    `json:"index"`
				Action     string `json:"action"`
				Status     string `json:"status"`
				Error      string `json:"error"`
				DurationMS int64  `json:"duration_ms"`
			} `json:"steps"`
		}
		if err := json.Unmarshal(reports, &childReports); err != nil {
			return err
		}
		parent := junitSuite{Name: runID.String()}
		for _, child := range childReports {
			for _, step := range child.Steps {
				item := junitCase{Name: fmt.Sprintf("%s / %d %s", child.SessionID, step.Index, step.Action), Time: fmt.Sprintf("%.3f", float64(step.DurationMS)/1000)}
				if step.Status == "failed" {
					message := step.Error
					item.Failure = &message
					parent.Failures++
				}
				if step.Status == "skipped" {
					message := "Skipped"
					item.Skipped = &message
				}
				parent.Cases = append(parent.Cases, item)
			}
			if len(child.Steps) == 0 && child.State != "passed" {
				message := "Session did not complete"
				parent.Cases = append(parent.Cases, junitCase{Name: child.SessionID.String(), Time: "0", Failure: &message})
				parent.Failures++
			}
		}
		parent.Tests = len(parent.Cases)
		xmlReport, err := xml.MarshalIndent(parent, "", "  ")
		if err != nil {
			return err
		}
		if err := storeWorkflowArtifact(ctx, tx, runID, nil, "junit.xml", "application/xml", xmlReport); err != nil {
			return err
		}
	}
	return nil
}

func (a *API) workerWorkflowStatus(w http.ResponseWriter, r *http.Request) {
	workerID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	commandID, err := routeID(r, "command_id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var state string
	var valid bool
	err = a.pool.QueryRow(r.Context(), `SELECT s.state,EXISTS(SELECT 1 FROM leases l WHERE l.profile_id=s.profile_id AND l.worker_id=s.worker_id AND l.state='active' AND l.expires_at>now()) FROM workflow_sessions s WHERE s.command_id=$1 AND s.worker_id=$2`, commandID, workerID).Scan(&state, &valid)
	if errors.Is(err, pgx.ErrNoRows) {
		var fenced bool
		if err := a.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM worker_commands WHERE id=$1 AND worker_id=$2 AND state='expired' AND last_error=$3)`, commandID, workerID, watchdogCommandError).Scan(&fenced); err == nil && fenced {
			httpx.WriteJSON(w, http.StatusOK, map[string]bool{"cancelled": true})
			return
		}
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "Workflow session not found.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if state == "queued" && valid {
		if _, err := a.pool.Exec(r.Context(), `UPDATE workflow_sessions SET state='running' WHERE command_id=$1 AND state='queued'`, commandID); err != nil {
			a.mapError(w, r, err)
			return
		}
		if _, err := a.pool.Exec(r.Context(), `UPDATE workflow_runs r SET state='running' FROM workflow_sessions s WHERE s.run_id=r.id AND s.command_id=$1 AND r.state='queued'`, commandID); err != nil {
			a.mapError(w, r, err)
			return
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"cancelled": !valid || state == "cancel_requested" || state == "cancelled"})
}

var artifactNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,120}$`)

func (a *API) workerWorkflowArtifact(w http.ResponseWriter, r *http.Request) {
	workerID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	commandID, err := routeID(r, "command_id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	name, contentType := r.Header.Get("X-Artifact-Name"), r.Header.Get("Content-Type")
	if !artifactNamePattern.MatchString(name) || (contentType != "image/png" && contentType != "video/mp4" && contentType != "text/plain") {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Invalid artifact name or type.")
		return
	}
	var runID, sessionID uuid.UUID
	var mode, state string
	err = a.pool.QueryRow(r.Context(), `SELECT run_id,id,evidence_mode,state FROM workflow_sessions WHERE command_id=$1 AND worker_id=$2`, commandID, workerID).Scan(&runID, &sessionID, &mode, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "Workflow session not found.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if state != "running" && state != "cancel_requested" || mode == "logs-only" && contentType != "text/plain" {
		httpx.Fail(w, r, http.StatusConflict, "state_conflict", "Artifact is not allowed for this session.")
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 100<<20))
	if err != nil || len(data) == 0 {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Invalid artifact body.")
		return
	}
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	// Recheck the command and session under lock after reading the upload;
	// a stale first attempt must never write evidence into the new attempt.
	if err := tx.QueryRow(r.Context(), `SELECT state FROM workflow_sessions WHERE id=$1 AND command_id=$2 AND worker_id=$3 FOR UPDATE`, sessionID, commandID, workerID).Scan(&state); err != nil || (state != "running" && state != "cancel_requested") {
		httpx.Fail(w, r, http.StatusConflict, "state_conflict", "Workflow attempt is no longer active.")
		return
	}
	if err := storeWorkflowArtifact(r.Context(), tx, runID, &sessionID, name, contentType, data); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]bool{"stored": true})
}

func (a *API) listRunArtifacts(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var exists bool
	if err := a.pool.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM workflow_runs WHERE id=$1 AND tenant_id=$2)`, id, principal.TenantID).Scan(&exists); err != nil {
		a.mapError(w, r, err)
		return
	}
	if !exists {
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "Workflow run not found.")
		return
	}
	rows, err := a.pool.Query(r.Context(), `SELECT a.id,a.session_id,a.name,a.content_type,a.sha256,a.size_bytes,a.expires_at,a.attempt_number FROM workflow_artifacts a JOIN workflow_runs r ON r.id=a.run_id WHERE a.run_id=$1 AND r.tenant_id=$2 AND a.expires_at>now() ORDER BY a.attempt_number,a.name,a.id`, id, principal.TenantID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var aid uuid.UUID
		var sid *uuid.UUID
		var name, kind, digest string
		var size int
		var attempt int
		var expires time.Time
		if err := rows.Scan(&aid, &sid, &name, &kind, &digest, &size, &expires, &attempt); err != nil {
			a.mapError(w, r, err)
			return
		}
		items = append(items, map[string]any{"id": aid, "session_id": sid, "name": name, "content_type": kind, "sha256": digest, "size_bytes": size, "expires_at": expires, "attempt_number": attempt})
	}
	if err := rows.Err(); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"artifacts": items})
}

func (a *API) downloadRunArtifact(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	runID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	artifactID, err := routeID(r, "artifact_id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var name, kind, digest string
	var data []byte
	var key *string
	err = a.pool.QueryRow(r.Context(), `SELECT a.name,a.content_type,a.content,a.storage_key,a.sha256 FROM workflow_artifacts a JOIN workflow_runs r ON r.id=a.run_id WHERE a.run_id=$1 AND r.tenant_id=$2 AND a.id=$3 AND a.expires_at>now()`, runID, principal.TenantID, artifactID).Scan(&name, &kind, &data, &key, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "Artifact not found.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if key != nil {
		store, err := configuredArtifactStore()
		if err != nil || store == nil {
			httpx.Fail(w, r, http.StatusServiceUnavailable, "artifact_unavailable", "S3 artifact storage is not available.")
			return
		}
		data, err = store.get(r.Context(), *key, digest)
		if err != nil {
			httpx.Fail(w, r, http.StatusBadGateway, "artifact_unavailable", "Artifact could not be retrieved or verified.")
			return
		}
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(name, `"`, "")+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
