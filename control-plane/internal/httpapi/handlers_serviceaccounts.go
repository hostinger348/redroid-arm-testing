package httpapi

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
)

type createServiceAccountRequest struct {
	Name               string   `json:"name"`
	Description        string   `json:"description"`
	Scopes             []string `json:"scopes"`
	RateLimitPerMinute int      `json:"rate_limit_per_minute"`
}

func (a *API) createServiceAccount(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	var request createServiceAccountRequest
	if err := httpx.DecodeJSON(w, r, &request); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	name := strings.TrimSpace(request.Name)
	if name == "" || utf8.RuneCountInString(name) > 120 {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "name must be 1-120 characters.")
		return
	}
	if utf8.RuneCountInString(strings.TrimSpace(request.Description)) > 500 {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "description must be at most 500 characters.")
		return
	}
	if _, err := auth.NormalizeScopes(request.Scopes); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if request.RateLimitPerMinute < 0 || request.RateLimitPerMinute > 100000 {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "rate_limit_per_minute must be between 1 and 100000, or omitted for the default.")
		return
	}

	created, err := a.auth.CreateServiceAccount(r.Context(), principal.TenantID, auth.CreateServiceAccountInput{
		Name:               name,
		Description:        request.Description,
		Scopes:             request.Scopes,
		RateLimitPerMinute: request.RateLimitPerMinute,
		CreatedBy:          principal.SubjectID,
	})
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordAudit(r, principal.TenantID, "user", principal.SubjectID.String(), "service_account.created", "service_account", created.Account.ID.String(), http.StatusCreated, map[string]any{
		"name":   created.Account.Name,
		"scopes": created.Account.Scopes,
	})
	w.Header().Set("X-ZeloDroid-One-Time-Secret", "true")
	httpx.WriteJSON(w, http.StatusCreated, created)
}

func (a *API) listServiceAccounts(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	accounts, err := a.auth.ListServiceAccounts(r.Context(), principal.TenantID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"service_accounts": accounts})
}

func (a *API) rotateServiceAccount(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	accountID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	rotated, err := a.auth.RotateServiceAccount(r.Context(), principal.TenantID, accountID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordAudit(r, principal.TenantID, "user", principal.SubjectID.String(), "service_account.key_rotated", "service_account", accountID.String(), http.StatusOK, map[string]any{
		"key_id": rotated.KeyMetadata.ID,
	})
	w.Header().Set("X-ZeloDroid-One-Time-Secret", "true")
	httpx.WriteJSON(w, http.StatusOK, rotated)
}

func (a *API) revokeServiceAccount(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	accountID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	account, err := a.auth.RevokeServiceAccount(r.Context(), principal.TenantID, accountID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordAudit(r, principal.TenantID, "user", principal.SubjectID.String(), "service_account.revoked", "service_account", accountID.String(), http.StatusOK, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"service_account": account,
		"revoked":         true,
	})
}
