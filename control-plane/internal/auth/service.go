package auth

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/secretstore"
	"golang.org/x/crypto/bcrypt"
)

// Refresh tokens are hashed with bcrypt cost 12 as required by File 5 Part 7.5.
const refreshHashCost = 12

var (
	ErrMembershipRequired      = errors.New("the user is not a member of any tenant")
	ErrTenantSelectionRequired = errors.New("the user belongs to more than one tenant; tenant_id is required")
	ErrTenantInactive          = errors.New("the tenant is not active")
	ErrUserDisabled            = errors.New("the user account is disabled")
	ErrInvalidRefreshToken     = errors.New("invalid refresh token")
	ErrRefreshTokenReuse       = errors.New("refresh token reuse detected")
	ErrRefreshTokenExpired     = errors.New("refresh token expired")
	ErrMembershipInactive      = errors.New("tenant membership is not active")
	ErrInvalidServiceKey       = errors.New("invalid service account key")
	ErrServiceAccountNameTaken = errors.New("a service account with this name already exists")
	ErrServiceAccountNotFound  = errors.New("service account not found")
	ErrServiceAccountNotActive = errors.New("service account is not active")
	ErrServiceKeyExpired       = errors.New("service account key expired")
	ErrMFARequired             = errors.New("administrator sign-in requires a TOTP code")
	ErrMFAInvalid              = errors.New("TOTP code is invalid or expired")
)

// User is the control-plane representation of a Firebase identity.
type User struct {
	ID          uuid.UUID `json:"id"`
	FirebaseUID string    `json:"firebase_uid"`
	Email       string    `json:"email"`
	DisplayName string    `json:"display_name"`
	CreatedAt   time.Time `json:"created_at"`
}

// Session is the result of a Firebase exchange or refresh-token rotation.
type Session struct {
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token"`
	TokenType    string    `json:"token_type"`
	ExpiresIn    int64     `json:"expires_in"`
	TenantID     uuid.UUID `json:"tenant_id"`
	Role         string    `json:"role"`
	Scopes       []string  `json:"scopes"`
	User         User      `json:"user"`
}

// Service owns identity, session and service-account persistence.
type Service struct {
	pool             *pgxpool.Pool
	issuer           *Issuer
	refreshTTL       time.Duration
	adminMFARequired bool
	secrets          secretstore.Provider
	now              func() time.Time
}

// NewService wires the auth service to the shared connection pool. When
// adminMFARequired is true, administrator logins must present a valid TOTP code.
// TOTP secrets are encrypted at rest with an ephemeral provider unless a
// durable one is installed via SetSecretsProvider.
func NewService(pool *pgxpool.Pool, issuer *Issuer, refreshTTL time.Duration, adminMFARequired bool) *Service {
	provider, err := secretstore.NewEphemeralProvider()
	if err != nil {
		panic(fmt.Sprintf("auth: ephemeral secrets provider: %v", err))
	}
	return &Service{
		pool:             pool,
		issuer:           issuer,
		refreshTTL:       refreshTTL,
		adminMFARequired: adminMFARequired,
		secrets:          provider,
		now:              func() time.Time { return time.Now().UTC() },
	}
}

// SetSecretsProvider installs the deployment's durable secret-management
// provider, replacing the ephemeral default.
func (s *Service) SetSecretsProvider(provider secretstore.Provider) { s.secrets = provider }

