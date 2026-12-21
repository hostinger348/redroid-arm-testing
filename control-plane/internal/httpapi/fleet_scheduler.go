package httpapi

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/profile"
	"github.com/zelodroid/control-plane/internal/telemetry"
)

type rollingRun struct {
	id, tenant     uuid.UUID
	parallel, warm int
}
type rollingItem struct {
	id, profile                          uuid.UUID
	worker, command, health, install     *uuid.UUID
	stage, state, deviceState, key, kind string
	payload, installPayload              json.RawMessage
	warmSince, warmChecked               *time.Time
	stopAttempts                         int
}

func (a *API) MaintainFleetScheduler(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := a.AdvanceFleetScheduler(ctx); err != nil && ctx.Err() == nil {
			a.logger.Warn("fleet scheduler tick failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// A session-level advisory lock allows one scheduler across API processes. The
// database queue and profile lifecycle records survive process restarts.
func (a *API) AdvanceFleetScheduler(ctx context.Context) error {
	conn, err := a.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext('zelodroid-rolling-fleet'))`).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return nil
	}
	defer func() {
		release, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, err := conn.Exec(release, `SELECT pg_advisory_unlock(hashtext('zelodroid-rolling-fleet'))`)
		if err != nil {
			_ = conn.Conn().Close(release)
		}
	}()
	// Lost workers are excluded immediately from placement. Existing leases
	// stay fenced until the local watchdog confirms teardown on reconnect.
	if _, err := conn.Exec(ctx, `UPDATE workers SET status='offline' WHERE status='online' AND enrolled_at IS NOT NULL AND (last_heartbeat_at IS NULL OR last_heartbeat_at<now()-interval '30 seconds')`); err != nil {
		return err
	}
	rows, err := a.pool.Query(ctx, `SELECT id,tenant_id,rolling_parallel,warm_pool_per_key FROM workflow_runs WHERE rolling_parallel IS NOT NULL AND completed_at IS NULL ORDER BY created_at,id`)
	if err != nil {
		return err
	}
	var runs []rollingRun
	for rows.Next() {
		var run rollingRun
		if err := rows.Scan(&run.id, &run.tenant, &run.parallel, &run.warm); err != nil {
			rows.Close()
			return err
		}
		runs = append(runs, run)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var failures []error
	for _, run := range runs {
		if err := a.advanceRollingRun(ctx, run); err != nil {
			failures = append(failures, fmt.Errorf("rolling fleet run %s: %w", run.id, err))
		}
	}
	return errors.Join(failures...)
}

func (a *API) rollingItems(ctx context.Context, runID uuid.UUID) ([]rollingItem, error) {
	rows, err := a.pool.Query(ctx, `SELECT s.id,s.profile_id,s.worker_id,s.command_id,s.health_command_id,s.rolling_state,s.state,p.state,COALESCE(p.android_version,0)::text||':'||COALESCE(p.identity->>'hardware_profile_id',p.identity->>'model',p.identity->'device'->>'model','default'),s.capture_kind,s.dispatch_payload,s.warm_since,s.warm_checked_at,s.stop_attempts,s.install_command_id,s.install_payload FROM workflow_sessions s JOIN profiles p ON p.id=s.profile_id WHERE s.run_id=$1 AND s.rolling_state<>'done' ORDER BY s.batch_position,s.id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []rollingItem
	for rows.Next() {
		var item rollingItem
		if err := rows.Scan(&item.id, &item.profile, &item.worker, &item.command, &item.health, &item.stage, &item.state, &item.deviceState, &item.key, &item.kind, &item.payload, &item.warmSince, &item.warmChecked, &item.stopAttempts, &item.install, &item.installPayload); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (a *API) advanceRollingRun(ctx context.Context, run rollingRun) error {
	items, err := a.rollingItems(ctx, run.id)
	if err != nil {
		return err
	}
	for _, item := range items {
		if err := a.reconcileRollingItem(ctx, run, item); err != nil {
			return err
		}
	}
	items, err = a.rollingItems(ctx, run.id)
	if err != nil {
		return err
	}
	executing := 0
	for _, item := range items {
		if item.stage == "executing" || item.stage == "installing" || item.stage == "stopping" {
			executing++
		}
	}
	for _, item := range items {
		if executing >= run.parallel {
			break
		}
		if item.stage != "warm" || item.state != "queued" || item.health != nil {
			continue
		}
		if err := a.dispatchRollingItem(ctx, run, item); err != nil {
			return err
		}
		executing++
	}
	items, err = a.rollingItems(ctx, run.id)
	if err != nil {
		return err
	}
	preparing := 0
	warmByKey := map[string]int{}
	for _, item := range items {
		if item.stage == "warming" || item.stage == "warm" || item.stage == "evicting" {
			preparing++
			warmByKey[item.key]++
		}
	}
	for _, item := range items {
		if item.stage != "waiting" || item.state != "queued" {
			continue
		}
		if executing+preparing >= run.parallel && warmByKey[item.key] >= run.warm {
			continue
		}
		result, err := a.profiles.StartForFleet(telemetry.FromPayload(ctx, item.payload), run.tenant, item.profile, run.id)
		if errors.Is(err, profile.ErrWorkerUnavailable) {
			continue
		}
		if err != nil {
			return err
		}
		if _, err := a.pool.Exec(ctx, `UPDATE workflow_sessions SET rolling_state='warming',worker_id=$2 WHERE id=$1 AND rolling_state='waiting'`, item.id, result.Lease.WorkerID); err != nil {
			return err
		}
		preparing++
		warmByKey[item.key]++
	}
	return nil
}

func (a *API) reconcileRollingItem(ctx context.Context, run rollingRun, item rollingItem) error {
	ctx = telemetry.FromPayload(ctx, item.payload)
	// A crash between committing the lease and advancing the queue is recoverable.
	if item.stage == "waiting" && item.deviceState != "stopped" {
		if _, err := a.pool.Exec(ctx, `UPDATE workflow_sessions SET rolling_state='warming',worker_id=(SELECT worker_id FROM leases WHERE profile_id=$2 AND state='active') WHERE id=$1`, item.id, item.profile); err != nil {
			return err
		}
		item.stage = "warming"
	}
	if item.state == "cancel_requested" && item.command == nil {
		stage := "stopping"
		if item.deviceState == "stopped" {
			stage = "done"
		}
		return a.finishUndispatched(ctx, run, item, "cancelled", stage, "batch cancelled before dispatch")
	}
	switch item.stage {
	case "waiting":
		return nil
	case "warming":
		if item.deviceState == "running" {
			_, err := a.pool.Exec(ctx, `UPDATE workflow_sessions SET rolling_state='warm',warm_since=now(),warm_checked_at=now() WHERE id=$1`, item.id)
			return err
		}
		if item.deviceState == "failed" {
			return a.finishUndispatched(ctx, run, item, "failed", "stopping", "profile boot failed")
		}
	case "warm":
		if item.deviceState != "running" || item.warmSince == nil || time.Since(*item.warmSince) >= 30*time.Minute {
			_, err := a.pool.Exec(ctx, `UPDATE workflow_sessions SET rolling_state='evicting',stop_attempts=0 WHERE id=$1`, item.id)
			return err
		}
		if item.health != nil {
			command, err := a.workers.GetCommand(ctx, *item.worker, *item.health)
			if err != nil {
				return err
			}
			switch command.State {
			case "succeeded":
				_, err = a.pool.Exec(ctx, `UPDATE workflow_sessions SET health_command_id=NULL,warm_checked_at=now() WHERE id=$1`, item.id)
			case "failed", "expired":
				_, err = a.pool.Exec(ctx, `UPDATE workflow_sessions SET rolling_state='evicting',stop_attempts=0 WHERE id=$1`, item.id)
			}
			return err
		}
		if item.warmChecked == nil || time.Since(*item.warmChecked) >= time.Minute {
			tx, err := a.pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			command, err := a.workers.EnqueueCommandOn(ctx, tx, *item.worker, "device.health", map[string]any{"device_id": item.profile})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE workflow_sessions SET health_command_id=$2 WHERE id=$1`, item.id, command.ID); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
	case "installing":
		command, err := a.workers.GetCommand(ctx, *item.worker, *item.install)
		if err != nil {
			return err
		}
		if command.State == "succeeded" {
			return a.dispatchRollingItem(ctx, run, item)
		}
		if command.State == "failed" || command.State == "expired" {
			return a.finishUndispatched(ctx, run, item, "failed", "stopping", "batch APK installation failed")
		}
	case "executing":
		if item.state == "passed" || item.state == "failed" || item.state == "cancelled" {
			_, err := a.pool.Exec(ctx, `UPDATE workflow_sessions SET rolling_state='stopping' WHERE id=$1`, item.id)
			return err
		}
		if item.command != nil && item.worker != nil {
			command, err := a.workers.GetCommand(ctx, *item.worker, *item.command)
			if err != nil {
				return err
			}
			if command.State == "expired" {
				return a.finishUndispatched(ctx, run, item, "failed", "stopping", "workflow command expired")
			}
		}
	case "stopping", "evicting":
		if item.deviceState == "stopped" {
			if item.stage == "evicting" {
				_, err := a.pool.Exec(ctx, `UPDATE workflow_sessions SET rolling_state='waiting',worker_id=NULL,health_command_id=NULL,warm_since=NULL,warm_checked_at=NULL,stop_attempts=0 WHERE id=$1`, item.id)
				return err
			}
			tx, err := a.pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `UPDATE workflow_sessions SET rolling_state='done' WHERE id=$1`, item.id); err != nil {
				return err
			}
			if err := a.aggregateWorkflowRun(ctx, tx, run.id); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
		if item.deviceState != "stopping" && item.stopAttempts < 2 {
			if _, err := a.profiles.StopForFleet(ctx, run.tenant, item.profile, run.id); err != nil {
				return err
			}
			_, err := a.pool.Exec(ctx, `UPDATE workflow_sessions SET stop_attempts=stop_attempts+1 WHERE id=$1`, item.id)
			return err
		}
	}
	return nil
}

func (a *API) dispatchRollingItem(ctx context.Context, run rollingRun, item rollingItem) error {
	ctx = telemetry.FromPayload(ctx, item.payload)
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var workerID uuid.UUID
	var state string
	var evidenceMode string
	var retentionDays *int
	if err := tx.QueryRow(ctx, `SELECT l.worker_id,s.state,s.evidence_mode,s.retention_days FROM workflow_sessions s JOIN profiles p ON p.id=s.profile_id JOIN leases l ON l.profile_id=p.id AND l.tenant_id=p.tenant_id WHERE s.id=$1 AND s.rolling_state IN ('warm','installing') AND p.state='running' AND l.state='active' AND l.expires_at>now() FOR UPDATE OF s`, item.id).Scan(&workerID, &state, &evidenceMode, &retentionDays); err != nil {
		return err
	}
	if state != "queued" {
		return nil
	}
	// A queued workload may have been submitted before the policy selected at
	// boot was published or rolled back. Recheck the actual lease policy.
	limits, err := policyLimitsForProfile(ctx, tx, run.tenant, item.profile)
	if err != nil {
		return err
	}
	var install struct {
		PackageName string `json:"package_name"`
	}
	if len(item.installPayload) > 0 && string(item.installPayload) != "null" {
		if err = json.Unmarshal(item.installPayload, &install); err != nil {
			return err
		}
	}
	if limits.Retention.MaxDays > 0 && (retentionDays == nil || *retentionDays > limits.Retention.MaxDays) {
		if _, err = tx.Exec(ctx, `UPDATE workflow_sessions SET retention_days=LEAST($2,(SELECT artifact_retention_days FROM tenants WHERE id=$3)) WHERE id=$1`, item.id, limits.Retention.MaxDays, run.tenant); err != nil {
			return err
		}
	}
	if (limits.Evidence.AllowedModes != nil && !slices.Contains(limits.Evidence.AllowedModes, evidenceMode)) || (install.PackageName != "" && !limits.permitsApp(install.PackageName)) {
		if err = tx.Commit(ctx); err != nil {
			return err
		}
		return a.finishUndispatched(ctx, run, item, "failed", "stopping", "queued workload excluded by the environment policy applied at boot")
	}
	if item.stage == "warm" && len(item.installPayload) > 0 && string(item.installPayload) != "null" {
		command, err := a.workers.EnqueueCommandOn(ctx, tx, workerID, "apps.install", item.installPayload)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE workflow_sessions SET rolling_state='installing',install_command_id=$2 WHERE id=$1`, item.id, command.ID); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	command, err := a.workers.EnqueueCommandOn(ctx, tx, workerID, item.kind, item.payload)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE workflow_sessions SET rolling_state='executing',worker_id=$2,command_id=$3 WHERE id=$1`, item.id, workerID, command.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE workflow_runs SET state='running' WHERE id=$1`, run.id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (a *API) finishUndispatched(ctx context.Context, run rollingRun, item rollingItem, state, stage, reason string) error {
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var current string
	var attempt int
	if err := tx.QueryRow(ctx, `SELECT state,attempt_number FROM workflow_sessions WHERE id=$1 FOR UPDATE`, item.id).Scan(&current, &attempt); err != nil {
		return err
	}
	if current == "passed" || current == "failed" || current == "cancelled" {
		return nil
	}
	if current == "cancel_requested" {
		state, reason = "cancelled", "batch cancelled before dispatch"
	}
	exitCode := 1
	if state == "cancelled" {
		exitCode = 2
	}
	fields := map[string]any{"run_id": run.id, "session_id": item.id, "profile_id": item.profile, "state": state, "exit_code": exitCode, "steps": []any{}, "error": reason, "completed_at": time.Now().UTC(), "attempt_number": attempt}
	if attempt == 2 && state == "failed" {
		fields["failure_reason"] = "failed_after_retry"
	}
	result, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE workflow_sessions SET state=$2,rolling_state=$3,result=$4,completed_at=now() WHERE id=$1`, item.id, state, stage, result); err != nil {
		return err
	}
	if err := storeWorkflowArtifact(ctx, tx, run.id, &item.id, "report.json", "application/json", result); err != nil {
		return fmt.Errorf("record undispatched report: %w", err)
	}
	suite := junitSuite{Name: item.id.String(), Tests: 1, Failures: 1, Cases: []junitCase{{Name: "workflow", Time: "0", Failure: &reason}}}
	junit, err := xml.MarshalIndent(suite, "", "  ")
	if err != nil {
		return err
	}
	if err := storeWorkflowArtifact(ctx, tx, run.id, &item.id, "junit.xml", "application/xml", junit); err != nil {
		return err
	}
	if err := a.aggregateWorkflowRun(ctx, tx, run.id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
