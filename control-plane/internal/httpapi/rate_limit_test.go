package httpapi_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zelodroid/control-plane/internal/config"
	"github.com/zelodroid/control-plane/internal/httpapi"
)

// useRateLimitServer swaps in an API instance with explicit rate limits so
// over-limit behavior can be exercised without exhausting the shared global
// server's generous windows.
func (e *testEnvironment) useRateLimitServer(t *testing.T, tenant, auth, device int) {
	t.Helper()
	api := httpapi.New(config.Config{
		TenantRateLimit: tenant,
		AuthRateLimit:   auth,
		DeviceRateLimit: device,
	}, e.pool, slog.New(slog.NewTextHandler(io.Discard, nil)), e.issuer, nil)
	e.server = httptest.NewServer(api.Router())
	t.Cleanup(e.server.Close)
}

func requireRateHeaders(t *testing.T, result httpResult, limit, remaining string) {
	t.Helper()
	if got := result.Headers.Get("X-RateLimit-Limit"); got != limit {
		t.Fatalf("X-RateLimit-Limit = %q, want %q", got, limit)
	}
	if got := result.Headers.Get("X-RateLimit-Remaining"); got != remaining {
		t.Fatalf("X-RateLimit-Remaining = %q, want %q", got, remaining)
	}
	if result.Headers.Get("X-RateLimit-Reset") == "" {
		t.Fatal("X-RateLimit-Reset header missing")
	}
}

// TestDeviceRateLimitWindow proves the per-device window rejects over-limit
// requests with standard headers, isolates devices from each other, and does
// not apply to non-device routes.
func TestDeviceRateLimitWindow(t *testing.T) {
	e := setupEnvironment(t)
	e.useRateLimitServer(t, 10000, 10000, 3)
	identity := e.seedIdentity(t, "rl-device", "tester")

	first := e.request(t, http.MethodPost, "/v1/devices", identity.Token, map[string]any{"name": "rl-one"}, nil)
	requireStatus(t, first, http.StatusCreated)
	deviceOne := decodeBody(t, first.Body)["device"].(map[string]any)["id"].(string)
	second := e.request(t, http.MethodPost, "/v1/devices", identity.Token, map[string]any{"name": "rl-two"}, nil)
	requireStatus(t, second, http.StatusCreated)
	deviceTwo := decodeBody(t, second.Body)["device"].(map[string]any)["id"].(string)

	for i, remaining := range []string{"2", "1", "0"} {
		result := e.request(t, http.MethodGet, "/v1/devices/"+deviceOne+"/state", identity.Token, nil, nil)
		requireStatus(t, result, http.StatusOK)
		requireRateHeaders(t, result, "3", remaining)
		if i == 0 && result.Headers.Get("X-RateLimit-Limit") != "3" {
			t.Fatalf("device window header not applied: %v", result.Headers)
		}
	}

	over := e.request(t, http.MethodGet, "/v1/devices/"+deviceOne+"/state", identity.Token, nil, nil)
	requireStatus(t, over, http.StatusTooManyRequests)
	requireActivationCode(t, over, "rate_limited")
	requireRateHeaders(t, over, "3", "0")
	if over.Headers.Get("Retry-After") != "60" {
		t.Fatalf("Retry-After = %q, want 60", over.Headers.Get("Retry-After"))
	}

	other := e.request(t, http.MethodGet, "/v1/devices/"+deviceTwo+"/state", identity.Token, nil, nil)
	requireStatus(t, other, http.StatusOK)

	list := e.request(t, http.MethodGet, "/v1/devices", identity.Token, nil, nil)
	requireStatus(t, list, http.StatusOK)
	requireRateHeaders(t, list, "10000", "9992")
}

// TestTenantRateLimitWindow proves the tenant window rejects over-limit
// requests with standard headers and Retry-After.
func TestTenantRateLimitWindow(t *testing.T) {
	e := setupEnvironment(t)
	e.useRateLimitServer(t, 2, 10000, 10000)
	identity := e.seedIdentity(t, "rl-tenant", "viewer")

	for _, remaining := range []string{"1", "0"} {
		result := e.request(t, http.MethodGet, "/v1/devices", identity.Token, nil, nil)
		requireStatus(t, result, http.StatusOK)
		requireRateHeaders(t, result, "2", remaining)
	}
	over := e.request(t, http.MethodGet, "/v1/devices", identity.Token, nil, nil)
	requireStatus(t, over, http.StatusTooManyRequests)
	requireActivationCode(t, over, "rate_limited")
	requireRateHeaders(t, over, "2", "0")
	if over.Headers.Get("Retry-After") != "60" {
		t.Fatalf("Retry-After = %q, want 60", over.Headers.Get("Retry-After"))
	}
}

// TestServiceAccountKeyRateLimit proves a key's declared per-minute limit is
// enforced independently of the tenant window.
func TestServiceAccountKeyRateLimit(t *testing.T) {
	e := setupEnvironment(t)
	e.useRateLimitServer(t, 10000, 10000, 10000)
	admin := e.seedIdentity(t, "rl-sa-admin", "admin")

	created := e.request(t, http.MethodPost, "/v1/auth/service-accounts", admin.Token,
		map[string]any{"name": "limited", "scopes": []string{"device:read"}, "rate_limit_per_minute": 2}, nil)
	requireStatus(t, created, http.StatusCreated)
	key := decodeBody(t, created.Body)["key"].(string)

	for _, remaining := range []string{"1", "0"} {
		result := e.request(t, http.MethodGet, "/v1/devices", key, nil, nil)
		requireStatus(t, result, http.StatusOK)
		if got := result.Headers.Get("X-RateLimit-Remaining"); got != remaining {
			t.Fatalf("key window remaining = %q, want %q", got, remaining)
		}
	}
	over := e.request(t, http.MethodGet, "/v1/devices", key, nil, nil)
	requireStatus(t, over, http.StatusTooManyRequests)
	requireActivationCode(t, over, "rate_limited")
	if over.Headers.Get("Retry-After") != "60" {
		t.Fatalf("Retry-After = %q, want 60", over.Headers.Get("Retry-After"))
	}
}

// TestAuthIPRateLimit proves unauthenticated authentication endpoints are
// bounded per source IP before any credential processing.
func TestAuthIPRateLimit(t *testing.T) {
	e := setupEnvironment(t)
	e.useRateLimitServer(t, 10000, 2, 10000)

	for i := 0; i < 2; i++ {
		result := e.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "", map[string]any{}, nil)
		if result.Status == http.StatusTooManyRequests {
			t.Fatalf("attempt %d rate limited too early", i+1)
		}
	}
	over := e.request(t, http.MethodPost, "/v1/auth/firebase/exchange", "", map[string]any{}, nil)
	requireStatus(t, over, http.StatusTooManyRequests)
	requireActivationCode(t, over, "rate_limited")
	if over.Headers.Get("Retry-After") != "60" {
		t.Fatalf("Retry-After = %q, want 60", over.Headers.Get("Retry-After"))
	}
}