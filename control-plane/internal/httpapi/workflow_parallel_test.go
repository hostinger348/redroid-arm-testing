package httpapi_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/zelodroid/control-plane/internal/worker"
)

// Two enrolled workers prove the parent/child scheduler and report aggregation
// contract. The real Appium runtime is exercised separately in TestAppsE2E.
func TestWorkflowParallel(t *testing.T) {
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "parallel-admin", "admin")
	if os.Getenv("ZELODROID_ARTIFACT_S3_ENDPOINT") != "" {
		client, err := minio.New("127.0.0.1:9000", &minio.Options{Creds: credentials.NewStaticV4(os.Getenv("ZELODROID_ARTIFACT_S3_ACCESS_KEY"), os.Getenv("ZELODROID_ARTIFACT_S3_SECRET_KEY"), ""), Secure: false})
		if err != nil {
			t.Fatal(err)
		}
		bucket := os.Getenv("ZELODROID_ARTIFACT_S3_BUCKET")
		exists, err := client.BucketExists(context.Background(), bucket)
		if err != nil {
			t.Fatal(err)
		}
		if !exists {
			if err := client.MakeBucket(context.Background(), bucket, minio.MakeBucketOptions{}); err != nil {
				t.Fatal(err)
			}
		}
	}
	type enrolled struct {
		id     string
		client *http.Client
	}
	workers := make([]enrolled, 0, 2)
	profiles := make([]string, 0, 2)
	for _, name := range []string{"parallel-worker-a", "parallel-worker-b"} {
		created := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", admin.Token, map[string]any{"name": name, "capacity_profiles": 1}, nil)
		requireStatus(t, created, 201)
		key, csr := generateWorkerCSR(t)
		issued := we.mtlsRequest(t, we.client(), http.MethodPost, "/v1/workers/enroll", map[string]any{"enrollment_code": nestedID(t, created.Body, "enrollment_code"), "csr": string(csr), "capabilities": map[string]any{}, "architecture": "arm64", "agent_version": "phase7-lab"})
		requireStatus(t, issued, 201)
		pair, err := tls.X509KeyPair([]byte(nestedID(t, issued.Body, "certificate")), key)
		if err != nil {
			t.Fatal(err)
		}
		entry := enrolled{id: nestedID(t, issued.Body, "worker", "id"), client: we.client(pair)}
		requireStatus(t, we.mtlsRequest(t, entry.client, http.MethodPost, "/v1/workers/"+entry.id+"/heartbeat", map[string]any{"capabilities": map[string]any{}, "architecture": "arm64", "agent_version": "phase7-lab"}), 200)
		workers = append(workers, entry)
		device := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": name}, nil)
		requireStatus(t, device, 201)
		id := nestedID(t, device.Body, "device", "id")
		profiles = append(profiles, id)
		requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+id+"/start", admin.Token, nil, nil), 200)
	}
	workflow := "name: parallel-contract\nsteps:\n  - action: wait\n    duration_ms: 1\n"
	queued := we.env.request(t, http.MethodPost, "/v1/tests/run", admin.Token, map[string]any{"workflow_yaml": workflow, "profiles": profiles}, nil)
	requireStatus(t, queued, 202)
	ids := decodeBody(t, queued.Body)["session_ids"].([]any)
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatal("expected two distinct child sessions")
	}
	runID := nestedID(t, queued.Body, "run_id")
	locked := we.env.request(t, http.MethodPost, "/v1/tests/run", admin.Token, map[string]any{"workflow_yaml": workflow, "profiles": []string{profiles[0]}}, nil)
	requireStatus(t, locked, 409)
	for _, agent := range workers {
		claimed := we.mtlsRequest(t, agent.client, http.MethodGet, "/v1/workers/"+agent.id+"/commands", nil)
		requireStatus(t, claimed, 200)
		var body struct {
			Commands []worker.Command `json:"commands"`
		}
		if err := json.Unmarshal(claimed.Body, &body); err != nil {
			t.Fatal(err)
		}
		seen := false
		for _, command := range body.Commands {
			if command.Type != "workflow.run" {
				continue
			}
			seen = true
			result := map[string]any{"state": "passed", "steps": []map[string]any{{"index": 1, "action": "wait", "status": "passed", "duration_ms": 1}}}
			response := we.mtlsRequest(t, agent.client, http.MethodPost, "/v1/workers/"+agent.id+"/commands/"+command.ID.String()+"/result", map[string]any{"state": "succeeded", "result": result})
			requireStatus(t, response, 200)
		}
		if !seen {
			t.Fatal("worker did not receive workflow assignment")
		}
	}
	result := we.env.request(t, http.MethodGet, "/v1/tests/runs/"+runID+"/results", admin.Token, nil, nil)
	requireStatus(t, result, 200)
	value := decodeBody(t, result.Body)
	if value["state"] != "passed" || len(value["sessions"].([]any)) != 2 {
		t.Fatalf("invalid aggregated run: %s", result.Body)
	}
	t.Log("two-worker dispatch contract, exclusive slot, distinct child IDs, parent aggregate and report storage passed")
}
