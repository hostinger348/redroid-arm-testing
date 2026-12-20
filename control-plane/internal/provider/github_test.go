package provider

import (
	"context"
	"encoding/json"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGitHubAdapterCorrelatesDispatchAndRun(t *testing.T) {
	session := uuid.New()
	connection := Connection{Repository: "owner/repo", Workflow: "zelodroid-provider.yml", Ref: "main", Enabled: true}
	var dispatches, cancels int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("X-GitHub-Api-Version") != "2026-03-10" {
			t.Errorf("missing provider headers")
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/repos/owner/repo/actions/workflows/zelodroid-provider.yml/dispatches":
			dispatches++
			var data struct {
				Ref    string            `json:"ref"`
				Inputs map[string]string `json:"inputs"`
			}
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil || data.Ref != "main" || data.Inputs["session_id"] != session.String() {
				t.Errorf("dispatch payload mismatch: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]int{"workflow_run_id": 777})
		case "/repos/owner/repo/actions/workflows/zelodroid-provider.yml/runs":
			_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": []Run{{ID: 777, Title: "ZeloDroid session " + session.String(), Event: "workflow_dispatch"}}})
		case "/repos/owner/repo/actions/runs/777":
			_ = json.NewEncoder(w).Encode(Run{ID: 777, Title: "ZeloDroid session " + session.String(), Status: "in_progress", Event: "workflow_dispatch", Attempt: 1})
		case "/repos/owner/repo/actions/runs/777/cancel":
			cancels++
			w.WriteHeader(202)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	client := NewGitHub("fixture-token")
	client.baseURL = server.URL
	ctx := context.Background()
	id, err := client.Dispatch(ctx, connection, session)
	if err != nil || id != 777 {
		t.Fatalf("dispatch %d %v", id, err)
	}
	id, err = client.Find(ctx, connection, session)
	if err != nil || id != 777 {
		t.Fatalf("find %d %v", id, err)
	}
	run, err := client.Status(ctx, connection, id)
	if err != nil || run.Status != "in_progress" {
		t.Fatalf("status %+v %v", run, err)
	}
	if err = client.Cancel(ctx, connection, id); err != nil || cancels != 1 || dispatches != 1 {
		t.Fatalf("cancel %v count %d dispatches %d", err, cancels, dispatches)
	}
}
