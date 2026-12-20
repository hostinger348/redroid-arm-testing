// Package profile owns device (Android profile) lifecycle and the exclusive
// worker leases that back a running device.
package profile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/events"
	"github.com/zelodroid/control-plane/internal/lease"
	"github.com/zelodroid/control-plane/internal/worker"
)

var (
	ErrNotFound      = errors.New("device not found")
	ErrNameTaken     = errors.New("a device with this name already exists")
	ErrStateConflict = errors.New("device is in a conflicting state")

	// ErrWorkerUnavailable is re-exported so HTTP handlers use one error surface.
	ErrWorkerUnavailable = lease.ErrWorkerUnavailable
)

// Profile is one tenant-owned Android profile.
type Profile struct {
	ID                   uuid.UUID       `json:"id"`
	TenantID             uuid.UUID       `json:"tenant_id"`
	Name                 string          `json:"name"`
	State                string          `json:"state"`
	AndroidVersion       *int            `json:"android_version,omitempty"`
	ExecutionBackend     string          `json:"execution_backend"`
	Identity             json.RawMessage `json:"identity"`
	Purpose              string          `json:"purpose"`
	Capabilities         []string        `json:"capabilities"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
	DestroyedAt          *time.Time      `json:"destroyed_at,omitempty"`
	RuntimeCommandQueued bool            `json:"-"`
}

// Lease is an exclusive reservation of a profile on a worker.
type Lease = lease.Lease

// StartResult is returned by start/restart operations.
type StartResult struct {
	Profile Profile `json:"device"`
	Lease   Lease   `json:"lease"`
}

// CreateInput is the validated lifecycle input.
type CreateInput struct {
	Name             string
	AndroidVersion   *int
	ExecutionBackend string
	Identity         json.RawMessage
	Purpose          string
	Capabilities     []string
}

// Service owns profile persistence and lease acquisition.
type Service struct {
	pool         *pgxpool.Pool
	leases       *lease.Manager
	verifyPolicy func([]byte, string) bool
}

func (s *Service) SetPolicyVerifier(verify func([]byte, string) bool) { s.verifyPolicy = verify }

// NewService creates the profile service.
func NewService(pool *pgxpool.Pool, leaseTTL time.Duration) *Service {
	return &Service{pool: pool, leases: lease.NewManager(pool, leaseTTL)}
}

const profileColumns = `id, tenant_id, name, state, android_version, execution_backend,
	identity, created_at, updated_at, destroyed_at,purpose,capabilities`

type scanner interface {
	Scan(dest ...any) error
}

func scanProfile(row scanner) (Profile, error) {
	var item Profile
	var identity []byte
	if err := row.Scan(&item.ID, &item.TenantID, &item.Name, &item.State, &item.AndroidVersion,
		&item.ExecutionBackend, &identity, &item.CreatedAt, &item.UpdatedAt, &item.DestroyedAt, &item.Purpose, &item.Capabilities); err != nil {
		return Profile{}, err
	}
	item.Identity = json.RawMessage(identity)
	if item.Capabilities == nil {
		item.Capabilities = []string{}
	}
	return item, nil
}

// ActiveWorkerID returns the worker holding the device's active lease. Screen
// and input commands are dispatched to exactly that worker.
func (s *Service) ActiveWorkerID(ctx context.Context, tenantID, profileID uuid.UUID) (uuid.UUID, error) {
	active, err := s.leases.ActiveLease(ctx, tenantID, profileID)
	if err != nil {
		return uuid.Nil, err
	}
	if active == nil || active.WorkerID == nil {
		return uuid.Nil, fmt.Errorf("%w: device has no active worker lease", ErrStateConflict)
	}
	var reserved bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM workflow_sessions WHERE profile_id=$1 AND rolling_state<>'done')`, profileID).Scan(&reserved); err != nil {
		return uuid.Nil, err
	}
	if reserved {
		return uuid.Nil, fmt.Errorf("%w: profile is reserved by a rolling fleet batch", ErrStateConflict)
	}
	var state string
	var multi bool
	if err := s.pool.QueryRow(ctx, `SELECT p.state,COALESCE(w.capabilities @> '{"multi_profile_runtime":true}'::jsonb,false) FROM profiles p JOIN workers w ON w.id=$2 WHERE p.id=$1 AND p.tenant_id=$3`, profileID, *active.WorkerID, tenantID).Scan(&state, &multi); err != nil {
		return uuid.Nil, err
	}
	if multi && (state != "running" || !active.ExpiresAt.After(time.Now())) {
		return uuid.Nil, fmt.Errorf("%w: isolated profile is not ready", ErrStateConflict)
	}
	return *active.WorkerID, nil
}

