package auth

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Kind distinguishes human and machine principals.
type Kind string

const (
	KindUser           Kind = "user"
	KindServiceAccount Kind = "service_account"
)

// Principal is the authenticated caller after token validation. Every handler
// authorises against this value, never against request-supplied tenant data.
type Principal struct {
	Kind      Kind
	SubjectID uuid.UUID
	TenantID  uuid.UUID
	Role      string
	Scopes    []string

	// Access-token metadata. Only populated for human JWT sessions; a service
	// account key is opaque and has no jti.
	TokenID   uuid.UUID
	ExpiresAt time.Time

	// ServiceKeyID is populated for API-key principals so the audit middleware
	// can update last-used timestamps without another lookup.
	ServiceKeyID uuid.UUID

	// RateLimitPerMinute is the per-key limit for service accounts. Human
	// sessions use the tenant-wide limit.
	RateLimitPerMinute int
}

// HasScope reports whether the principal carries a scope. Service-account
// scopes come from the database on every request, so revocation is immediate.
func (p Principal) HasScope(scope string) bool {
	for _, candidate := range p.Scopes {
		if candidate == scope {
			return true
		}
	}
	return false
}

// IsHuman reports whether the principal is a human user rather than a key.
func (p Principal) IsHuman() bool { return p.Kind == KindUser }

type principalKey struct{}

// WithPrincipal attaches the authenticated caller to the request context.
func WithPrincipal(ctx context.Context, principal Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, principal)
}

// PrincipalFrom returns the authenticated caller. The boolean is false only if
// the authentication middleware was not applied to the route.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	principal, ok := ctx.Value(principalKey{}).(Principal)
	return principal, ok
}
