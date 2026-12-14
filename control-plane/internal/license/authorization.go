package license

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/zelodroid/control-plane/internal/auth"
)

// Entitlement errors deliberately do not distinguish foreign resources from
// expired, transferred or revoked credentials.
var (
	ErrClientEntitlement = errors.New("current client activation is required")
	ErrAdminEntitlement  = errors.New("current admin activation is required")
)

// AuthorizeClient revalidates a signed client activation against authoritative
// state. This is not a fresh proof of key possession: that remains the
// activation challenge protocol. Treat the certificate as a sensitive bearer
// credential.
func (r *Repository) AuthorizeClient(ctx context.Context, issuer *auth.Issuer, certificate string, tenantID, userID uuid.UUID) error {
	return r.authorize(ctx, issuer, certificate, tenantID, userID, ProductClient, ErrClientEntitlement)
}

// AuthorizeAdmin mirrors AuthorizeClient for the separate administrator
// entitlement: only a current, same-customer zelodroid-admin activation
// authorizes admin-console operations. A client activation never does.
func (r *Repository) AuthorizeAdmin(ctx context.Context, issuer *auth.Issuer, certificate string, tenantID, userID uuid.UUID) error {
	return r.authorize(ctx, issuer, certificate, tenantID, userID, ProductAdmin, ErrAdminEntitlement)
}

func (r *Repository) authorize(ctx context.Context, issuer *auth.Issuer, certificate string, tenantID, userID uuid.UUID, product string, denial error) error {
	if certificate == "" || len(certificate) > 8192 {
		return denial
	}
	claims, err := issuer.ParseActivation(certificate)
	if err != nil || claims.TenantID != tenantID || claims.Product != product {
		return denial
	}
	item, err := r.Get(ctx, tenantID, claims.LicenseID)
	if errors.Is(err, ErrNotFound) {
		return denial
	}
	if err != nil {
		return err
	}
	if checkStatus(item) != nil || item.Status != "issued" ||
		item.Source != "control-plane" || item.Product != product ||
		item.Environment != claims.Environment || item.Revision != claims.Revision ||
		item.MachineID != claims.Subject || item.MachineBindingID == nil ||
		*item.MachineBindingID != claims.BindingID {
		return denial
	}
	var uid string
	err = r.pool.QueryRow(ctx, `SELECT firebase_uid FROM users WHERE id = $1`, userID).Scan(&uid)
	if errors.Is(err, pgx.ErrNoRows) {
		return denial
	}
	if err != nil {
		return err
	}
	if uid != item.CustomerFirebaseUID {
		return denial
	}
	return nil
}
