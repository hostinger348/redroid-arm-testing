package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zelodroid/control-plane/internal/db"
)

const (
	serviceKeyLifetime = 90 * 24 * time.Hour
	serviceKeyGrace    = 24 * time.Hour
)

// ServiceAccount is the non-secret representation returned by the API.
type ServiceAccount struct {
	ID                 uuid.UUID  `json:"id"`
	TenantID           uuid.UUID  `json:"tenant_id"`
	Name               string     `json:"name"`
	Description        string     `json:"description"`
	Scopes             []string   `json:"scopes"`
	Status             string     `json:"status"`
	RateLimitPerMinute int        `json:"rate_limit_per_minute"`
	CreatedBy          *uuid.UUID `json:"created_by,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	LastUsedAt         *time.Time `json:"last_used_at,omitempty"`
}

// ServiceAccountKey is public key metadata. Secret material is never stored or
// returned after creation.
type ServiceAccountKey struct {
	ID               uuid.UUID  `json:"id"`
	ServiceAccountID uuid.UUID  `json:"service_account_id"`
	CreatedAt        time.Time  `json:"created_at"`
	ExpiresAt        time.Time  `json:"expires_at"`
	GraceUntil       *time.Time `json:"grace_until,omitempty"`
	RevokedAt        *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt       *time.Time `json:"last_used_at,omitempty"`
}

// CreatedServiceAccount bundles a new account with the one-time plaintext key.
type CreatedServiceAccount struct {
	Account     ServiceAccount    `json:"service_account"`
	Key         string            `json:"key"`
	KeyMetadata ServiceAccountKey `json:"key_metadata"`
}

// CreateServiceAccountInput is the validated handler input.
type CreateServiceAccountInput struct {
	Name               string
	Description        string
	Scopes             []string
	RateLimitPerMinute int
	CreatedBy          uuid.UUID
}

// AuthenticatedKey is the result of successful API-key authentication.
type AuthenticatedKey struct {
	Principal    Principal
	Account      ServiceAccount
	KeyID        uuid.UUID
	KeyExpiresAt time.Time
}

// CreateServiceAccount inserts an account and its first key atomically.
func (s *Service) CreateServiceAccount(ctx context.Context, tenantID uuid.UUID, input CreateServiceAccountInput) (CreatedServiceAccount, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" || len([]rune(name)) > 120 {
		return CreatedServiceAccount{}, errors.New("name must be 1-120 characters")
	}
	description := strings.TrimSpace(input.Description)
	if len([]rune(description)) > 500 {
		return CreatedServiceAccount{}, errors.New("description must be at most 500 characters")
	}
	scopes, err := NormalizeScopes(input.Scopes)
	if err != nil {
		return CreatedServiceAccount{}, err
	}
	if input.RateLimitPerMinute == 0 {
		input.RateLimitPerMinute = 100
	}
	if input.RateLimitPerMinute < 1 || input.RateLimitPerMinute > 100000 {
		return CreatedServiceAccount{}, errors.New("rate_limit_per_minute must be between 1 and 100000")
	}

	keyID := uuid.New()
	rawKey, err := GenerateServiceKey(keyID)
	if err != nil {
		return CreatedServiceAccount{}, err
	}
	_, secret, _ := ParseServiceKey(rawKey)
	secretHash, err := HashSecret(secret)
	if err != nil {
		return CreatedServiceAccount{}, fmt.Errorf("hash service key: %w", err)
	}
	expiresAt := s.now().Add(serviceKeyLifetime)

	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return CreatedServiceAccount{}, fmt.Errorf("begin create service account: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var account ServiceAccount
	err = tx.QueryRow(ctx, `
		INSERT INTO service_accounts (tenant_id, name, description, scopes, rate_limit_per_minute, created_by)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, tenant_id, name, description, scopes, status, rate_limit_per_minute,
		          created_by, created_at, updated_at, last_used_at`,
		tenantID, name, description, scopes, input.RateLimitPerMinute, input.CreatedBy).
		Scan(&account.ID, &account.TenantID, &account.Name, &account.Description, &account.Scopes,
			&account.Status, &account.RateLimitPerMinute, &account.CreatedBy, &account.CreatedAt,
			&account.UpdatedAt, &account.LastUsedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return CreatedServiceAccount{}, ErrServiceAccountNameTaken
		}
		return CreatedServiceAccount{}, fmt.Errorf("insert service account: %w", err)
	}

	var key ServiceAccountKey
	err = tx.QueryRow(ctx, `
		INSERT INTO service_account_keys (id, service_account_id, secret_hash, expires_at)
		VALUES ($1, $2, $3, $4)
		RETURNING id, service_account_id, created_at, expires_at, grace_until, revoked_at, last_used_at`,
		keyID, account.ID, secretHash, expiresAt).
		Scan(&key.ID, &key.ServiceAccountID, &key.CreatedAt, &key.ExpiresAt, &key.GraceUntil, &key.RevokedAt, &key.LastUsedAt)
	if err != nil {
		return CreatedServiceAccount{}, fmt.Errorf("insert service account key: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return CreatedServiceAccount{}, fmt.Errorf("commit service account: %w", err)
	}
	return CreatedServiceAccount{Account: account, Key: rawKey, KeyMetadata: key}, nil
}

// ListServiceAccounts returns every account for one tenant.
func (s *Service) ListServiceAccounts(ctx context.Context, tenantID uuid.UUID) ([]ServiceAccount, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, tenant_id, name, description, scopes, status, rate_limit_per_minute,
		       created_by, created_at, updated_at, last_used_at
		FROM service_accounts
		WHERE tenant_id = $1
		ORDER BY created_at, id`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list service accounts: %w", err)
	}
	defer rows.Close()

	accounts := make([]ServiceAccount, 0)
	for rows.Next() {
		var account ServiceAccount
		if err := rows.Scan(&account.ID, &account.TenantID, &account.Name, &account.Description,
			&account.Scopes, &account.Status, &account.RateLimitPerMinute, &account.CreatedBy,
			&account.CreatedAt, &account.UpdatedAt, &account.LastUsedAt); err != nil {
			return nil, fmt.Errorf("scan service account: %w", err)
		}
		accounts = append(accounts, account)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate service accounts: %w", err)
	}
	return accounts, nil
}

