package httpapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/zelodroid/control-plane/internal/lease"
	"github.com/zelodroid/control-plane/internal/provider"
)

type providerSession struct {
	ID, Tenant, Profile                 uuid.UUID
	Connection                          provider.Connection
	Status                              string
	RunID                               *int64
	Worker, Restore, Checkpoint         *uuid.UUID
	Accepted, Warning, Expires, Cleanup *time.Time
	Created, Updated                    time.Time
	Canceled                            bool
}

func (a *API) MaintainProviderSessions(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if err := a.AdvanceProviderSessions(ctx); err != nil && ctx.Err() == nil {
			a.logger.Warn("provider reconciliation failed", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *API) AdvanceProviderSessions(ctx context.Context) error {
	if !a.providerConfigured() {
		return nil
	}
	rows, err := a.pool.Query(ctx, `SELECT id FROM provider_sessions WHERE status NOT IN ('completed','failed') ORDER BY created_at LIMIT 100`)
	if err != nil {
		return err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if err = a.reconcileProviderSession(ctx, id); err != nil {
			failures = append(failures, fmt.Errorf("session %s: %w", id, err))
		}
	}
	return errors.Join(failures...)
}

func (a *API) reconcileProviderSession(ctx context.Context, id uuid.UUID) error {
	// A session-level advisory lock serializes reconciliation across processes,
	// while profile and backup services retain their own transactional locks.
	conn, err := a.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var locked bool
	if err = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1,0))`, "provider:"+id.String()).Scan(&locked); err != nil || !locked {
		return err
	}
	defer func() {
		unlock, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(unlock, `SELECT pg_advisory_unlock(hashtextextended($1,0))`, "provider:"+id.String()); err != nil {
			_ = conn.Conn().Close(unlock)
		}
	}()
	var s providerSession
	s.ID = id
	err = conn.QueryRow(ctx, `SELECT tenant_id,profile_id,repository,workflow,git_ref,status,run_id,worker_id,restore_backup_id,checkpoint_id,accepted_at,warning_at,expires_at,cleanup_deadline,created_at,updated_at,cancel_requested FROM provider_sessions WHERE id=$1`, id).Scan(&s.Tenant, &s.Profile, &s.Connection.Repository, &s.Connection.Workflow, &s.Connection.Ref, &s.Status, &s.RunID, &s.Worker, &s.Restore, &s.Checkpoint, &s.Accepted, &s.Warning, &s.Expires, &s.Cleanup, &s.Created, &s.Updated, &s.Canceled)
	if err != nil {
		return err
	}
	if s.Status == "completed" || s.Status == "failed" {
		return nil
	}
	if s.Connection.Repository != a.providerRepository || s.Connection.Workflow != a.providerWorkflow || s.Connection.Ref != a.providerRef {
		return errors.New("session uses a provider connection no longer approved")
	}
	update := func(state, detail string) error {
		_, err := conn.Exec(ctx, `UPDATE provider_sessions SET status=$2,last_error=NULLIF($3,''),updated_at=now() WHERE id=$1`, id, state, detail)
		return err
	}
	if s.Status == "pending" {
		if s.Canceled {
			return a.finishProviderSession(ctx, s, false, "Canceled before allocation")
		}
		if err = update("dispatching", ""); err != nil {
			return err
		}
		run, err := a.githubProvider.Dispatch(ctx, s.Connection, id)
		if errors.Is(err, provider.ErrDispatchUnknown) {
			return update("dispatching", "Dispatch outcome unknown; reconciling exact run title")
		}
		if err != nil {
			return a.finishProviderSession(ctx, s, false, "Workflow dispatch rejected")
		}
		_, err = conn.Exec(ctx, `UPDATE provider_sessions SET run_id=$2,status='dispatched',updated_at=now() WHERE id=$1`, id, run)
		return err
	}
	if s.RunID == nil {
		run, err := a.githubProvider.Find(ctx, s.Connection, id)
		if err != nil {
			return err
		}
		if run == 0 {
			if a.now().Sub(s.Created) > 20*time.Minute {
				return update("orphaned", "Dispatch outcome remains uncertain; awaiting run reconciliation")
			}
			return nil
		}
		_, err = conn.Exec(ctx, `UPDATE provider_sessions SET run_id=$2,status='dispatched',updated_at=now() WHERE id=$1`, id, run)
		return err
	}
	run, err := a.githubProvider.Status(ctx, s.Connection, *s.RunID)
	if err != nil {
		return err
	}
	if run.Title != "ZeloDroid session "+id.String() || run.Event != "workflow_dispatch" {
		return update("orphaned", "Unexpected workflow run identity")
	}
	if run.Attempt > 1 {
		// Reruns cannot own the original lease. Cancel an active rerun, then
		// release the original allocation only after GitHub confirms termination.
		if run.Status == "completed" {
			return a.finishProviderSession(ctx, s, false, "Unexpected workflow rerun ended")
		}
		if s.Status == "orphaned" && a.now().Sub(s.Updated) < 30*time.Second {
			return nil
		}
		if err = a.githubProvider.Cancel(ctx, s.Connection, *s.RunID); err != nil {
			return err
		}
		return update("orphaned", "Unexpected workflow rerun; waiting for confirmed remote cleanup")
	}
	var profileState string
	if err = conn.QueryRow(ctx, `SELECT state FROM profiles WHERE id=$1 AND tenant_id=$2`, s.Profile, s.Tenant).Scan(&profileState); err != nil {
		return err
	}
	if run.Status == "completed" {
		var saved bool
		if s.Checkpoint != nil {
			if err = conn.QueryRow(ctx, `SELECT state='completed' AND artifact_uploaded FROM backups WHERE id=$1`, *s.Checkpoint).Scan(&saved); err != nil {
				return err
			}
		}
		return a.finishProviderSession(ctx, s, saved && profileState == "stopped", "Remote run ended")
	}
	now := a.now()
	if s.Status == "dispatched" {
		if s.Canceled || now.Sub(s.Created) > 20*time.Minute {
			if err = a.githubProvider.Cancel(ctx, s.Connection, *s.RunID); err != nil {
				return err
			}
			return update("cleanup", "")
		}
		return nil
	}
	if s.Status == "orphaned" || s.Status == "cleanup" {
		if s.Cleanup == nil || !s.Cleanup.After(now) {
			if err = a.githubProvider.Cancel(ctx, s.Connection, *s.RunID); err != nil {
				return err
			}
			return update("orphaned", "Waiting for confirmed remote cleanup")
		}
		return nil
	}
	if s.Expires == nil || s.Warning == nil {
		return errors.New("accepted provider session is missing its deadline")
	}
	if !s.Expires.After(now) {
		if profileState == "running" || profileState == "starting" || profileState == "failed" {
			_, _ = a.profiles.Stop(ctx, s.Tenant, s.Profile)
		}
		// Runner-side deadline is independent of control-plane availability.
		// Wait for confirmed remote completion before releasing the lease.
		if err = a.githubProvider.Cancel(ctx, s.Connection, *s.RunID); err != nil {
			return err
		}
		return update("cleanup", "Lease expired")
	}
	if s.Status == "claimed" || s.Status == "starting" {
		if s.Canceled || !s.Warning.After(now) {
			if err = a.githubProvider.Cancel(ctx, s.Connection, *s.RunID); err != nil {
				return err
			}
			return update("cleanup", "Canceled before device ready")
		}
		if profileState == "running" {
			return update("running", "")
		}
		if profileState == "starting" || profileState == "provisioning" {
			return update("starting", "")
		}
		if profileState == "failed" {
			if err = a.githubProvider.Cancel(ctx, s.Connection, *s.RunID); err != nil {
				return err
			}
			return update("cleanup", "Profile startup failed")
		}
		if s.Worker == nil {
			return nil
		}
		var ready bool
		if err = conn.QueryRow(ctx, `SELECT status='online' AND architecture='arm64' AND capabilities @> '{"multi_profile_runtime":true,"network_isolation":true,"snapshot_runtime":true}'::jsonb FROM workers WHERE id=$1`, *s.Worker).Scan(&ready); err != nil {
			return err
		}
		if !ready {
			return nil
		}
		if s.Restore != nil {
			_, err = a.backups.Restore(ctx, s.Tenant, s.Profile, *s.Restore)
		} else {
			_, err = a.profiles.Start(ctx, s.Tenant, s.Profile)
		}
		if err != nil {
			return err
		}
		return update("starting", "")
	}
	if s.Status == "running" {
		if profileState == "failed" || profileState == "stopped" {
			if err = a.githubProvider.Cancel(ctx, s.Connection, *s.RunID); err != nil {
				return err
			}
			return update("cleanup", "Profile stopped unexpectedly")
		}
		if s.Canceled || !s.Warning.After(now) {
			if _, err = conn.Exec(ctx, `UPDATE workflow_sessions SET state='cancel_requested' WHERE profile_id=$1 AND state IN ('queued','running')`, s.Profile); err != nil {
				return err
			}
			return update("checkpointing", "")
		}
		return nil
	}
	if s.Status == "checkpointing" {
		if s.Checkpoint == nil {
			var backupID uuid.UUID
			err = conn.QueryRow(ctx, `SELECT id FROM backups WHERE tenant_id=$1 AND profile_id=$2 AND worker_id=$3 AND created_at>=$4 ORDER BY created_at DESC LIMIT 1`, s.Tenant, s.Profile, s.Worker, s.Updated).Scan(&backupID)
			if errors.Is(err, pgx.ErrNoRows) {
				if profileState != "running" {
					return nil
				}
				item, e := a.backups.Create(ctx, s.Tenant, s.Profile)
				if e != nil {
					return e
				}
				backupID = item.ID
			} else if err != nil {
				return err
			}
			_, err = conn.Exec(ctx, `UPDATE provider_sessions SET checkpoint_id=$2 WHERE id=$1`, id, backupID)
			return err
		}
		var state string
		if err = conn.QueryRow(ctx, `SELECT state FROM backups WHERE id=$1`, *s.Checkpoint).Scan(&state); err != nil {
			return err
		}
		if state == "failed" {
			_, err = conn.Exec(ctx, `UPDATE provider_sessions SET checkpoint_id=NULL,updated_at=now(),last_error='Checkpoint failed; retrying before lease expiry' WHERE id=$1`, id)
			return err
		}
		if state != "completed" {
			return nil
		}
		if profileState == "running" {
			if _, err = a.profiles.Stop(ctx, s.Tenant, s.Profile); err != nil {
				return err
			}
		}
		return update("stopping", "")
	}
	if s.Status == "stopping" && profileState == "stopped" {
		if err = a.githubProvider.Cancel(ctx, s.Connection, *s.RunID); err != nil {
			return err
		}
		return update("cleanup", "")
	}
	return nil
}

func (a *API) finishProviderSession(ctx context.Context, s providerSession, success bool, detail string) error {
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if s.Worker != nil {
		if _, err = tx.Exec(ctx, `UPDATE workers SET status='disabled',certificate_sha256=NULL WHERE id=$1`, *s.Worker); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE worker_commands SET state='expired',completed_at=now(),last_error='provider session ended' WHERE worker_id=$1 AND state IN ('pending','dispatched')`, *s.Worker); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE backups SET state='failed',completed_at=now() WHERE worker_id=$1 AND state='running'`, *s.Worker); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE restores SET state='failed',completed_at=now() WHERE worker_id=$1 AND state='running'`, *s.Worker); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE snapshot_caches SET cleaned=true WHERE worker_id=$1`, *s.Worker); err != nil {
			return err
		}
		rows, e := tx.Query(ctx, `UPDATE workflow_sessions SET state='failed',rolling_state='done',completed_at=now(),result=jsonb_build_object('error','provider_session_ended') WHERE worker_id=$1 AND state IN ('queued','running','cancel_requested') RETURNING run_id`, *s.Worker)
		if e != nil {
			return e
		}
		var runs []uuid.UUID
		for rows.Next() {
			var run uuid.UUID
			if e = rows.Scan(&run); e != nil {
				rows.Close()
				return e
			}
			runs = append(runs, run)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return e
		}
		for _, run := range runs {
			if e = a.aggregateWorkflowRun(ctx, tx, run); e != nil {
				return e
			}
		}
		if _, err = lease.NewManager(a.pool, a.cfg.LeaseTTL).ReleaseActive(ctx, tx, s.Tenant, s.Profile); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE profiles SET state=CASE WHEN $2 THEN 'stopped' ELSE 'failed' END WHERE id=$1 AND state NOT IN ('stopped','destroyed')`, s.Profile, success); err != nil {
			return err
		}
	}
	state := "failed"
	if success {
		state = "completed"
	}
	if _, err = tx.Exec(ctx, `UPDATE provider_sessions SET status=$2,last_error=CASE WHEN $2='completed' THEN NULL ELSE $3 END,completed_at=now(),updated_at=now(),usage_minutes=CASE WHEN accepted_at IS NULL THEN 0 ELSE LEAST(15,GREATEST(1,CEIL(EXTRACT(EPOCH FROM (LEAST(now(),expires_at)-accepted_at))/60)::int)) END WHERE id=$1`, s.ID, state, detail); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