// ExchangeFirebase maps a verified Firebase identity onto a tenant membership
// and returns a short-lived control-plane access token plus a refresh token.
func (s *Service) ExchangeFirebase(ctx context.Context, identity FirebaseIdentity, requestedTenant *uuid.UUID, userAgent string, ip netip.Addr, mfaCode string) (Session, error) {
	if strings.TrimSpace(identity.UID) == "" {
		return Session{}, ErrInvalidFirebaseToken
	}
	user, status, err := s.upsertUser(ctx, identity)
	if err != nil {
		return Session{}, err
	}
	if status != "active" {
		return Session{}, ErrUserDisabled
	}

	tenantID, role, err := s.resolveMembership(ctx, user.ID, requestedTenant)
	if err != nil {
		return Session{}, err
	}
	if s.adminMFARequired && role == "admin" {
		if err := s.enforceAdminMFA(ctx, user.ID, mfaCode); err != nil {
			return Session{}, err
		}
	}
	scopes, ok := ScopesForRole(role)
	if !ok {
		return Session{}, ErrMembershipInactive
	}
	accessToken, _, err := s.issuer.Issue(user.ID, tenantID, role, scopes)
	if err != nil {
		return Session{}, err
	}
	refreshToken, err := s.newRefreshToken(ctx, user.ID, tenantID, uuid.New(), userAgent, ip)
	if err != nil {
		return Session{}, err
	}
	return Session{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		TokenType:    "Bearer",
		ExpiresIn:    int64(s.issuer.AccessTTL().Seconds()),
		TenantID:     tenantID,
		Role:         role,
		Scopes:       scopes,
		User:         user,
	}, nil
}

func (s *Service) upsertUser(ctx context.Context, identity FirebaseIdentity) (User, string, error) {
	var user User
	var status string
	err := s.pool.QueryRow(ctx, `
		INSERT INTO users (firebase_uid, email, display_name, last_seen_at)
		VALUES ($1, $2, $3, now())
		ON CONFLICT (firebase_uid) DO UPDATE SET
			email = CASE WHEN EXCLUDED.email <> '' THEN EXCLUDED.email ELSE users.email END,
			display_name = CASE WHEN EXCLUDED.display_name <> '' THEN EXCLUDED.display_name ELSE users.display_name END,
			last_seen_at = now()
		RETURNING id, firebase_uid, email, display_name, created_at, status`,
		identity.UID, truncate(identity.Email, 254), truncate(identity.DisplayName, 200)).
		Scan(&user.ID, &user.FirebaseUID, &user.Email, &user.DisplayName, &user.CreatedAt, &status)
	if err != nil {
		return User{}, "", fmt.Errorf("upsert user: %w", err)
	}
	return user, status, nil
}

