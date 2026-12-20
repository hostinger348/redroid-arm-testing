// Package worker owns worker-node inventory and draining.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zelodroid/control-plane/internal/db"
)

var (
	ErrNotFound      = errors.New("worker not found")
	ErrStateConflict = errors.New("worker is in a conflicting state")
)

// Worker is a machine that can host Android profiles.
type Worker struct {
	ID               uuid.UUID       `json:"id"`
	Name             string          `json:"name"`
	Endpoint         string          `json:"endpoint"`
	Status           string          `json:"status"`
	CapacityProfiles int             `json:"capacity_profiles"`
	ActiveProfiles   int             `json:"active_profiles"`
	DrainRequestedAt *time.Time      `json:"drain_requested_at,omitempty"`
	LastHeartbeatAt  *time.Time      `json:"last_heartbeat_at,omitempty"`
	EnrolledAt       *time.Time      `json:"enrolled_at,omitempty"`
	AgentVersion     *string         `json:"agent_version,omitempty"`
	Architecture     *string         `json:"architecture,omitempty"`
	Capabilities     json.RawMessage `json:"capabilities,omitempty"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

// Health is the aggregate payload for /v1/health/workers.
type Health struct {
	Status   string `json:"status"`
	Total    int    `json:"total"`
	Online   int    `json:"online"`
	Draining int    `json:"draining"`
	Offline  int    `json:"offline"`
	Disabled int    `json:"disabled"`
	Capacity int    `json:"capacity_profiles"`
	Active   int    `json:"active_profiles"`
}

// Service reads and mutates worker state.
type Service struct {
	pool *pgxpool.Pool
	ca   *CA
}

// NewService creates the worker service.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// SetCA attaches the worker certificate authority used for enrollment.
func (s *Service) SetCA(ca *CA) { s.ca = ca }

const workerColumns = `id, name, endpoint, status, capacity_profiles, active_profiles,
	drain_requested_at, last_heartbeat_at, enrolled_at, agent_version, architecture,
	capabilities, created_at, updated_at`

type scanner interface {
	Scan(dest ...any) error
}

func scanWorker(row scanner) (Worker, error) {
	var item Worker
	var capabilities []byte
	err := row.Scan(&item.ID, &item.Name, &item.Endpoint, &item.Status, &item.CapacityProfiles,
		&item.ActiveProfiles, &item.DrainRequestedAt, &item.LastHeartbeatAt, &item.EnrolledAt,
		&item.AgentVersion, &item.Architecture, &capabilities, &item.CreatedAt, &item.UpdatedAt)
	if err != nil {
		return item, err
	}
	if len(capabilities) == 0 || string(capabilities) == "null" {
		item.Capabilities = json.RawMessage(`{}`)
	} else {
		item.Capabilities = json.RawMessage(capabilities)
	}
	return item, nil
}

// List returns workers ordered by name.
func (s *Service) List(ctx context.Context, limit int) ([]Worker, error) {
	if limit < 1 || limit > 200 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `SELECT `+workerColumns+` FROM workers ORDER BY name, id LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("list workers: %w", err)
	}
	defer rows.Close()
	result := make([]Worker, 0, limit)
	for rows.Next() {
		item, err := scanWorker(rows)
		if err != nil {
			return nil, fmt.Errorf("scan worker: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate workers: %w", err)
	}
	return result, nil
}

// Drain stops new leases from being placed on a worker while existing leases
// continue running.
func (s *Service) Drain(ctx context.Context, workerID uuid.UUID) (Worker, error) {
	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return Worker{}, fmt.Errorf("begin drain: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	item, err := scanWorker(tx.QueryRow(ctx, `
		SELECT `+workerColumns+` FROM workers WHERE id = $1 FOR UPDATE`, workerID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Worker{}, ErrNotFound
	}
	if err != nil {
		return Worker{}, fmt.Errorf("lock worker: %w", err)
	}
	if item.Status == "draining" {
		return item, nil
	}
	if item.Status != "online" {
		return Worker{}, fmt.Errorf("%w: worker is %s", ErrStateConflict, item.Status)
	}
	item, err = scanWorker(tx.QueryRow(ctx, `
		UPDATE workers SET status = 'draining', drain_requested_at = now()
		WHERE id = $1
		RETURNING `+workerColumns, workerID))
	if err != nil {
		return Worker{}, fmt.Errorf("drain worker: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Worker{}, fmt.Errorf("commit drain: %w", err)
	}
	return item, nil
}

// Undrain re-enables a drained worker for new leases.
func (s *Service) Undrain(ctx context.Context, workerID uuid.UUID) (Worker, error) {
	conn := db.Conn(ctx, s.pool)
	item, err := scanWorker(conn.QueryRow(ctx, `
		UPDATE workers SET status = 'online', drain_requested_at = NULL
		WHERE id = $1 AND status = 'draining'
		RETURNING `+workerColumns, workerID))
	if errors.Is(err, pgx.ErrNoRows) {
		current, getErr := scanWorker(conn.QueryRow(ctx,
			`SELECT `+workerColumns+` FROM workers WHERE id = $1`, workerID))
		if errors.Is(getErr, pgx.ErrNoRows) {
			return Worker{}, ErrNotFound
		}
		if getErr != nil {
			return Worker{}, fmt.Errorf("load worker: %w", getErr)
		}
		if current.Status == "online" {
			return current, nil
		}
		return Worker{}, fmt.Errorf("%w: worker is %s", ErrStateConflict, current.Status)
	}
	if err != nil {
		return Worker{}, fmt.Errorf("undrain worker: %w", err)
	}
	return item, nil
}

// Health aggregates worker capacity and status for operators.
func (s *Service) Health(ctx context.Context, tenantID uuid.UUID) (Health, error) {
	var health Health
	err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE status = 'online'),
		       COUNT(*) FILTER (WHERE status = 'draining'),
		       COUNT(*) FILTER (WHERE status = 'offline'),
		       COUNT(*) FILTER (WHERE status = 'disabled'),
		       COALESCE(SUM(capacity_profiles), 0),
		       COALESCE(SUM(active_profiles), 0)
		FROM workers w WHERE (w.tenant_id IS NULL OR w.tenant_id=$1) AND NOT EXISTS(SELECT 1 FROM provider_sessions s WHERE s.worker_id=w.id AND s.status IN ('completed','failed'))`, tenantID).
		Scan(&health.Total, &health.Online, &health.Draining, &health.Offline,
			&health.Disabled, &health.Capacity, &health.Active)
	if err != nil {
		return Health{}, fmt.Errorf("aggregate worker health: %w", err)
	}
	health.Status = "degraded"
	if health.Online > 0 {
		health.Status = "ok"
	}
	return health, nil
}
