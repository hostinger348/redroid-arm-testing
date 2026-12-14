// Package audit writes the append-only security trail. Rows are protected by
// database triggers; application code can insert but never rewrite history.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zelodroid/control-plane/internal/db"
)

// Entry is one immutable audit record.
type Entry struct {
	TenantID   *uuid.UUID
	ActorType  string
	ActorID    string
	Action     string
	TargetType string
	TargetID   string
	RequestID  string
	IP         netip.Addr
	UserAgent  string
	StatusCode int
	Metadata   map[string]any
}

// Recorder persists audit entries.
type Recorder struct {
	pool *pgxpool.Pool
}

// NewRecorder returns a recorder backed by the shared pool.
func NewRecorder(pool *pgxpool.Pool) *Recorder {
	return &Recorder{pool: pool}
}

var validActorTypes = map[string]struct{}{
	"user": {}, "service_account": {}, "system": {}, "anonymous": {},
}

// Record inserts one entry. It never updates an existing row.
func (r *Recorder) Record(ctx context.Context, entry Entry) error {
	if _, ok := validActorTypes[entry.ActorType]; !ok {
		return fmt.Errorf("invalid audit actor type %q", entry.ActorType)
	}
	if strings.TrimSpace(entry.Action) == "" || len(entry.Action) > 120 {
		return fmt.Errorf("audit action must be 1-120 characters")
	}
	metadata := entry.Metadata
	if metadata == nil {
		metadata = map[string]any{}
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("encode audit metadata: %w", err)
	}
	var ip any
	if entry.IP.IsValid() {
		ip = entry.IP
	}
	_, err = db.Conn(ctx, r.pool).Exec(ctx, `
		INSERT INTO audit_entries
			(tenant_id, actor_type, actor_id, action, target_type, target_id,
			 request_id, ip, user_agent, status_code, metadata)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULLIF($10, 0), $11)`,
		entry.TenantID, entry.ActorType, entry.ActorID, entry.Action, entry.TargetType,
		entry.TargetID, entry.RequestID, ip, entry.UserAgent, entry.StatusCode, encoded)
	if err != nil {
		return fmt.Errorf("insert audit entry: %w", err)
	}
	return nil
}
