package httpapi_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zelodroid/control-plane/internal/worker"
)

func TestPhase8SLOAndP0Contracts(t *testing.T) {
	we := setupWorkerEnvironment(t)
	ctx := context.Background()
	admin := we.env.seedIdentity(t, "operations-admin", "admin")
	t.Setenv("ZELODROID_OPERATIONS_TOKEN", "lab-operations-token")
	operator := func(method, path string, body any) httpResult {
		t.Helper()
		data, _ := json.Marshal(body)
		req, err := http.NewRequest(method, we.env.server.URL+path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer lab-operations-token")
		req.Header.Set("Content-Type", "application/json")
		resp, err := we.env.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		result, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return httpResult{Status: resp.StatusCode, Body: result}
	}
	requireStatus(t, operator("POST", "/v1/operations/deployments", map[string]any{"revision": "lab-fixture", "completed_at": time.Now().Add(-10 * time.Minute), "action": "deploy"}), 201)
	if _, err := we.env.pool.Exec(ctx, `INSERT INTO telemetry_http_minute(minute,method,route,status,bucket_ms,samples,duration_ms) VALUES(date_trunc('minute',now()),'GET','/fixture-slo',200,100,98,9800),(date_trunc('minute',now()),'GET','/fixture-slo',500,1000,2,2000)`); err != nil {
		t.Fatal(err)
	}
	if err := we.api.ComputeSLO(ctx); err != nil {
		t.Fatal(err)
	}
	var value float64
	var state string
	if err := we.env.pool.QueryRow(ctx, `SELECT value,status FROM operations_slo WHERE indicator='api_latency_p99' AND dimension='GET /fixture-slo'`).Scan(&value, &state); err != nil || value != 1000 || state != "breached" {
		t.Fatalf("API p99 %g %s %v", value, state, err)
	}
	gate := operator("GET", "/v1/operations/deployment-gate", nil)
	requireStatus(t, gate, 200)
	if decodeBody(t, gate.Body)["deployment_frozen"] != true {
		t.Fatal("error-budget freeze missing")
	}
	if err := we.api.ComputeSLO(ctx); err != nil {
		t.Fatal(err)
	}
	var alerts int
	if err := we.env.pool.QueryRow(ctx, `SELECT count(*) FROM operations_notifications WHERE payload->>'type'='slo_breached' AND payload->'slo'->>'dimension'='GET /fixture-slo'`).Scan(&alerts); err != nil || alerts != 1 {
		t.Fatalf("duplicate/missing alert %d %v", alerts, err)
	}
	delivered := make(chan struct{}, 10)
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Idempotency-Key") == "" {
			w.WriteHeader(400)
			return
		}
		delivered <- struct{}{}
		w.WriteHeader(200)
	}))
	defer webhook.Close()
	t.Setenv("ZELODROID_OPERATIONS_WEBHOOK_URL", webhook.URL)
	maintain, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { we.api.MaintainSLO(maintain); close(done) }()
	select {
	case <-delivered:
	case <-time.After(10 * time.Second):
		cancel()
		<-done
		t.Fatal("SLO alert not delivered to local webhook")
	}
	cancel()
	<-done
	// The synthetic fixture is now healthy again before exercising P0 freeze.
	if _, err := we.env.pool.Exec(ctx, `DELETE FROM telemetry_http_minute WHERE route='/fixture-slo' AND status=500`); err != nil {
		t.Fatal(err)
	}
	if err := we.api.ComputeSLO(ctx); err != nil {
		t.Fatal(err)
	}
	enrollment := we.env.request(t, "POST", "/v1/workers/enrollments", admin.Token, map[string]any{"name": "p0-worker", "capacity_profiles": 2}, nil)
	requireStatus(t, enrollment, 201)
	key, csr := generateWorkerCSR(t)
	caps := map[string]any{"multi_profile_runtime": true, "runtime_capacity": 2, "scheduler_capacity": 2}
	enrolled := we.mtlsRequest(t, we.client(), "POST", "/v1/workers/enroll", map[string]any{"enrollment_code": nestedID(t, enrollment.Body, "enrollment_code"), "csr": string(csr), "capabilities": caps, "architecture": "arm64"})
	requireStatus(t, enrolled, 201)
	pair, err := tls.X509KeyPair([]byte(nestedID(t, enrolled.Body, "certificate")), key)
	if err != nil {
		t.Fatal(err)
	}
	client := we.client(pair)
	base := "/v1/workers/" + nestedID(t, enrolled.Body, "worker", "id")
	requireStatus(t, we.mtlsRequest(t, client, "POST", base+"/heartbeat", map[string]any{"capabilities": caps, "architecture": "arm64"}), 200)
	device := we.env.request(t, "POST", "/v1/devices", admin.Token, map[string]any{"name": "P0 fixture", "purpose": "app_testing", "capabilities": []string{"app_testing"}}, nil)
	requireStatus(t, device, 201)
	id := nestedID(t, device.Body, "device", "id")
	requireStatus(t, we.env.request(t, "POST", "/v1/devices/"+id+"/start", admin.Token, nil, nil), 200)
	claim := func(kind string) worker.Command {
		t.Helper()
		result := we.mtlsRequest(t, client, "GET", base+"/commands", nil)
		requireStatus(t, result, 200)
		var list struct {
			Commands []worker.Command `json:"commands"`
		}
		if err := json.Unmarshal(result.Body, &list); err != nil || len(list.Commands) != 1 || list.Commands[0].Type != kind {
			t.Fatalf("wanted %s: %s", kind, result.Body)
		}
		return list.Commands[0]
	}
	boot := claim("device.start")
	var payload map[string]any
	_ = json.Unmarshal(boot.Payload, &payload)
	leaseID := payload["lease_id"].(string)
	requireStatus(t, we.mtlsRequest(t, client, "POST", base+"/commands/"+boot.ID.String()+"/result", map[string]any{"state": "succeeded", "result": map[string]any{"ready": true}}), 200)
	check := map[string]any{"device_id": id, "lease_id": leaseID, "egress_ip": "192.0.2.99"}
	requireStatus(t, we.mtlsRequest(t, client, "POST", base+"/egress-check", check), 200)
	run := we.env.request(t, "POST", "/v1/tests/run", admin.Token, map[string]any{"profiles": []string{id}, "workflow_yaml": "name: p0\nsteps:\n  - action: wait\n    duration_ms: 1\n"}, nil)
	requireStatus(t, run, 202)
	workflow := claim("workflow.run")
	requireStatus(t, we.mtlsRequest(t, client, "GET", base+"/commands/"+workflow.ID.String()+"/workflow", nil), 200)
	report := map[string]any{"device_id": id, "lease_id": leaseID, "reason": "identity_leak", "removed": true, "egress_ip": "192.0.2.99", "retry_available": true, "attempt_number": 1}
	requireStatus(t, we.mtlsRequest(t, client, "POST", base+"/runtime-failures", report), 200)
	requireStatus(t, we.mtlsRequest(t, client, "POST", base+"/runtime-failures", report), 200)
	var incidentID, decision, reason string
	var attempt int
	if err := we.env.pool.QueryRow(ctx, `SELECT id::text,rollback_decision FROM operations_incidents WHERE profile_id=$1`, id).Scan(&incidentID, &decision); err != nil || decision != "rollback" {
		t.Fatalf("incident %s %v", decision, err)
	}
	if err := we.env.pool.QueryRow(ctx, `SELECT result->>'failure_reason',attempt_number FROM workflow_sessions WHERE run_id=$1`, nestedID(t, run.Body, "run_id")).Scan(&reason, &attempt); err != nil || reason != "failed_identity_leak" || attempt != 1 {
		t.Fatalf("P0 session %s %d %v", reason, attempt, err)
	}
	if err := we.env.pool.QueryRow(ctx, `SELECT count(*) FROM operations_quarantine WHERE egress_ip='192.0.2.99' AND expires_at>now()+interval '23 hours'`).Scan(&alerts); err != nil || alerts != 1 {
		t.Fatalf("quarantine %d %v", alerts, err)
	}
	requireStatus(t, operator("POST", "/v1/operations/deployments", map[string]any{"revision": "blocked-fixture", "completed_at": time.Now(), "action": "deploy"}), 409)
	status := we.env.request(t, "GET", "/v1/operations/status", admin.Token, nil, nil)
	requireStatus(t, status, 200)
	other := we.env.seedIdentity(t, "other-operations-admin", "admin")
	otherStatus := we.env.request(t, "GET", "/v1/operations/status", other.Token, nil, nil)
	requireStatus(t, otherStatus, 200)
	if len(decodeBody(t, otherStatus.Body)["incidents"].([]any)) != 0 {
		t.Fatal("cross-tenant incident disclosure")
	}
	requireStatus(t, operator("POST", "/v1/operations/incidents/"+incidentID+"/regression", map[string]any{"sessions": 1000, "leaks": 0, "evidence_reference": "synthetic contract fixture"}), 409)
	requireStatus(t, we.env.request(t, "POST", "/v1/operations/incidents/"+incidentID+"/triage", admin.Token, map[string]any{"postmortem": "fixture root cause", "prevention": "fixture regression", "tenant_notified": true}, nil), 200)
	requireStatus(t, operator("POST", "/v1/operations/incidents/"+incidentID+"/regression", map[string]any{"sessions": 999, "leaks": 0, "evidence_reference": "synthetic contract fixture"}), 400)
	requireStatus(t, operator("POST", "/v1/operations/incidents/"+incidentID+"/regression", map[string]any{"sessions": 1000, "leaks": 0, "evidence_reference": "synthetic contract fixture"}), 409)
	requireStatus(t, operator("POST", "/v1/operations/deployments", map[string]any{"revision": "rollback-fixture", "completed_at": time.Now().Add(-time.Hour), "action": "rollback", "incident_id": incidentID}), 409)
	requireStatus(t, operator("POST", "/v1/operations/deployments", map[string]any{"revision": "rollback-fixture", "completed_at": time.Now(), "action": "rollback", "incident_id": incidentID}), 201)
	requireStatus(t, operator("POST", "/v1/operations/incidents/"+incidentID+"/regression", map[string]any{"sessions": 1000, "leaks": 0, "evidence_reference": "synthetic contract fixture only; no actual load claim"}), 200)
}
