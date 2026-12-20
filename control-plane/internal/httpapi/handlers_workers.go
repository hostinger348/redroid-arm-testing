package httpapi

import (
	"net/http"
	"strconv"

	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
)

func (a *API) listWorkers(w http.ResponseWriter, r *http.Request) {
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 200 {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 200.")
			return
		}
		limit = parsed
	}
	workers, err := a.workers.List(r.Context(), limit)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"workers": workers})
}

func (a *API) drainWorker(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	workerID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	item, err := a.workers.Drain(r.Context(), workerID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordAudit(r, principal.TenantID, "user", principal.SubjectID.String(), "worker.drained", "worker", workerID.String(), http.StatusOK, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"worker": item})
}

func (a *API) undrainWorker(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	workerID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	item, err := a.workers.Undrain(r.Context(), workerID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordAudit(r, principal.TenantID, "user", principal.SubjectID.String(), "worker.undrained", "worker", workerID.String(), http.StatusOK, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"worker": item})
}

func (a *API) healthWorkers(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	health, err := a.workers.Health(r.Context(), principal.TenantID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, health)
}

func (a *API) healthDevices(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	health, err := a.profiles.Health(r.Context(), principal.TenantID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, health)
}
