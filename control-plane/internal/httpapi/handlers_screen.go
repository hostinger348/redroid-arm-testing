package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/httpx"
)

const screenCommandTimeout = 12 * time.Second

// screenFrame asks the device's leased worker for one screencap and returns the
// PNG as base64. The worker executes screen.frame and posts the result through
// the normal command channel, so no inbound connection to the worker is needed.
func (a *API) screenFrame(w http.ResponseWriter, r *http.Request) {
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
	command, err := a.workers.EnqueueCommand(r.Context(), workerID, "screen.frame", map[string]any{
		"device_id": deviceID.String(),
	})
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	deadline := time.Now().Add(screenCommandTimeout)
	for {
		current, getErr := a.workers.GetCommand(r.Context(), workerID, command.ID)
		if getErr != nil {
			a.mapError(w, r, getErr)
			return
		}
		switch current.State {
		case "succeeded":
			var frame struct {
				Image  string `json:"image"`
				Width  int    `json:"width"`
				Height int    `json:"height"`
			}
			if err := json.Unmarshal(current.Result, &frame); err != nil || frame.Image == "" {
				httpx.Fail(w, r, http.StatusBadGateway, "screen_failed", "The worker returned no frame.")
				return
			}
			httpx.WriteJSON(w, http.StatusOK, map[string]any{
				"format": "png",
				"width":  frame.Width,
				"height": frame.Height,
				"image":  frame.Image,
			})
			return
		case "failed":
			detail := "The worker reported a failed screen command."
			if current.LastError != nil && *current.LastError != "" {
				detail = *current.LastError
			}
			httpx.Fail(w, r, http.StatusBadGateway, "screen_failed", detail)
			return
		}
		if time.Now().After(deadline) {
			httpx.Fail(w, r, http.StatusGatewayTimeout, "screen_timeout", "The worker did not return a frame in time.")
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(150 * time.Millisecond):
		}
	}
}

type inputRequest struct {
	Type       string `json:"type"`
	X          int    `json:"x"`
	Y          int    `json:"y"`
	X1         int    `json:"x1"`
	Y1         int    `json:"y1"`
	X2         int    `json:"x2"`
	Y2         int    `json:"y2"`
	DurationMS int    `json:"duration_ms"`
	Text       string `json:"text"`
	KeyCode    int    `json:"keycode"`
}

// inputCommand forwards one touch/key/text action to the leased worker.
func (a *API) inputCommand(w http.ResponseWriter, r *http.Request) {
	principal, _ := auth.PrincipalFrom(r.Context())
	deviceID, err := routeID(r, "id")
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var request inputRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	if err := decoder.Decode(&request); err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", "The input body is not valid JSON.")
		return
	}
	commandType, payload, err := request.command()
	if err != nil {
		httpx.Fail(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	payload["device_id"] = deviceID.String()
	workerID, err := a.profiles.ActiveWorkerID(r.Context(), principal.TenantID, deviceID)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	command, err := a.workers.EnqueueCommand(r.Context(), workerID, commandType, payload)
	if err != nil {
		a.mapError(w, r, err)
		return
	}
	a.recordPrincipalAudit(r, principal, "device."+commandType, "device", deviceID.String(),
		http.StatusAccepted, map[string]any{"command_id": command.ID.String()})
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{
		"command_id": command.ID,
		"state":      command.State,
	})
}

func (request inputRequest) command() (string, map[string]any, error) {
	switch request.Type {
	case "tap":
		if request.X < 0 || request.Y < 0 {
			return "", nil, errInvalidInput("tap coordinates must be non-negative")
		}
		return "input.tap", map[string]any{"x": request.X, "y": request.Y}, nil
	case "swipe":
		if request.X1 < 0 || request.Y1 < 0 || request.X2 < 0 || request.Y2 < 0 {
			return "", nil, errInvalidInput("swipe coordinates must be non-negative")
		}
		return "input.swipe", map[string]any{
			"x1": request.X1, "y1": request.Y1,
			"x2": request.X2, "y2": request.Y2,
			"duration_ms": request.DurationMS,
		}, nil
	case "text":
		if request.Text == "" {
			return "", nil, errInvalidInput("text must not be empty")
		}
		return "input.text", map[string]any{"text": request.Text}, nil
	case "key":
		if request.KeyCode <= 0 {
			return "", nil, errInvalidInput("keycode must be positive")
		}
		return "input.key", map[string]any{"keycode": request.KeyCode}, nil
	default:
		return "", nil, errInvalidInput("type must be tap, swipe, text or key")
	}
}

type invalidInput string

func (e invalidInput) Error() string { return string(e) }

func errInvalidInput(message string) error { return invalidInput(message) }
