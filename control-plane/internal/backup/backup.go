// Package backup orchestrates per-profile encrypted-volume backups and
// restores. The control plane owns the state machine and the marker protocol;
// the worker agent performs the actual checkpoint, encryption and transfer.
package backup

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/events"
	"github.com/zelodroid/control-plane/internal/lease"
	"github.com/zelodroid/control-plane/internal/worker"
)

var (
	// ErrNotFound means a backup or restore does not exist for the tenant.
	ErrNotFound = errors.New("backup not found")
	// ErrNotRunning means the device has no active lease, so no worker can act.
	ErrNotRunning = errors.New("device is not running on a worker")
	// ErrStateConflict means the backup cannot move as requested.
	ErrStateConflict = errors.New("backup is in a conflicting state")
	// ErrMarkerMismatch means the worker's post-operation marker did not match.
	ErrMarkerMismatch = errors.New("backup marker verification failed")
)

// Backup is one encrypted checkpoint of a profile volume.
type Backup struct {
	ID            uuid.UUID       `json:"id"`
	TenantID      uuid.UUID       `json:"tenant_id"`
	ProfileID     uuid.UUID       `json:"profile_id"`
	WorkerID      *uuid.UUID      `json:"worker_id,omitempty"`
	State         string          `json:"state"`
	Marker        string          `json:"marker"`
	StorageRef    *string         `json:"storage_ref,omitempty"`
	SizeBytes     int64           `json:"size_bytes"`
	SHA256        *string         `json:"sha256,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
	CompletedAt   *time.Time      `json:"completed_at,omitempty"`
	Format        *string         `json:"snapshot_format,omitempty"`
	Compatibility json.RawMessage `json:"compatibility,omitempty"`
	ExpiresAt     *time.Time      `json:"expires_at,omitempty"`
}

// Restore re-materialises one backup on a worker.
type Restore struct {
	ID          uuid.UUID  `json:"id"`
	TenantID    uuid.UUID  `json:"tenant_id"`
	ProfileID   uuid.UUID  `json:"profile_id"`
	BackupID    uuid.UUID  `json:"backup_id"`
	WorkerID    *uuid.UUID `json:"worker_id,omitempty"`
	State       string     `json:"state"`
	Marker      string     `json:"marker"`
	CreatedAt   time.Time  `json:"created_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// Service owns backup persistence and worker command orchestration.
type Service struct {
	pool           *pgxpool.Pool
	workers        *worker.Service
	leases         *lease.Manager
	policyResolver func(context.Context, pgx.Tx, lease.Lease, map[string]any) error
}

func (s *Service) SetPolicyResolver(resolve func(context.Context, pgx.Tx, lease.Lease, map[string]any) error) {
	s.policyResolver = resolve
}

// NewService builds the backup service.
func NewService(pool *pgxpool.Pool, workers *worker.Service, ttl time.Duration) *Service {
	return &Service{pool: pool, workers: workers, leases: lease.NewManager(pool, ttl)}
}

const backupColumns = `id, tenant_id, profile_id, worker_id, state, marker, storage_ref,
	size_bytes, sha256, created_at, completed_at,snapshot_format,compatibility,expires_at`

const restoreColumns = `id, tenant_id, profile_id, backup_id, worker_id, state, marker,
	created_at, completed_at`

func scanBackup(row pgx.Row) (Backup, error) {
	var item Backup
	err := row.Scan(&item.ID, &item.TenantID, &item.ProfileID, &item.WorkerID, &item.State,
		&item.Marker, &item.StorageRef, &item.SizeBytes, &item.SHA256, &item.CreatedAt, &item.CompletedAt, &item.Format, &item.Compatibility, &item.ExpiresAt)
	return item, err
}

func scanRestore(row pgx.Row) (Restore, error) {
	var item Restore
	err := row.Scan(&item.ID, &item.TenantID, &item.ProfileID, &item.BackupID, &item.WorkerID,
		&item.State, &item.Marker, &item.CreatedAt, &item.CompletedAt)
	return item, err
}

// activeWorker returns the worker currently hosting a running profile, or
// ErrNotRunning when the profile has no active lease.
func (s *Service) activeWorker(ctx context.Context, tx pgx.Tx, tenantID, profileID uuid.UUID) (uuid.UUID, error) {
	var workerID uuid.UUID
	err := tx.QueryRow(ctx, `
		SELECT worker_id FROM leases
		WHERE tenant_id = $1 AND profile_id = $2 AND state = 'active' AND expires_at>now()`,
		tenantID, profileID).Scan(&workerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrNotRunning
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("read active lease: %w", err)
	}
	return workerID, nil
}

// Create starts a backup of a running profile: it mints a marker, enqueues a
// backup.create command to the hosting worker, and marks the job running. The
// marker is the string the worker must echo back after transferring the
// encrypted volume.
func (s *Service) Create(ctx context.Context, tenantID, profileID uuid.UUID) (Backup, error) {
	marker, err := randomMarker()
	if err != nil {
		return Backup{}, err
	}
	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return Backup{}, fmt.Errorf("begin backup create: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	workerID, err := s.activeWorker(ctx, tx, tenantID, profileID)
	if err != nil {
		return Backup{}, err
	}
	var multi, native bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE(capabilities @> '{"multi_profile_runtime":true}'::jsonb,false),COALESCE(capabilities @> '{"snapshot_runtime":true}'::jsonb,false) FROM workers WHERE id=$1`, workerID).Scan(&multi, &native); err != nil {
		return Backup{}, err
	}
	if multi && !native {
		return Backup{}, fmt.Errorf("%w: worker snapshot storage is not configured", ErrStateConflict)
	}
	var format *string
	var compatibility json.RawMessage
	var expires *time.Time
	var policyID *string
	var policyDocument json.RawMessage
	if native {
		if err := snapshotProfileState(ctx, tx, tenantID, profileID, "running"); err != nil {
			return Backup{}, err
		}
		value := "oci-data-v1"
		format = &value
		var days int
		if err := tx.QueryRow(ctx, `SELECT jsonb_build_object('android_version',p.android_version,'execution_backend',p.execution_backend,'identity',p.identity),t.artifact_retention_days FROM profiles p JOIN tenants t ON t.id=p.tenant_id WHERE p.id=$1`, profileID).Scan(&compatibility, &days); err != nil {
			return Backup{}, err
		}
		err = tx.QueryRow(ctx, `SELECT c.payload->>'policy_id',c.payload->'environment_policy' FROM leases l JOIN worker_commands c ON c.payload->>'lease_id'=l.id::text WHERE l.profile_id=$1 AND l.state='active' AND c.type IN ('device.start','device.restart','backup.restore') AND c.state='succeeded' ORDER BY c.completed_at DESC LIMIT 1`, profileID).Scan(&policyID, &policyDocument)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return Backup{}, err
		}
		if policyID != nil {
			var p struct {
				Retention struct {
					MaxDays int `json:"max_days"`
				} `json:"retention_policy"`
			}
			if err = json.Unmarshal(policyDocument, &p); err != nil {
				return Backup{}, err
			}
			if p.Retention.MaxDays > 0 {
				days = min(days, p.Retention.MaxDays)
			}
		}
		deadline := time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour)
		expires = &deadline
		if _, err := tx.Exec(ctx, `UPDATE profiles SET state='provisioning' WHERE id=$1`, profileID); err != nil {
			return Backup{}, err
		}
		if _, err := events.Publish(ctx, tx, tenantID, "device.snapshot_started", map[string]any{"device_id": profileID}); err != nil {
			return Backup{}, err
		}
	}
	item, err := scanBackup(tx.QueryRow(ctx, `
		INSERT INTO backups (tenant_id, profile_id, worker_id, state, marker,snapshot_format,compatibility,expires_at)
		VALUES ($1, $2, $3, 'running', $4,$5,$6,$7)
		RETURNING `+backupColumns, tenantID, profileID, workerID, marker, format, compatibility, expires))
	if err != nil {
		return Backup{}, fmt.Errorf("insert backup: %w", err)
	}
	if native {
		if _, err := tx.Exec(ctx, `INSERT INTO snapshot_caches(backup_id,worker_id) VALUES($1,$2)`, item.ID, workerID); err != nil {
			return Backup{}, err
		}
	}
	payload := map[string]any{
		"backup_id":       item.ID.String(),
		"profile_id":      profileID.String(),
		"marker":          marker,
		"device_id":       profileID.String(),
		"snapshot_format": format,
	}
	if policyID != nil {
		payload["policy_id"] = *policyID
		payload["environment_policy"] = policyDocument
	}
	command, err := s.workers.EnqueueCommandOn(ctx, tx, workerID, "backup.create", payload)
	if err != nil {
		return Backup{}, fmt.Errorf("enqueue backup command: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE backups SET command_id = $1 WHERE id = $2`, command.ID, item.ID); err != nil {
		return Backup{}, fmt.Errorf("bind backup command: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Backup{}, fmt.Errorf("commit backup create: %w", err)
	}
	item.Marker = marker
	return item, nil
}

// snapshotProfileState serializes snapshot operations with fleet allocation
// and rejects profiles currently owned by workflows or another checkpoint.
func snapshotProfileState(ctx context.Context, tx pgx.Tx, tenantID, profileID uuid.UUID, required string) error {
	var state string
	if err := tx.QueryRow(ctx, `SELECT state FROM profiles WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, tenantID, profileID).Scan(&state); err != nil {
		return err
	}
	if state != required {
		return fmt.Errorf("%w: profile must be %s", ErrStateConflict, required)
	}
	var busy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workflow_sessions WHERE profile_id=$1 AND (state IN ('queued','running','cancel_requested') OR rolling_state<>'done')) OR EXISTS(SELECT 1 FROM backups WHERE profile_id=$1 AND state='running') OR EXISTS(SELECT 1 FROM restores WHERE profile_id=$1 AND state='running')`, profileID).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return fmt.Errorf("%w: profile is busy", ErrStateConflict)
	}
	return nil
}

// List returns the backups for one tenant-owned profile, newest first.
func (s *Service) List(ctx context.Context, tenantID, profileID uuid.UUID, limit int) ([]Backup, error) {
	if limit < 1 || limit > 200 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+backupColumns+` FROM backups
		WHERE tenant_id = $1 AND profile_id = $2
		ORDER BY created_at DESC, id
		LIMIT $3`, tenantID, profileID, limit)
	if err != nil {
		return nil, fmt.Errorf("list backups: %w", err)
	}
	defer rows.Close()
	result := make([]Backup, 0, limit)
	for rows.Next() {
		item, err := scanBackup(rows)
		if err != nil {
			return nil, fmt.Errorf("scan backup: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate backups: %w", err)
	}
	return result, nil
}

// Get returns one tenant-scoped backup.
func (s *Service) Get(ctx context.Context, tenantID, profileID, backupID uuid.UUID) (Backup, error) {
	item, err := scanBackup(s.pool.QueryRow(ctx, `
		SELECT `+backupColumns+` FROM backups
		WHERE id = $1 AND tenant_id = $2 AND profile_id = $3`, backupID, tenantID, profileID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Backup{}, ErrNotFound
	}
	if err != nil {
		return Backup{}, fmt.Errorf("get backup: %w", err)
	}
	return item, nil
}

// Restore enqueues a backup.restore command to the device's current worker and
// records the operation as a restores row. The worker must echo the original
// backup marker after re-materialising the volume.
func (s *Service) Restore(ctx context.Context, tenantID, profileID, backupID uuid.UUID) (Restore, error) {
	current, err := s.Get(ctx, tenantID, profileID, backupID)
	if err != nil {
		return Restore{}, err
	}
	if current.State != "completed" {
		return Restore{}, fmt.Errorf("%w: backup is %s", ErrStateConflict, current.State)
	}

	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return Restore{}, fmt.Errorf("begin restore: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var workerID uuid.UUID
	var assignment *lease.Lease
	if current.Format != nil {
		if err := snapshotProfileState(ctx, tx, tenantID, profileID, "stopped"); err != nil {
			return Restore{}, err
		}
		var valid bool
		if err := tx.QueryRow(ctx, `SELECT b.state='completed' AND b.artifact_uploaded AND b.expires_at>now() AND b.compatibility=jsonb_build_object('android_version',p.android_version,'execution_backend',p.execution_backend,'identity',p.identity) FROM backups b JOIN profiles p ON p.id=b.profile_id WHERE b.id=$1 FOR UPDATE OF b`, backupID).Scan(&valid); err != nil {
			return Restore{}, err
		}
		if !valid || current.StorageRef == nil || current.SHA256 == nil {
			return Restore{}, fmt.Errorf("%w: snapshot is expired, corrupt or incompatible", ErrStateConflict)
		}
		var hasLease bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM leases WHERE profile_id=$1 AND state='active')`, profileID).Scan(&hasLease); err != nil {
			return Restore{}, err
		}
		if hasLease {
			return Restore{}, fmt.Errorf("%w: restore requires no active write lease", ErrStateConflict)
		}
		selected, err := s.leases.AcquireSnapshot(ctx, tx, tenantID, profileID, current.WorkerID)
		if err != nil {
			return Restore{}, err
		}
		assignment = &selected
		workerID = *selected.WorkerID
		if _, err := tx.Exec(ctx, `UPDATE profiles SET state='starting' WHERE id=$1`, profileID); err != nil {
			return Restore{}, err
		}
		if _, err := events.Publish(ctx, tx, tenantID, "device.restore_started", map[string]any{"device_id": profileID}); err != nil {
			return Restore{}, err
		}
	} else {
		workerID, err = s.activeWorker(ctx, tx, tenantID, profileID)
		if err != nil {
			return Restore{}, err
		}
	}
	item, err := scanRestore(tx.QueryRow(ctx, `
		INSERT INTO restores (tenant_id, profile_id, backup_id, worker_id, state, marker)
		VALUES ($1, $2, $3, $4, 'running', $5)
		RETURNING `+restoreColumns, tenantID, profileID, backupID, workerID, current.Marker))
	if err != nil {
		return Restore{}, fmt.Errorf("insert restore: %w", err)
	}
	payload := map[string]any{
		"backup_id":   backupID.String(),
		"profile_id":  profileID.String(),
		"storage_ref": current.StorageRef,
		"marker":      current.Marker,
		"device_id":   profileID.String(), "restore_id": item.ID.String(), "snapshot_format": current.Format, "sha256": current.SHA256,
	}
	if assignment != nil {
		payload["lease_id"] = assignment.ID.String()
		if s.policyResolver != nil {
			if err := s.policyResolver(ctx, tx, *assignment, payload); err != nil {
				return Restore{}, err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO snapshot_caches(backup_id,worker_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, backupID, workerID); err != nil {
			return Restore{}, err
		}
	}
	command, err := s.workers.EnqueueCommandOn(ctx, tx, workerID, "backup.restore", payload)
	if err != nil {
		return Restore{}, fmt.Errorf("enqueue restore command: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE restores SET command_id = $1 WHERE id = $2`, command.ID, item.ID); err != nil {
		return Restore{}, fmt.Errorf("bind restore command: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Restore{}, fmt.Errorf("commit restore: %w", err)
	}
	return item, nil
}

// ListRestores returns restore operations for a profile.
func (s *Service) ListRestores(ctx context.Context, tenantID, profileID uuid.UUID, limit int) ([]Restore, error) {
	if limit < 1 || limit > 200 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+restoreColumns+` FROM restores
		WHERE tenant_id = $1 AND profile_id = $2
		ORDER BY created_at DESC, id
		LIMIT $3`, tenantID, profileID, limit)
	if err != nil {
		return nil, fmt.Errorf("list restores: %w", err)
	}
	defer rows.Close()
	result := make([]Restore, 0, limit)
	for rows.Next() {
		item, err := scanRestore(rows)
		if err != nil {
			return nil, fmt.Errorf("scan restore: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate restores: %w", err)
	}
	return result, nil
}

// resultPayload is the worker-reported result of a backup/restore command.
type resultPayload struct {
	Marker         string `json:"marker"`
	MarkerVerified bool   `json:"marker_verified"`
	StorageRef     string `json:"storage_ref,omitempty"`
	SizeBytes      int64  `json:"size_bytes,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
}

// ApplyNativeResult is called inside the worker-command transaction so the
// snapshot state and profile transition cannot disagree after a crash.
func (s *Service) ApplyNativeResult(ctx context.Context, command worker.Command) (bool, error) {
	conn := db.Conn(ctx, s.pool)
	var profileID, backupID, tenantID uuid.UUID
	var marker, prior string
	var format *string
	var storageRef, digest *string
	var size int64
	var uploaded bool
	switch command.Type {
	case "backup.create":
		err := conn.QueryRow(ctx, `SELECT id,profile_id,tenant_id,marker,state,snapshot_format,storage_ref,sha256,size_bytes,artifact_uploaded FROM backups WHERE command_id=$1 FOR UPDATE`, command.ID).Scan(&backupID, &profileID, &tenantID, &marker, &prior, &format, &storageRef, &digest, &size, &uploaded)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if format == nil {
			return false, nil
		}
		if prior != "running" {
			return true, nil
		}
		var payload resultPayload
		valid := command.State == "succeeded" && json.Unmarshal(command.Result, &payload) == nil && payload.MarkerVerified && payload.Marker == marker && uploaded && storageRef != nil && digest != nil && payload.StorageRef == *storageRef && payload.SHA256 == *digest && payload.SizeBytes == size
		state, deviceState := "failed", "failed"
		if valid {
			state, deviceState = "completed", "running"
		}
		if _, err := conn.Exec(ctx, `UPDATE backups SET state=$2,completed_at=now() WHERE id=$1`, backupID, state); err != nil {
			return true, err
		}
		if _, err = conn.Exec(ctx, `UPDATE profiles SET state=$2 WHERE id=$1 AND state='provisioning'`, profileID, deviceState); err != nil {
			return true, err
		}
		_, err = events.Publish(ctx, conn, tenantID, "device.snapshot_finished", map[string]any{"device_id": profileID, "state": state})
		return true, err
	case "backup.restore":
		err := conn.QueryRow(ctx, `SELECT r.backup_id,r.profile_id,r.tenant_id,r.marker,r.state,b.snapshot_format FROM restores r JOIN backups b ON b.id=r.backup_id WHERE r.command_id=$1 FOR UPDATE OF r`, command.ID).Scan(&backupID, &profileID, &tenantID, &marker, &prior, &format)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if format == nil {
			return false, nil
		}
		if prior != "running" {
			return true, nil
		}
		var payload resultPayload
		state, deviceState := "failed", "failed"
		if command.State == "succeeded" && json.Unmarshal(command.Result, &payload) == nil && payload.MarkerVerified && payload.Marker == marker {
			state, deviceState = "completed", "running"
		}
		if _, err := conn.Exec(ctx, `UPDATE restores SET state=$2,completed_at=now() WHERE command_id=$1`, command.ID, state); err != nil {
			return true, err
		}
		if _, err = conn.Exec(ctx, `UPDATE profiles SET state=$2,storage_worker_id=CASE WHEN $2='running' THEN $3 ELSE storage_worker_id END WHERE id=$1 AND state='starting'`, profileID, deviceState, command.WorkerID); err != nil {
			return true, err
		}
		_, err = events.Publish(ctx, conn, tenantID, "device.restore_finished", map[string]any{"device_id": profileID, "state": state})
		return true, err
	default:
		return false, nil
	}
}

// ApplyResult maps a completed worker command back onto the backup or restore
// state machine. It enforces the marker protocol: a success without a matching
// marker is recorded as a failure.
func (s *Service) ApplyResult(ctx context.Context, command worker.Command) error {
	switch command.Type {
	case "backup.create":
		return s.completeBackup(ctx, command)
	case "backup.restore":
		return s.completeRestore(ctx, command)
	default:
		return nil
	}
}

func (s *Service) completeBackup(ctx context.Context, command worker.Command) error {
	if command.State == "failed" {
		_, err := s.pool.Exec(ctx, `
			UPDATE backups SET state = 'failed', completed_at = now()
			WHERE command_id = $1 AND state = 'running'`, command.ID)
		return err
	}
	var payload resultPayload
	if err := json.Unmarshal(command.Result, &payload); err != nil {
		return fmt.Errorf("%w: invalid backup result", ErrMarkerMismatch)
	}
	var marker string
	if err := s.pool.QueryRow(ctx, `
		SELECT marker FROM backups WHERE command_id = $1`, command.ID).Scan(&marker); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("load backup marker: %w", err)
	}
	if !payload.MarkerVerified || payload.Marker != marker {
		if _, err := s.pool.Exec(ctx, `
			UPDATE backups SET state = 'failed', completed_at = now()
			WHERE command_id = $1`, command.ID); err != nil {
			return err
		}
		return ErrMarkerMismatch
	}
	if payload.SHA256 != "" {
		if raw, decodeErr := hex.DecodeString(payload.SHA256); decodeErr != nil || len(raw) != 32 {
			if _, err := s.pool.Exec(ctx, `
				UPDATE backups SET state = 'failed', completed_at = now()
				WHERE command_id = $1`, command.ID); err != nil {
				return err
			}
			return fmt.Errorf("%w: invalid snapshot digest", ErrMarkerMismatch)
		}
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE backups
		SET state = 'completed', completed_at = now(),
		    storage_ref = COALESCE(NULLIF($2, ''), storage_ref),
		    size_bytes = COALESCE($3, 0),
		    sha256 = COALESCE(NULLIF($4, ''), sha256)
		WHERE command_id = $1 AND state = 'running'`,
		command.ID, payload.StorageRef, payload.SizeBytes, payload.SHA256)
	return err
}

func (s *Service) completeRestore(ctx context.Context, command worker.Command) error {
	if command.State == "failed" {
		_, err := s.pool.Exec(ctx, `
			UPDATE restores SET state = 'failed', completed_at = now()
			WHERE command_id = $1 AND state = 'running'`, command.ID)
		return err
	}
	var payload resultPayload
	if err := json.Unmarshal(command.Result, &payload); err != nil {
		return fmt.Errorf("%w: invalid restore result", ErrMarkerMismatch)
	}
	var marker string
	if err := s.pool.QueryRow(ctx, `
		SELECT marker FROM restores WHERE command_id = $1`, command.ID).Scan(&marker); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("load restore marker: %w", err)
	}
	if !payload.MarkerVerified || payload.Marker != marker {
		if _, err := s.pool.Exec(ctx, `
			UPDATE restores SET state = 'failed', completed_at = now()
			WHERE command_id = $1`, command.ID); err != nil {
			return err
		}
		return ErrMarkerMismatch
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE restores SET state = 'completed', completed_at = now()
		WHERE command_id = $1 AND state = 'running'`, command.ID)
	return err
}

func randomMarker() (string, error) {
	buffer := make([]byte, 32)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("generate backup marker: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}
