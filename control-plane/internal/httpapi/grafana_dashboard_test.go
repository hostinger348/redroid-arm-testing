package httpapi_test

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
)

var dashboardMetricToken = regexp.MustCompile(`[a-z][a-z0-9_]{3,}`)
var promQLGrouping = regexp.MustCompile(`\b(by|without|on|ignoring|group_left|group_right)\s*\([^)]*\)`)
var promQLKeywords = map[string]bool{
	"histogram_quantile": true, "sum": true, "rate": true, "irate": true, "increase": true,
	"avg": true, "max": true, "min": true, "count": true, "by": true, "le": true, "on": true,
	"ignoring": true, "group_left": true, "group_right": true, "offset": true, "bool": true,
	"clamp_min": true, "clamp_max": true, "topk": true, "bottomk": true, "without": true,
}
var writerMetricShape = regexp.MustCompile(`^[a-z][a-z0-9_]*(_total|_bytes|_seconds|_ms|_up|_depth|_active|_remaining|_breached|_open|_successful|_frozen)$`)

// TestGrafanaDashboardMatchesMetrics guards the provisioned dashboard against
// metric drift: every metric family referenced by a panel query must exist in
// the control-plane metrics writer, and the live exposition must serve the
// unconditional platform families.
func TestGrafanaDashboardMatchesMetrics(t *testing.T) {
	dashboardRaw, err := os.ReadFile("../../../infra/observability/grafana/dashboards/zelodroid-platform.json")
	if err != nil {
		t.Fatalf("dashboard file: %v", err)
	}
	var dashboard struct {
		UID    string `json:"uid"`
		Panels []struct {
			Title      string `json:"title"`
			Datasource struct {
				UID string `json:"uid"`
			} `json:"datasource"`
			Targets []struct {
				Expr string `json:"expr"`
			} `json:"targets"`
		} `json:"panels"`
	}
	if err := json.Unmarshal(dashboardRaw, &dashboard); err != nil {
		t.Fatalf("dashboard JSON: %v", err)
	}
	if dashboard.UID == "" || len(dashboard.Panels) < 10 {
		t.Fatalf("dashboard must have a uid and at least 10 panels, got %d", len(dashboard.Panels))
	}

	writerSource, err := os.ReadFile("observability.go")
	if err != nil {
		t.Fatalf("metrics writer source: %v", err)
	}
	families := map[string]bool{}
	for _, token := range dashboardMetricToken.FindAllString(string(writerSource), -1) {
		if writerMetricShape.MatchString(token) {
			families[token] = true
		}
	}
	for _, required := range []string{"p0_incidents_open", "slo_budget_remaining", "slo_breached"} {
		if !strings.Contains(string(writerSource), required) {
			t.Fatalf("metrics writer no longer defines %s", required)
		}
		families[required] = true
	}

	for _, panel := range dashboard.Panels {
		if panel.Datasource.UID != "prometheus" {
			t.Fatalf("panel %q must use the provisioned prometheus datasource", panel.Title)
		}
		if len(panel.Targets) == 0 {
			t.Fatalf("panel %q has no queries", panel.Title)
		}
		for _, target := range panel.Targets {
			if strings.TrimSpace(target.Expr) == "" {
				t.Fatalf("panel %q has an empty query", panel.Title)
			}
			for _, token := range dashboardMetricToken.FindAllString(promQLGrouping.ReplaceAllString(target.Expr, ""), -1) {
				if promQLKeywords[token] {
					continue
				}
				base := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(token, "_bucket"), "_sum"), "_count")
				if !families[token] && !families[base] {
					t.Fatalf("panel %q references unknown metric %q", panel.Title, token)
				}
			}
		}
	}

	e := setupEnvironment(t)
	e.seedWorker(t, "grafana-worker", 1)
	if _, err := e.pool.Exec(t.Context(), `
		INSERT INTO telemetry_http_minute (minute, method, route, status, bucket_ms, samples, duration_ms)
		VALUES (date_trunc('minute', now()), 'GET', '/v1/devices', 200, 250, 5, 100)`); err != nil {
		t.Fatal(err)
	}
	response, err := e.client.Get(e.server.URL + "/v1/health/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("metrics status %d: %s", response.StatusCode, body)
	}
	for _, family := range []string{
		"http_request_duration_seconds", "orchestrator_requests_total",
		"scheduler_queue_depth", "p0_incidents_open", "worker_devices_active",
	} {
		if !strings.Contains(string(body), family) {
			t.Fatalf("live exposition missing unconditional family %s", family)
		}
	}
}