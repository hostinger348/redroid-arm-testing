// Package license manages control-plane licenses and reads legacy grant records.
package license

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrNotFound is returned for a license outside the caller's tenant.
var ErrNotFound = errors.New("license not found")

// License is the metadata for a control-plane license or a mirrored Phase 1 grant.
type License struct {
	ID                  uuid.UUID       `json:"id"`
	TenantID            uuid.UUID       `json:"tenant_id"`
	CustomerFirebaseUID string          `json:"customer_firebase_uid"`
	Product             string          `json:"product"`
	Environment         string          `json:"environment"`
	Status              string          `json:"status"`
	Revision            int             `json:"revision"`
	ExpiresAt           time.Time       `json:"expires_at"`
	Limits              json.RawMessage `json:"limits"`
	KeyID               string          `json:"key_id,omitempty"`
	Source              string          `json:"source"`
	RevokedAt           *time.Time      `json:"revoked_at,omitempty"`
	CreatedAt           time.Time       `json:"created_at"`
	UpdatedAt           time.Time       `json:"updated_at"`
	SignedGrant         string          `json:"signed_grant,omitempty"`
	MachineID           string          `json:"machine_id,omitempty"`
	MachineBindingID    *uuid.UUID      `json:"machine_binding_id,omitempty"`
	MachineTransferred  bool            `json:"machine_transferred"`
}

// Repository reads licenses for one tenant.
type Repository struct {
	pool *pgxpool.Pool
	// OwnerUID, when set, allows the configured license owner to move an
	// admin activation between machines at activation time (owner identity +
	// TOTP + one-time key already authenticate the owner). Client licenses
	// remain strictly machine-bound.
	OwnerUID string
}

// NewRepository creates the license repository.
func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

const licenseColumns = `id, tenant_id, customer_firebase_uid, product, environment, status,
	revision, expires_at, limits, COALESCE(key_id, ''), source, revoked_at, created_at, updated_at,
	COALESCE(signed_grant, ''), approved_machine_key, machine_binding_id, machine_transferred`

type scanner interface {
	Scan(dest ...any) error
}

func scanLicense(row scanner) (License, error) {
	var item License
	var limits, publicKey []byte
	if err := row.Scan(&item.ID, &item.TenantID, &item.CustomerFirebaseUID, &item.Product,
		&item.Environment, &item.Status, &item.Revision, &item.ExpiresAt, &limits, &item.KeyID,
		&item.Source, &item.RevokedAt, &item.CreatedAt, &item.UpdatedAt, &item.SignedGrant,
		&publicKey, &item.MachineBindingID, &item.MachineTransferred); err != nil {
		return License{}, err
	}
	item.Limits = json.RawMessage(limits)
	item.MachineID = machineID(publicKey)
	return item, nil
}

// List returns licenses for a tenant, newest first.
func (r *Repository) List(ctx context.Context, tenantID uuid.UUID, limit int) ([]License, error) {
	if limit < 1 || limit > 200 {
		limit = 100
	}
	rows, err := r.pool.Query(ctx, `
		SELECT `+licenseColumns+`
		FROM licenses
		WHERE tenant_id = $1
		ORDER BY created_at DESC, id
		LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("list licenses: %w", err)
	}
	defer rows.Close()
	result := make([]License, 0, limit)
	for rows.Next() {
		item, err := scanLicense(rows)
		if err != nil {
			return nil, fmt.Errorf("scan license: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate licenses: %w", err)
	}
	return result, nil
}

// Get returns one tenant-scoped license.
func (r *Repository) Get(ctx context.Context, tenantID, licenseID uuid.UUID) (License, error) {
	item, err := scanLicense(r.pool.QueryRow(ctx, `
		SELECT `+licenseColumns+` FROM licenses WHERE id = $1 AND tenant_id = $2`,
		licenseID, tenantID))
	if errors.Is(err, pgx.ErrNoRows) {
		return License{}, ErrNotFound
	}
	if err != nil {
		return License{}, fmt.Errorf("get license: %w", err)
	}
	return item, nil
}
