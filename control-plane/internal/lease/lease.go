// Package lease owns the exclusive profile-to-worker reservation. Leases are
// always created and released inside the caller's transaction so device state,
// worker load and the lease row commit atomically.
package lease

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrWorkerUnavailable means no online worker has spare capacity.
var ErrWorkerUnavailable = errors.New("no worker has spare capacity")

// Lease is one reservation.
type Lease struct {
	ID         uuid.UUID  `json:"id"`
	TenantID   uuid.UUID  `json:"tenant_id"`
	ProfileID  uuid.UUID  `json:"profile_id"`
	WorkerID   *uuid.UUID `json:"worker_id,omitempty"`
	State      string     `json:"state"`
	StartsAt   time.Time  `json:"starts_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	ReleasedAt *time.Time `json:"released_at,omitempty"`
}

// Manager acquires and releases leases.
type Manager struct {
	pool *pgxpool.Pool
	ttl  time.Duration
}

// NewManager constructs a lease manager with a fixed lease lifetime.
func NewManager(pool *pgxpool.Pool, ttl time.Duration) *Manager {
	return &Manager{pool: pool, ttl: ttl}
}

// Acquire reserves a worker for a profile. The worker row is locked with SKIP
// LOCKED so concurrent starts cannot overbook the same slot.
func (m *Manager) Acquire(ctx context.Context, tx pgx.Tx, tenantID, profileID uuid.UUID) (Lease, error) {
	return m.acquire(ctx, tx, tenantID, profileID, false, false, nil)
}

func (m *Manager) AcquireRolling(ctx context.Context, tx pgx.Tx, tenantID, profileID uuid.UUID) (Lease, error) {
	return m.acquire(ctx, tx, tenantID, profileID, true, false, nil)
}

func (m *Manager) AcquireSnapshot(ctx context.Context, tx pgx.Tx, tenantID, profileID uuid.UUID, preferred *uuid.UUID) (Lease, error) {
	return m.acquire(ctx, tx, tenantID, profileID, true, true, preferred)
}

func (m *Manager) acquire(ctx context.Context, tx pgx.Tx, tenantID, profileID uuid.UUID, rolling, snapshot bool, preferred *uuid.UUID) (Lease, error) {
	var workerID uuid.UUID
	err := tx.QueryRow(ctx, `
		SELECT id FROM workers
		WHERE status = 'online' AND active_profiles < capacity_profiles
		AND (enrolled_at IS NULL OR last_heartbeat_at>=now()-interval '30 seconds')
		AND (tenant_id IS NULL OR tenant_id=$5)
		AND (NOT COALESCE(capabilities @> '{"multi_profile_runtime":true}'::jsonb,false)
		     OR CASE WHEN jsonb_typeof(capabilities->'runtime_capacity')='number'
		             THEN active_profiles < (capabilities->>'runtime_capacity')::numeric ELSE false END)
	AND (NOT $1 OR (capabilities @> '{"multi_profile_runtime":true}'::jsonb AND CASE WHEN jsonb_typeof(capabilities->'scheduler_capacity')='number' THEN active_profiles < (capabilities->>'scheduler_capacity')::numeric ELSE false END))
	AND (NOT $2 OR capabilities @> '{"snapshot_runtime":true}'::jsonb)
	AND ($2 OR NOT EXISTS(SELECT 1 FROM profiles p WHERE p.id=$4 AND p.storage_worker_id IS NOT NULL AND p.storage_worker_id<>workers.id))
	AND (NOT EXISTS(SELECT 1 FROM provider_sessions s WHERE s.worker_id=workers.id) OR EXISTS(SELECT 1 FROM provider_sessions s WHERE s.worker_id=workers.id AND s.profile_id=$4 AND s.tenant_id=$5 AND s.status IN ('claimed','starting','running') AND s.warning_at>now() AND NOT s.cancel_requested))
	AND (NOT EXISTS(SELECT 1 FROM provider_sessions s WHERE s.profile_id=$4 AND s.status NOT IN ('completed','failed')) OR EXISTS(SELECT 1 FROM provider_sessions s WHERE s.profile_id=$4 AND s.worker_id=workers.id AND s.status IN ('claimed','starting','running') AND s.warning_at>now() AND NOT s.cancel_requested))
		ORDER BY CASE WHEN id=$3 THEN 0 ELSE 1 END,active_profiles, name
		LIMIT 1
		FOR UPDATE SKIP LOCKED`, rolling, snapshot, preferred, profileID, tenantID).Scan(&workerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Lease{}, ErrWorkerUnavailable
	}
	if err != nil {
		return Lease{}, fmt.Errorf("select worker: %w", err)
	}
	var result Lease
	err = tx.QueryRow(ctx, `
		INSERT INTO leases (tenant_id, profile_id, worker_id, expires_at)
		VALUES ($1, $2, $3, LEAST(now() + ($4::int * interval '1 second'), COALESCE((SELECT expires_at FROM provider_sessions WHERE profile_id=$2 AND worker_id=$3 AND status IN ('claimed','starting','running')), 'infinity'::timestamptz)))
		RETURNING id, tenant_id, profile_id, worker_id, state, starts_at, expires_at, released_at`,
		tenantID, profileID, workerID, int(m.ttl.Seconds())).
		Scan(&result.ID, &result.TenantID, &result.ProfileID, &result.WorkerID,
			&result.State, &result.StartsAt, &result.ExpiresAt, &result.ReleasedAt)
	if err != nil {
		return Lease{}, fmt.Errorf("insert lease: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE workers SET active_profiles = active_profiles + 1 WHERE id = $1`, workerID); err != nil {
		return Lease{}, fmt.Errorf("increment worker load: %w", err)
	}
	return result, nil
}

