package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/zelodroid/control-plane/internal/audit"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/db"
	"github.com/zelodroid/control-plane/internal/httpx"
)

var idempotencyKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{7,199}$`)

// authenticate accepts either a control-plane JWT or a fleet_sa_ API key and
// attaches the resolved principal. The two paths converge on one Principal.
func (a *API) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := a.extractBearer(r)
		if !ok {
			httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "A Bearer token is required.")
			return
		}

		if strings.HasPrefix(token, auth.ServiceKeyPrefix) {
			if allowed, _, _ := a.limiter.allow("key-auth:"+remoteIP(r).String(), a.cfg.TenantRateLimit, a.now()); !allowed {
				w.Header().Set("Retry-After", "60")
				httpx.Fail(w, r, http.StatusTooManyRequests, "rate_limited", "Too many API-key requests.")
				return
			}
			result, err := a.auth.AuthenticateServiceKey(r.Context(), token)
			if err != nil {
				a.logger.Warn("service key rejected",
					slog.String("request_id", httpx.RequestIDFrom(r.Context())),
					slog.String("path", r.URL.Path))
				httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "The API key is invalid, expired or revoked.")
				return
			}
			// Touch before the request so a long-lived WebSocket still records
			// usage at connect time.
			a.auth.TouchServiceKey(r.Context(), result.KeyID, result.Account.ID)
			ctx := auth.WithPrincipal(r.Context(), result.Principal)
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		claims, err := a.issuer.Parse(token)
		if err != nil {
			httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "The access token is invalid or expired.")
			return
		}
		tokenID, err := uuid.Parse(claims.ID)
		if err != nil {
			httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "The access token is invalid or expired.")
			return
		}
		tenantID, err := uuid.Parse(claims.TenantID)
		if err != nil {
			httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "The access token is invalid or expired.")
			return
		}
		subjectID, err := uuid.Parse(claims.Subject)
		if err != nil {
			httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "The access token is invalid or expired.")
			return
		}
		revoked, err := a.auth.AccessTokenRevoked(r.Context(), tokenID)
		if err != nil {
			a.logger.Error("revocation lookup failed", slog.String("request_id", httpx.RequestIDFrom(r.Context())), slog.Any("error", err))
			httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "Authentication is temporarily unavailable.")
			return
		}
		if revoked {
			httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "The access token has been revoked.")
			return
		}
		userStatus, membershipStatus, tenantStatus, role, err := a.auth.MembershipState(r.Context(), subjectID, tenantID)
		if err != nil {
			if errors.Is(err, auth.ErrMembershipInactive) {
				httpx.Fail(w, r, http.StatusForbidden, "forbidden", "The tenant membership is not active.")
				return
			}
			a.logger.Error("membership lookup failed", slog.String("request_id", httpx.RequestIDFrom(r.Context())), slog.Any("error", err))
			httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "Authentication is temporarily unavailable.")
			return
		}
		if userStatus != "active" || membershipStatus != "active" || tenantStatus != "active" {
			httpx.Fail(w, r, http.StatusForbidden, "forbidden", "The tenant membership is not active.")
			return
		}
		// Role is re-read from the database. A demotion therefore applies on the
		// next request instead of waiting for the access token to expire.
		scopes, ok := auth.ScopesForRole(role)
		if !ok {
			httpx.Fail(w, r, http.StatusForbidden, "forbidden", "The tenant membership has no valid role.")
			return
		}
		principal := auth.Principal{
			Kind:               auth.KindUser,
			SubjectID:          subjectID,
			TenantID:           tenantID,
			Role:               role,
			Scopes:             scopes,
			TokenID:            tokenID,
			ExpiresAt:          claims.ExpiresAt.Time,
			RateLimitPerMinute: a.cfg.TenantRateLimit,
		}
		next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), principal)))
	})
}

func (a *API) extractBearer(r *http.Request) (string, bool) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header != "" {
		parts := strings.Fields(header)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" {
			return "", false
		}
		return parts[1], true
	}
	// Browser WebSocket clients cannot set headers. The query fallback is only
	// enabled for loopback development and only on the stream endpoint.
	if a.cfg.AllowQueryToken && r.URL.Path == "/v1/events/stream" {
		if token := strings.TrimSpace(r.URL.Query().Get("access_token")); token != "" {
			return token, true
		}
	}
	return "", false
}

func (a *API) requireScope(scope string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			principal, ok := auth.PrincipalFrom(r.Context())
			if !ok {
				httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
				return
			}
			if !principal.HasScope(scope) {
				httpx.Fail(w, r, http.StatusForbidden, "forbidden", "The token does not grant the "+scope+" scope.")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (a *API) requireHumanAdmin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := auth.PrincipalFrom(r.Context())
		if !ok {
			httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if !principal.IsHuman() || principal.Role != "admin" {
			httpx.Fail(w, r, http.StatusForbidden, "forbidden", "This endpoint requires a human tenant administrator.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireAdminFactor fails closed on sensitive admin mutations when MFA is
// required: even a valid admin JWT is refused until the account has an active
// TOTP factor. This closes tokens issued before enrollment or before the
// deployment enabled enforcement.
func (a *API) requireAdminFactor(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.cfg.AdminMFARequired {
			next.ServeHTTP(w, r)
			return
		}
		principal, ok := auth.PrincipalFrom(r.Context())
		if !ok || !principal.IsHuman() || principal.Role != "admin" {
			next.ServeHTTP(w, r)
			return
		}
		enrolled, err := a.auth.AdminFactorEnrolled(r.Context(), principal.SubjectID)
		if err != nil {
			a.logger.Error("mfa enrollment lookup failed", slog.String("request_id", httpx.RequestIDFrom(r.Context())), slog.Any("error", err))
			httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "MFA verification is temporarily unavailable.")
			return
		}
		if !enrolled {
			httpx.Fail(w, r, http.StatusForbidden, "mfa_required", "Administrator MFA enrollment is required for this operation.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// rateWindow is a fixed one-minute counter. Fixed windows are sufficient for
// the single-node Phase 2 deployment; Redis-backed sliding limits are a Phase 3
// concern once the API runs in more than one process.
type rateWindow struct {
	start time.Time
	count int
}

type rateLimiter struct {
	mu        sync.Mutex
	windows   map[string]*rateWindow
	lastSweep time.Time
}

func newRateLimiter() *rateLimiter {
	return &rateLimiter{windows: make(map[string]*rateWindow)}
}

func (l *rateLimiter) allow(key string, limit int, now time.Time) (bool, int, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.windows) > 10000 || now.Sub(l.lastSweep) > 10*time.Minute {
		for candidate, window := range l.windows {
			if now.Sub(window.start) >= time.Minute {
				delete(l.windows, candidate)
			}
		}
		l.lastSweep = now
	}
	window, ok := l.windows[key]
	if !ok || now.Sub(window.start) >= time.Minute {
		window = &rateWindow{start: now}
		l.windows[key] = window
	}
	window.count++
	remaining := limit - window.count
	if remaining < 0 {
		remaining = 0
	}
	return window.count <= limit, remaining, window.start.Add(time.Minute)
}

func setRateHeaders(w http.ResponseWriter, limit, remaining int, reset time.Time) {
	w.Header().Set("X-RateLimit-Limit", fmt.Sprintf("%d", limit))
	w.Header().Set("X-RateLimit-Remaining", fmt.Sprintf("%d", remaining))
	w.Header().Set("X-RateLimit-Reset", fmt.Sprintf("%d", reset.Unix()))
}

func (a *API) limitTenant(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := auth.PrincipalFrom(r.Context())
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		allowed, remaining, reset := a.limiter.allow("tenant:"+principal.TenantID.String(), a.cfg.TenantRateLimit, a.now())
		if principal.Kind == auth.KindServiceAccount && principal.RateLimitPerMinute > 0 {
			keyAllowed, keyRemaining, keyReset := a.limiter.allow("key:"+principal.ServiceKeyID.String(), principal.RateLimitPerMinute, a.now())
			if !keyAllowed {
				allowed = false
			}
			if keyRemaining < remaining {
				remaining = keyRemaining
			}
			if keyReset.After(reset) {
				reset = keyReset
			}
		}
		setRateHeaders(w, a.cfg.TenantRateLimit, remaining, reset)
		if !allowed {
			w.Header().Set("Retry-After", "60")
			httpx.Fail(w, r, http.StatusTooManyRequests, "rate_limited", "The request rate limit has been exceeded.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// limitDevice enforces a per-tenant, per-device window on device-scoped
// routes. On those routes the rate headers describe the device window; the
// tenant window is still enforced independently by limitTenant.
func (a *API) limitDevice(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := auth.PrincipalFrom(r.Context())
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		pattern := chi.RouteContext(r.Context()).RoutePattern()
		if !strings.Contains(pattern, "/devices/{id}") {
			next.ServeHTTP(w, r)
			return
		}
		deviceID, err := routeID(r, "id")
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		allowed, remaining, reset := a.limiter.allow(
			"device:"+principal.TenantID.String()+":"+deviceID.String(),
			a.cfg.DeviceRateLimit, a.now())
		setRateHeaders(w, a.cfg.DeviceRateLimit, remaining, reset)
		if !allowed {
			w.Header().Set("Retry-After", "60")
			httpx.Fail(w, r, http.StatusTooManyRequests, "rate_limited", "The device request rate limit has been exceeded.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *API) limitAuthIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowed, remaining, reset := a.limiter.allow("auth:"+remoteIP(r).String(), a.cfg.AuthRateLimit, a.now())
		setRateHeaders(w, a.cfg.AuthRateLimit, remaining, reset)
		if !allowed {
			w.Header().Set("Retry-After", "60")
			httpx.Fail(w, r, http.StatusTooManyRequests, "rate_limited", "Too many authentication attempts. Try again later.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// auditServiceAccount emits one audit row for every API-key request, as
// required by File 4 Part 6. Human actions are audited by their handlers.
func (a *API) auditServiceAccount(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := auth.PrincipalFrom(r.Context())
		if !ok || principal.Kind != auth.KindServiceAccount {
			next.ServeHTTP(w, r)
			return
		}
		recorder := &auditRecorder{ResponseWriter: w, status: http.StatusInternalServerError}
		next.ServeHTTP(recorder, r)

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		entry := audit.Entry{
			TenantID:   uuidPtr(principal.TenantID),
			ActorType:  "service_account",
			ActorID:    principal.SubjectID.String(),
			Action:     "api.request",
			TargetType: "route",
			TargetID:   r.URL.Path,
			RequestID:  httpx.RequestIDFrom(r.Context()),
			IP:         remoteIP(r),
			UserAgent:  r.UserAgent(),
			StatusCode: recorder.status,
			Metadata: map[string]any{
				"method": r.Method,
			},
		}
		if err := a.audit.Record(ctx, entry); err != nil {
			a.logger.Error("service-account audit failed",
				slog.String("request_id", httpx.RequestIDFrom(r.Context())),
				slog.Any("error", err))
		}
	})
}

type auditRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *auditRecorder) WriteHeader(status int) {
	if r.wrote {
		return
	}
	r.status = status
	r.wrote = true
	r.ResponseWriter.WriteHeader(status)
}

func (r *auditRecorder) Write(body []byte) (int, error) {
	if !r.wrote {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(body)
}

func (r *auditRecorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (r *auditRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("response writer does not support hijacking")
	}
	connection, buffer, err := hijacker.Hijack()
	if err == nil {
		r.status = http.StatusSwitchingProtocols
		r.wrote = true
	}
	return connection, buffer, err
}

func (r *auditRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func remoteIP(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	address, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return address
}

func uuidPtr(value uuid.UUID) *uuid.UUID { return &value }

// idempotency implements the File 5 Part 7.3 contract for mutating requests.
// The response is stored so a replay returns the original resource instead of
// performing the mutation again.
func (a *API) idempotency(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if key == "" {
			next.ServeHTTP(w, r)
			return
		}
		if !idempotencyKeyPattern.MatchString(key) {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Idempotency-Key must be 8-200 characters using letters, digits, '.', '_', ':' or '-'.")
			return
		}
		principal, ok := auth.PrincipalFrom(r.Context())
		if !ok {
			httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}

		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, httpx.MaxBodyBytes))
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				httpx.Fail(w, r, http.StatusRequestEntityTooLarge, "invalid_request", "The request body is too large.")
				return
			}
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "The request body could not be read.")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		hash := sha256.Sum256([]byte(string(principal.Kind) + "\n" + principal.SubjectID.String() +
			"\n" + r.Method + "\n" + r.URL.RequestURI() + "\n" + r.Header.Get("Content-Type") + "\n" + string(body)))
		requestHash := hex.EncodeToString(hash[:])

		ctx := r.Context()
		tx, err := a.pool.Begin(ctx)
		if err != nil {
			a.idempotencyUnavailable(w, r, err)
			return
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = tx.Rollback(cleanup)
		}()
		if _, err := tx.Exec(ctx, `
			DELETE FROM idempotency_keys
			WHERE tenant_id = $1 AND key = $2 AND expires_at <= now()`,
			principal.TenantID, key); err != nil {
			a.logger.Error("idempotency cleanup failed", slog.Any("error", err))
			httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "The idempotency store is unavailable.")
			return
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO idempotency_keys (tenant_id, key, method, path, request_hash, expires_at)
			VALUES ($1, $2, $3, $4, $5, now() + interval '24 hours')
			ON CONFLICT (tenant_id, key) DO NOTHING`,
			principal.TenantID, key, r.Method, r.URL.Path, requestHash)
		if err != nil {
			a.logger.Error("idempotency insert failed", slog.Any("error", err))
			httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "The idempotency store is unavailable.")
			return
		}
		if tag.RowsAffected() == 0 {
			a.replayIdempotent(w, r, tx, principal.TenantID, key, requestHash)
			return
		}
		a.executeIdempotent(w, r, tx, principal.TenantID, key, next)
	})
}

