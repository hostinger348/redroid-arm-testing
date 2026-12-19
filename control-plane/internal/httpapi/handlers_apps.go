package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
)

var appPackagePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*(\.[a-zA-Z][a-zA-Z0-9_]*)*$`)

func (a *API) getAppCommand(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	commandID, err := routeID(r, "command_id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var state string
	var result json.RawMessage
	err = a.pool.QueryRow(r.Context(), `SELECT c.state,c.result FROM worker_commands c JOIN profiles p ON p.id=$1 WHERE p.tenant_id=$2 AND c.id=$3 AND c.payload->>'device_id'=p.id::text AND c.type IN ('apps.install','apps.uninstall')`, deviceID, principal.TenantID, commandID).Scan(&state, &result)
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Fail(w, r, http.StatusNotFound, "not_found", "App command not found.")
		return
	}
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	response := map[string]any{"command_id": commandID, "state": state, "result": result}
	if state == "failed" {
		response["error"] = "The worker could not complete the app operation."
	}
	httpx.WriteJSON(w, http.StatusOK, response)
}

func (a *API) listDeviceApps(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	workerID, err := a.profiles.ActiveWorkerID(r.Context(), principal.TenantID, deviceID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	command, err := a.workers.EnqueueCommand(r.Context(), workerID, "apps.list", map[string]string{"device_id": deviceID.String()})
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	deadline := time.NewTimer(screenCommandTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	for {
		current, err := a.workers.GetCommand(r.Context(), workerID, command.ID)
		if err != nil {
			a.mapError(w, r, err)
			return
		}
		switch current.State {
		case "succeeded":
			var result struct {
				Packages []string `json:"packages"`
			}
			if json.Unmarshal(current.Result, &result) != nil || result.Packages == nil {
				httpx.Fail(w, r, http.StatusBadGateway, "apps_failed", "The worker returned an invalid package list.")
				return
			}
			apps, err := a.appInventory(r.Context(), deviceID, result.Packages)
			if err != nil {
				a.mapError(w, r, err)
				return
			}
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"packages": result.Packages, "apps": apps})
			return
		case "failed":
			httpx.Fail(w, r, http.StatusBadGateway, "apps_failed", "The worker could not list installed apps.")
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-deadline.C:
			httpx.Fail(w, r, http.StatusGatewayTimeout, "apps_timeout", "The worker did not return the app list in time.")
			return
		case <-ticker.C:
		}
	}
}

func (a *API) uninstallDeviceApp(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	packageName := chi.URLParam(r, "app_id")
	if !appPackagePattern.MatchString(packageName) {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "An Android package name is required.")
		return
	}
	workerID, err := a.profiles.ActiveWorkerID(r.Context(), principal.TenantID, deviceID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	command, err := a.workers.EnqueueCommand(r.Context(), workerID, "apps.uninstall", map[string]string{
		"device_id": deviceID.String(), "package_name": packageName,
	})
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "device.apps.uninstall", "device", deviceID.String(), http.StatusAccepted, map[string]any{"command_id": command.ID.String(), "package_name": packageName})
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"command_id": command.ID, "state": command.State})
}