// ReleaseActive releases any active lease for a profile and returns its id.
func (m *Manager) ReleaseActive(ctx context.Context, tx pgx.Tx, tenantID, profileID uuid.UUID) (uuid.UUID, error) {
	var leaseID uuid.UUID
	var workerID *uuid.UUID
	err := tx.QueryRow(ctx, `
		UPDATE leases
		SET state = 'released', released_at = now()
		WHERE tenant_id = $1 AND profile_id = $2 AND state = 'active'
		RETURNING id, worker_id`, tenantID, profileID).Scan(&leaseID, &workerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("release lease: %w", err)
	}
	if workerID != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE workers SET active_profiles = GREATEST(active_profiles - 1, 0)
			WHERE id = $1`, *workerID); err != nil {
			return uuid.Nil, fmt.Errorf("decrement worker load: %w", err)
		}
	}
	return leaseID, nil
}

// ActiveID returns the active lease id for a profile, if any.
func (m *Manager) ActiveID(ctx context.Context, tx pgx.Tx, tenantID, profileID uuid.UUID) (uuid.UUID, error) {
	var leaseID uuid.UUID
	err := tx.QueryRow(ctx, `
		SELECT id FROM leases
		WHERE tenant_id = $1 AND profile_id = $2 AND state = 'active'`, tenantID, profileID).Scan(&leaseID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("load active lease: %w", err)
	}
	return leaseID, nil
}

// ActiveLease returns a device's active lease, or nil when it has none.
func (m *Manager) ActiveLease(ctx context.Context, tenantID, profileID uuid.UUID) (*Lease, error) {
	var item Lease
	err := m.pool.QueryRow(ctx, `
		SELECT id, tenant_id, profile_id, worker_id, state, starts_at, expires_at, released_at
		FROM leases
		WHERE tenant_id = $1 AND profile_id = $2 AND state = 'active'
		ORDER BY starts_at DESC
		LIMIT 1`, tenantID, profileID).
		Scan(&item.ID, &item.TenantID, &item.ProfileID, &item.WorkerID,
			&item.State, &item.StartsAt, &item.ExpiresAt, &item.ReleasedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load active lease: %w", err)
	}
	return &item, nil
}

// ListActive returns active leases for a tenant, used by operators and tests.
func (m *Manager) ListActive(ctx context.Context, tenantID uuid.UUID) ([]Lease, error) {
	rows, err := m.pool.Query(ctx, `
		SELECT id, tenant_id, profile_id, worker_id, state, starts_at, expires_at, released_at
		FROM leases
		WHERE tenant_id = $1 AND state = 'active'
		ORDER BY starts_at, id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list leases: %w", err)
	}
	defer rows.Close()
	result := make([]Lease, 0)
	for rows.Next() {
		var item Lease
		if err := rows.Scan(&item.ID, &item.TenantID, &item.ProfileID, &item.WorkerID,
			&item.State, &item.StartsAt, &item.ExpiresAt, &item.ReleasedAt); err != nil {
			return nil, fmt.Errorf("scan lease: %w", err)
		}
		result = append(result, item)
	}
	return result, rows.Err()
}
