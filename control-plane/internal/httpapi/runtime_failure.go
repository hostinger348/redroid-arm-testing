package httpapi

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/zelodroid/control-plane/internal/events"
	"github.com/zelodroid/control-plane/internal/httpx"
	"github.com/zelodroid/control-plane/internal/lease"
	"github.com/zelodroid/control-plane/internal/profile"
)

const watchdogCommandError = "runtime removed by watchdog"

// workerRuntimeFailure accepts only a confirmed cleanup for the worker's
// exact active lease. Delayed reports from an old runtime are idempotent and
// cannot affect a newly assigned profile or another worker.
func (a *API) workerRuntimeFailure(w http.ResponseWriter, r *http.Request) {
	workerID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var request struct {
		DeviceID       uuid.UUID `json:"device_id"`
		LeaseID        uuid.UUID `json:"lease_id"`
		Reason         string    `json:"reason"`
		Removed        bool      `json:"removed"`
		Attempt        int       `json:"attempt_number"`
		Country        string    `json:"expected_country"`
		RetryAvailable bool      `json:"retry_available"`
		EgressIP       string    `json:"egress_ip,omitempty"`
	}
	if err := httpx.DecodeJSON(w, r, &request); err != nil || request.DeviceID == uuid.Nil || request.LeaseID == uuid.Nil || !request.Removed {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Confirmed runtime removal and a lease are required.")
		return
	}
	switch request.Reason {
	case "gateway_heartbeat_lost", "phone_unavailable", "adb_unavailable", "appium_unavailable", "startup_interrupted", "normal_stop", "runtime_start_failed", "identity_leak":
	default:
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Unknown runtime failure reason.")
		return
	}
	if request.Reason == "identity_leak" && net.ParseIP(request.EgressIP) == nil {
		httpx.Fail(w, r, 400, "invalid_request", "Observed egress IP required for confirmed identity leak.")
		return
	}
	ctx := r.Context()
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	// Serialize recovery with the rolling scheduler's state transitions.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('zelodroid-rolling-fleet'))`); err != nil {
		a.mapError(w, r, err)
		return
	}
	var tenantID uuid.UUID
	var profileState string
	var identity []byte
	if err := tx.QueryRow(ctx, `SELECT tenant_id,state,identity FROM profiles WHERE id=$1 FOR UPDATE`, request.DeviceID).Scan(&tenantID, &profileState, &identity); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.WriteJSON(w, http.StatusOK, map[string]bool{"accepted": false})
			return
		}
		a.mapError(w, r, err)
		return
	}
	var assigned uuid.UUID
	err = tx.QueryRow(ctx, `SELECT id FROM leases WHERE profile_id=$1 AND tenant_id=$2 AND worker_id=$3 AND id=$4 AND state='active' FOR UPDATE`, request.DeviceID, tenantID, workerID, request.LeaseID).Scan(&assigned)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.WriteJSON(w, http.StatusOK, map[string]bool{"accepted": false})
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	var retryAllowed bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT (payload->'environment_policy'->'network_policy'->>'retry_enabled')::boolean FROM worker_commands WHERE worker_id=$1 AND payload->>'lease_id'=$2 AND type IN ('device.start','device.restart','backup.restore') ORDER BY created_at DESC LIMIT 1),true)`, workerID, request.LeaseID.String()).Scan(&retryAllowed); err != nil {
		a.mapError(w, r, err)
		return
	}
	if request.Reason == "identity_leak" {
		if err := recordIdentityIncident(ctx, tx, tenantID, request.DeviceID, request.LeaseID, net.ParseIP(request.EgressIP).String()); err != nil {
			a.mapError(w, r, err)
			return
		}
	}
	next := "failed"
	if profileState == "stopping" && request.Reason != "identity_leak" {
		next = "stopped"
	}
	if _, err := tx.Exec(ctx, `UPDATE profiles SET state=$2 WHERE id=$1`, request.DeviceID, next); err != nil {
		a.mapError(w, r, err)
		return
	}
	if _, err := lease.NewManager(a.pool, a.cfg.LeaseTTL).ReleaseActive(ctx, tx, tenantID, request.DeviceID); err != nil {
		a.mapError(w, r, err)
		return
	}
	if _, err := tx.Exec(ctx, `UPDATE worker_commands SET state='expired',last_error=$3,completed_at=now() WHERE worker_id=$1 AND payload->>'device_id'=$2 AND state IN ('pending','dispatched')`, workerID, request.DeviceID.String(), watchdogCommandError); err != nil {
		a.mapError(w, r, err)
		return
	}
	// Expired commands are fenced from late result delivery. Complete the
	// corresponding snapshot jobs now, in the cleanup transaction.
	if _, err := tx.Exec(ctx, `UPDATE backups SET state='failed',completed_at=now() WHERE profile_id=$1 AND state='running' AND command_id IN (SELECT id FROM worker_commands WHERE worker_id=$2 AND state='expired' AND last_error=$3)`, request.DeviceID, workerID, watchdogCommandError); err != nil {
		a.mapError(w, r, err)
		return
	}
	if _, err := tx.Exec(ctx, `UPDATE restores SET state='failed',completed_at=now() WHERE profile_id=$1 AND state='running' AND command_id IN (SELECT id FROM worker_commands WHERE worker_id=$2 AND state='expired' AND last_error=$3)`, request.DeviceID, workerID, watchdogCommandError); err != nil {
		a.mapError(w, r, err)
		return
	}
	var sessionID, runID uuid.UUID
	var sessionState string
	var rolling *string
	var attempt int
	var previousCommand *uuid.UUID
	err = tx.QueryRow(ctx, `SELECT id,run_id,state,rolling_state,attempt_number,command_id FROM workflow_sessions WHERE profile_id=$1 AND worker_id=$2 AND state IN ('queued','running','cancel_requested') FOR UPDATE`, request.DeviceID, workerID).Scan(&sessionID, &runID, &sessionState, &rolling, &attempt, &previousCommand)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		a.mapError(w, r, err)
		return
	}
	if err == nil {
		retry := retryAllowed && request.Reason != "identity_leak" && request.RetryAvailable && request.Attempt == 1 && attempt == 1 && sessionState != "cancel_requested" && profileState != "stopping" && profile.RetryIdentityCompatible(identity, request.Country)
		var directKind *string
		var directPayload json.RawMessage
		if retry && rolling == nil {
			// A directly dispatched session can also recover. Its original
			// immutable worker payload becomes the queued retry workload.
			if previousCommand == nil {
				retry = false
			} else {
				var kind string
				err := tx.QueryRow(ctx, `SELECT type,payload FROM worker_commands WHERE id=$1 AND worker_id=$2 AND type IN ('workflow.run','script.run')`, *previousCommand, workerID).Scan(&kind, &directPayload)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					a.mapError(w, r, err)
					return
				}
				if err != nil {
					retry = false
				} else {
					directKind = &kind
				}
			}
		}
		state, exitCode := "failed", 1
		if sessionState == "cancel_requested" && request.Reason != "identity_leak" {
			state, exitCode = "cancelled", 2
		}
		reportFields := map[string]any{"run_id": runID, "session_id": sessionID, "profile_id": request.DeviceID, "state": state, "exit_code": exitCode, "steps": []any{}, "error": request.Reason, "completed_at": time.Now().UTC(), "attempt_number": attempt}
		if retry {
			reportFields["artifact_status"] = "partial"
		}
		if attempt == 2 && state == "failed" {
			reportFields["failure_reason"] = "failed_after_retry"
		}
		if request.Reason == "identity_leak" {
			reportFields["failure_reason"] = "failed_identity_leak"
		}
		report, _ := json.Marshal(reportFields)
		suite := junitSuite{Name: sessionID.String(), Tests: 1, Failures: 1, Cases: []junitCase{{Name: "runtime", Time: "0", Failure: &request.Reason}}}
		junit, err := xml.MarshalIndent(suite, "", "  ")
		if err != nil {
			a.mapError(w, r, err)
			return
		}
		if err := storeWorkflowArtifact(ctx, tx, runID, &sessionID, "report.json", "application/json", report); err != nil {
			a.mapError(w, r, err)
			return
		}
		if err := storeWorkflowArtifact(ctx, tx, runID, &sessionID, "junit.xml", "application/xml", junit); err != nil {
			a.mapError(w, r, err)
			return
		}
		if retry {
			if _, err := tx.Exec(ctx, `UPDATE profiles SET state='stopped' WHERE id=$1`, request.DeviceID); err != nil {
				a.mapError(w, r, err)
				return
			}
			if directKind != nil {
				if _, err := tx.Exec(ctx, `UPDATE workflow_runs SET rolling_parallel=COALESCE(rolling_parallel,1),state='running',completed_at=NULL WHERE id=$1`, runID); err != nil {
					a.mapError(w, r, err)
					return
				}
				if _, err := tx.Exec(ctx, `UPDATE workflow_sessions SET capture_kind=$2,dispatch_payload=$3 WHERE id=$1`, sessionID, *directKind, directPayload); err != nil {
					a.mapError(w, r, err)
					return
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE workflow_sessions SET attempt_number=2,state='queued',rolling_state='waiting',worker_id=NULL,command_id=NULL,health_command_id=NULL,install_command_id=NULL,warm_since=NULL,warm_checked_at=NULL,stop_attempts=0,result=NULL,completed_at=NULL WHERE id=$1`, sessionID); err != nil {
				a.mapError(w, r, err)
				return
			}
		} else {
			if rolling != nil {
				stage := "done"
				rolling = &stage
			}
			if _, err := tx.Exec(ctx, `UPDATE workflow_sessions SET state=$2,rolling_state=$3,result=$4,completed_at=now() WHERE id=$1`, sessionID, state, rolling, report); err != nil {
				a.mapError(w, r, err)
				return
			}
			if err := a.aggregateWorkflowRun(ctx, tx, runID); err != nil {
				a.mapError(w, r, err)
				return
			}
		}
	}
	if _, err := events.Publish(ctx, tx, tenantID, "device."+next, map[string]any{"device_id": request.DeviceID, "lease_id": request.LeaseID, "reason": request.Reason}); err != nil {
		a.mapError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"accepted": true})
}