func (a *API) executeIdempotent(w http.ResponseWriter, r *http.Request, tx pgx.Tx, tenantID uuid.UUID, key string, next http.Handler) {
	recorder := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
	next.ServeHTTP(recorder, r.WithContext(db.WithTransaction(r.Context(), tx)))
	bodyOut := recorder.body.Bytes()
	storeBody := bodyOut
	oneTimeSecret := recorder.header.Get("X-ZeloDroid-One-Time-Secret") == "true"
	if oneTimeSecret {
		redacted, ok := redactOneTimeSecret(bodyOut)
		if !ok {
			a.idempotencyUnavailable(w, r, errors.New("one-time response could not be redacted"))
			return
		}
		storeBody = redacted
		recorder.header.Del("X-ZeloDroid-One-Time-Secret")
	}
	// Failed operations roll back both the reservation and any writes.
	if recorder.status < 400 {
		if len(storeBody) > 1<<20 || (len(storeBody) > 0 && !json.Valid(storeBody)) {
			a.idempotencyUnavailable(w, r, errors.New("invalid stored response"))
			return
		}
		_, err := tx.Exec(r.Context(), `
			UPDATE idempotency_keys
			SET status_code = $3, response_body = $4, expires_at = now() + interval '24 hours'
			WHERE tenant_id = $1 AND key = $2`,
			tenantID, key, recorder.status, nullableJSON(storeBody))
		if err != nil {
			a.idempotencyUnavailable(w, r, err)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			a.idempotencyUnavailable(w, r, err)
			return
		}
	}
	copyHeaders(w.Header(), recorder.header)
	w.WriteHeader(recorder.status)
	if len(bodyOut) > 0 {
		_, _ = w.Write(bodyOut)
	}
}

