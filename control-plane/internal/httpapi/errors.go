package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/audit"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/backup"
	"github.com/zelodroid/control-plane/internal/httpx"
	"github.com/zelodroid/control-plane/internal/license"
	"github.com/zelodroid/control-plane/internal/profile"
	"github.com/zelodroid/control-plane/internal/worker"
)

// mapError converts domain errors into the documented error envelope. Unknown
// errors are logged and returned as a generic 500 without internal details.
func (a *API) mapError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, auth.ErrFirebaseCertificatesUnavailable):
		a.logger.Warn("Firebase signing certificates unavailable", "request_id", httpx.RequestIDFrom(r.Context()), "error", err)
		w.Header().Set("Retry-After", "5")
		httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "Firebase verification is temporarily unavailable.")
	case errors.Is(err, auth.ErrInvalidFirebaseToken):
		httpx.Fail(w, r, http.StatusUnauthorized, "invalid_firebase_token", "The Firebase ID token is invalid or expired.")
	case errors.Is(err, auth.ErrMembershipRequired):
		httpx.Fail(w, r, http.StatusForbidden, "membership_required", "This account is not a member of a tenant. Ask an administrator to add it.")
	case errors.Is(err, auth.ErrTenantSelectionRequired):
		httpx.Fail(w, r, http.StatusBadRequest, "tenant_required", "This account belongs to more than one tenant; provide tenant_id.")
	case errors.Is(err, auth.ErrTenantInactive), errors.Is(err, auth.ErrMembershipInactive), errors.Is(err, auth.ErrUserDisabled):
		httpx.Fail(w, r, http.StatusForbidden, "forbidden", "The tenant membership is not active.")
	case errors.Is(err, auth.ErrInvalidRefreshToken), errors.Is(err, auth.ErrRefreshTokenExpired):
		httpx.Fail(w, r, http.StatusUnauthorized, "invalid_refresh_token", "The refresh token is invalid or expired.")
	case errors.Is(err, auth.ErrRefreshTokenReuse):
		httpx.Fail(w, r, http.StatusUnauthorized, "refresh_token_reuse", "Refresh token reuse was detected; the session has been revoked.")
	case errors.Is(err, auth.ErrInvalidServiceKey), errors.Is(err, auth.ErrServiceKeyExpired):
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "The API key is invalid, expired or revoked.")
	case errors.Is(err, auth.ErrServiceAccountNameTaken):
		httpx.Fail(w, r, http.StatusConflict, "conflict", "A service account with this name already exists.")
	case errors.Is(err, auth.ErrServiceAccountNotFound):
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "The service account does not exist.")
	case errors.Is(err, auth.ErrMFARequired):
		httpx.Fail(w, r, http.StatusForbidden, "mfa_required", "Administrator sign-in requires a TOTP code.")
	case errors.Is(err, auth.ErrMFAInvalid):
		httpx.Fail(w, r, http.StatusUnauthorized, "mfa_invalid", "The TOTP code is invalid or expired.")
	case errors.Is(err, auth.ErrServiceAccountNotActive):
		httpx.Fail(w, r, http.StatusConflict, "state_conflict", "The service account is not active.")
	case errors.Is(err, profile.ErrNotFound):
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "The device does not exist.")
	case errors.Is(err, profile.ErrNameTaken):
		httpx.Fail(w, r, http.StatusConflict, "conflict", "A device with this name already exists.")
	case errors.Is(err, profile.ErrStateConflict):
		httpx.Fail(w, r, http.StatusConflict, "state_conflict", "The device is in a conflicting state.")
	case errors.Is(err, profile.ErrWorkerUnavailable):
		httpx.Fail(w, r, http.StatusServiceUnavailable, "worker_unavailable", "No worker has spare capacity. Retry with backoff.")
	case errors.Is(err, worker.ErrNotFound):
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "The worker does not exist.")
	case errors.Is(err, worker.ErrStateConflict):
		httpx.Fail(w, r, http.StatusConflict, "state_conflict", "The worker is in a conflicting state.")
	case errors.Is(err, worker.ErrEnrollmentInvalid):
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthorized", "The enrollment code is invalid, expired, or already used.")
	case errors.Is(err, worker.ErrCertificateUnavailable):
		httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "Worker certificate issuance is not configured.")
	case errors.Is(err, worker.ErrCommandNotFound):
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "The worker command does not exist.")
	case errors.Is(err, worker.ErrNameTaken):
		httpx.Fail(w, r, http.StatusConflict, "conflict", "A worker with this name already exists.")
	case errors.Is(err, backup.ErrNotFound):
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "The backup does not exist.")
	case errors.Is(err, backup.ErrNotRunning):
		httpx.Fail(w, r, http.StatusConflict, "state_conflict", "The device is not running on a worker.")
	case errors.Is(err, backup.ErrStateConflict):
		httpx.Fail(w, r, http.StatusConflict, "state_conflict", "The backup is in a conflicting state.")
	case errors.Is(err, license.ErrNotFound):
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "The license does not exist.")
	case errors.Is(err, context.DeadlineExceeded):
		httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "The request timed out. Retry with backoff.")
	default:
		a.logger.Error("unhandled request error",
			slog.String("request_id", httpx.RequestIDFrom(r.Context())),
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Any("error", err))
		httpx.Fail(w, r, http.StatusInternalServerError, "internal", "The request could not be completed.")
	}
}

// recordAudit is best-effort: a database outage must not turn a committed domain
// change into a misleading 500, but the failure is logged at error level.
func (a *API) recordAudit(r *http.Request, tenantID uuid.UUID, actorType, actorID, action, targetType, targetID string, status int, metadata map[string]any) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
	defer cancel()
	entry := audit.Entry{
		TenantID:   uuidPtr(tenantID),
		ActorType:  actorType,
		ActorID:    actorID,
		Action:     action,
		TargetType: targetType,
		TargetID:   targetID,
		RequestID:  httpx.RequestIDFrom(r.Context()),
		IP:         remoteIP(r),
		UserAgent:  r.UserAgent(),
		StatusCode: status,
		Metadata:   metadata,
	}
	if err := a.audit.Record(ctx, entry); err != nil {
		a.logger.Error("audit write failed",
			slog.String("request_id", httpx.RequestIDFrom(r.Context())),
			slog.String("action", action),
			slog.Any("error", err))
	}
}

func actorOf(principal auth.Principal) (string, string) {
	if principal.Kind == auth.KindServiceAccount {
		return "service_account", principal.SubjectID.String()
	}
	return "user", principal.SubjectID.String()
}

// recordPrincipalAudit is the common case: the caller is the actor.
func (a *API) recordPrincipalAudit(r *http.Request, principal auth.Principal, action, targetType, targetID string, status int, metadata map[string]any) {
	actorType, actorID := actorOf(principal)
	a.recordAudit(r, principal.TenantID, actorType, actorID, action, targetType, targetID, status, metadata)
}
