package httpapi

import (
	"net/http"

	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
)

type provisionCustomerInput struct {
	FirebaseUID string `json:"firebase_uid"`
}

func (a *API) provisionCustomer(w http.ResponseWriter, r *http.Request) {
	var input provisionCustomerInput
	if err := httpx.DecodeJSON(w, r, &input); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	principal, _ := auth.PrincipalFrom(r.Context())
	customer, err := a.licenses.ProvisionCustomer(r.Context(), principal.TenantID, input.FirebaseUID, licenseAudit(r, principal))
	if err != nil {
		a.licenseError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"customer": customer})
}