func checkFleetReservation(ctx context.Context, tx pgx.Tx, profileID, runID uuid.UUID) error {
	var snapshotBusy bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backups WHERE profile_id=$1 AND snapshot_format IS NOT NULL AND state='running') OR EXISTS(SELECT 1 FROM restores r JOIN backups b ON b.id=r.backup_id WHERE r.profile_id=$1 AND b.snapshot_format IS NOT NULL AND r.state='running')`, profileID).Scan(&snapshotBusy); err != nil {
		return err
	}
	if snapshotBusy {
		return fmt.Errorf("%w: snapshot operation is in progress", ErrStateConflict)
	}
	var reserved uuid.UUID
	err := tx.QueryRow(ctx, `SELECT run_id FROM workflow_sessions WHERE profile_id=$1 AND rolling_state<>'done'`, profileID).Scan(&reserved)
	if errors.Is(err, pgx.ErrNoRows) && runID == uuid.Nil {
		return nil
	}
	if err == nil && reserved == runID {
		return nil
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return fmt.Errorf("%w: profile is reserved by a different fleet operation", ErrStateConflict)
}

func multiRuntimeWorker(ctx context.Context, tx pgx.Tx, workerID *uuid.UUID) (bool, error) {
	if workerID == nil {
		return false, nil
	}
	var multi bool
	err := tx.QueryRow(ctx, `SELECT COALESCE(capabilities @> '{"multi_profile_runtime":true}'::jsonb,false) FROM workers WHERE id=$1`, *workerID).Scan(&multi)
	return multi, err
}

func (s *Service) queueRuntimeCommand(ctx context.Context, tx pgx.Tx, assignment Lease, kind string) error {
	payload := map[string]any{"device_id": assignment.ProfileID, "lease_id": assignment.ID}
	if kind == "device.start" || kind == "device.restart" {
		if err := s.AttachEnvironmentPolicy(ctx, tx, assignment, payload); err != nil {
			return err
		}
	}
	if kind == "device.start" {
		var attempt int
		var country string
		if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT attempt_number FROM workflow_sessions WHERE profile_id=p.id AND rolling_state IN ('waiting','warming') AND state='queued' LIMIT 1),1),COALESCE(identity->'locale'->>'region','') FROM profiles p WHERE p.id=$1`, assignment.ProfileID).Scan(&attempt, &country); err != nil {
			return err
		}
		payload["attempt_number"], payload["expected_country"] = attempt, country
	}
	_, err := worker.NewService(s.pool).EnqueueCommandOn(ctx, tx, *assignment.WorkerID, kind, payload)
	return err
}

