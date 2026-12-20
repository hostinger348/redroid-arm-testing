package httpapi_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

func retentionTestStore(t *testing.T) {
	t.Helper()
	// No object calls are expected in these database-only regressions.
	t.Setenv("ZELODROID_ARTIFACT_S3_ENDPOINT", "http://127.0.0.1:1")
	t.Setenv("ZELODROID_ARTIFACT_S3_BUCKET", "retention-fixture")
	t.Setenv("ZELODROID_ARTIFACT_S3_ACCESS_KEY", "fixture")
	t.Setenv("ZELODROID_ARTIFACT_S3_SECRET_KEY", "fixture-only")
}

func TestSnapshotDeleteWaitsForRestoreReservation(t *testing.T) {
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "retention-race-admin", "admin")
	workerID := we.env.seedWorker(t, "retention-race-worker", 1)
	created := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "retention-race-profile"}, nil)
	requireStatus(t, created, 201)
	profileID := uuid.MustParse(nestedID(t, created.Body, "device", "id"))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var backupID uuid.UUID
	if err := we.env.pool.QueryRow(ctx, `INSERT INTO backups(tenant_id,profile_id,worker_id,state,marker,snapshot_format,expires_at) VALUES($1,$2,$3,'completed','0123456789abcdef','oci-data-v1',now()+interval '1 hour') RETURNING id`, admin.TenantID, profileID, workerID).Scan(&backupID); err != nil {
		t.Fatal(err)
	}
	tx, err := we.env.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `SELECT id FROM backups WHERE id=$1 FOR UPDATE`, backupID); err != nil {
		t.Fatal(err)
	}
	// Simulate exactly the ordering of a live restore transaction: the row
	// lock is held, DELETE arrives, then the restore reservation commits.
	type response struct {
		result httpResult
		err    error
	}
	done := make(chan response, 1)
	path := "/v1/devices/" + profileID.String() + "/snapshots/" + backupID.String()
	go func() {
		result, err := we.env.doRequest(http.MethodDelete, path, admin.Token, nil, nil)
		done <- response{result, err}
	}()
	for deadline := time.Now().Add(5 * time.Second); ; {
		var waiting bool
		if err := we.env.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND (query LIKE 'SELECT id FROM backups WHERE id=$1 AND profile_id=$2%' OR query LIKE 'UPDATE backups b SET state=CASE%'))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("snapshot delete did not wait for the backup row lock")
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO restores(tenant_id,profile_id,backup_id,worker_id,state,marker) VALUES($1,$2,$3,$4,'running','0123456789abcdef')`, admin.TenantID, profileID, backupID, workerID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case reply := <-done:
		if reply.err != nil {
			t.Fatal(reply.err)
		}
		requireStatus(t, reply.result, 409)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Automatic expiry must honour the same active reservation.
	retentionTestStore(t)
	if _, err := we.env.pool.Exec(ctx, `UPDATE backups SET expires_at=now()-interval '1 minute' WHERE id=$1`, backupID); err != nil {
		t.Fatal(err)
	}
	if err := we.api.AdvanceSnapshotRetention(ctx); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := we.env.pool.QueryRow(ctx, `SELECT state FROM backups WHERE id=$1`, backupID).Scan(&state); err != nil || state != "completed" {
		t.Fatalf("in-use snapshot changed state: %s %v", state, err)
	}
	if _, err := we.env.pool.Exec(ctx, `UPDATE restores SET state='completed' WHERE backup_id=$1`, backupID); err != nil {
		t.Fatal(err)
	}
	requireStatus(t, we.env.request(t, http.MethodDelete, path, admin.Token, nil, nil), 202)
}

func TestSnapshotRetentionDoesNotStarveNewDeletes(t *testing.T) {
	we := setupWorkerEnvironment(t)
	retentionTestStore(t)
	admin := we.env.seedIdentity(t, "retention-queue-admin", "admin")
	workerID := we.env.seedWorker(t, "retention-queue-worker", 1)
	created := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "retention-queue-profile"}, nil)
	requireStatus(t, created, 201)
	profileID := uuid.MustParse(nestedID(t, created.Body, "device", "id"))
	ctx := context.Background()
	if _, err := we.env.pool.Exec(ctx, `WITH old AS (INSERT INTO backups(tenant_id,profile_id,worker_id,state,marker,snapshot_format,object_removed,created_at) SELECT $1,$2,$3,'deleting','0123456789abcdef','oci-data-v1',true,now()-interval '1 day' FROM generate_series(1,30) RETURNING id) INSERT INTO snapshot_caches(backup_id,worker_id,attempts) SELECT id,$3,3 FROM old`, admin.TenantID, profileID, workerID); err != nil {
		t.Fatal(err)
	}
	var ready uuid.UUID
	if err := we.env.pool.QueryRow(ctx, `INSERT INTO backups(tenant_id,profile_id,worker_id,state,marker,snapshot_format,object_removed) VALUES($1,$2,$3,'deleting','0123456789abcdef','oci-data-v1',true) RETURNING id`, admin.TenantID, profileID, workerID).Scan(&ready); err != nil {
		t.Fatal(err)
	}
	if err := we.api.AdvanceSnapshotRetention(ctx); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := we.env.pool.QueryRow(ctx, `SELECT state FROM backups WHERE id=$1`, ready).Scan(&state); err != nil || state != "deleted" {
		t.Fatalf("new delete was starved: %s %v", state, err)
	}
}
