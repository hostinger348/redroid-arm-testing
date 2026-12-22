package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
)

type exchangeRequest struct {
	IDToken  string `json:"id_token"`
	TenantID string `json:"tenant_id"`
	MfaCode  string `json:"mfa_code"`
}

func (a *API) exchangeFirebase(w http.ResponseWriter, r *http.Request) {
	var request exchangeRequest
	if err := httpx.DecodeJSON(w, r, &request); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if strings.TrimSpace(request.IDToken) == "" {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "id_token is required.")
		return
	}
	var requestedTenant *uuid.UUID
	if strings.TrimSpace(request.TenantID) != "" {
		tenantID, err := uuid.Parse(request.TenantID)
		if err != nil {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "tenant_id must be a UUID.")
			return
		}
		requestedTenant = &tenantID
	}
	identity, err := a.firebase.Verify(r.Context(), request.IDToken)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	session, err := a.auth.ExchangeFirebase(r.Context(), identity, requestedTenant, r.UserAgent(), remoteIP(r), request.MfaCode)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordAudit(r, session.TenantID, "user", session.User.ID.String(), "auth.login", "user", session.User.ID.String(), http.StatusOK, map[string]any{
		"provider": "firebase",
		"role":     session.Role,
	})
	httpx.WriteJSON(w, http.StatusOK, session)
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

func (a *API) refresh(w http.ResponseWriter, r *http.Request) {
	var request refreshRequest
	if err := httpx.DecodeJSON(w, r, &request); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if strings.TrimSpace(request.RefreshToken) == "" {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "refresh_token is required.")
		return
	}
	session, err := a.auth.Refresh(r.Context(), request.RefreshToken, r.UserAgent(), remoteIP(r))
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordAudit(r, session.TenantID, "user", session.User.ID.String(), "auth.refresh", "user", session.User.ID.String(), http.StatusOK, map[string]any{
		"role": session.Role,
	})
	httpx.WriteJSON(w, http.StatusOK, session)
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok || !principal.IsHuman() {
		httpx.Fail(w, r, http.StatusForbidden, "forbidden", "Only human sessions can be logged out.")
		return
	}
	if r.ContentLength != 0 {
		var request refreshRequest
		if err := httpx.DecodeJSON(w, r, &request); err != nil {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		if request.RefreshToken != "" {
			if err := a.auth.RevokeRefreshFamily(r.Context(), principal, request.RefreshToken); err != nil {
				if errors.Is(err, auth.ErrInvalidRefreshToken) {
					httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "refresh_token is invalid.")
				} else {
					a.mapError(w, r, err)
				}
				return
			}
		}
	}
	if err := a.auth.RevokeAccess(r.Context(), principal, "logout"); err != nil {
		a.logger.Error("access revocation failed", "error", err)
		httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "Logout could not be completed. Retry.")
		return
	}
	a.recordAudit(r, principal.TenantID, "user", principal.SubjectID.String(), "auth.logout", "user", principal.SubjectID.String(), http.StatusNoContent, nil)
	w.WriteHeader(http.StatusNoContent)
}

type meResponse struct {
	User     auth.User `json:"user"`
	TenantID uuid.UUID `json:"tenant_id"`
	Role     string    `json:"role"`
	Scopes   []string  `json:"scopes"`
	Kind     auth.Kind `json:"kind"`
}

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	if !principal.IsHuman() {
		httpx.WriteJSON(w, http.StatusOK, meResponse{
			TenantID: principal.TenantID,
			Role:     principal.Role,
			Scopes:   principal.Scopes,
			Kind:     principal.Kind,
		})
		return
	}
	user, err := a.auth.Me(r.Context(), principal.SubjectID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, meResponse{
		User:     user,
		TenantID: principal.TenantID,
		Role:     principal.Role,
		Scopes:   principal.Scopes,
		Kind:     principal.Kind,
	})
}

type totpCodeRequest struct {
	Code string `json:"code"`
}

func (a *API) mfaStatus(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	status, err := a.auth.TOTPStatus(r.Context(), principal.SubjectID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, status)
}

func (a *API) totpSetup(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	user, err := a.auth.Me(r.Context(), principal.SubjectID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	account := user.Email
	if account == "" {
		account = user.FirebaseUID
	}
	secret, otpauthURL, err := a.auth.TOTPSetup(r.Context(), principal.SubjectID, account)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"secret": secret, "otpauth_url": otpauthURL})
}

func (a *API) totpConfirm(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	var request totpCodeRequest
	if err := httpx.DecodeJSON(w, r, &request); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	codes, err := a.auth.TOTPConfirm(r.Context(), principal.SubjectID, request.Code)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"totp_enabled": true, "recovery_codes": codes})
}

func (a *API) totpDisable(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	var request totpCodeRequest
	if err := httpx.DecodeJSON(w, r, &request); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := a.auth.TOTPDisable(r.Context(), principal.SubjectID, request.Code); err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"totp_enabled": false})
}
