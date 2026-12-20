package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/minio/minio-go/v7"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
)

func (a *API) deleteSnapshot(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	profileID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, 400, "invalid_request", err.Error())
		return
	}
	backupID, err := routeID(r, "backup_id")
	if err != nil {
		httpx.Fail(w, r, 400, "invalid_request", err.Error())
		return
	}
	tx, err := a.pool.Begin(r.Context())
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	// Restore locks this same backup row before inserting its reservation. A
	// subsequent statement observes any restore committed while we waited.
	var locked uuid.UUID
	err = tx.QueryRow(r.Context(), `SELECT id FROM backups WHERE id=$1 AND profile_id=$2 AND tenant_id=$3 AND snapshot_format='oci-data-v1' FOR UPDATE`, backupID, profileID, principal.TenantID).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Fail(w, r, 409, "state_conflict", "Snapshot is unavailable or is in use.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	tag, err := tx.Exec(r.Context(), `UPDATE backups b SET state=CASE WHEN state='deleted' THEN state ELSE 'deleting' END WHERE id=$1 AND state IN ('completed','failed','deleting','deleted') AND NOT EXISTS(SELECT 1 FROM restores WHERE backup_id=b.id AND state='running')`, locked)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 {
		httpx.Fail(w, r, 409, "state_conflict", "Snapshot is unavailable or is in use.")
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "device.snapshot_deleted", "device", profileID.String(), 202, map[string]any{"backup_id": backupID})
	httpx.WriteJSON(w, 202, map[string]string{"state": "deletion_requested"})
}

func (a *API) MaintainSnapshotRetention(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		if err := a.AdvanceSnapshotRetention(ctx); err != nil && ctx.Err() == nil {
			a.logger.Warn("snapshot retention failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *API) AdvanceSnapshotRetention(ctx context.Context) error {
	store, err := configuredArtifactStore()
	if err != nil || store == nil {
		return err
	}
	if _, err := a.pool.Exec(ctx, `WITH expired AS (UPDATE backups b SET state='failed',completed_at=now() FROM worker_commands c WHERE c.id=b.command_id AND c.state='expired' AND b.snapshot_format IS NOT NULL AND b.state='running' RETURNING b.profile_id) UPDATE profiles SET state='failed' WHERE id IN (SELECT profile_id FROM expired) AND state='provisioning'`); err != nil {
		return err
	}
	if _, err := a.pool.Exec(ctx, `WITH expired AS (UPDATE restores r SET state='failed',completed_at=now() FROM worker_commands c,backups b WHERE c.id=r.command_id AND c.state='expired' AND b.id=r.backup_id AND b.snapshot_format IS NOT NULL AND r.state='running' RETURNING r.profile_id) UPDATE profiles SET state='failed' WHERE id IN (SELECT profile_id FROM expired) AND state='starting'`); err != nil {
		return err
	}
	if err := a.markExpiredSnapshots(ctx); err != nil {
		return err
	}
	ids, err := a.actionableSnapshotDeletes(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		if err := a.pruneSnapshot(ctx, store, id); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (a *API) markExpiredSnapshots(ctx context.Context) error {
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT b.id FROM backups b WHERE b.snapshot_format IS NOT NULL AND b.expires_at<=now() AND b.state IN ('completed','failed') AND NOT EXISTS(SELECT 1 FROM restores WHERE backup_id=b.id AND state='running') ORDER BY b.created_at LIMIT 30 FOR UPDATE OF b SKIP LOCKED`)
	if err != nil {
		return err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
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
	if len(ids) > 0 {
		// Recheck after obtaining the lock, with a fresh statement snapshot.
		if _, err := tx.Exec(ctx, `UPDATE backups b SET state='deleting' WHERE b.id=ANY($1) AND NOT EXISTS(SELECT 1 FROM restores WHERE backup_id=b.id AND state='running')`, ids); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (a *API) actionableSnapshotDeletes(ctx context.Context) ([]uuid.UUID, error) {
	// Ignore cleanup jobs that are waiting for an outstanding command or have
	// exhausted their attempts. They must not monopolize the bounded batch.
	rows, err := a.pool.Query(ctx, `SELECT b.id FROM backups b WHERE b.state='deleting' AND NOT EXISTS(SELECT 1 FROM restores WHERE backup_id=b.id AND state='running') AND (
		NOT b.object_removed OR NOT EXISTS(SELECT 1 FROM snapshot_caches c WHERE c.backup_id=b.id AND NOT c.cleaned)
		OR EXISTS(SELECT 1 FROM snapshot_caches c LEFT JOIN worker_commands w ON w.id=c.command_id WHERE c.backup_id=b.id AND NOT c.cleaned AND (w.state='succeeded' OR (c.attempts<3 AND COALESCE(w.state,'') NOT IN ('pending','dispatched'))))
	) ORDER BY b.created_at,b.id LIMIT 30`)
	if err != nil {
		return nil, err
	}
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return ids, nil
}

func (a *API) pruneSnapshot(ctx context.Context, store *s3Artifacts, id uuid.UUID) error {
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var item snapshotObject
	item.id = id
	var objectRemoved bool
	err = tx.QueryRow(ctx, `SELECT tenant_id,profile_id,object_removed FROM backups WHERE id=$1 AND state='deleting' FOR UPDATE SKIP LOCKED`, id).Scan(&item.tenant, &item.profile, &objectRemoved)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var inUse bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM restores WHERE backup_id=$1 AND state='running')`, id).Scan(&inUse); err != nil {
		return err
	}
	if inUse {
		return nil
	}
	if !objectRemoved {
		if err := store.client.RemoveObject(ctx, store.bucket, item.objectKey(), minio.RemoveObjectOptions{}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE backups SET object_removed=true,artifact_uploaded=false WHERE id=$1`, id); err != nil {
			return err
		}
	}
	rows, err := tx.Query(ctx, `SELECT c.worker_id,c.command_id,c.attempts,COALESCE(w.state,'') FROM snapshot_caches c LEFT JOIN worker_commands w ON w.id=c.command_id WHERE c.backup_id=$1 AND NOT c.cleaned`, id)
	if err != nil {
		return err
	}
	type cache struct {
		worker   uuid.UUID
		command  *uuid.UUID
		attempts int
		state    string
	}
	var caches []cache
	for rows.Next() {
		var entry cache
		if err := rows.Scan(&entry.worker, &entry.command, &entry.attempts, &entry.state); err != nil {
			rows.Close()
			return err
		}
		caches = append(caches, entry)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, entry := range caches {
		if entry.state == "succeeded" {
			if _, err := tx.Exec(ctx, `UPDATE snapshot_caches SET cleaned=true WHERE backup_id=$1 AND worker_id=$2`, id, entry.worker); err != nil {
				return err
			}
			continue
		}
		if entry.attempts >= 3 || entry.state == "pending" || entry.state == "dispatched" {
			continue
		}
		command, err := a.workers.EnqueueCommandOn(ctx, tx, entry.worker, "backup.delete", map[string]any{"backup_id": id, "device_id": item.profile, "snapshot_format": "oci-data-v1"})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE snapshot_caches SET command_id=$3,attempts=attempts+1 WHERE backup_id=$1 AND worker_id=$2`, id, entry.worker, command.ID); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE backups SET state='deleted',storage_ref=NULL WHERE id=$1 AND object_removed AND NOT EXISTS(SELECT 1 FROM snapshot_caches WHERE backup_id=$1 AND NOT cleaned)`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
