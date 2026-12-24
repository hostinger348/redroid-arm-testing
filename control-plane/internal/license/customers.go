package license

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/audit"
	"github.com/zelodroid/control-plane/internal/db"
)

// Customer is a tenant member provisioned by the owner from the portal.
type Customer struct {
	FirebaseUID string    `json:"firebase_uid"`
	UserID      uuid.UUID `json:"user_id"`
	Role        string    `json:"role"`
	Status      string    `json:"status"`
}

// ProvisionCustomer adds an approved portal customer to the tenant as an
// active tester so a license can be issued for them and their client can
// connect. Existing memberships keep their role and are only re-activated.
func (r *Repository) ProvisionCustomer(ctx context.Context, tenantID uuid.UUID, firebaseUID string, entry audit.Entry) (Customer, error) {
	if firebaseUID == "" || utf8.RuneCountInString(firebaseUID) > 128 || strings.ContainsRune(firebaseUID, 0) {
		return Customer{}, fmt.Errorf("%w: invalid customer Firebase UID", ErrInvalidInput)
	}
	tx, err := db.Begin(ctx, r.pool)
	if err != nil {
		return Customer{}, err
	}
	defer tx.Rollback(ctx)
	result := Customer{FirebaseUID: firebaseUID}
	if err := tx.QueryRow(ctx, `
		INSERT INTO users (firebase_uid) VALUES ($1)
		ON CONFLICT (firebase_uid) DO UPDATE SET firebase_uid = EXCLUDED.firebase_uid
		RETURNING id`, firebaseUID).Scan(&result.UserID); err != nil {
		return Customer{}, fmt.Errorf("upsert customer user: %w", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO memberships (tenant_id, user_id, role) VALUES ($1, $2, 'tester')
		ON CONFLICT (tenant_id, user_id) DO UPDATE SET status = 'active'
		RETURNING role, status`, tenantID, result.UserID).Scan(&result.Role, &result.Status); err != nil {
		return Customer{}, fmt.Errorf("upsert customer membership: %w", err)
	}
	entry.TenantID = &tenantID
	entry.Action = "customer.provisioned"
	entry.TargetType = "customer"
	entry.TargetID = firebaseUID
	entry.StatusCode = http.StatusCreated
	entry.Metadata = map[string]any{"role": result.Role}
	if err := audit.NewRecorder(r.pool).Record(db.WithTransaction(ctx, tx), entry); err != nil {
		return Customer{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Customer{}, err
	}
	return result, nil
}
