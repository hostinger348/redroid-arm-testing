package httpapi

import (
	"errors"
	"net/http"

	"github.com/zelodroid/control-plane/internal/audit"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
	"github.com/zelodroid/control-plane/internal/license"
)

func (a *API) issueLicense(w http.ResponseWriter, r *http.Request) {
	var input license.IssueInput
	if err := httpx.DecodeJSON(w, r, &input); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	principal, _ := auth.PrincipalFrom(r.Context())
	issued, err := a.licenses.Issue(r.Context(), principal.TenantID, input, licenseAudit(r, principal))
	if err != nil {
		a.licenseError(w, r, err)
		return
	}
	w.Header().Set("X-ZeloDroid-One-Time-Secret", "true")
	httpx.WriteJSON(w, http.StatusCreated, issued)
}

func (a *API) getLicense(w http.ResponseWriter, r *http.Request) {
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	principal, _ := auth.PrincipalFrom(r.Context())
	item, err := a.licenses.Get(r.Context(), principal.TenantID, id)
	if err != nil {
		a.licenseError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"license": item})
}

func (a *API) changeLicenseStatus(status string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := routeID(r, "id")
		if err != nil {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		var input license.StatusInput
		if err := httpx.DecodeJSON(w, r, &input); err != nil {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
			return
		}
		principal, _ := auth.PrincipalFrom(r.Context())
		item, err := a.licenses.ChangeStatus(r.Context(), principal.TenantID, id, status, input, licenseAudit(r, principal))
		if err != nil {
			a.licenseError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"license": item})
	}
}

func licenseAudit(r *http.Request, principal auth.Principal) audit.Entry {
	return audit.Entry{
		ActorType: "user",
		ActorID:   principal.SubjectID.String(),
		RequestID: httpx.RequestIDFrom(r.Context()),
		IP:        remoteIP(r),
		UserAgent: r.UserAgent(),
	}
}

func (a *API) licenseError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, license.ErrInvalidInput):
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, license.ErrCustomerInactive):
		httpx.Fail(w, r, http.StatusNotFound, "customer_not_found", "No active customer membership in this tenant.")
	case errors.Is(err, license.ErrExternalIssuer):
		httpx.Fail(w, r, http.StatusConflict, "external_issuer", "This license is managed by the Phase 1 issuer.")
	case errors.Is(err, license.ErrRevisionConflict):
		httpx.Fail(w, r, http.StatusConflict, "state_conflict", "Refresh the license before requesting another transition.")
	default:
		a.mapError(w, r, err)
	}
}