// redactOneTimeSecret removes a plaintext API key or worker enrollment code
// from a stored idempotent response. The first response still contains the
// secret exactly once; a replay returns the resource metadata with the secret
// nulled and a `*_redacted` flag set.
func redactOneTimeSecret(body []byte) ([]byte, bool) {
	var envelope map[string]any
	if err := json.Unmarshal(body, &envelope); err != nil {
		return body, false
	}
	for _, field := range []string{"key", "enrollment_code"} {
		secret, exists := envelope[field]
		if !exists {
			continue
		}
		if _, isString := secret.(string); !isString {
			continue
		}
		envelope[field] = nil
		envelope[field+"_redacted"] = true
		redacted, err := json.Marshal(envelope)
		if err != nil {
			return body, false
		}
		return redacted, true
	}
	return body, false
}

func (a *API) replayIdempotent(w http.ResponseWriter, r *http.Request, tx pgx.Tx, tenantID uuid.UUID, key, requestHash string) {
	var (
		storedHash   string
		statusCode   *int
		responseBody []byte
	)
	err := tx.QueryRow(r.Context(), `
		SELECT request_hash, status_code, response_body
		FROM idempotency_keys WHERE tenant_id = $1 AND key = $2`,
		tenantID, key).Scan(&storedHash, &statusCode, &responseBody)
	if err != nil {
		a.idempotencyUnavailable(w, r, err)
		return
	}
	if storedHash != requestHash {
		httpx.Fail(w, r, http.StatusConflict, "idempotency_conflict", "This Idempotency-Key was already used with a different request.")
		return
	}
	if statusCode != nil {
		w.Header().Set("Idempotent-Replayed", "true")
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(*statusCode)
		if len(responseBody) > 0 {
			_, _ = w.Write(responseBody)
		}
		return
	}
	httpx.Fail(w, r, http.StatusConflict, "idempotency_incomplete", "This key has an incomplete prior record; check the resource state before retrying.")
}

