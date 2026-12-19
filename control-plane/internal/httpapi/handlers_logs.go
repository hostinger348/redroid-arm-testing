package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
)

func (a *API) deviceLogs(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	id, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	workerID, err := a.profiles.ActiveWorkerID(r.Context(), principal.TenantID, id)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	command, err := a.workers.EnqueueCommand(r.Context(), workerID, "device.logs", map[string]string{"device_id": id.String()})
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
		if current.State == "succeeded" {
			var result struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(current.Result, &result); err != nil {
				httpx.Fail(w, r, http.StatusBadGateway, "logs_failed", "Worker returned an invalid log response.")
				return
			}
			httpx.WriteJSON(w, http.StatusOK, result)
			return
		}
		if current.State == "failed" || current.State == "expired" {
			httpx.Fail(w, r, http.StatusBadGateway, "logs_failed", "Worker could not collect device logs.")
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-deadline.C:
			httpx.Fail(w, r, http.StatusGatewayTimeout, "logs_timeout", "Worker did not return logs.")
			return
		case <-ticker.C:
		}
	}
}
