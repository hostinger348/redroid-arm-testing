package auth

import (
	"context"
	"encoding/base64"
	"strings"

	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
)

// TOTP factors apply to the administrator role only; tester/viewer operators
// keep password-only sign-in. Enforcement is gated by adminMFARequired on the
// Service so the Spark-compatible behaviour is explicitly opt-in per deployment.

// MFAStatus reports the current TOTP enrollment state for a user.
type MFAStatus struct {
	TOTPEnabled bool `json:"totp_enabled"`
}

// TOTPSetup issues a new, still-unconfirmed TOTP secret and returns the one-time
// secret plus the otpauth URL the operator scans into an authenticator app.
func (s *Service) TOTPSetup(ctx context.Context, userID uuid.UUID, accountName string) (secret, otpauthURL string, err error) {
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "ZeloDroid", AccountName: accountName})
	if err != nil {
		return "", "", err
	}
	secret = key.Secret()
	protected, err := s.secrets.Protect([]byte(secret), "totp:"+userID.String())
	if err != nil {
		return "", "", err
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE users
		SET totp_secret = $2, totp_enabled = false, totp_confirmed_at = NULL, updated_at = now()
		WHERE id = $1`, userID, base64.StdEncoding.EncodeToString(protected)); err != nil {
		return "", "", err
	}
	return secret, key.URL(), nil
}

// readTOTP decodes and decrypts a stored TOTP secret. Values are bound to the
// user so a ciphertext copied between rows fails authentication.
func (s *Service) readTOTP(userID uuid.UUID, stored *string) (string, error) {
	if stored == nil {
		return "", nil
	}
	ciphertext, err := base64.StdEncoding.DecodeString(*stored)
	if err != nil {
		return "", ErrMFAInvalid
	}
	plaintext, err := s.secrets.Unprotect(ciphertext, "totp:"+userID.String())
	if err != nil {
		return "", ErrMFAInvalid
	}
	return string(plaintext), nil
}

// TOTPConfirm validates one code against the pending secret and activates it.
func (s *Service) TOTPConfirm(ctx context.Context, userID uuid.UUID, code string) error {
	var stored *string
	if err := s.pool.QueryRow(ctx, `SELECT totp_secret FROM users WHERE id = $1`, userID).Scan(&stored); err != nil {
		return err
	}
	secret, err := s.readTOTP(userID, stored)
	if err != nil || secret == "" || !totp.Validate(strings.TrimSpace(code), secret) {
		return ErrMFAInvalid
	}
	_, err = s.pool.Exec(ctx, `
		UPDATE users SET totp_enabled = true, totp_confirmed_at = now(), updated_at = now()
		WHERE id = $1`, userID)
	return err
}

// TOTPDisable verifies the current code and then removes the factor.
func (s *Service) TOTPDisable(ctx context.Context, userID uuid.UUID, code string) error {
	var stored *string
	var enabled bool
	if err := s.pool.QueryRow(ctx, `SELECT totp_secret, totp_enabled FROM users WHERE id = $1`, userID).Scan(&stored, &enabled); err != nil {
		return err
	}
	secret, err := s.readTOTP(userID, stored)
	if !enabled || err != nil || secret == "" || !totp.Validate(strings.TrimSpace(code), secret) {
		return ErrMFAInvalid
	}
	_, err = s.pool.Exec(ctx, `
		UPDATE users SET totp_secret = NULL, totp_enabled = false, totp_confirmed_at = NULL, updated_at = now()
		WHERE id = $1`, userID)
	return err
}

// TOTPStatus reports whether the user has an active TOTP factor.
func (s *Service) TOTPStatus(ctx context.Context, userID uuid.UUID) (MFAStatus, error) {
	var enabled bool
	if err := s.pool.QueryRow(ctx, `SELECT totp_enabled FROM users WHERE id = $1`, userID).Scan(&enabled); err != nil {
		return MFAStatus{}, err
	}
	return MFAStatus{TOTPEnabled: enabled}, nil
}

// enforceAdminMFA fails closed: a missing factor or missing/incorrect code
// denies the login rather than silently continuing.
func (s *Service) enforceAdminMFA(ctx context.Context, userID uuid.UUID, code string) error {
	var stored *string
	var enabled bool
	if err := s.pool.QueryRow(ctx, `SELECT totp_secret, totp_enabled FROM users WHERE id = $1`, userID).Scan(&stored, &enabled); err != nil {
		return err
	}
	if !enabled || stored == nil {
		return ErrMFARequired
	}
	if strings.TrimSpace(code) == "" {
		return ErrMFARequired
	}
	secret, err := s.readTOTP(userID, stored)
	if err != nil || secret == "" {
		return ErrMFAInvalid
	}
	if !totp.Validate(strings.TrimSpace(code), secret) {
		return ErrMFAInvalid
	}
	return nil
}
