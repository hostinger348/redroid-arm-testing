package httpapi_test

import (
	"bytes"
	"context"
	"fmt"
	"github.com/zelodroid/control-plane/internal/telemetry"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPhase8RollingQueueContract(t *testing.T) {
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "rolling-queue-admin", "admin")
	var ids []string
	for i := 0; i < 3; i++ {
		created := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": fmt.Sprintf("queued-%d", i)}, nil)
		requireStatus(t, created, 201)
		ids = append(ids, nestedID(t, created.Body, "device", "id"))
	}
	queued := we.env.request(t, http.MethodPost, "/v1/fleets/run", admin.Token, map[string]any{"rolling": true, "parallel": 1, "warm_pool": 1, "profiles": ids, "workflow_yaml": "name: queued\nsteps:\n  - action: wait\n    duration_ms: 1\n"}, nil)
	requireStatus(t, queued, 202)
	runID := nestedID(t, queued.Body, "run_id")
	if err := we.api.AdvanceFleetScheduler(context.Background()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := we.env.pool.QueryRow(context.Background(), `SELECT count(*) FROM workflow_sessions WHERE run_id=$1 AND rolling_state='waiting'`, runID).Scan(&count); err != nil || count != 3 {
		t.Fatalf("queue did not persist while no worker: %d %v", count, err)
	}
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+ids[0]+"/start", admin.Token, nil, nil), 409)
	requireStatus(t, we.env.request(t, http.MethodDelete, "/v1/tests/runs/"+runID, admin.Token, nil, nil), 202)
	if err := we.api.AdvanceFleetScheduler(context.Background()); err != nil {
		t.Fatal(err)
	}
	status := we.env.request(t, http.MethodGet, "/v1/tests/runs/"+runID+"/results", admin.Token, nil, nil)
	requireStatus(t, status, 200)
	if decodeBody(t, status.Body)["state"] != "cancelled" {
		t.Fatalf("cancelled queue did not reach terminal state: %s", status.Body)
	}
	var reports, junit int
	if err := we.env.pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM workflow_sessions WHERE run_id=$1 AND result->>'exit_code'='2'),(SELECT count(*) FROM workflow_artifacts WHERE run_id=$1 AND session_id IS NOT NULL AND name='junit.xml')`, runID).Scan(&reports, &junit); err != nil || reports != 3 || junit != 3 {
		t.Fatalf("cancelled child reports or JUnit missing: %d %d %v", reports, junit, err)
	}
}

func TestPhase8RollingFleetE2E(t *testing.T) {
	binary, root := os.Getenv("ZELODROID_E2E_WORKER_BINARY"), os.Getenv("ZELODROID_E2E_BINDER_ROOT")
	gatewayImage := os.Getenv("ZELODROID_E2E_GATEWAY_IMAGE")
	apk := os.Getenv("ZELODROID_E2E_APK")
	if binary == "" || root == "" || apk == "" || gatewayImage == "" {
		t.Skip("real worker, binderfs slots and signed APK required")
	}
	var traceMu sync.Mutex
	traceStages := map[string]map[string]bool{}
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		var request collectortrace.ExportTraceServiceRequest
		if err != nil || proto.Unmarshal(data, &request) != nil {
			http.Error(w, "invalid trace", 400)
			return
		}
		traceMu.Lock()
		for _, resource := range request.ResourceSpans {
			for _, scope := range resource.ScopeSpans {
				for _, span := range scope.Spans {
					key := fmt.Sprintf("%x", span.TraceId)
					if traceStages[key] == nil {
						traceStages[key] = map[string]bool{}
					}
					traceStages[key][span.Name] = true
				}
			}
		}
		traceMu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(collector.Close)
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", collector.URL+"/v1/traces")
	shutdownTrace, err := telemetry.Configure(context.Background(), "zelodroid-lab-api")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = shutdownTrace(context.Background()) })
	we := setupWorkerEnvironment(t)
	admin := we.env.seedIdentity(t, "rolling-admin", "admin")
	created := we.env.request(t, http.MethodPost, "/v1/workers/enrollments", admin.Token, map[string]any{"name": "rolling-worker", "capacity_profiles": 5}, nil)
	requireStatus(t, created, 201)
	stateDir := t.TempDir()
	configDir := t.TempDir()
	proxyIP, proxyPort, _ := networkFixture(t, "192.0.2.53")
	caPath := filepath.Join(stateDir, "ca.pem")
	if err := os.WriteFile(caPath, we.ca.CertificatePEM(), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binary, "--control-plane", we.mtls.URL, "--enroll-code", nestedID(t, created.Body, "enrollment_code"), "--ca-cert", caPath, "--state-dir", stateDir, "--heartbeat-interval", "1s", "--runtime-slots", "5", "--binder-root", root, "--slot-disk-gib", "1", "--gateway-image", gatewayImage, "--gateway-config-dir", configDir)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var workerErr error
	go func() { workerErr = cmd.Wait(); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for deadline := time.Now().Add(45 * time.Second); ; {
		select {
		case <-done:
			t.Fatalf("worker exited: %v", workerErr)
		default:
		}
		var capacity int
		err := we.env.pool.QueryRow(ctx, `SELECT COALESCE((capabilities->>'scheduler_capacity')::int,0) FROM workers WHERE name='rolling-worker' AND status='online'`).Scan(&capacity)
		if err == nil && capacity >= 2 {
			t.Logf("worker resource-aware scheduler capacity: %d", capacity)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker did not publish at least two resource slots: %v, capacity %d", err, capacity)
		}
		time.Sleep(time.Second)
	}
	var ids []string
	for i := 0; i < 3; i++ {
		device := we.env.request(t, http.MethodPost, "/v1/devices", admin.Token, map[string]any{"name": fmt.Sprintf("rolling-profile-%d", i)}, nil)
		requireStatus(t, device, 201)
		id := nestedID(t, device.Body, "device", "id")
		writeGatewayFixture(t, configDir, id, proxyIP, proxyPort)
		ids = append(ids, id)
		t.Cleanup(func() {
			_ = exec.Command("docker", "rm", "-f", "zelodroid-"+id+"-gateway", "zelodroid-"+id).Run()
			_ = exec.Command("docker", "volume", "rm", "zelodroid-"+id+"-data").Run()
		})
	}
	data, err := os.ReadFile(apk)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, we.env.server.URL+"/v1/apps/custom", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+admin.Token)
	req.Header.Set("X-ZeloDroid-Activation", admin.Certificate)
	req.Header.Set("Content-Type", "application/vnd.android.package-archive")
	resp, err := we.env.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	requireStatus(t, httpResult{Status: resp.StatusCode, Body: body}, 201)
	appID := nestedID(t, body, "app", "id")
	source := `import json, os, subprocess, time
