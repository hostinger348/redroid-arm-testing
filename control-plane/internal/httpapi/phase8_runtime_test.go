package httpapi_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/zelodroid/control-plane/internal/worker"
)

func TestPhase8RuntimeContract(t *testing.T) {
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "phase8-contract-admin", "admin")
	created := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", admin.Token, map[string]any{"name": "phase8-contract-worker", "capacity_profiles": 5}, nil)
	requireStatus(t, created, 201)
	key, csr := generateWorkerCSR(t)
	caps := map[string]any{"multi_profile_runtime": true, "runtime_capacity": 2}
	enrolled := we.mtlsRequest(t, we.client(), http.MethodPost, "/v1/workers/enroll", map[string]any{"enrollment_code": nestedID(t, created.Body, "enrollment_code"), "csr": string(csr), "capabilities": caps, "architecture": "arm64"})
	requireStatus(t, enrolled, 201)
	pair, err := tls.X509KeyPair([]byte(nestedID(t, enrolled.Body, "certificate")), key)
	if err != nil {
		t.Fatal(err)
	}
	client := we.client(pair)
	workerID := nestedID(t, enrolled.Body, "worker", "id")
	base := "/v1/workers/" + workerID
	requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/heartbeat", map[string]any{"capabilities": caps, "architecture": "arm64"}), 200)
	var ids []string
	for _, name := range []string{"first", "second", "third"} {
		created := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": name, "purpose": "app_testing", "capabilities": []string{"app_testing"}}, nil)
		requireStatus(t, created, 201)
		ids = append(ids, nestedID(t, created.Body, "device", "id"))
	}
	start := func(id string, status int) {
		resp := we.env.request(t, http.MethodPost, "/v1/devices/"+id+"/start", admin.Token, nil, nil)
		requireStatus(t, resp, status)
		if status == 200 && nestedID(t, resp.Body, "device", "state") != "starting" {
			t.Fatal("profile ready before worker boot")
		}
	}
	claim := func() []worker.Command {
		resp := we.mtlsRequest(t, client, http.MethodGet, base+"/commands", nil)
		requireStatus(t, resp, 200)
		var value struct {
			Commands []worker.Command `json:"commands"`
		}
		if err := json.Unmarshal(resp.Body, &value); err != nil {
			t.Fatal(err)
		}
		return value.Commands
	}
	complete := func(command worker.Command, state string, result map[string]any) {
		requireStatus(t, we.mtlsRequest(t, client, http.MethodPost, base+"/commands/"+command.ID.String()+"/result", map[string]any{"state": state, "result": result}), 200)
	}
	state := func(id, want string) {
		resp := we.env.request(t, http.MethodGet, "/v1/devices/"+id, admin.Token, nil, nil)
		requireStatus(t, resp, 200)
		if nestedID(t, resp.Body, "device", "state") != want {
			t.Fatalf("profile %s expected %s: %s", id, want, resp.Body)
		}
	}
	start(ids[0], 200)
	start(ids[1], 200)
	start(ids[2], 503)
	commands := claim()
	if len(commands) != 2 {
		t.Fatalf("expected two independent boot commands: %+v", commands)
	}
	if len(claim()) != 0 {
		t.Fatal("same target redispatched")
	}
	for _, command := range commands {
		complete(command, "succeeded", map[string]any{"ready": true})
	}
	state(ids[0], "running")
	state(ids[1], "running")
	queued := we.env.request(t, http.MethodPost, "/v1/fleets/run", admin.Token, map[string]any{"workflow_yaml": "name: parallel\nsteps:\n  - action: wait\n    duration_ms: 1\n", "selector": "capability=app_testing,status=ready", "parallel": 2}, nil)
	requireStatus(t, queued, 202)
	if len(decodeBody(t, queued.Body)["session_ids"].([]any)) != 2 {
		t.Fatal("selector did not choose two profiles on one worker")
	}
	commands = claim()
	if len(commands) != 2 {
		t.Fatalf("expected two concurrent workflows, got %d", len(commands))
	}
	input := we.env.request(t, http.MethodPost, "/v1/devices/"+ids[0]+"/input", admin.Token, map[string]any{"type": "tap", "x": 1, "y": 1}, nil)
	requireStatus(t, input, 202)
	if len(claim()) != 0 {
		t.Fatal("input overlapped same-profile workflow")
	}
	for _, command := range commands {
		complete(command, "succeeded", map[string]any{"state": "passed", "steps": []map[string]any{{"index": 1, "action": "wait", "status": "passed", "duration_ms": 1}}})
	}
	commands = claim()
	if len(commands) != 1 || commands[0].Type != "input.tap" {
		t.Fatalf("expected waiting input: %+v", commands)
	}
	var payload map[string]any
	_ = json.Unmarshal(commands[0].Payload, &payload)
	if payload["device_id"] != ids[0] {
		t.Fatalf("input target is missing: %v", payload)
	}
	complete(commands[0], "succeeded", map[string]any{"tap": true})
	stop := we.env.request(t, http.MethodPost, "/v1/devices/"+ids[0]+"/stop", admin.Token, nil, nil)
	requireStatus(t, stop, 200)
	state(ids[0], "stopping")
	start(ids[2], 503)
	commands = claim()
	if len(commands) != 1 || commands[0].Type != "device.stop" {
		t.Fatalf("missing stop: %+v", commands)
	}
	complete(commands[0], "failed", nil)
	state(ids[0], "failed")
	start(ids[2], 503)
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+ids[0]+"/stop", admin.Token, nil, nil), 200)
	commands = claim()
	if len(commands) != 1 {
		t.Fatalf("missing stop retry: %+v", commands)
	}
	complete(commands[0], "succeeded", map[string]any{"stopped": true})
	state(ids[0], "stopped")
	start(ids[2], 200)
	var active int
	if err := we.env.pool.QueryRow(context.Background(), "SELECT active_profiles FROM workers WHERE id=$1", workerID).Scan(&active); err != nil || active != 2 {
		t.Fatalf("worker capacity %d, error %v", active, err)
	}
}
