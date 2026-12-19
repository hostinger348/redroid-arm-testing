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
	var key *string
	store, err := configuredArtifactStore()
	if err != nil {
		return err
	}
	if store != nil {
		var tenantID uuid.UUID
		if err := conn.QueryRow(ctx, `SELECT tenant_id FROM workflow_runs WHERE id=$1`, runID).Scan(&tenantID); err != nil {
			return err
		}
		prefix := tenantID.String() + "/" + runID.String() + "/"
		if sessionID != nil {
			prefix += sessionID.String() + "/"
		}
		object := prefix + sha + "-" + name
		if err := store.put(ctx, object, contentType, data); err != nil {
			return err
		}
		key = &object
		data = nil
	}
	_, err = conn.Exec(ctx, `INSERT INTO workflow_artifacts(run_id,session_id,name,content_type,content,storage_key,size_bytes,sha256) VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(run_id,session_id,name) DO UPDATE SET content_type=excluded.content_type,content=excluded.content,storage_key=excluded.storage_key,size_bytes=excluded.size_bytes,sha256=excluded.sha256`, runID, sessionID, name, contentType, data, key, size, sha)
	return err
}

func (a *API) applyWorkflowResult(ctx context.Context, command worker.Command) error {
	if command.Type != "workflow.run" {
		return nil
	}
	tx, err := db.Begin(ctx, a.pool)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var sessionID, runID, profileID uuid.UUID
	var prior string
	err = tx.QueryRow(ctx, `SELECT id,run_id,profile_id,state FROM workflow_sessions WHERE command_id=$1 AND worker_id=$2 FOR UPDATE`, command.ID, command.WorkerID).Scan(&sessionID, &runID, &profileID, &prior)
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
	report := map[string]any{"run_id": runID, "session_id": sessionID, "profile_id": profileID, "state": outcome.State, "steps": outcome.Steps, "completed_at": command.CompletedAt}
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
	if _, err := tx.Exec(ctx, `SELECT id FROM workflow_runs WHERE id=$1 FOR UPDATE`, runID); err != nil {
		return err
	}
	var active, failed, cancelled int
	if err := tx.QueryRow(ctx, `SELECT count(*) FILTER(WHERE state IN ('queued','running','cancel_requested')),count(*) FILTER(WHERE state='failed'),count(*) FILTER(WHERE state='cancelled') FROM workflow_sessions WHERE run_id=$1`, runID).Scan(&active, &failed, &cancelled); err != nil {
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
		aggregate, err := json.Marshal(map[string]any{"run_id": runID, "state": state, "sessions": reports})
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
	return tx.Commit(ctx)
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
	if err := storeWorkflowArtifact(r.Context(), a.pool, runID, &sessionID, name, contentType, data); err != nil {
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
	rows, err := a.pool.Query(r.Context(), `SELECT a.id,a.session_id,a.name,a.content_type,a.sha256,a.size_bytes FROM workflow_artifacts a JOIN workflow_runs r ON r.id=a.run_id WHERE a.run_id=$1 AND r.tenant_id=$2 ORDER BY a.name,a.id`, id, principal.TenantID)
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
		if err := rows.Scan(&aid, &sid, &name, &kind, &digest, &size); err != nil {
			a.mapError(w, r, err)
			return
		}
		items = append(items, map[string]any{"id": aid, "session_id": sid, "name": name, "content_type": kind, "sha256": digest, "size_bytes": size})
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
	err = a.pool.QueryRow(r.Context(), `SELECT a.name,a.content_type,a.content,a.storage_key,a.sha256 FROM workflow_artifacts a JOIN workflow_runs r ON r.id=a.run_id WHERE a.run_id=$1 AND r.tenant_id=$2 AND a.id=$3`, runID, principal.TenantID, artifactID).Scan(&name, &kind, &data, &key, &digest)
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