func (s *Service) resolveMembership(ctx context.Context, userID uuid.UUID, requestedTenant *uuid.UUID) (uuid.UUID, string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.tenant_id, m.role, t.status
		FROM memberships m
		JOIN tenants t ON t.id = m.tenant_id
		WHERE m.user_id = $1 AND m.status = 'active' AND ($2::uuid IS NULL OR m.tenant_id = $2)
		ORDER BY m.created_at, m.tenant_id`,
		userID, requestedTenant)
	if err != nil {
		return uuid.Nil, "", fmt.Errorf("load memberships: %w", err)
	}
	defer rows.Close()

	type membership struct {
		tenantID uuid.UUID
		role     string
		status   string
	}
	var memberships []membership
	for rows.Next() {
		var candidate membership
		if err := rows.Scan(&candidate.tenantID, &candidate.role, &candidate.status); err != nil {
			return uuid.Nil, "", fmt.Errorf("scan membership: %w", err)
		}
		memberships = append(memberships, candidate)
	}
	if err := rows.Err(); err != nil {
		return uuid.Nil, "", fmt.Errorf("iterate memberships: %w", err)
	}
	if len(memberships) == 0 {
		return uuid.Nil, "", ErrMembershipRequired
	}
	if len(memberships) > 1 {
		return uuid.Nil, "", ErrTenantSelectionRequired
	}
	if memberships[0].status != "active" {
		return uuid.Nil, "", ErrTenantInactive
	}
	if _, ok := ScopesForRole(memberships[0].role); !ok {
		return uuid.Nil, "", ErrMembershipInactive
	}
	return memberships[0].tenantID, memberships[0].role, nil
}

func (s *Service) newRefreshToken(ctx context.Context, userID, tenantID, familyID uuid.UUID, userAgent string, ip netip.Addr) (string, error) {
	rowID := uuid.New()
	raw, err := GenerateRefreshToken(rowID)
	if err != nil {
		return "", err
	}
	_, secret, _ := ParseRefreshToken(raw)
	hash, err := bcrypt.GenerateFromPassword([]byte(secret), refreshHashCost)
	if err != nil {
		return "", fmt.Errorf("hash refresh token: %w", err)
	}
	var ipValue any
	if ip.IsValid() {
		ipValue = ip
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO refresh_tokens (id, family_id, user_id, tenant_id, token_hash, expires_at, user_agent, ip)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		rowID, familyID, userID, tenantID, string(hash), s.now().Add(s.refreshTTL), truncate(userAgent, 500), ipValue)
	if err != nil {
		return "", fmt.Errorf("insert refresh token: %w", err)
	}
	return raw, nil
}

// Refresh rotates a refresh token. Reuse of an already-rotated token revokes
// the whole token family, which is the standard reuse-detection response.
func (s *Service) Refresh(ctx context.Context, raw, userAgent string, ip netip.Addr) (Session, error) {
	rowID, secret, err := ParseRefreshToken(raw)
	if err != nil {
		return Session{}, ErrInvalidRefreshToken
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Session{}, fmt.Errorf("begin refresh: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockRefreshFamily(ctx, tx, rowID); errors.Is(err, pgx.ErrNoRows) {
		_ = compareDummyRefresh(secret)
		return Session{}, ErrInvalidRefreshToken
	} else if err != nil {
		return Session{}, err
	}

	var (
		userID       uuid.UUID
		tenantID     uuid.UUID
		familyID     uuid.UUID
		tokenHash    string
		expiresAt    time.Time
		rotatedAt    *time.Time
		revokedAt    *time.Time
		userStatus   string
		role         string
		memberStatus string
		tenantStatus string
		user         User
	)
	err = tx.QueryRow(ctx, `
		SELECT rt.user_id, rt.tenant_id, rt.family_id, rt.token_hash, rt.expires_at,
		       rt.rotated_at, rt.revoked_at,
		       u.status, u.firebase_uid, u.email, u.display_name, u.created_at,
		       COALESCE(m.role, ''), COALESCE(m.status, ''), COALESCE(t.status, '')
		FROM refresh_tokens rt
		JOIN users u ON u.id = rt.user_id
		LEFT JOIN memberships m ON m.user_id = rt.user_id AND m.tenant_id = rt.tenant_id
		LEFT JOIN tenants t ON t.id = rt.tenant_id
		WHERE rt.id = $1
		FOR UPDATE OF rt`,
		rowID).Scan(
		&userID, &tenantID, &familyID, &tokenHash, &expiresAt, &rotatedAt, &revokedAt,
		&userStatus, &user.FirebaseUID, &user.Email, &user.DisplayName, &user.CreatedAt,
		&role, &memberStatus, &tenantStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = compareDummyRefresh(secret)
		return Session{}, ErrInvalidRefreshToken
	}
	if err != nil {
		return Session{}, fmt.Errorf("load refresh token: %w", err)
	}
	var replacementID uuid.UUID
	var replacementRaw string
	var replacementHash []byte
	var replacementErr error
	prepareReplacement := func() {
		replacementID = uuid.New()
		replacementRaw, replacementErr = GenerateRefreshToken(replacementID)
		if replacementErr != nil {
			return
		}
		_, replacementSecret, _ := ParseRefreshToken(replacementRaw)
		replacementHash, replacementErr = bcrypt.GenerateFromPassword([]byte(replacementSecret), refreshHashCost)
	}
	// Verification and replacement hashing are independent. For an eligible
	// row, overlap both cost-12 operations while holding the family lock.
	// The replacement is never persisted unless verification and all account
	// checks succeed. Ineligible and reused tokens still perform one compare.
	var compareErr error
	if revokedAt == nil && rotatedAt == nil && s.now().Before(expiresAt) && userStatus == "active" && memberStatus == "active" && tenantStatus == "active" {
		compared := make(chan error, 1)
		go func() {
			compared <- bcrypt.CompareHashAndPassword([]byte(tokenHash), []byte(secret))
		}()
		prepareReplacement()
		compareErr = <-compared
	} else {
		compareErr = bcrypt.CompareHashAndPassword([]byte(tokenHash), []byte(secret))
	}
	if compareErr != nil {
		return Session{}, ErrInvalidRefreshToken
	}
	if revokedAt != nil || rotatedAt != nil {
		if _, err := tx.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = now() WHERE family_id = $1 AND revoked_at IS NULL`, familyID); err != nil {
			return Session{}, fmt.Errorf("revoke token family: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return Session{}, fmt.Errorf("commit family revocation: %w", err)
		}
		return Session{}, ErrRefreshTokenReuse
	}
	if !s.now().Before(expiresAt) {
		return Session{}, ErrRefreshTokenExpired
	}
	if userStatus != "active" {
		return Session{}, ErrUserDisabled
	}
	if memberStatus != "active" {
		return Session{}, ErrMembershipInactive
	}
	if tenantStatus != "active" {
		return Session{}, ErrTenantInactive
	}
	user.ID = userID
	scopes, ok := ScopesForRole(role)
	if !ok {
		return Session{}, ErrMembershipInactive
	}

	accessToken, _, err := s.issuer.Issue(userID, tenantID, role, scopes)
	if err != nil {
		return Session{}, err
	}
	if replacementID == uuid.Nil {
		prepareReplacement()
	}
	if replacementErr != nil {
		return Session{}, fmt.Errorf("prepare refresh token: %w", replacementErr)
	}
	now := s.now()
	var ipValue any
	if ip.IsValid() {
		ipValue = ip
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO refresh_tokens (id, family_id, user_id, tenant_id, token_hash, expires_at, user_agent, ip)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		replacementID, familyID, userID, tenantID, string(replacementHash), now.Add(s.refreshTTL), truncate(userAgent, 500), ipValue)
	if err != nil {
		return Session{}, fmt.Errorf("insert replacement refresh token: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE refresh_tokens SET rotated_at = now(), replaced_by = $2 WHERE id = $1`,
		rowID, replacementID); err != nil {
		return Session{}, fmt.Errorf("mark refresh token rotated: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Session{}, fmt.Errorf("commit refresh: %w", err)
	}
	return Session{
		AccessToken:  accessToken,
		RefreshToken: replacementRaw,
		TokenType:    "Bearer",
		ExpiresIn:    int64(s.issuer.AccessTTL().Seconds()),
		TenantID:     tenantID,
		Role:         role,
		Scopes:       scopes,
		User:         user,
	}, nil
}

// RevokeAccess records the jti of an access token in the revocation list until
// its natural expiry. PostgreSQL replaces the Redis lookup from File 5 for the
// local Phase 2 deployment.
func (s *Service) RevokeAccess(ctx context.Context, principal Principal, reason string) error {
	if principal.TokenID == uuid.Nil || principal.Kind != KindUser {
		return nil
	}
	if reason == "" {
		reason = "logout"
	}
	_, err := db.Conn(ctx, s.pool).Exec(ctx, `
		INSERT INTO revoked_access_tokens (jti, user_id, tenant_id, expires_at, reason)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (jti) DO NOTHING`,
		principal.TokenID, principal.SubjectID, principal.TenantID, principal.ExpiresAt, truncate(reason, 120))
	if err != nil {
		return fmt.Errorf("revoke access token: %w", err)
	}
	return nil
}

// RevokeRefreshFamily revokes the family that owns the supplied refresh token.
// The secret is checked first so a stolen token id alone is useless.
func (s *Service) RevokeRefreshFamily(ctx context.Context, principal Principal, raw string) error {
	rowID, secret, err := ParseRefreshToken(raw)
	if err != nil {
		return ErrInvalidRefreshToken
	}
	var tokenHash string
	var familyID uuid.UUID
	tx, err := db.Begin(ctx, s.pool)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockRefreshFamily(ctx, tx, rowID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInvalidRefreshToken
		}
		return err
	}
	err = tx.QueryRow(ctx, `
		SELECT token_hash, family_id FROM refresh_tokens WHERE id = $1 AND user_id = $2 AND tenant_id = $3`,
		rowID, principal.SubjectID, principal.TenantID).
		Scan(&tokenHash, &familyID)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = compareDummyRefresh(secret)
		return ErrInvalidRefreshToken
	}
	if err != nil {
		return fmt.Errorf("load refresh token: %w", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(tokenHash), []byte(secret)); err != nil {
		return ErrInvalidRefreshToken
	}
	_, err = tx.Exec(ctx, `
		UPDATE refresh_tokens SET revoked_at = now()
		WHERE family_id = $1 AND revoked_at IS NULL`, familyID)
	if err != nil {
		return fmt.Errorf("revoke refresh family: %w", err)
	}
	return tx.Commit(ctx)
}

