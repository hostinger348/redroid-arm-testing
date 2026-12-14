package httpapi

import (
	"errors"
	"net/http"
	"slices"

	"github.com/zelodroid/control-plane/internal/audit"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/config"
	"github.com/zelodroid/control-plane/internal/httpx"
	"github.com/zelodroid/control-plane/internal/license"
)

func (a *API) requireLicenseOwner(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, _ := auth.PrincipalFrom(r.Context())
		if a.cfg.LicenseOwnerUID == "" {
			httpx.Fail(w, r, http.StatusForbidden, "owner_required", "No license owner is configured.")
			return
		}
		user, err := a.auth.Me(r.Context(), principal.SubjectID)
		if err != nil {
			a.activationError(w, r, err)
			return
		}
		if user.FirebaseUID != a.cfg.LicenseOwnerUID {
			httpx.Fail(w, r, http.StatusForbidden, "owner_required", "This operation requires the configured license owner.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *API) machineChallenge(w http.ResponseWriter, r *http.Request) {
	challenge, err := a.licenses.Challenge(r.Context())
	if err != nil {
		a.activationError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, challenge)
}

func (a *API) activateMachine(w http.ResponseWriter, r *http.Request) {
	var input license.ActivateInput
	if err := httpx.DecodeJSON(w, r, &input); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	entry := audit.Entry{RequestID: httpx.RequestIDFrom(r.Context()), IP: remoteIP(r), UserAgent: r.UserAgent()}
	if !a.activationVersionAllowed(w, r, input.ClientVersion) {
		return
	}
	result, err := a.licenses.Activate(r.Context(), a.issuer, input, entry)
	if err != nil {
		a.activationError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (a *API) verifyMachine(w http.ResponseWriter, r *http.Request) {
	var input license.VerifyInput
	if err := httpx.DecodeJSON(w, r, &input); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !a.activationVersionAllowed(w, r, input.ClientVersion) {
		return
	}
	item, err := a.licenses.VerifyActivation(r.Context(), a.issuer, input)
	if err != nil {
		a.activationError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"license": item})
}

func (a *API) activationVersionAllowed(w http.ResponseWriter, r *http.Request, version string) bool {
	if version != "" && !config.ValidActivationVersion(version) {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_client_version", "client_version is not a valid release identifier.")
		return false
	}
	if len(a.cfg.ActivationVersions) != 0 && !slices.Contains(a.cfg.ActivationVersions, version) {
		httpx.Fail(w, r, http.StatusForbidden, "client_version_unsupported", "This client release is not enabled for activation.")
		return false
	}
	return true
}

func (a *API) transferMachine(w http.ResponseWriter, r *http.Request) {
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var input license.TransferInput
	if err := httpx.DecodeJSON(w, r, &input); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	principal, _ := auth.PrincipalFrom(r.Context())
	item, err := a.licenses.Transfer(r.Context(), principal.TenantID, id, input, licenseAudit(r, principal))
	if err != nil {
		a.activationError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"license": item})
}

func (a *API) activationError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, license.ErrInvalidKey):
		httpx.Fail(w, r, http.StatusUnauthorized, "invalid_key", err.Error())
	case errors.Is(err, auth.ErrInvalidCertificate):
		httpx.Fail(w, r, http.StatusUnauthorized, "invalid_certificate", err.Error())
	case errors.Is(err, license.ErrMachineProof):
		httpx.Fail(w, r, http.StatusUnauthorized, "invalid_machine_proof", err.Error())
	case errors.Is(err, license.ErrWrongProduct):
		httpx.Fail(w, r, http.StatusForbidden, "incorrect_product", err.Error())
	case errors.Is(err, license.ErrExpired):
		httpx.Fail(w, r, http.StatusForbidden, "license_expired", err.Error())
	case errors.Is(err, license.ErrCustomerInactive):
		httpx.Fail(w, r, http.StatusForbidden, "customer_inactive", "This license has no active customer membership.")
	case errors.Is(err, license.ErrSuspended):
		httpx.Fail(w, r, http.StatusForbidden, "license_suspended", err.Error())
	case errors.Is(err, license.ErrRevoked):
		httpx.Fail(w, r, http.StatusForbidden, "license_revoked", err.Error())
	case errors.Is(err, license.ErrMachineLimit):
		httpx.Fail(w, r, http.StatusConflict, "machine_limit", err.Error())
	case errors.Is(err, license.ErrMachineUnpinned), errors.Is(err, license.ErrMachineMismatch):
		httpx.Fail(w, r, http.StatusConflict, "machine_not_approved", err.Error())
	case errors.Is(err, license.ErrChallenge):
		httpx.Fail(w, r, http.StatusConflict, "invalid_challenge", err.Error())
	case errors.Is(err, license.ErrTransferUsed):
		httpx.Fail(w, r, http.StatusConflict, "transfer_used", err.Error())
	case errors.Is(err, license.ErrNoActiveBinding):
		httpx.Fail(w, r, http.StatusConflict, "no_active_binding", err.Error())
	case errors.Is(err, license.ErrInvalidInput), errors.Is(err, license.ErrNotFound),
		errors.Is(err, license.ErrExternalIssuer), errors.Is(err, license.ErrRevisionConflict):
		a.licenseError(w, r, err)
	default:
		a.logger.Error("activation operation failed", "request_id", httpx.RequestIDFrom(r.Context()), "error", err)
		httpx.Fail(w, r, http.StatusServiceUnavailable, "backend_unavailable", "The licensing backend could not complete the request.")
	}
}
