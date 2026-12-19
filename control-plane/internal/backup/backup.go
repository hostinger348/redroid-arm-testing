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
	ID          uuid.UUID  `json:"id"`
	TenantID    uuid.UUID  `json:"tenant_id"`
	ProfileID   uuid.UUID  `json:"profile_id"`
	WorkerID    *uuid.UUID `json:"worker_id,omitempty"`
	State       string     `json:"state"`
	Marker      string     `json:"marker"`
	StorageRef  *string    `json:"storage_ref,omitempty"`
	SizeBytes   int64      `json:"size_bytes"`
	SHA256      *string    `json:"sha256,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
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
	pool    *pgxpool.Pool
	workers *worker.Service
}

// NewService builds the backup service.
func NewService(pool *pgxpool.Pool, workers *worker.Service) *Service {
	return &Service{pool: pool, workers: workers}
}

const backupColumns = `id, tenant_id, profile_id, worker_id, state, marker, storage_ref,
	size_bytes, sha256, created_at, completed_at`

const restoreColumns = `id, tenant_id, profile_id, backup_id, worker_id, state, marker,
	created_at, completed_at`

func scanBackup(row pgx.Row) (Backup, error) {
	var item Backup
	err := row.Scan(&item.ID, &item.TenantID, &item.ProfileID, &item.WorkerID, &item.State,
		&item.Marker, &item.StorageRef, &item.SizeBytes, &item.SHA256, &item.CreatedAt, &item.CompletedAt)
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
		WHERE tenant_id = $1 AND profile_id = $2 AND state = 'active'`,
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
	item, err := scanBackup(tx.QueryRow(ctx, `
		INSERT INTO backups (tenant_id, profile_id, worker_id, state, marker)
		VALUES ($1, $2, $3, 'running', $4)
		RETURNING `+backupColumns, tenantID, profileID, workerID, marker))
	if err != nil {
		return Backup{}, fmt.Errorf("insert backup: %w", err)
	}
	command, err := s.workers.EnqueueCommandOn(ctx, tx, workerID, "backup.create", map[string]any{
		"backup_id":  item.ID.String(),
		"profile_id": profileID.String(),
		"marker":     marker,
	})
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

	workerID, err := s.activeWorker(ctx, tx, tenantID, profileID)
	if err != nil {
		return Restore{}, err
	}
	item, err := scanRestore(tx.QueryRow(ctx, `
		INSERT INTO restores (tenant_id, profile_id, backup_id, worker_id, state, marker)
		VALUES ($1, $2, $3, $4, 'running', $5)
		RETURNING `+restoreColumns, tenantID, profileID, backupID, workerID, current.Marker))
	if err != nil {
		return Restore{}, fmt.Errorf("insert restore: %w", err)
	}
	command, err := s.workers.EnqueueCommandOn(ctx, tx, workerID, "backup.restore", map[string]any{
		"backup_id":   backupID.String(),
		"profile_id":  profileID.String(),
		"storage_ref": current.StorageRef,
		"marker":      current.Marker,
	})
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
