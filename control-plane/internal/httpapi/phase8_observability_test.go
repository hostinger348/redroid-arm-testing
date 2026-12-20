package httpapi_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestPhase8MetricsAndReadiness(t *testing.T) {
	env := setupEnvironment(t)
	t.Setenv("ZELODROID_METRICS_TOKEN", "lab-metrics-token")
	response, err := env.client.Get(env.server.URL + "/v1/health/ready")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("readiness %d", response.StatusCode)
	}
	response, err = env.client.Get(env.server.URL + "/v1/health/metrics")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 401 {
		t.Fatalf("unauthenticated scrape returned %d", response.StatusCode)
	}
	request, err := http.NewRequest(http.MethodGet, env.server.URL+"/v1/health/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer lab-metrics-token")
	response, err = env.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 || !strings.Contains(string(body), `orchestrator_requests_total{method="GET",path="/v1/health/ready",status="200"} 1`) || !strings.Contains(string(body), "http_request_duration_seconds_bucket") {
		t.Fatalf("metrics missing: %s", body)
	}
}
