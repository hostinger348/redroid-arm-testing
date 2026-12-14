package license

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/zelodroid/control-plane/internal/audit"
	"github.com/zelodroid/control-plane/internal/db"
)

var (
	ErrInvalidInput     = errors.New("invalid license request")
	ErrCustomerInactive = errors.New("customer has no active membership in this tenant")
	ErrExternalIssuer   = errors.New("license is managed by the local issuer")
	ErrRevisionConflict = errors.New("license revision or status changed")
)

type IssueInput struct {
	CustomerFirebaseUID string          `json:"customer_firebase_uid"`
	Product             string          `json:"product"`
	Environment         string          `json:"environment"`
	ExpiresAt           time.Time       `json:"expires_at"`
	Limits              json.RawMessage `json:"limits"`
	Reason              string          `json:"reason"`
	MachinePublicKey    string          `json:"machine_public_key"`
}

type Issued struct {
	License License `json:"license"`
	Key     string  `json:"key"`
}

// Issue creates a native staging license. Only the one-time response contains the key.
func (r *Repository) Issue(ctx context.Context, tenantID uuid.UUID, input IssueInput, entry audit.Entry) (Issued, error) {
	now := time.Now()
	if input.Environment != "staging" {
		return Issued{}, fmt.Errorf("%w: native issuance currently requires the staging environment", ErrInvalidInput)
	}
	if !input.ExpiresAt.After(now) || input.ExpiresAt.After(now.Add(3650*24*time.Hour)) {
		return Issued{}, fmt.Errorf("%w: expires_at must be in the future and within ten years", ErrInvalidInput)
	}
	if input.CustomerFirebaseUID == "" || utf8.RuneCountInString(input.CustomerFirebaseUID) > 128 || strings.ContainsRune(input.CustomerFirebaseUID, 0) {
		return Issued{}, fmt.Errorf("%w: invalid customer Firebase UID", ErrInvalidInput)
	}
	if err := validateLimits(input.Product, input.Limits); err != nil {
		return Issued{}, err
	}
	reason, err := validateReason(input.Reason)
	if err != nil {
		return Issued{}, err
	}
	_, approvedKey, err := parseMachineKey(input.MachinePublicKey)
	if err != nil {
		return Issued{}, err
	}

	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return Issued{}, fmt.Errorf("generate license key: %w", err)
	}
	key := base64.RawURLEncoding.EncodeToString(secret)
	hash := sha256.Sum256([]byte(key))

	tx, err := db.Begin(ctx, r.pool)
	if err != nil {
		return Issued{}, err
	}
	defer tx.Rollback(ctx)
	item, err := scanLicense(tx.QueryRow(ctx, `
		WITH customer AS (
			SELECT u.firebase_uid FROM users u
			JOIN memberships m ON m.user_id = u.id
			JOIN tenants t ON t.id = m.tenant_id
			WHERE t.id = $1 AND u.firebase_uid = $2
			  AND t.status = 'active' AND m.status = 'active' AND u.status = 'active'
			FOR SHARE OF t, m, u
		)
		INSERT INTO licenses (tenant_id, customer_firebase_uid, product, environment, expires_at, limits, source, key_hash, approved_machine_key)
		SELECT $1, firebase_uid, $3, $4, $5, $6, 'control-plane', $7, $8 FROM customer
		RETURNING `+licenseColumns, tenantID, input.CustomerFirebaseUID, input.Product,
		input.Environment, input.ExpiresAt, input.Limits, hash[:], approvedKey))
	if errors.Is(err, pgx.ErrNoRows) {
		return Issued{}, ErrCustomerInactive
	}
	if err != nil {
		return Issued{}, fmt.Errorf("insert license: %w", err)
	}
	if err := r.recordMutation(ctx, tx, entry, item, "license.issued", reason, http.StatusCreated); err != nil {
		return Issued{}, err
	}
	return Issued{License: item, Key: key}, nil
}

type StatusInput struct {
	ExpectedRevision int    `json:"expected_revision"`
	Reason           string `json:"reason"`
}

// ChangeStatus applies a revision-checked suspension or terminal revocation.
func (r *Repository) ChangeStatus(ctx context.Context, tenantID, id uuid.UUID, status string, input StatusInput, entry audit.Entry) (License, error) {
	if input.ExpectedRevision < 1 || (status != "suspended" && status != "revoked") {
		return License{}, ErrInvalidInput
	}
	reason, err := validateReason(input.Reason)
	if err != nil {
		return License{}, err
	}
	tx, err := db.Begin(ctx, r.pool)
	if err != nil {
		return License{}, err
	}
	defer tx.Rollback(ctx)

	item, err := scanLicense(tx.QueryRow(ctx, `
		SELECT `+licenseColumns+` FROM licenses WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return License{}, ErrNotFound
	}
	if err != nil {
		return License{}, fmt.Errorf("lock license: %w", err)
	}
	if item.Source != "control-plane" {
		return License{}, ErrExternalIssuer
	}
	if item.Revision != input.ExpectedRevision || item.Status == "revoked" || item.Status == status {
		return License{}, ErrRevisionConflict
	}
	item, err = scanLicense(tx.QueryRow(ctx, `
		UPDATE licenses SET status = $3, revision = revision + 1,
			revoked_at = CASE WHEN $3 = 'revoked' THEN now() ELSE NULL END
		WHERE tenant_id = $1 AND id = $2 RETURNING `+licenseColumns, tenantID, id, status))
	if err != nil {
		return License{}, fmt.Errorf("update license: %w", err)
	}
	if err := r.recordMutation(ctx, tx, entry, item, "license."+status, reason, http.StatusOK); err != nil {
		return License{}, err
	}
	return item, nil
}

func (r *Repository) recordMutation(ctx context.Context, tx pgx.Tx, entry audit.Entry, item License, action, reason string, status int) error {
	entry.TenantID = &item.TenantID
	entry.Action = action
	entry.TargetType = "license"
	entry.TargetID = item.ID.String()
	entry.StatusCode = status
	if entry.Metadata == nil {
		entry.Metadata = make(map[string]any)
	}
	entry.Metadata["product"] = item.Product
	entry.Metadata["environment"] = item.Environment
	entry.Metadata["revision"] = item.Revision
	entry.Metadata["reason"] = reason
	if err := audit.NewRecorder(r.pool).Record(db.WithTransaction(ctx, tx), entry); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func validateReason(input string) (string, error) {
	reason := strings.TrimSpace(input)
	if n := utf8.RuneCountInString(reason); n < 10 || n > 500 || strings.ContainsRune(reason, 0) {
		return "", fmt.Errorf("%w: reason must be 10–500 characters", ErrInvalidInput)
	}
	return reason, nil
}
