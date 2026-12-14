// Package events is the durable, tenant-scoped event log behind the realtime
// stream. PostgreSQL is the source of truth; WebSocket clients replay by
// sequence number.
package events

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Querier is satisfied by both *pgxpool.Pool and pgx.Tx, so callers can publish
// inside the same transaction that changes domain state.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Event is one row of the replayable stream.
type Event struct {
	Seq       int64           `json:"seq"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

// Publish appends an event and returns its sequence number. Passing a pgx.Tx
// makes the event atomic with the state change.
func Publish(ctx context.Context, q Querier, tenantID uuid.UUID, eventType string, payload any) (int64, error) {
	if payload == nil {
		payload = map[string]any{}
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return 0, fmt.Errorf("encode event payload: %w", err)
	}
	var seq int64
	if err := q.QueryRow(ctx,
		`INSERT INTO events (tenant_id, type, payload) VALUES ($1, $2, $3) RETURNING seq`,
		tenantID, eventType, encoded).Scan(&seq); err != nil {
		return 0, fmt.Errorf("insert event %q: %w", eventType, err)
	}
	return seq, nil
}

// Store reads events for the WebSocket replay path.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns an event reader backed by the shared pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// List returns events with seq > afterSeq for one tenant, oldest first.
func (s *Store) List(ctx context.Context, tenantID uuid.UUID, afterSeq int64, limit int) ([]Event, error) {
	if limit < 1 || limit > 1000 {
		limit = 500
	}
	rows, err := s.pool.Query(ctx, `
		SELECT seq, type, payload, created_at
		FROM events
		WHERE tenant_id = $1 AND seq > $2
		ORDER BY seq
		LIMIT $3`, tenantID, afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	defer rows.Close()

	result := make([]Event, 0, limit)
	for rows.Next() {
		var event Event
		if err := rows.Scan(&event.Seq, &event.Type, &event.Payload, &event.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		result = append(result, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate events: %w", err)
	}
	return result, nil
}

// LatestSeq returns the newest event sequence for a tenant, or zero.
func (s *Store) LatestSeq(ctx context.Context, tenantID uuid.UUID) (int64, error) {
	var seq int64
	err := s.pool.QueryRow(ctx,
		`SELECT COALESCE(MAX(seq), 0) FROM events WHERE tenant_id = $1`, tenantID).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("latest event seq: %w", err)
	}
	return seq, nil
}
