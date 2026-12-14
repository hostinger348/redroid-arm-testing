package httpapi_test

import (
	"net/http"
	"testing"
)

// TestDeviceLifecycleExercise drives the same endpoints the Windows console
// uses for the profile dashboard and detail screens. It proves the state
// machine, lease acquisition, worker capacity and error mapping, not just the
// create/list paths covered elsewhere.
func TestDeviceLifecycleExercise(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedIdentity(t, "device-admin", "admin")
	worker := e.seedWorker(t, "worker-alpha", 1)
	viewer := e.seedIdentity(t, "device-viewer", "viewer")

	deviceID := func(name string) string {
		t.Helper()
		response := e.request(t, http.MethodPost, "/v1/devices", admin.Token,
			map[string]string{"name": name, "execution_backend": "redroid-arm"}, nil)
		requireStatus(t, response, 201)
		body := decodeBody(t, response.Body)
		return body["device"].(map[string]any)["id"].(string)
	}

	state := func(id string) string {
		t.Helper()
		response := e.request(t, http.MethodGet, "/v1/devices/"+id, admin.Token, nil, nil)
		requireStatus(t, response, 200)
		return decodeBody(t, response.Body)["device"].(map[string]any)["state"].(string)
	}

	// Viewer roles can read devices but must not start them.
	first := deviceID("Pixel 11")
	requireStatus(t, e.request(t, http.MethodPost, "/v1/devices/"+first+"/start", viewer.Token, nil, nil), 403)

	// Starting acquires a lease on the sole online worker.
	started := e.request(t, http.MethodPost, "/v1/devices/"+first+"/start", admin.Token, nil, nil)
	requireStatus(t, started, 200)
	startedBody := decodeBody(t, started.Body)
	if startedBody["device"].(map[string]any)["state"] != "running" {
		t.Fatalf("state after start = %v, want running", startedBody["device"].(map[string]any)["state"])
	}
	if lease := startedBody["lease"].(map[string]any); lease["worker_id"].(string) != worker.String() {
		t.Fatalf("lease worker = %v, want %s", lease["worker_id"], worker.String())
	}

	// A second start from the running state is a conflict, not a silent retry.
	conflict := e.request(t, http.MethodPost, "/v1/devices/"+first+"/start", admin.Token, nil, nil)
	requireStatus(t, conflict, 409)

	// The sole worker is at capacity, so a different device cannot start yet.
	second := deviceID("Pixel 12")
	unavailable := e.request(t, http.MethodPost, "/v1/devices/"+second+"/start", admin.Token, nil, nil)
	requireStatus(t, unavailable, 503)
	if code := decodeBody(t, unavailable.Body)["error"].(map[string]any)["code"].(string); code != "worker_unavailable" {
		t.Fatalf("error code = %s, want worker_unavailable", code)
	}

	// Restart keeps the device running and replaces the lease.
	requireStatus(t, e.request(t, http.MethodPost, "/v1/devices/"+first+"/restart", admin.Token, nil, nil), 200)

	// Stopping releases the worker slot, which frees it for the next device.
	stopped := e.request(t, http.MethodPost, "/v1/devices/"+first+"/stop", admin.Token, nil, nil)
	requireStatus(t, stopped, 200)
	requireStatus(t, e.request(t, http.MethodPost, "/v1/devices/"+second+"/start", admin.Token, nil, nil), 200)

	// The dedicated state endpoint reports the current state without the body.
	stateResponse := e.request(t, http.MethodGet, "/v1/devices/"+first+"/state", admin.Token, nil, nil)
	requireStatus(t, stateResponse, 200)
	stateBody := decodeBody(t, stateResponse.Body)
	if stateBody["state"] != "stopped" {
		t.Fatalf("state endpoint = %v, want stopped", stateBody["state"])
	}

	// Destroy is terminal and returns the final record.
	if state(first) != "stopped" {
		t.Fatalf("state before destroy = %s, want stopped", state(first))
	}
	destroyed := e.request(t, http.MethodDelete, "/v1/devices/"+first, admin.Token, nil, nil)
	requireStatus(t, destroyed, 200)
	if body := decodeBody(t, destroyed.Body); body["destroyed"] != true || body["device"].(map[string]any)["state"] != "destroyed" {
		t.Fatalf("destroy response = %s", string(destroyed.Body))
	}
}