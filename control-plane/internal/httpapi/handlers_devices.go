package httpapi

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
	"github.com/zelodroid/control-plane/internal/profile"
)

var validDeviceStates = map[string]struct{}{
	"provisioning": {}, "stopped": {}, "starting": {}, "running": {},
	"stopping": {}, "failed": {}, "destroyed": {},
}

type createDeviceRequest struct {
	Name             string          `json:"name"`
	AndroidVersion   *int            `json:"android_version"`
	ExecutionBackend string          `json:"execution_backend"`
	Identity         json.RawMessage `json:"identity"`
	Purpose          string          `json:"purpose"`
	Capabilities     []string        `json:"capabilities"`
}

func (a *API) createDevice(w http.ResponseWriter, r *http.Request) {
	principal, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		httpx.Fail(w, r, http.StatusUnauthorized, "unauthenticated", "Authentication is required.")
		return
	}
	var request createDeviceRequest
	if err := httpx.DecodeJSON(w, r, &request); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	name := strings.TrimSpace(request.Name)
	if name == "" || utf8.RuneCountInString(name) > 120 {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "name must be 1-120 characters.")
		return
	}
	if request.AndroidVersion != nil && (*request.AndroidVersion < 8 || *request.AndroidVersion > 16) {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "android_version must be between 8 and 16.")
		return
	}
	if request.ExecutionBackend != "" && request.ExecutionBackend != "redroid-arm" && request.ExecutionBackend != "docker-android" {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "execution_backend must be redroid-arm or docker-android.")
		return
	}
	if request.Purpose != "" && request.Purpose != "general" && request.Purpose != "app_testing" && request.Purpose != "account_management" {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Invalid profile purpose.")
		return
	}
	for _, capability := range request.Capabilities {
		if capability != "general" && capability != "app_testing" && capability != "account_management" {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "Invalid profile capability.")
			return
		}
	}
	identity := request.Identity
	if len(identity) == 0 {
		identity = json.RawMessage(`{}`)
	}
	var identityObject map[string]any
	if err := json.Unmarshal(identity, &identityObject); err != nil || identityObject == nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "identity must be a JSON object.")
		return
	}

	device, err := a.profiles.Create(r.Context(), principal.TenantID, profile.CreateInput{
		Name:             name,
		AndroidVersion:   request.AndroidVersion,
		ExecutionBackend: request.ExecutionBackend,
		Identity:         identity,
		Purpose:          request.Purpose,
		Capabilities:     request.Capabilities,
	})
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "device.created", "device", device.ID.String(), http.StatusCreated, map[string]any{
		"name": device.Name,
	})
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"device": device})
}

func (a *API) listDevices(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	if state != "" {
		if _, ok := validDeviceStates[state]; !ok {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "state filter is not a valid device state.")
			return
		}
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 200 {
			httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 200.")
			return
		}
		limit = parsed
	}
	devices, err := a.profiles.List(r.Context(), principal.TenantID, state, limit)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"devices": devices})
}

func (a *API) getDevice(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	device, err := a.profiles.Get(r.Context(), principal.TenantID, deviceID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"device": device})
}

func (a *API) getDeviceState(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	device, err := a.profiles.Get(r.Context(), principal.TenantID, deviceID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"device_id":    device.ID,
		"state":        device.State,
		"updated_at":   device.UpdatedAt,
		"destroyed_at": device.DestroyedAt,
	})
}

func (a *API) getDeviceObservability(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	observability, err := a.profiles.Observability(r.Context(), principal.TenantID, deviceID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, observability)
}

func (a *API) startDevice(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !a.allowManualProviderLifecycle(w, r, principal.TenantID, deviceID) {
		return
	}
	result, err := a.profiles.Start(r.Context(), principal.TenantID, deviceID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if result.Lease.WorkerID != nil && !result.Profile.RuntimeCommandQueued {
		if _, err := a.workers.EnqueueCommand(r.Context(), *result.Lease.WorkerID, "device.start", map[string]any{
			"device_id": deviceID.String(),
		}); err != nil {
			httpx.Fail(w, r, http.StatusBadGateway, "device_start_failed", "The device lease was acquired but the worker command could not be queued.")
			return
		}
	}
	a.recordPrincipalAudit(r, principal, "device.started", "device", deviceID.String(), http.StatusOK, map[string]any{
		"worker_id": result.Lease.WorkerID,
	})
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (a *API) stopDevice(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !a.allowManualProviderLifecycle(w, r, principal.TenantID, deviceID) {
		return
	}
	workerID, leaseErr := a.profiles.ActiveWorkerID(r.Context(), principal.TenantID, deviceID)
	device, err := a.profiles.Stop(r.Context(), principal.TenantID, deviceID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	if leaseErr == nil && !device.RuntimeCommandQueued {
		_, _ = a.workers.EnqueueCommand(r.Context(), workerID, "device.stop", map[string]any{
			"device_id": deviceID.String(),
		})
	}
	a.recordPrincipalAudit(r, principal, "device.stopped", "device", deviceID.String(), http.StatusOK, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"device": device})
}

func (a *API) restartDevice(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !a.allowManualProviderLifecycle(w, r, principal.TenantID, deviceID) {
		return
	}
	result, err := a.profiles.Restart(r.Context(), principal.TenantID, deviceID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "device.restarted", "device", deviceID.String(), http.StatusOK, map[string]any{
		"worker_id": result.Lease.WorkerID,
	})
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (a *API) destroyDevice(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !a.allowManualProviderLifecycle(w, r, principal.TenantID, deviceID) {
		return
	}
	device, err := a.profiles.Destroy(r.Context(), principal.TenantID, deviceID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "device.destroyed", "device", deviceID.String(), http.StatusOK, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"device": device, "destroyed": true})
}
