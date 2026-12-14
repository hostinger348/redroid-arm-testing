package auth

import (
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// Scopes are the canonical authorization scopes from the Fleet Engineering
// Addendum Part 7.5. Part 6's plural spelling (devices:read) is accepted as an
// alias at service-account creation and normalised to these values.
const (
	ScopeDeviceRead   = "device:read"
	ScopeDeviceWrite  = "device:write"
	ScopeSessionRead  = "session:read"
	ScopeSessionRun   = "session:run"
	ScopeArtifactRead = "artifact:read"
)

// Claims is the signed control-plane JWT payload.
type Claims struct {
	TenantID string   `json:"tenant"`
	Role     string   `json:"role"`
	Scopes   []string `json:"scopes"`
	jwt.RegisteredClaims
}

// ErrInvalidToken is returned for any token that fails signature or claim
// validation. Callers map it to HTTP 401 without exposing the reason.
var ErrInvalidToken = errors.New("invalid access token")

var roleScopes = map[string][]string{
	"admin":  {ScopeDeviceRead, ScopeDeviceWrite, ScopeSessionRead, ScopeSessionRun, ScopeArtifactRead},
	"tester": {ScopeDeviceRead, ScopeDeviceWrite, ScopeSessionRead, ScopeSessionRun, ScopeArtifactRead},
	"viewer": {ScopeDeviceRead, ScopeSessionRead, ScopeArtifactRead},
}

// ScopesForRole returns a copy of the documented scope set for a role.
func ScopesForRole(role string) ([]string, bool) {
	scopes, ok := roleScopes[role]
	if !ok {
		return nil, false
	}
	out := make([]string, len(scopes))
	copy(out, scopes)
	return out, true
}

// IsValidServiceScope reports whether a service account may be granted a scope.
func IsValidServiceScope(scope string) bool {
	for _, known := range roleScopes["tester"] {
		if scope == known {
			return true
		}
	}
	return false
}

// NormalizeScopes validates, de-duplicates, and sorts service-account scopes.
// Input is accepted with either the Part 6 plural aliases or canonical names.
func NormalizeScopes(input []string) ([]string, error) {
	aliases := map[string]string{
		"devices:read":   ScopeDeviceRead,
		"devices:write":  ScopeDeviceWrite,
		"tests:run":      ScopeSessionRun,
		"artifacts:read": ScopeArtifactRead,
		"sessions:read":  ScopeSessionRead,
		"sessions:run":   ScopeSessionRun,
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(input))
	for _, raw := range input {
		scope := raw
		if canonical, ok := aliases[scope]; ok {
			scope = canonical
		}
		if !IsValidServiceScope(scope) {
			return nil, fmt.Errorf("unsupported scope %q", raw)
		}
		if _, exists := seen[scope]; exists {
			continue
		}
		seen[scope] = struct{}{}
		out = append(out, scope)
	}
	if len(out) == 0 {
		return nil, errors.New("at least one scope is required")
	}
	sort.Strings(out)
	return out, nil
}

// Issuer signs and verifies RS256 access tokens.
type Issuer struct {
	private   *rsa.PrivateKey
	public    *rsa.PublicKey
	keyID     string
	issuer    string
	audience  string
	accessTTL time.Duration
}

// NewIssuer loads an RSA private key from PEM (PKCS#1 or PKCS#8).
func NewIssuer(privateKeyPEM []byte, issuer, audience string, accessTTL time.Duration) (*Issuer, error) {
	private, err := jwt.ParseRSAPrivateKeyFromPEM(privateKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("parse RSA private key: %w", err)
	}
	if private.N.BitLen() < 2048 {
		return nil, errors.New("RSA signing key must be at least 2048 bits")
	}
	if err := private.Validate(); err != nil {
		return nil, fmt.Errorf("validate RSA private key: %w", err)
	}
	kid, err := jwkThumbprint(&private.PublicKey)
	if err != nil {
		return nil, err
	}
	return &Issuer{
		private: private, public: &private.PublicKey, keyID: kid,
		issuer: issuer, audience: audience, accessTTL: accessTTL,
	}, nil
}

// KeyID returns the RFC 7638 thumbprint used as the JWKS key id.
func (i *Issuer) KeyID() string { return i.keyID }

// AccessTTL returns the configured access-token lifetime.
func (i *Issuer) AccessTTL() time.Duration { return i.accessTTL }

// Issue creates a signed access token for a human user.
func (i *Issuer) Issue(userID, tenantID uuid.UUID, role string, scopes []string) (string, Claims, error) {
	now := time.Now().UTC()
	claims := Claims{
		TenantID: tenantID.String(),
		Role:     role,
		Scopes:   scopes,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    i.issuer,
			Audience:  jwt.ClaimStrings{i.audience},
			Subject:   userID.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(i.accessTTL)),
			ID:        uuid.NewString(),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = i.keyID
	signed, err := token.SignedString(i.private)
	if err != nil {
		return "", Claims{}, fmt.Errorf("sign access token: %w", err)
	}
	return signed, claims, nil
}

// Parse verifies signature, issuer, audience, expiry and mandatory claims.
func (i *Issuer) Parse(raw string) (Claims, error) {
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodRS256.Alg()}),
		jwt.WithIssuer(i.issuer),
		jwt.WithAudience(i.audience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
	)
	var claims Claims
	_, err := parser.ParseWithClaims(raw, &claims, func(token *jwt.Token) (any, error) {
		kid, _ := token.Header["kid"].(string)
		if kid != i.keyID {
			return nil, ErrInvalidToken
		}
		return i.public, nil
	})
	if err != nil {
		return Claims{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}
	if claims.IssuedAt == nil || len(claims.Audience) != 1 ||
		claims.ExpiresAt.Sub(claims.IssuedAt.Time) != i.accessTTL {
		return Claims{}, ErrInvalidToken
	}
	if _, err := uuid.Parse(claims.Subject); err != nil {
		return Claims{}, fmt.Errorf("%w: subject is not a UUID", ErrInvalidToken)
	}
	if _, err := uuid.Parse(claims.TenantID); err != nil {
		return Claims{}, fmt.Errorf("%w: tenant is not a UUID", ErrInvalidToken)
	}
	if _, ok := roleScopes[claims.Role]; !ok {
		return Claims{}, fmt.Errorf("%w: unknown role", ErrInvalidToken)
	}
	if len(claims.Scopes) == 0 {
		return Claims{}, fmt.Errorf("%w: missing scopes", ErrInvalidToken)
	}
	if _, err := uuid.Parse(claims.ID); err != nil {
		return Claims{}, fmt.Errorf("%w: jti is not a UUID", ErrInvalidToken)
	}
	return claims, nil
}

type jwk struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// JWKS returns the public key set for downstream services.
func (i *Issuer) JWKS() map[string]any {
	return map[string]any{"keys": []jwk{{
		Kty: "RSA", Use: "sig", Alg: "RS256", Kid: i.keyID,
		N: base64.RawURLEncoding.EncodeToString(i.public.N.Bytes()),
		E: base64.RawURLEncoding.EncodeToString(big.NewInt(int64(i.public.E)).Bytes()),
	}}}
}

func jwkThumbprint(public *rsa.PublicKey) (string, error) {
	canonical, err := json.Marshal(struct {
		E   string `json:"e"`
		Kty string `json:"kty"`
		N   string `json:"n"`
	}{
		E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(public.E)).Bytes()),
		Kty: "RSA",
		N:   base64.RawURLEncoding.EncodeToString(public.N.Bytes()),
	})
	if err != nil {
		return "", fmt.Errorf("encode JWK thumbprint input: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return base64.RawURLEncoding.EncodeToString(sum[:]), nil
}
