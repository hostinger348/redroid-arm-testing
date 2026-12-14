package httpapi_test

import (
	"net/http"
	"testing"
)

// TestDeviceObservability locks the truthful T-005 read contract: telemetry,
// logs and backup stay unavailable until a worker runtime exists, while the
// session timer comes from the real active lease.
func TestDeviceObservability(t *testing.T) {
	e := setupEnvironment(t)
	admin := e.seedIdentity(t, "observability-admin", "admin")
	e.seedWorker(t, "observability-worker", 1)

	create := e.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]string{"name": "Pixel 13"}, nil)
	requireStatus(t, create, 201)
	deviceID := decodeBody(t, create.Body)["device"].(map[string]any)["id"].(string)

	get := func() map[string]any {
		t.Helper()
		response := e.request(t, http.MethodGet, "/v1/devices/"+deviceID+"/observability", admin.Token, nil, nil)
		requireStatus(t, response, 200)
		return decodeBody(t, response.Body)
	}

	// Stopped: no session, and worker-only surfaces are truthfully unavailable.
	stopped := get()
	if _, ok := stopped["lease"]; ok {
		t.Fatalf("stopped device unexpectedly has a lease: %v", stopped["lease"])
	}
	for _, key := range []string{"telemetry", "logs", "backup"} {
		section, ok := stopped[key].(map[string]any)
		if !ok || section["available"] != false || section["reason"] != "worker_required" {
			t.Fatalf("%s = %v, want unavailable/worker_required", key, stopped[key])
		}
	}

	// Running: reports the real lease (session-timer source), and telemetry
	// remains unavailable because no worker runtime can produce it yet.
	requireStatus(t, e.request(t, http.MethodPost, "/v1/devices/"+deviceID+"/start", admin.Token, nil, nil), 200)
	running := get()
	lease, ok := running["lease"].(map[string]any)
	if !ok || lease["starts_at"] == "" || lease["expires_at"] == "" {
		t.Fatalf("running device lease missing/incomplete: %v", running["lease"])
	}
	if running["telemetry"].(map[string]any)["available"] != false {
		t.Fatalf("telemetry must stay unavailable without a worker runtime: %v", running["telemetry"])
	}

	// Unknown ids stay indistinguishable from a foreign tenant's device.
	missing := e.request(t, http.MethodGet, "/v1/devices/00000000-0000-0000-0000-000000000000/observability", admin.Token, nil, nil)
	requireStatus(t, missing, 404)
}
