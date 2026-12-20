package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
	"github.com/zelodroid/control-plane/internal/license"
)

func (a *API) requireAdminFeature(feature string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			claims, err := a.issuer.ParseActivation(r.Header.Get(adminActivationHeader))
			// Numeric limits coexist with feature flags in the activation.
			var raw map[string]json.RawMessage
			if err != nil || json.Unmarshal(claims.Limits, &raw) != nil {
				httpx.Fail(w, r, http.StatusForbidden, "feature_required", "The administrator feature is not enabled.")
				return
			}
			var enabled bool
			if json.Unmarshal(raw[feature], &enabled) != nil || !enabled {
				httpx.Fail(w, r, http.StatusForbidden, "feature_required", "The administrator feature is not enabled.")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

const activationHeader = "X-ZeloDroid-Activation"

// Human runtime access always requires a current, same-customer client
// certificate. API-key callers retain their independent scoped authorization.
func (a *API) requireClientEntitlement(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := auth.PrincipalFrom(r.Context())
		if !ok {
			httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if principal.IsHuman() {
			certificate := r.Header.Get(activationHeader)
			if err := a.licenses.AuthorizeClient(r.Context(), a.issuer, certificate, principal.TenantID, principal.SubjectID); err != nil {
				if errors.Is(err, license.ErrClientEntitlement) {
					httpx.Fail(w, r, http.StatusForbidden, "activation_required", "A current client activation for this tenant and customer is required.")
				} else {
					httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "Entitlement verification is temporarily unavailable.")
				}
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// A normal /auth/me remains usable by the owner/web/CLI auth flows. The desktop
// supplies its certificate so user resolution also verifies customer ownership.
func (a *API) checkOptionalClientEntitlement(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, present := r.Header[http.CanonicalHeaderKey(activationHeader)]; present {
			a.requireClientEntitlement(next).ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

const adminActivationHeader = "X-ZeloDroid-Admin-Activation"

// Admin-console operations require a separate, current, same-customer
// zelodroid-admin activation, independent of the operator client entitlement.
// A client activation never authorizes these routes.
func (a *API) requireAdminEntitlement(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := auth.PrincipalFrom(r.Context())
		if !ok {
			httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
			return
		}
		if principal.IsHuman() {
			certificate := r.Header.Get(adminActivationHeader)
			if err := a.licenses.AuthorizeAdmin(r.Context(), a.issuer, certificate, principal.TenantID, principal.SubjectID); err != nil {
				if errors.Is(err, license.ErrAdminEntitlement) {
					httpx.Fail(w, r, http.StatusForbidden, "admin_entitlement_required", "A current zelodroid-admin activation for this tenant and customer is required.")
				} else {
					httpx.Fail(w, r, http.StatusServiceUnavailable, "service_unavailable", "Entitlement verification is temporarily unavailable.")
				}
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
