package httpapi_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/zelodroid/control-plane/internal/backup"
	"github.com/zelodroid/control-plane/internal/worker"
)

func TestPhase8WatchdogLeaseFencing(t *testing.T) {
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "phase8-watchdog-admin", "admin")
	enrollment := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", admin.Token, map[string]any{"name": "watchdog-worker", "capacity_profiles": 2}, nil)
	requireStatus(t, enrollment, 201)
	key, csr := generateWorkerCSR(t)
	caps := map[string]any{"multi_profile_runtime": true, "runtime_capacity": 2, "scheduler_capacity": 2, "snapshot_runtime": true}
	enrolled := we.mtlsRequest(t, we.client(), http.MethodPost, "/v1/workers/enroll", map[string]any{"enrollment_code": nestedID(t, enrollment.Body, "enrollment_code"), "csr": string(csr), "capabilities": caps, "architecture": "arm64"})
	requireStatus(t, enrolled, 201)
	pair, err := tls.X509KeyPair([]byte(nestedID(t, enrolled.Body, "certificate")), key)
	if err != nil {
		t.Fatal(err)
	}
	client := we.client(pair)
	workerID := nestedID(t, enrolled.Body, "worker", "id")
	base := "/v1/workers/" + workerID
	requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/heartbeat", map[string]any{"capabilities": caps, "architecture": "arm64"}), 200)
	device := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "watched device", "purpose": "app_testing", "capabilities": []string{"app_testing"}}, nil)
	requireStatus(t, device, 201)
	id := nestedID(t, device.Body, "device", "id")
	start := func() (worker.Command, string) {
		t.Helper()
		requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+id+"/start", admin.Token, nil, nil), 200)
		response := we.mtlsRequest(t, client, http.MethodGet, base+"/commands", nil)
		requireStatus(t, response, 200)
		var value struct {
			Commands []worker.Command `json:"commands"`
		}
		if err := json.Unmarshal(response.Body, &value); err != nil || len(value.Commands) != 1 {
			t.Fatalf("boot command: %s", response.Body)
		}
		var payload map[string]any
		if err := json.Unmarshal(value.Commands[0].Payload, &payload); err != nil {
			t.Fatal(err)
		}
		return value.Commands[0], payload["lease_id"].(string)
	}
	complete := func(command worker.Command) {
		requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/commands/"+command.ID.String()+"/result", map[string]any{"state": "succeeded", "result": map[string]any{"ready": true}}), 200)
	}
	state := func(want string) {
		result := we.env.request(t, http.MethodGet, "/v1/devices/"+id, admin.Token, nil, nil)
		requireStatus(t, result, 200)
		if nestedID(t, result.Body, "device", "state") != want {
			t.Fatalf("device state: %s", result.Body)
		}
	}
	first, lease := start()
	complete(first)
	state("running")
	input := we.env.request(t, http.MethodPost, "/v1/devices/"+id+"/input", admin.Token, map[string]any{"type": "tap", "x": 1, "y": 1}, nil)
	requireStatus(t, input, 202)
	response := we.mtlsRequest(t, client, http.MethodGet, base+"/commands", nil)
	var value struct {
		Commands []worker.Command `json:"commands"`
	}
	if err := json.Unmarshal(response.Body, &value); err != nil || len(value.Commands) != 1 {
		t.Fatalf("input command: %s", response.Body)
	}
	report := map[string]any{"device_id": id, "lease_id": lease, "reason": "phone_unavailable", "removed": true}
	requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/runtime-failures", report), 200)
	state("failed")
	complete(value.Commands[0])
	var commandState string
	if err := we.env.pool.QueryRow(context.Background(), `SELECT state FROM worker_commands WHERE id=$1`, value.Commands[0].ID).Scan(&commandState); err != nil || commandState != "expired" {
		t.Fatalf("late result was not fenced: %s %v", commandState, err)
	}
	second, secondLease := start()
	if secondLease == lease {
		t.Fatal("recovery reused released lease")
	}
	complete(second)
	requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/runtime-failures", report), 200)
	state("running")
	var active int
	if err := we.env.pool.QueryRow(context.Background(), `SELECT active_profiles FROM workers WHERE id=$1`, workerID).Scan(&active); err != nil || active != 1 {
		t.Fatalf("lease accounting %d %v", active, err)
	}
	var tenant uuid.UUID
	if err := we.env.pool.QueryRow(context.Background(), `SELECT tenant_id FROM profiles WHERE id=$1`, id).Scan(&tenant); err != nil {
		t.Fatal(err)
	}
	job, err := backup.NewService(we.env.pool, worker.NewService(we.env.pool), time.Minute).Create(context.Background(), tenant, uuid.MustParse(id))
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/runtime-failures", map[string]any{"device_id": id, "lease_id": secondLease, "reason": "gateway_heartbeat_lost", "removed": true}), 200)
	var jobState string
	if err := we.env.pool.QueryRow(context.Background(), `SELECT state FROM backups WHERE id=$1`, job.ID).Scan(&jobState); err != nil || jobState != "failed" {
		t.Fatalf("snapshot job was left running: %s %v", jobState, err)
	}
	state("failed")
	identity := map[string]any{"device": map[string]any{"build_type": "user", "build_tags": "release-keys"}, "locale": map[string]any{"region": "US", "timezone": "America/New_York"}, "location": map[string]any{"country_code": "US", "latitude": 40.7, "longitude": -74.0}, "network": map[string]any{"proxy": map[string]any{"country_code": "US"}}}
	device = we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": "retry", "identity": identity}, nil)
	requireStatus(t, device, 201)
	retryID := nestedID(t, device.Body, "device", "id")
	batch := we.env.request(t, http.MethodPost, "/v1/fleets/run", admin.Token, map[string]any{"rolling": true, "parallel": 1, "warm_pool": 0, "profiles": []string{retryID}, "workflow_yaml": "name: retry\nsteps:\n  - action: wait\n    duration_ms: 1\n"}, nil)
	requireStatus(t, batch, 202)
	runID := nestedID(t, batch.Body, "run_id")
	advance := func() {
		t.Helper()
		if err := we.api.AdvanceFleetScheduler(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(kind string) worker.Command {
		t.Helper()
		response := we.mtlsRequest(t, client, http.MethodGet, base+"/commands", nil)
		requireStatus(t, response, 200)
		var value struct {
			Commands []worker.Command `json:"commands"`
		}
		if err := json.Unmarshal(response.Body, &value); err != nil || len(value.Commands) != 1 || value.Commands[0].Type != kind {
			t.Fatalf("expected %s: %s", kind, response.Body)
		}
		return value.Commands[0]
	}
	advance()
	primaryBoot := claim("device.start")
	var payload map[string]any
	if err := json.Unmarshal(primaryBoot.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	primaryLease := payload["lease_id"].(string)
	complete(primaryBoot)
	advance()
	primaryWorkflow := claim("workflow.run")
	requireStatus(t, we.mtlsRequest(t, client, http.MethodGet, base+"/commands/"+primaryWorkflow.ID.String()+"/workflow", nil), 200)
	retryReport := map[string]any{"device_id": retryID, "lease_id": primaryLease, "reason": "gateway_heartbeat_lost", "removed": true, "attempt_number": 1, "expected_country": "US", "retry_available": true}
	requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/runtime-failures", retryReport), 200)
	requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/runtime-failures", retryReport), 200)
	oldStatus := we.mtlsRequest(t, client, http.MethodGet, base+"/commands/"+primaryWorkflow.ID.String()+"/workflow", nil)
	requireStatus(t, oldStatus, 200)
	if decodeBody(t, oldStatus.Body)["cancelled"] != true {
		t.Fatalf("old attempt still runnable: %s", oldStatus.Body)
	}
	advance()
	retryBoot := claim("device.start")
	if err := json.Unmarshal(retryBoot.Payload, &payload); err != nil || payload["attempt_number"] != float64(2) || payload["lease_id"] == primaryLease {
		t.Fatalf("invalid retry boot: %s", retryBoot.Payload)
	}
	complete(retryBoot)
	advance()
	finalWorkflow := claim("workflow.run")
	requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/commands/"+finalWorkflow.ID.String()+"/result", map[string]any{"state": "succeeded", "result": map[string]any{"state": "passed", "steps": []any{}}}), 200)
	advance()
	advance()
	complete(claim("device.stop"))
	advance()
	result := we.env.request(t, http.MethodGet, "/v1/tests/runs/"+runID+"/results", admin.Token, nil, nil)
	if decodeBody(t, result.Body)["state"] != "passed" {
		t.Fatalf("retry did not complete: %s", result.Body)
	}
	var attempts, reports int
	if err := we.env.pool.QueryRow(context.Background(), `SELECT (SELECT attempt_number FROM workflow_sessions WHERE run_id=$1),(SELECT count(*) FROM workflow_artifacts WHERE run_id=$1 AND session_id IS NOT NULL AND name='report.json')`, runID).Scan(&attempts, &reports); err != nil || attempts != 2 || reports != 2 {
		t.Fatalf("retry evidence %d %d %v", attempts, reports, err)
	}
}
