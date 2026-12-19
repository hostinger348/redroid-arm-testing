package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// scriptHarness stubs the host commands and the control-plane side channel so
// the script executor can run a real interpreter without a device.
func scriptHarness(t *testing.T, cancellation ...func() bool) (*Agent, *[]string, *[]string) {
	t.Helper()
	previous := runCommand
	t.Cleanup(func() { runCommand = previous })
	var calls []string
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		call := name + " " + strings.Join(args, " ")
		calls = append(calls, call)
		if name == "docker" {
			return []byte("127.0.0.1:5555\n"), nil
		}
		if strings.Contains(call, "screencap") {
			return []byte("png-fixture"), nil
		}
		if strings.Contains(call, "logcat") {
			return []byte("logcat fixture\n"), nil
		}
		return []byte(""), nil
	}
	var uploaded []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/workflow") {
			w.Header().Set("Content-Type", "application/json")
			cancelled := len(cancellation) > 0 && cancellation[0]()
			_ = json.NewEncoder(w).Encode(map[string]bool{"cancelled": cancelled})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/artifacts") {
			uploaded = append(uploaded, r.Header.Get("X-Artifact-Name"))
			w.WriteHeader(http.StatusCreated)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	a := New(Config{ControlPlaneURL: server.URL})
	RegisterRuntime(a, RuntimeConfig{})
	a.http = server.Client()
	a.workerID = "worker-fixture"
	t.Cleanup(func() {
		if len(uploaded) == 0 {
			t.Log("no artifacts uploaded")
		}
	})
	return a, &calls, &uploaded
}

func TestScriptExecutorCancelsRunningScript(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node interpreter required")
	}
	var polls atomic.Int32
	a, _, _ := scriptHarness(t, func() bool { return polls.Add(1) > 1 })
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	payload, _ := json.Marshal(map[string]any{"device_id": "d1439398-d3f3-426f-a4e9-43c65994d43c", "evidence_mode": "logs-only", "script": map[string]string{"name": "cancel.js", "language": "javascript", "source": `setInterval(() => {}, 1000);`}})
	result, err := a.executors.Execute(ctx, Command{Type: "script.run", Payload: payload})
	if err != nil || result["state"] != "cancelled" || ctx.Err() != nil {
		t.Fatalf("running script cancellation: %v, %v, context: %v", result, err, ctx.Err())
	}
}

func TestScriptExecutorFailsOnOversizedOutputLine(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node interpreter required")
	}
	a, _, _ := scriptHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	payload, _ := json.Marshal(map[string]any{"device_id": "d1439398-d3f3-426f-a4e9-43c65994d43c", "evidence_mode": "logs-only", "script": map[string]string{"name": "oversized.js", "language": "javascript", "source": `console.log('x'.repeat(2 * 1024 * 1024));`}})
	result, err := a.executors.Execute(ctx, Command{Type: "script.run", Payload: payload})
	if err != nil || result["state"] != "failed" || ctx.Err() != nil {
		t.Fatalf("oversized output: %v, %v, context: %v", result, err, ctx.Err())
	}
	steps := result["steps"].([]stepResult)
	if len(steps) == 0 || steps[0].Action != "stdout" {
		t.Fatalf("missing output failure: %+v", steps)
	}
}

func TestScriptExecutorPassed(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node interpreter required")
	}
	a, _, _ := scriptHarness(t)
	source := `console.log(JSON.stringify({step:"boot",status:"passed"}));
console.log("plain progress line");
console.log(JSON.stringify({step:"check",status:"passed",message:"ok"}));`
	payload, _ := json.Marshal(map[string]any{"device_id": "d1439398-d3f3-426f-a4e9-43c65994d43c", "evidence_mode": "logs-only", "script": map[string]string{"name": "pass.js", "language": "javascript", "source": source}})
	result, err := a.executors.Execute(context.Background(), Command{Type: "script.run", Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	if result["state"] != "passed" {
		t.Fatalf("state: %v", result["state"])
	}
	steps := result["steps"].([]stepResult)
	if len(steps) != 2 || steps[0].Action != "boot" || steps[1].Action != "check" {
		t.Fatalf("steps: %+v", steps)
	}
}

func TestScriptExecutorStructuredStdoutArtifact(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node interpreter required")
	}
	a, _, uploaded := scriptHarness(t)
	source := `console.log(JSON.stringify({step:"check",status:"passed"}));`
	payload, _ := json.Marshal(map[string]any{"device_id": "d1439398-d3f3-426f-a4e9-43c65994d43c", "evidence_mode": "logs-only", "script": map[string]string{"name": "structured.js", "language": "javascript", "source": source}})
	result, err := a.executors.Execute(context.Background(), Command{Type: "script.run", Payload: payload})
	if err != nil || result["state"] != "passed" {
		t.Fatalf("script run: %v, %v", result, err)
	}
	for _, name := range *uploaded {
		if name == "script-stdout.log" {
			return
		}
	}
	t.Fatal("structured-only stdout was not saved as a log artifact")
}

func TestScriptExecutorFailureAndExitCode(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node interpreter required")
	}
	a, _, _ := scriptHarness(t)
	source := `console.log(JSON.stringify({step:"login",status:"failed",message:"wrong password"}));
process.exitCode = 3;`
	payload, _ := json.Marshal(map[string]any{"device_id": "d1439398-d3f3-426f-a4e9-43c65994d43c", "evidence_mode": "failure-capture", "script": map[string]string{"name": "fail.js", "language": "javascript", "source": source}})
	result, err := a.executors.Execute(context.Background(), Command{Type: "script.run", Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	if result["state"] != "failed" {
		t.Fatalf("state: %v", result["state"])
	}
	steps := result["steps"].([]stepResult)
	if len(steps) != 2 || steps[0].Status != "failed" || steps[1].Action != "exit" || !strings.Contains(steps[1].Error, "code 3") {
		t.Fatalf("steps: %+v", steps)
	}
}

func TestScriptExecutorRejectsUnknownLanguage(t *testing.T) {
	a, _, _ := scriptHarness(t)
	payload, _ := json.Marshal(map[string]any{"device_id": "d1439398-d3f3-426f-a4e9-43c65994d43c", "script": map[string]string{"name": "x.rb", "language": "ruby", "source": "puts 1"}})
	if _, err := a.executors.Execute(context.Background(), Command{Type: "script.run", Payload: payload}); err == nil {
		t.Fatal("unknown language accepted")
	}
}