func (a *API) idempotencyUnavailable(w http.ResponseWriter, r *http.Request, err error) {
	a.logger.Error("idempotent request failed", slog.String("request_id", httpx.RequestIDFrom(r.Context())), slog.Any("error", err))
	httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "The idempotent request could not be confirmed. Retry with the same key.")
}

type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
	wrote  bool
}

func (b *bufferedResponse) Header() http.Header { return b.header }

func (b *bufferedResponse) WriteHeader(status int) {
	if b.wrote {
		return
	}
	b.wrote = true
	b.status = status
}

func (b *bufferedResponse) Write(body []byte) (int, error) {
	if !b.wrote {
		b.WriteHeader(http.StatusOK)
	}
	return b.body.Write(body)
}

func copyHeaders(destination, source http.Header) {
	for name, values := range source {
		for _, value := range values {
			destination.Add(name, value)
		}
	}
}

func nullableJSON(body []byte) any {
	if len(body) == 0 {
		return nil
	}
	return string(body)
}

// routeID extracts and validates a UUID path parameter.
func routeID(r *http.Request, name string) (uuid.UUID, error) {
	value := chi.URLParam(r, name)
	id, err := uuid.Parse(value)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%s must be a UUID", name)
	}
	return id, nil
}

// cors answers browser preflights and marks allowed portal origins. Origins
// come from configuration; anything else receives no CORS headers, so the
// browser blocks it. Preflights are answered before authentication because
// they carry no credentials by design.
func (a *API) cors(next http.Handler) http.Handler {
	allowed := make(map[string]bool, len(a.cfg.CORSOrigins))
	for _, origin := range a.cfg.CORSOrigins {
		allowed[origin] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && allowed[origin] {
			header := w.Header()
			header.Set("Access-Control-Allow-Origin", origin)
			header.Add("Vary", "Origin")
			header.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			header.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key, X-ZeloDroid-Admin-Activation, ngrok-skip-browser-warning")
			header.Set("Access-Control-Max-Age", "600")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