func lockedRuntimeLease(ctx context.Context, tx pgx.Tx, tenantID, profileID uuid.UUID) (*Lease, error) {
	var assignment Lease
	err := tx.QueryRow(ctx, `SELECT id,tenant_id,profile_id,worker_id,state,starts_at,expires_at,released_at FROM leases WHERE tenant_id=$1 AND profile_id=$2 AND state='active' FOR UPDATE`, tenantID, profileID).Scan(&assignment.ID, &assignment.TenantID, &assignment.ProfileID, &assignment.WorkerID, &assignment.State, &assignment.StartsAt, &assignment.ExpiresAt, &assignment.ReleasedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &assignment, nil
}

// List returns profiles for exactly one tenant.
func (s *Service) List(ctx context.Context, tenantID uuid.UUID, state string, limit int) ([]Profile, error) {
	if limit < 1 || limit > 200 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT `+profileColumns+`
		FROM profiles
		WHERE tenant_id = $1 AND ($2 = '' OR state = $2)
		ORDER BY created_at, id
		LIMIT $3`, tenantID, state, limit)
	if err != nil {
		return nil, fmt.Errorf("list profiles: %w", err)
	}
	defer rows.Close()

	result := make([]Profile, 0, limit)
	for rows.Next() {
		item, err := scanProfile(rows)
		if err != nil {
			return nil, fmt.Errorf("scan profile: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profiles: %w", err)
	}
	return result, nil
}

// Get returns one tenant-scoped profile.
func (s *Service) Get(ctx context.Context, tenantID, profileID uuid.UUID) (Profile, error) {
	item, err := scanProfile(s.pool.QueryRow(ctx, `
		SELECT `+profileColumns+` FROM profiles WHERE id = $1 AND tenant_id = $2`,
		profileID, tenantID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Profile{}, ErrNotFound
	}
	if err != nil {
		return Profile{}, fmt.Errorf("get profile: %w", err)
	}
	return item, nil
}

// Health summarises device states for operators. Failed devices degrade the
// fleet status; an empty fleet is not an error.
type Health struct {
	Status string         `json:"status"`
	Total  int            `json:"total"`
	States map[string]int `json:"states"`
}

// Health aggregates profiles for /v1/health/devices.
func (s *Service) Health(ctx context.Context, tenantID uuid.UUID) (Health, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT state, COUNT(*) FROM profiles WHERE tenant_id = $1 GROUP BY state`, tenantID)
	if err != nil {
		return Health{}, fmt.Errorf("aggregate device health: %w", err)
	}
	defer rows.Close()
	health := Health{Status: "ok", States: map[string]int{}}
	for rows.Next() {
		var state string
		var count int
		if err := rows.Scan(&state, &count); err != nil {
			return Health{}, fmt.Errorf("scan device health: %w", err)
		}
		health.States[state] = count
		health.Total += count
	}
	if err := rows.Err(); err != nil {
		return Health{}, fmt.Errorf("iterate device health: %w", err)
	}
	if health.States["failed"] > 0 {
		health.Status = "degraded"
	}
	return health, nil
}

