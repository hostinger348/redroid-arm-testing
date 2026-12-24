package license

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/zelodroid/control-plane/internal/audit"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/db"
)

var (
	ErrInvalidKey      = errors.New("invalid activation key")
	ErrWrongProduct    = errors.New("incorrect product key type")
	ErrExpired         = errors.New("license expired")
	ErrSuspended       = errors.New("license suspended")
	ErrRevoked         = errors.New("license revoked")
	ErrMachineMismatch = errors.New("machine does not match the approved binding")
	ErrMachineLimit    = errors.New("the license already has its one active machine")
	ErrMachineUnpinned = errors.New("license has no approved machine")
	ErrMachineProof    = errors.New("invalid machine signature")
	ErrChallenge       = errors.New("expired, invalid or already consumed challenge")
	ErrTransferUsed    = errors.New("the one permitted transfer has been used")
	ErrNoActiveBinding = errors.New("license has no active machine to replace")
)

type Challenge struct {
	ID        uuid.UUID `json:"challenge_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

type MachineProof struct {
	ChallengeID      uuid.UUID `json:"challenge_id"`
	MachinePublicKey string    `json:"machine_public_key"`
	Signature        string    `json:"signature"`
}

type ActivateInput struct {
	Key           string `json:"key"`
	Product       string `json:"product"`
	ClientVersion string `json:"client_version,omitempty"`
	MachineProof
}

type VerifyInput struct {
	Certificate   string `json:"certificate"`
	Product       string `json:"product"`
	ClientVersion string `json:"client_version,omitempty"`
	MachineProof
}

type Activation struct {
	License     License `json:"license"`
	Certificate string  `json:"certificate"`
}

func (r *Repository) Challenge(ctx context.Context) (Challenge, error) {
	var result Challenge
	err := r.pool.QueryRow(ctx, `
		WITH expired AS (
			DELETE FROM machine_challenges WHERE expires_at <= now()
		)
		INSERT INTO machine_challenges DEFAULT VALUES RETURNING id, expires_at`).Scan(&result.ID, &result.ExpiresAt)
	return result, err
}

func consumeChallenge(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	tag, err := tx.Exec(ctx, `DELETE FROM machine_challenges WHERE id = $1 AND expires_at > clock_timestamp()`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrChallenge
	}
	return nil
}

func checkStatus(item License) error {
	switch item.Status {
	case "revoked":
		return ErrRevoked
	case "suspended":
		return ErrSuspended
	}
	if !time.Now().Before(item.ExpiresAt) {
		return ErrExpired
	}
	return nil
}

func requireActiveCustomer(ctx context.Context, tx pgx.Tx, item License) error {
	var marker int
	err := tx.QueryRow(ctx, `SELECT 1 FROM memberships m
		JOIN users u ON u.id = m.user_id JOIN tenants t ON t.id = m.tenant_id
		WHERE m.tenant_id = $1 AND u.firebase_uid = $2
		AND m.status = 'active' AND u.status = 'active' AND t.status = 'active'
		FOR SHARE OF m, u, t`, item.TenantID, item.CustomerFirebaseUID).Scan(&marker)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrCustomerInactive
	}
	return err
}

func (r *Repository) Activate(ctx context.Context, issuer *auth.Issuer, input ActivateInput, entry audit.Entry) (Activation, error) {
	if len(input.Key) != base64.RawURLEncoding.EncodedLen(32) {
		return Activation{}, ErrInvalidKey
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(input.Key); err != nil {
		return Activation{}, ErrInvalidKey
	}
	pub, raw, err := parseMachineKey(input.MachinePublicKey)
	if err != nil {
		return Activation{}, err
	}
	if !verifyMachineProof(pub, machinePurpose("activate", input.Product, input.ClientVersion), input.ChallengeID, input.Key, input.Signature) {
		return Activation{}, ErrMachineProof
	}
	digest := sha256.Sum256([]byte(input.Key))
	tx, err := db.Begin(ctx, r.pool)
	if err != nil {
		return Activation{}, err
	}
	defer tx.Rollback(ctx)
	item, err := scanLicense(tx.QueryRow(ctx, `
		SELECT `+licenseColumns+` FROM licenses
		WHERE key_hash = $1 AND source = 'control-plane' AND environment = 'staging' FOR UPDATE`, digest[:]))
	if errors.Is(err, pgx.ErrNoRows) {
		return Activation{}, ErrInvalidKey
	}
	if err != nil {
		return Activation{}, err
	}
	if input.Product != item.Product {
		return Activation{}, ErrWrongProduct
	}
	if err := checkStatus(item); err != nil {
		return Activation{}, err
	}
	if item.MachineID == "" {
		return Activation{}, ErrMachineUnpinned
	}
	if item.MachineID != machineID(raw) {
		if r.OwnerUID != "" && item.Product == ProductAdmin && item.CustomerFirebaseUID == r.OwnerUID {
			// The configured owner may activate admin from any browser/machine;
			// the binding moves and the move is audited.
			item, err = scanLicense(tx.QueryRow(ctx, `
				UPDATE licenses SET approved_machine_key = $2, machine_binding_id = NULL, machine_transferred = true
				WHERE id = $1 RETURNING `+licenseColumns, item.ID, raw))
			if err != nil {
				return Activation{}, err
			}
			if err := r.recordRebind(ctx, tx, entry, item); err != nil {
				return Activation{}, err
			}
		} else if item.MachineBindingID != nil {
			return Activation{}, ErrMachineLimit
		} else {
			return Activation{}, ErrMachineMismatch
		}
	}
	if err := requireActiveCustomer(ctx, tx, item); err != nil {
		return Activation{}, err
	}
	if err := consumeChallenge(ctx, tx, input.ChallengeID); err != nil {
		return Activation{}, err
	}
	if item.MachineBindingID == nil {
		item, err = scanLicense(tx.QueryRow(ctx, `UPDATE licenses SET machine_binding_id = gen_random_uuid()
			WHERE id = $1 RETURNING `+licenseColumns, item.ID))
		if err != nil {
			return Activation{}, err
		}
	}
	now := time.Now()
	cert, err := issuer.SignActivation(auth.ActivationClaims{
		TenantID: item.TenantID, LicenseID: item.ID, BindingID: *item.MachineBindingID,
		Product: item.Product, Environment: item.Environment, Revision: item.Revision, Limits: item.Limits,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject: item.MachineID, IssuedAt: jwt.NewNumericDate(now), NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(item.ExpiresAt), ID: uuid.NewString(),
		},
	})
	if err != nil {
		return Activation{}, fmt.Errorf("sign activation certificate: %w", err)
	}
	entry.ActorType, entry.ActorID = "system", item.MachineID
	entry.Metadata = map[string]any{"binding_id": item.MachineBindingID, "machine_id": item.MachineID}
	if err := r.recordMutation(ctx, tx, entry, item, "license.activated", "", http.StatusOK); err != nil {
		return Activation{}, err
	}
	return Activation{License: item, Certificate: cert}, nil
}

// recordRebind writes the owner admin rebind audit row inside the activation
// transaction without committing it (the activation commits at its end).
func (r *Repository) recordRebind(ctx context.Context, tx pgx.Tx, entry audit.Entry, item License) error {
	// The HTTP handler entry carries no actor until the activation record; the
	// recorder rejects an empty actor type, so this row sets its own.
	entry.ActorType, entry.ActorID = "system", item.MachineID
	entry.TenantID = &item.TenantID
	entry.Action = "license.admin_rebind"
	entry.TargetType = "license"
	entry.TargetID = item.ID.String()
	entry.StatusCode = http.StatusOK
	entry.Metadata = map[string]any{
		"product": item.Product, "environment": item.Environment,
		"reason": "Owner admin activation moved to a new machine.",
	}
	return audit.NewRecorder(r.pool).Record(db.WithTransaction(ctx, tx), entry)
}

// VerifyActivation requires a valid certificate, fresh proof of key possession and
// the current database state. A signature alone is never treated as authorization.
func (r *Repository) VerifyActivation(ctx context.Context, issuer *auth.Issuer, input VerifyInput) (License, error) {
	if len(input.Certificate) > 8192 {
		return License{}, auth.ErrInvalidCertificate
	}
	claims, err := issuer.ParseActivation(input.Certificate)
	if err != nil {
		return License{}, err
	}
	if claims.Product != input.Product {
		return License{}, ErrWrongProduct
	}
	pub, raw, err := parseMachineKey(input.MachinePublicKey)
	if err != nil {
		return License{}, err
	}
	if machineID(raw) != claims.Subject ||
		!verifyMachineProof(pub, machinePurpose("verify", input.Product, input.ClientVersion), input.ChallengeID, input.Certificate, input.Signature) {
		return License{}, ErrMachineProof
	}
	tx, err := db.Begin(ctx, r.pool)
	if err != nil {
		return License{}, err
	}
	defer tx.Rollback(ctx)
	item, err := scanLicense(tx.QueryRow(ctx, `SELECT `+licenseColumns+` FROM licenses
		WHERE id = $1 AND tenant_id = $2 FOR SHARE`, claims.LicenseID, claims.TenantID))
	if errors.Is(err, pgx.ErrNoRows) {
		return License{}, auth.ErrInvalidCertificate
	}
	if err != nil {
		return License{}, err
	}
	if err := checkStatus(item); err != nil {
		return License{}, err
	}
	if item.Source != "control-plane" || item.Product != claims.Product || item.Environment != claims.Environment ||
		item.MachineID != claims.Subject || item.MachineBindingID == nil || *item.MachineBindingID != claims.BindingID ||
		item.Revision != claims.Revision {
		return License{}, auth.ErrInvalidCertificate
	}
	if err := requireActiveCustomer(ctx, tx, item); err != nil {
		return License{}, err
	}
	if err := consumeChallenge(ctx, tx, input.ChallengeID); err != nil {
		return License{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return License{}, err
	}
	return item, nil
}

type TransferInput struct {
	StatusInput
	MachinePublicKey string `json:"machine_public_key"`
}

// Transfer consumes the one replacement, invalidates the old binding immediately,
// and pins the next activation to the exact replacement key approved by the owner.
func (r *Repository) Transfer(ctx context.Context, tenantID, id uuid.UUID, input TransferInput, entry audit.Entry) (License, error) {
	reason, err := validateReason(input.Reason)
	if err != nil {
		return License{}, err
	}
	_, key, err := parseMachineKey(input.MachinePublicKey)
	if err != nil {
		return License{}, err
	}
	tx, err := db.Begin(ctx, r.pool)
	if err != nil {
		return License{}, err
	}
	defer tx.Rollback(ctx)
	item, err := scanLicense(tx.QueryRow(ctx, `SELECT `+licenseColumns+` FROM licenses
		WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, id, tenantID))
	if errors.Is(err, pgx.ErrNoRows) {
		return License{}, ErrNotFound
	}
	if err != nil {
		return License{}, err
	}
	if item.Source != "control-plane" {
		return License{}, ErrExternalIssuer
	}
	if err := checkStatus(item); err != nil {
		return License{}, err
	}
	if input.ExpectedRevision != item.Revision {
		return License{}, ErrRevisionConflict
	}
	if item.MachineTransferred {
		return License{}, ErrTransferUsed
	}
	if item.MachineBindingID == nil {
		return License{}, ErrNoActiveBinding
	}
	if item.MachineID == machineID(key) {
		return License{}, fmt.Errorf("%w: replacement must be a different machine", ErrInvalidInput)
	}
	if err := requireActiveCustomer(ctx, tx, item); err != nil {
		return License{}, err
	}
	oldMachine, oldBinding := item.MachineID, *item.MachineBindingID
	item, err = scanLicense(tx.QueryRow(ctx, `UPDATE licenses SET approved_machine_key = $2,
		machine_binding_id = NULL, machine_transferred = true, revision = revision + 1
		WHERE id = $1 RETURNING `+licenseColumns, id, key))
	if err != nil {
		return License{}, err
	}
	entry.Metadata = map[string]any{"previous_machine_id": oldMachine, "previous_binding_id": oldBinding, "replacement_machine_id": item.MachineID}
	if err := r.recordMutation(ctx, tx, entry, item, "license.machine_transfer_approved", reason, http.StatusOK); err != nil {
		return License{}, err
	}
	return item, nil
}
