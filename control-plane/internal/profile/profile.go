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
	ID               uuid.UUID       `json:"id"`
	TenantID         uuid.UUID       `json:"tenant_id"`
	Name             string          `json:"name"`
	State            string          `json:"state"`
	AndroidVersion   *int            `json:"android_version,omitempty"`
	ExecutionBackend string          `json:"execution_backend"`
	Identity         json.RawMessage `json:"identity"`
	Purpose          string          `json:"purpose"`
	Capabilities     []string        `json:"capabilities"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
	DestroyedAt      *time.Time      `json:"destroyed_at,omitempty"`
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
	pool   *pgxpool.Pool
	leases *lease.Manager
}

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
	return *active.WorkerID, nil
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
	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return StartResult{}, fmt.Errorf("begin start: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	item, err := lockProfile(ctx, tx, tenantID, profileID)
	if err != nil {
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
	if _, err := s.leases.ReleaseActive(ctx, tx, tenantID, profileID); err != nil {
		return StartResult{}, err
	}
	lease, err := s.leases.Acquire(ctx, tx, tenantID, profileID)
	if err != nil {
		return StartResult{}, err
	}
	item, err = scanProfile(tx.QueryRow(ctx, `
		UPDATE profiles SET state = 'running' WHERE id = $1 AND tenant_id = $2
		RETURNING `+profileColumns, profileID, tenantID))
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
	return StartResult{Profile: item, Lease: lease}, nil
}

// Stop releases the lease. Stopping an already-stopped device is idempotent.
func (s *Service) Stop(ctx context.Context, tenantID, profileID uuid.UUID) (Profile, error) {
	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return Profile{}, fmt.Errorf("begin stop: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	item, err := lockProfile(ctx, tx, tenantID, profileID)
	if err != nil {
		return Profile{}, err
	}
	switch item.State {
	case "destroyed":
		return Profile{}, ErrNotFound
	case "stopped":
		return item, nil
	case "failed", "running", "starting":
	default:
		return Profile{}, fmt.Errorf("%w: device cannot stop from %s", ErrStateConflict, item.State)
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
	switch item.State {
	case "running", "stopped", "failed":
	case "destroyed":
		return StartResult{}, ErrNotFound
	default:
		return StartResult{}, fmt.Errorf("%w: device cannot restart from %s", ErrStateConflict, item.State)
	}
	if _, err := s.leases.ReleaseActive(ctx, tx, tenantID, profileID); err != nil {
		return StartResult{}, err
	}
	lease, err := s.leases.Acquire(ctx, tx, tenantID, profileID)
	if err != nil {
		return StartResult{}, err
	}
	item, err = scanProfile(tx.QueryRow(ctx, `
		UPDATE profiles SET state = 'running' WHERE id = $1 AND tenant_id = $2
		RETURNING `+profileColumns, profileID, tenantID))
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
	return StartResult{Profile: item, Lease: lease}, nil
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