// RotateServiceAccount issues a new key and leaves the previous key valid for a
// 24-hour grace period so deployments can be rolled without downtime.
func (s *Service) RotateServiceAccount(ctx context.Context, tenantID, accountID uuid.UUID) (CreatedServiceAccount, error) {
	keyID := uuid.New()
	rawKey, err := GenerateServiceKey(keyID)
	if err != nil {
		return CreatedServiceAccount{}, err
	}
	_, secret, _ := ParseServiceKey(rawKey)
	secretHash, err := HashSecret(secret)
	if err != nil {
		return CreatedServiceAccount{}, fmt.Errorf("hash service key: %w", err)
	}
	now := s.now()
	expiresAt := now.Add(serviceKeyLifetime)

	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return CreatedServiceAccount{}, fmt.Errorf("begin rotate: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var account ServiceAccount
	err = tx.QueryRow(ctx, `
		SELECT id, tenant_id, name, description, scopes, status, rate_limit_per_minute,
		       created_by, created_at, updated_at, last_used_at
		FROM service_accounts
		WHERE id = $1 AND tenant_id = $2
		FOR UPDATE`, accountID, tenantID).
		Scan(&account.ID, &account.TenantID, &account.Name, &account.Description, &account.Scopes,
			&account.Status, &account.RateLimitPerMinute, &account.CreatedBy, &account.CreatedAt,
			&account.UpdatedAt, &account.LastUsedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CreatedServiceAccount{}, ErrServiceAccountNotFound
	}
	if err != nil {
		return CreatedServiceAccount{}, fmt.Errorf("lock service account: %w", err)
	}
	if account.Status != "active" {
		return CreatedServiceAccount{}, ErrServiceAccountNotActive
	}

	if _, err := tx.Exec(ctx, `
		UPDATE service_account_keys
		SET expires_at = LEAST(expires_at, $2), grace_until = $2
		WHERE service_account_id = $1 AND revoked_at IS NULL AND expires_at > $3`,
		accountID, now.Add(serviceKeyGrace), now); err != nil {
		return CreatedServiceAccount{}, fmt.Errorf("schedule old key expiry: %w", err)
	}

	var key ServiceAccountKey
	err = tx.QueryRow(ctx, `
		INSERT INTO service_account_keys (id, service_account_id, secret_hash, expires_at)
		VALUES ($1, $2, $3, $4)
		RETURNING id, service_account_id, created_at, expires_at, grace_until, revoked_at, last_used_at`,
		keyID, accountID, secretHash, expiresAt).
		Scan(&key.ID, &key.ServiceAccountID, &key.CreatedAt, &key.ExpiresAt, &key.GraceUntil, &key.RevokedAt, &key.LastUsedAt)
	if err != nil {
		return CreatedServiceAccount{}, fmt.Errorf("insert rotated key: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return CreatedServiceAccount{}, fmt.Errorf("commit rotate: %w", err)
	}
	return CreatedServiceAccount{Account: account, Key: rawKey, KeyMetadata: key}, nil
}

// RevokeServiceAccount disables the account and revokes every key immediately.
func (s *Service) RevokeServiceAccount(ctx context.Context, tenantID, accountID uuid.UUID) (ServiceAccount, error) {
	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return ServiceAccount{}, fmt.Errorf("begin revoke: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var account ServiceAccount
	err = tx.QueryRow(ctx, `
		UPDATE service_accounts
		SET status = 'revoked'
		WHERE id = $1 AND tenant_id = $2
		RETURNING id, tenant_id, name, description, scopes, status, rate_limit_per_minute,
		          created_by, created_at, updated_at, last_used_at`, accountID, tenantID).
		Scan(&account.ID, &account.TenantID, &account.Name, &account.Description, &account.Scopes,
			&account.Status, &account.RateLimitPerMinute, &account.CreatedBy, &account.CreatedAt,
			&account.UpdatedAt, &account.LastUsedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ServiceAccount{}, ErrServiceAccountNotFound
	}
	if err != nil {
		return ServiceAccount{}, fmt.Errorf("revoke service account: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE service_account_keys SET revoked_at = now()
		WHERE service_account_id = $1 AND revoked_at IS NULL`, accountID); err != nil {
		return ServiceAccount{}, fmt.Errorf("revoke service account keys: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return ServiceAccount{}, fmt.Errorf("commit revoke: %w", err)
	}
	return account, nil
}

// AuthenticateServiceKey validates an opaque key. Every failure is intentionally
// reported as ErrInvalidServiceKey so callers cannot distinguish a missing key
// from a revoked or expired one.
func (s *Service) AuthenticateServiceKey(ctx context.Context, raw string) (AuthenticatedKey, error) {
	keyID, secret, err := ParseServiceKey(raw)
	if err != nil {
		_ = verifyDummyArgon(secret)
		return AuthenticatedKey{}, ErrInvalidServiceKey
	}
	var (
		result       AuthenticatedKey
		secretHash   string
		expiresAt    time.Time
		revokedAt    *time.Time
		graceUntil   *time.Time
		tenantStatus string
	)
	err = s.pool.QueryRow(ctx, `
		SELECT k.secret_hash, k.expires_at, k.revoked_at, k.grace_until,
		       sa.id, sa.tenant_id, sa.name, sa.description, sa.scopes, sa.status,
		       sa.rate_limit_per_minute, sa.created_by, sa.created_at, sa.updated_at,
		       sa.last_used_at, t.status
		FROM service_account_keys k
		JOIN service_accounts sa ON sa.id = k.service_account_id
		JOIN tenants t ON t.id = sa.tenant_id
		WHERE k.id = $1`, keyID).Scan(
		&secretHash, &expiresAt, &revokedAt, &graceUntil,
		&result.Account.ID, &result.Account.TenantID, &result.Account.Name, &result.Account.Description,
		&result.Account.Scopes, &result.Account.Status, &result.Account.RateLimitPerMinute,
		&result.Account.CreatedBy, &result.Account.CreatedAt, &result.Account.UpdatedAt,
		&result.Account.LastUsedAt, &tenantStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = verifyDummyArgon(secret)
		return AuthenticatedKey{}, ErrInvalidServiceKey
	}
	if err != nil {
		return AuthenticatedKey{}, fmt.Errorf("load service account key: %w", err)
	}
	if err := verifyArgon(secretHash, secret); err != nil {
		return AuthenticatedKey{}, ErrInvalidServiceKey
	}
	now := s.now()
	if revokedAt != nil || !now.Before(expiresAt) {
		return AuthenticatedKey{}, ErrInvalidServiceKey
	}
	if result.Account.Status != "active" || tenantStatus != "active" {
		return AuthenticatedKey{}, ErrInvalidServiceKey
	}
	_ = graceUntil
	result.KeyID = keyID
	result.KeyExpiresAt = expiresAt
	result.Principal = Principal{
		Kind:               KindServiceAccount,
		SubjectID:          result.Account.ID,
		TenantID:           result.Account.TenantID,
		Role:               "service_account",
		Scopes:             result.Account.Scopes,
		ExpiresAt:          expiresAt,
		ServiceKeyID:       keyID,
		RateLimitPerMinute: result.Account.RateLimitPerMinute,
	}
	return result, nil
}

// TouchServiceKey records last-used timestamps. Failures are non-fatal for the
// request and are handled by the caller.
func (s *Service) TouchServiceKey(ctx context.Context, keyID, accountID uuid.UUID) {
	_, _ = s.pool.Exec(ctx, `UPDATE service_account_keys SET last_used_at = now() WHERE id = $1`, keyID)
	_, _ = s.pool.Exec(ctx, `UPDATE service_accounts SET last_used_at = now() WHERE id = $1`, accountID)
}

func verifyArgon(hash, secret string) error {
	ok, err := VerifySecret(hash, secret)
	if err != nil || !ok {
		return ErrInvalidServiceKey
	}
	return nil
}

func verifyDummyArgon(secret string) error {
	if secret == "" {
		secret = "missing"
	}
	_, _ = VerifySecret(dummyHash, secret)
	return ErrInvalidServiceKey
}