assert subprocess.check_output(['adb','-s',os.environ['ZELODROID_ADB_SERIAL'],'shell','getprop','sys.boot_completed'],text=True).strip() == '1'
assert subprocess.check_output(['adb','-s',os.environ['ZELODROID_ADB_SERIAL'],'shell','pm','path','com.zelodroid.phase7fixture'],text=True).strip().startswith('package:')
time.sleep(20)
print(json.dumps({'step':'rolling-boot','status':'passed'}))`
	queued := we.env.request(t, http.MethodPost, "/v1/fleets/run", admin.Token, map[string]any{"rolling": true, "parallel": 1, "warm_pool": 1, "profiles": ids, "app_id": appID, "script_name": "rolling.py", "script_language": "python", "script_source": source}, nil)
	requireStatus(t, queued, 202)
	runID := nestedID(t, queued.Body, "run_id")
	requireStatus(t, we.env.request(t, http.MethodPost, "/v1/devices/"+ids[0]+"/start", admin.Token, nil, nil), 409)
	peakActive, peakWarm := 0, 0
	observedMetrics := false
	healthDue := false
	for deadline := time.Now().Add(5 * time.Minute); ; {
		if err := we.api.AdvanceFleetScheduler(ctx); err != nil {
			t.Fatal(err)
		}
		var active, warm int
		if err := we.env.pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE rolling_state IN ('installing','executing')),count(*) FILTER(WHERE rolling_state='warm') FROM workflow_sessions WHERE run_id=$1`, runID).Scan(&active, &warm); err != nil {
			t.Fatal(err)
		}
		peakActive = max(peakActive, active)
		if active > 0 {
			peakWarm = max(peakWarm, warm)
			if !observedMetrics {
				var samples int
				if err := we.env.pool.QueryRow(ctx, `SELECT count(*) FROM telemetry_devices WHERE cpu_seconds>0 AND memory_bytes>0 AND rx_bytes+tx_bytes>0 AND gateway_up AND gateway_latency_ms IS NOT NULL`).Scan(&samples); err != nil {
					t.Fatal(err)
				}
				if samples > 0 {
					response, err := we.env.client.Get(we.env.server.URL + "/v1/health/metrics")
					if err != nil {
						t.Fatal(err)
					}
					body, err := io.ReadAll(response.Body)
					response.Body.Close()
					if err != nil || response.StatusCode != 200 {
						t.Fatalf("metrics: status=%d %s %v", response.StatusCode, body, err)
					}
					for _, name := range []string{"device_cpu_seconds_total{id=", "device_memory_bytes{id=", "device_network_bytes_total{id=", "gateway_upstream_latency_ms_count{id=", "orchestrator_requests_total{", "scheduler_queue_depth", "worker_devices_active{", "boot_duration_seconds_bucket{"} {
						if !strings.Contains(string(body), name) {
							t.Fatalf("missing metric %s", name)
						}
					}
					observedMetrics = true
				}
			}
		}
		if active > 1 {
			t.Fatal("rolling scheduler exceeded parallel limit")
		}
		if active > 0 && warm > 0 && !healthDue {
			if _, err := we.env.pool.Exec(ctx, `UPDATE workflow_sessions SET warm_checked_at=now()-interval '61 seconds' WHERE run_id=$1 AND rolling_state='warm'`, runID); err != nil {
				t.Fatal(err)
			}
			healthDue = true
		}
		status := we.env.request(t, http.MethodGet, "/v1/tests/runs/"+runID+"/results", admin.Token, nil, nil)
		requireStatus(t, status, 200)
		value := decodeBody(t, status.Body)
		if value["state"] == "passed" {
			break
		}
		if value["state"] == "failed" || value["state"] == "cancelled" || time.Now().After(deadline) {
			t.Fatalf("rolling batch did not complete: %s", status.Body)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if peakActive != 1 || peakWarm < 1 {
		t.Fatalf("did not observe warm device behind active batch: active %d warm %d", peakActive, peakWarm)
	}
	var active, stopped, finished, healthChecks int
	if err := we.env.pool.QueryRow(ctx, `SELECT (SELECT active_profiles FROM workers WHERE name='rolling-worker'),(SELECT count(*) FROM profiles WHERE id IN (SELECT profile_id FROM workflow_sessions WHERE run_id=$1) AND state='stopped'),(SELECT count(*) FROM workflow_sessions WHERE run_id=$1 AND state='passed' AND rolling_state='done')`, runID).Scan(&active, &stopped, &finished); err != nil {
		t.Fatal(err)
	}
	if active != 0 || stopped != 3 || finished != 3 {
		t.Fatalf("incomplete cleanup active=%d stopped=%d passed=%d", active, stopped, finished)
	}
	if err := we.env.pool.QueryRow(ctx, `SELECT count(*) FROM worker_commands WHERE type='device.health' AND state='succeeded'`).Scan(&healthChecks); err != nil || healthChecks < 1 {
		t.Fatalf("warm health check not observed: %d %v", healthChecks, err)
	}
	t.Logf("rolling fleet 3/3 sessions passed, peak executing=%d, warm alongside active=%d, zero active leases", peakActive, peakWarm)
	if !observedMetrics {
		t.Fatal("no live measured device telemetry during execution")
	}
	for deadline := time.Now().Add(15 * time.Second); ; {
		traceMu.Lock()
		complete := false
		for _, stages := range traceStages {
			if stages["spawn"] && stages["boot"] && stages["install"] && stages["test"] && stages["teardown"] {
				complete = true
				break
			}
		}
		traceMu.Unlock()
		if complete {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("collector did not receive correlated lifecycle stages")
		}
		time.Sleep(time.Second)
	}
	t.Log("live per-device metrics and correlated OTLP spawn/boot/install/test/teardown spans verified")
	if err := we.api.ComputeSLO(ctx); err != nil {
		t.Fatal(err)
	}
	var success, cold float64
	if err := we.env.pool.QueryRow(ctx, `SELECT (SELECT value FROM operations_slo WHERE indicator='session_success'),(SELECT value FROM operations_slo WHERE indicator='cold_boot_p95')`).Scan(&success, &cold); err != nil || success != 100 || cold <= 0 || cold >= 90 {
		t.Fatalf("measured SLO session=%g cold=%g err=%v", success, cold, err)
	}
	t.Logf("measured SLO session success %.0f%%, cold boot p95 %.2fs", success, cold)
}