// Create inserts a stopped profile. No worker is contacted at this stage.
func (s *Service) Create(ctx context.Context, tenantID uuid.UUID, input CreateInput) (Profile, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" || len([]rune(name)) > 120 {
		return Profile{}, errors.New("name must be 1-120 characters")
	}
	if input.Purpose == "" {
		input.Purpose = "general"
	}
	if input.Purpose != "general" && input.Purpose != "app_testing" && input.Purpose != "account_management" {
		return Profile{}, errors.New("invalid profile purpose")
	}
	if input.Capabilities == nil {
		input.Capabilities = []string{}
	}
	for _, capability := range input.Capabilities {
		if capability != "app_testing" && capability != "account_management" && capability != "general" {
			return Profile{}, errors.New("invalid profile capability")
		}
	}
	if input.AndroidVersion != nil && (*input.AndroidVersion < 8 || *input.AndroidVersion > 16) {
		return Profile{}, errors.New("android_version must be between 8 and 16")
	}
	backend := input.ExecutionBackend
	if backend == "" {
		backend = "redroid-arm"
	}
	if backend != "redroid-arm" && backend != "docker-android" {
		return Profile{}, errors.New("execution_backend must be redroid-arm or docker-android")
	}
	identity := input.Identity
	if len(identity) == 0 {
		identity = json.RawMessage(`{}`)
	}
	var object map[string]any
	if err := json.Unmarshal(identity, &object); err != nil || object == nil {
		return Profile{}, errors.New("identity must be a JSON object")
	}

	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return Profile{}, fmt.Errorf("begin create profile: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	item, err := scanProfile(tx.QueryRow(ctx, `
		INSERT INTO profiles (tenant_id, name, android_version, execution_backend, identity,purpose,capabilities)
		VALUES ($1, $2, $3, $4, $5,$6,$7)
		RETURNING `+profileColumns,
		tenantID, name, input.AndroidVersion, backend, string(identity), input.Purpose, input.Capabilities))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Profile{}, ErrNameTaken
		}
		return Profile{}, fmt.Errorf("insert profile: %w", err)
	}
	if _, err := events.Publish(ctx, tx, tenantID, "device.created", map[string]any{
		"device_id": item.ID,
		"name":      item.Name,
		"state":     item.State,
	}); err != nil {
		return Profile{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Profile{}, fmt.Errorf("commit create profile: %w", err)
	}
	return item, nil
}

// Start acquires a worker lease and moves the device to running.
func (s *Service) Start(ctx context.Context, tenantID, profileID uuid.UUID) (StartResult, error) {
	return s.start(ctx, tenantID, profileID, uuid.Nil)
}

func (s *Service) StartForFleet(ctx context.Context, tenantID, profileID, runID uuid.UUID) (StartResult, error) {
	return s.start(ctx, tenantID, profileID, runID)
}

func (s *Service) start(ctx context.Context, tenantID, profileID, runID uuid.UUID) (StartResult, error) {
	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return StartResult{}, fmt.Errorf("begin start: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	item, err := lockProfile(ctx, tx, tenantID, profileID)
	if err != nil {
		return StartResult{}, err
	}
	if err := checkFleetReservation(ctx, tx, profileID, runID); err != nil {
		return StartResult{}, err
	}
	switch item.State {
	case "running":
		return StartResult{}, fmt.Errorf("%w: device is already running", ErrStateConflict)
	case "starting", "stopping", "provisioning":
		return StartResult{}, fmt.Errorf("%w: device is transitioning", ErrStateConflict)
	case "stopped", "failed":
	case "destroyed":
		return StartResult{}, ErrNotFound
	default:
		return StartResult{}, fmt.Errorf("%w: device cannot start from %s", ErrStateConflict, item.State)
	}

	// A stopped device should not hold a lease, but clean up if a previous
	// process crashed between the state write and the lease release.
	if existing, err := lockedRuntimeLease(ctx, tx, tenantID, profileID); err != nil {
		return StartResult{}, err
	} else if existing != nil {
		multi, err := multiRuntimeWorker(ctx, tx, existing.WorkerID)
		if err != nil {
			return StartResult{}, err
		}
		if multi {
			return StartResult{}, fmt.Errorf("%w: stop the existing isolated runtime before starting again", ErrStateConflict)
		}
	}
	if _, err := s.leases.ReleaseActive(ctx, tx, tenantID, profileID); err != nil {
		return StartResult{}, err
	}
	var lease Lease
	if runID == uuid.Nil {
		lease, err = s.leases.Acquire(ctx, tx, tenantID, profileID)
	} else {
		lease, err = s.leases.AcquireRolling(ctx, tx, tenantID, profileID)
	}
	if err != nil {
		return StartResult{}, err
	}
	multi, err := multiRuntimeWorker(ctx, tx, lease.WorkerID)
	if err != nil {
		return StartResult{}, err
	}
	state := "running"
	if !multi {
		if err := s.rejectLegacyPolicy(ctx, tx, lease); err != nil {
			return StartResult{}, err
		}
	}
	if multi {
		state = "starting"
		if err := s.queueRuntimeCommand(ctx, tx, lease, "device.start"); err != nil {
			return StartResult{}, err
		}
	}
	item, err = scanProfile(tx.QueryRow(ctx, `
		UPDATE profiles SET state = $3 WHERE id = $1 AND tenant_id = $2
		RETURNING `+profileColumns, profileID, tenantID, state))
	if err != nil {
		return StartResult{}, fmt.Errorf("mark profile running: %w", err)
	}
	if _, err := events.Publish(ctx, tx, tenantID, "device.started", map[string]any{
		"device_id": item.ID,
		"worker_id": lease.WorkerID,
		"lease_id":  lease.ID,
	}); err != nil {
		return StartResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return StartResult{}, fmt.Errorf("commit start: %w", err)
	}
	item.RuntimeCommandQueued = multi
	return StartResult{Profile: item, Lease: lease}, nil
}

// Stop releases the lease. Stopping an already-stopped device is idempotent.
func (s *Service) Stop(ctx context.Context, tenantID, profileID uuid.UUID) (Profile, error) {
	return s.stop(ctx, tenantID, profileID, uuid.Nil)
}

func (s *Service) StopForFleet(ctx context.Context, tenantID, profileID, runID uuid.UUID) (Profile, error) {
	return s.stop(ctx, tenantID, profileID, runID)
}

func (s *Service) stop(ctx context.Context, tenantID, profileID, runID uuid.UUID) (Profile, error) {
	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return Profile{}, fmt.Errorf("begin stop: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	item, err := lockProfile(ctx, tx, tenantID, profileID)
	if err != nil {
		return Profile{}, err
	}
	if err := checkFleetReservation(ctx, tx, profileID, runID); err != nil {
		return Profile{}, err
	}
	switch item.State {
	case "destroyed":
		return Profile{}, ErrNotFound
	case "stopped":
		return item, nil
	case "stopping":
		item.RuntimeCommandQueued = true
		return item, nil
	case "failed", "running", "starting":
	default:
		return Profile{}, fmt.Errorf("%w: device cannot stop from %s", ErrStateConflict, item.State)
	}
	assignment, err := lockedRuntimeLease(ctx, tx, tenantID, profileID)
	if err != nil {
		return Profile{}, err
	}
	if assignment != nil {
		multi, err := multiRuntimeWorker(ctx, tx, assignment.WorkerID)
		if err != nil {
			return Profile{}, err
		}
		if multi {
			if err := s.queueRuntimeCommand(ctx, tx, *assignment, "device.stop"); err != nil {
				return Profile{}, err
			}
			item, err = scanProfile(tx.QueryRow(ctx, `UPDATE profiles SET state='stopping' WHERE id=$1 AND tenant_id=$2 RETURNING `+profileColumns, profileID, tenantID))
			if err != nil {
				return Profile{}, err
			}
			if err := tx.Commit(ctx); err != nil {
				return Profile{}, err
			}
			item.RuntimeCommandQueued = true
			return item, nil
		}
	}
	released, err := s.leases.ReleaseActive(ctx, tx, tenantID, profileID)
	if err != nil {
		return Profile{}, err
	}
	item, err = scanProfile(tx.QueryRow(ctx, `
		UPDATE profiles SET state = 'stopped' WHERE id = $1 AND tenant_id = $2
		RETURNING `+profileColumns, profileID, tenantID))
	if err != nil {
		return Profile{}, fmt.Errorf("mark profile stopped: %w", err)
	}
	if _, err := events.Publish(ctx, tx, tenantID, "device.stopped", map[string]any{
		"device_id": item.ID,
		"lease_id":  released,
	}); err != nil {
		return Profile{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Profile{}, fmt.Errorf("commit stop: %w", err)
	}
	return item, nil
}

// Restart replaces the lease and keeps the device running.
func (s *Service) Restart(ctx context.Context, tenantID, profileID uuid.UUID) (StartResult, error) {
	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return StartResult{}, fmt.Errorf("begin restart: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	item, err := lockProfile(ctx, tx, tenantID, profileID)
	if err != nil {
		return StartResult{}, err
	}
	if err := checkFleetReservation(ctx, tx, profileID, uuid.Nil); err != nil {
		return StartResult{}, err
	}
	switch item.State {
	case "running", "stopped", "failed":
	case "destroyed":
		return StartResult{}, ErrNotFound
	default:
		return StartResult{}, fmt.Errorf("%w: device cannot restart from %s", ErrStateConflict, item.State)
	}
	if existing, err := lockedRuntimeLease(ctx, tx, tenantID, profileID); err != nil {
		return StartResult{}, err
	} else if existing != nil {
		multi, err := multiRuntimeWorker(ctx, tx, existing.WorkerID)
		if err != nil {
			return StartResult{}, err
		}
		if multi {
			if item.State != "running" {
				return StartResult{}, fmt.Errorf("%w: stop the failed runtime before restarting", ErrStateConflict)
			}
			if err := s.queueRuntimeCommand(ctx, tx, *existing, "device.restart"); err != nil {
				return StartResult{}, err
			}
			item, err = scanProfile(tx.QueryRow(ctx, `UPDATE profiles SET state='starting' WHERE id=$1 AND tenant_id=$2 RETURNING `+profileColumns, profileID, tenantID))
			if err != nil {
				return StartResult{}, err
			}
			if err := tx.Commit(ctx); err != nil {
				return StartResult{}, err
			}
			item.RuntimeCommandQueued = true
			return StartResult{Profile: item, Lease: *existing}, nil
		}
	}
	if _, err := s.leases.ReleaseActive(ctx, tx, tenantID, profileID); err != nil {
		return StartResult{}, err
	}
	lease, err := s.leases.Acquire(ctx, tx, tenantID, profileID)
	if err != nil {
		return StartResult{}, err
	}
	multi, err := multiRuntimeWorker(ctx, tx, lease.WorkerID)
	if err != nil {
		return StartResult{}, err
	}
	state := "running"
	if !multi {
		if err := s.rejectLegacyPolicy(ctx, tx, lease); err != nil {
			return StartResult{}, err
		}
	}
	if multi {
		state = "starting"
		if err := s.queueRuntimeCommand(ctx, tx, lease, "device.start"); err != nil {
			return StartResult{}, err
		}
	}
	item, err = scanProfile(tx.QueryRow(ctx, `
		UPDATE profiles SET state = $3 WHERE id = $1 AND tenant_id = $2
		RETURNING `+profileColumns, profileID, tenantID, state))
	if err != nil {
		return StartResult{}, fmt.Errorf("mark profile restarted: %w", err)
	}
	if _, err := events.Publish(ctx, tx, tenantID, "device.restarted", map[string]any{
		"device_id": item.ID,
		"worker_id": lease.WorkerID,
		"lease_id":  lease.ID,
	}); err != nil {
		return StartResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return StartResult{}, fmt.Errorf("commit restart: %w", err)
	}
	item.RuntimeCommandQueued = multi
	return StartResult{Profile: item, Lease: lease}, nil
}

// ApplyRuntimeResult commits isolated lifecycle transitions only for the lease
// which issued the command. A failed stop retains its reservation so another
// profile cannot consume a slot before the host confirms teardown.
func (s *Service) ApplyRuntimeResult(ctx context.Context, tx pgx.Tx, command worker.Command) error {
	if command.Type != "device.start" && command.Type != "device.stop" && command.Type != "device.restart" {
		return nil
	}
	var payload struct {
		DeviceID string    `json:"device_id"`
		LeaseID  uuid.UUID `json:"lease_id"`
	}
	if err := json.Unmarshal(command.Payload, &payload); err != nil {
		return err
	}
	if payload.LeaseID == uuid.Nil {
		return nil
	}
	deviceID, err := uuid.Parse(payload.DeviceID)
	if err != nil {
		return err
	}
	var tenantID uuid.UUID
	var state string
	if err := tx.QueryRow(ctx, `SELECT tenant_id,state FROM profiles WHERE id=$1 FOR UPDATE`, deviceID).Scan(&tenantID, &state); err != nil {
		return err
	}
	assignment, err := lockedRuntimeLease(ctx, tx, tenantID, deviceID)
	if err != nil {
		return err
	}
	if assignment == nil || assignment.ID != payload.LeaseID || assignment.WorkerID == nil || *assignment.WorkerID != command.WorkerID {
		return nil
	}
	var latest uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id FROM worker_commands WHERE worker_id=$1 AND payload->>'lease_id'=$2 AND type IN ('device.start','device.stop','device.restart') ORDER BY created_at DESC,id DESC LIMIT 1`, command.WorkerID, payload.LeaseID.String()).Scan(&latest); err != nil {
		return err
	}
	if latest != command.ID {
		return nil
	}
	next := "failed"
	if command.Type == "device.stop" {
		if state != "stopping" {
			return nil
		}
		if command.State == "succeeded" {
			next = "stopped"
			if _, err := s.leases.ReleaseActive(ctx, tx, tenantID, deviceID); err != nil {
				return err
			}
		}
	} else {
		if state != "starting" {
			return nil
		}
		if command.State == "succeeded" {
			next = "running"
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE profiles SET state=$2,storage_worker_id=CASE WHEN $2='running' THEN $3 ELSE storage_worker_id END WHERE id=$1`, deviceID, next, command.WorkerID); err != nil {
		return err
	}
	_, err = events.Publish(ctx, tx, tenantID, "device."+next, map[string]any{"device_id": deviceID, "lease_id": payload.LeaseID})
	return err
}

// Destroy marks a stopped device as destroyed. Repeating the call is idempotent.
func (s *Service) Destroy(ctx context.Context, tenantID, profileID uuid.UUID) (Profile, error) {
	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return Profile{}, fmt.Errorf("begin destroy: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	item, err := lockProfile(ctx, tx, tenantID, profileID)
	if err != nil {
		return Profile{}, err
	}
	var providerReserved bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM provider_sessions WHERE profile_id=$1 AND status NOT IN ('completed','failed'))`, profileID).Scan(&providerReserved); err != nil {
		return Profile{}, err
	}
	if providerReserved {
		return Profile{}, fmt.Errorf("%w: profile reserved by a temporary provider", ErrStateConflict)
	}
	if err := checkFleetReservation(ctx, tx, profileID, uuid.Nil); err != nil {
		return Profile{}, err
	}
	if item.State == "destroyed" {
		return item, nil
	}
	leaseID, err := s.leases.ActiveID(ctx, tx, tenantID, profileID)
	if err != nil {
		return Profile{}, err
	}
	if leaseID != uuid.Nil {
		return Profile{}, fmt.Errorf("%w: stop the device before destroying it", ErrStateConflict)
	}
	if item.State != "stopped" && item.State != "failed" {
		return Profile{}, fmt.Errorf("%w: device cannot be destroyed from %s", ErrStateConflict, item.State)
	}
	item, err = scanProfile(tx.QueryRow(ctx, `
		UPDATE profiles SET state = 'destroyed', destroyed_at = now()
		WHERE id = $1 AND tenant_id = $2
		RETURNING `+profileColumns, profileID, tenantID))
	if err != nil {
		return Profile{}, fmt.Errorf("mark profile destroyed: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM profile_account_bindings WHERE profile_id=$1 AND tenant_id=$2`, profileID, tenantID); err != nil {
		return Profile{}, fmt.Errorf("release account binding: %w", err)
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT w.id FROM leases l JOIN workers w ON w.id=l.worker_id WHERE l.profile_id=$1 AND l.tenant_id=$2 AND w.capabilities @> '{"snapshot_runtime":true}'::jsonb AND NOT EXISTS(SELECT 1 FROM provider_sessions s WHERE s.worker_id=w.id AND s.status IN ('completed','failed'))`, profileID, tenantID)
	if err != nil {
		return Profile{}, err
	}
	var storageWorkers []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return Profile{}, err
		}
		storageWorkers = append(storageWorkers, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return Profile{}, err
	}
	for _, id := range storageWorkers {
		if _, err := worker.NewService(s.pool).EnqueueCommandOn(ctx, tx, id, "device.purge", map[string]any{"device_id": profileID}); err != nil {
			return Profile{}, err
		}
	}
	if _, err := events.Publish(ctx, tx, tenantID, "device.destroyed", map[string]any{
		"device_id": item.ID,
		"name":      item.Name,
	}); err != nil {
		return Profile{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Profile{}, fmt.Errorf("commit destroy: %w", err)
	}
	return item, nil
}

func lockProfile(ctx context.Context, tx pgx.Tx, tenantID, profileID uuid.UUID) (Profile, error) {
	item, err := scanProfile(tx.QueryRow(ctx, `
		SELECT `+profileColumns+` FROM profiles
		WHERE id = $1 AND tenant_id = $2
		FOR UPDATE`, profileID, tenantID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Profile{}, ErrNotFound
	}
	if err != nil {
		return Profile{}, fmt.Errorf("lock profile: %w", err)
	}
	return item, nil
}