func lockRefreshFamily(ctx context.Context, tx pgx.Tx, rowID uuid.UUID) error {
	var familyID uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT family_id FROM refresh_tokens WHERE id = $1`, rowID).Scan(&familyID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('refresh:' || $1::uuid::text, 0))`, familyID)
	return err
}

// AccessTokenRevoked is the per-request revocation check.
func (s *Service) AccessTokenRevoked(ctx context.Context, tokenID uuid.UUID) (bool, error) {
	var revoked bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM revoked_access_tokens WHERE jti = $1)`, tokenID).Scan(&revoked)
	if err != nil {
		return false, fmt.Errorf("check access token revocation: %w", err)
	}
	return revoked, nil
}

// MembershipState returns the current user, membership and tenant status. It is
// called on every JWT request so disabling a user or membership is immediate
// even though the signed token remains cryptographically valid.
func (s *Service) MembershipState(ctx context.Context, userID, tenantID uuid.UUID) (userStatus, membershipStatus, tenantStatus string, role string, err error) {
	err = s.pool.QueryRow(ctx, `
		SELECT u.status, COALESCE(m.status, ''), COALESCE(t.status, ''), COALESCE(m.role, '')
		FROM users u
		LEFT JOIN memberships m ON m.user_id = u.id AND m.tenant_id = $2
		LEFT JOIN tenants t ON t.id = $2
		WHERE u.id = $1`,
		userID, tenantID).Scan(&userStatus, &membershipStatus, &tenantStatus, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "", "", ErrMembershipInactive
	}
	if err != nil {
		return "", "", "", "", fmt.Errorf("check membership state: %w", err)
	}
	return userStatus, membershipStatus, tenantStatus, role, nil
}

// Me returns the current user profile for /v1/auth/me.
func (s *Service) Me(ctx context.Context, userID uuid.UUID) (User, error) {
	var user User
	err := s.pool.QueryRow(ctx, `
		SELECT id, firebase_uid, email, display_name, created_at FROM users WHERE id = $1`, userID).
		Scan(&user.ID, &user.FirebaseUID, &user.Email, &user.DisplayName, &user.CreatedAt)
	if err != nil {
		return User{}, fmt.Errorf("load user: %w", err)
	}
	return user, nil
}

var dummyRefreshHash = func() string {
	hash, err := bcrypt.GenerateFromPassword([]byte("zelodroid-timing-equalisation-refresh"), refreshHashCost)
	if err != nil {
		panic("bcrypt dummy hash: " + err.Error())
	}
	return string(hash)
}()

func compareDummyRefresh(secret string) error {
	return bcrypt.CompareHashAndPassword([]byte(dummyRefreshHash), []byte(secret))
}

func truncate(value string, limit int) string {
	value = strings.TrimSpace(value)
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}
