package httpapi_test

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zelodroid/control-plane/internal/auth"
	"github.com/zelodroid/control-plane/internal/config"
	"github.com/zelodroid/control-plane/internal/httpapi"
)

// TestEventDeliveryLatencyWithinTwoSeconds measures the realtime path behind
// the T-004 "dashboard updates within 2 seconds" acceptance using the
// production event-poll default (1s), not the faster test-harness value. It
// records, for each committed device state change, the time until that event
// reaches a subscriber WebSocket.
func TestEventDeliveryLatencyWithinTwoSeconds(t *testing.T) {
	e := setupEnvironment(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	verifier := auth.NewFirebaseCertVerifier(testProjectID, globalFirebaseURL)
	api := httpapi.New(config.Config{
		AuthRateLimit:     10000,
		TenantRateLimit:   10000,
		DeviceRateLimit:   10000,
		RefreshTokenTTL:   7 * 24 * time.Hour,
		EventPollInterval: time.Second,
	}, e.pool, logger, e.issuer, verifier)
	e.server = httptest.NewServer(api.Router())
	t.Cleanup(e.server.Close)

	admin := e.seedIdentity(t, "latency-admin", "admin")
	connection := dialStream(t, e, admin.Token, e.activations[admin.Token], 0)
	defer connection.Close()

	const samples = 3
	var latencies []time.Duration
	for i := 0; i < samples; i++ {
		name := fmt.Sprintf("latency-%d", i)
		result := e.request(t, http.MethodPost, "/v1/devices", admin.Token,
			map[string]string{"name": name}, nil)
		requireStatus(t, result, 201)
		committedAt := time.Now()

		event := readEvent(t, connection)
		deliveredAt := time.Now()
		latency := deliveredAt.Sub(committedAt)
		latencies = append(latencies, latency)

		if getDeviceName(t, event) != name {
			t.Fatalf("unexpected event delivery order: got %q, want %q", getDeviceName(t, event), name)
		}
		if latency > 2*time.Second {
			t.Fatalf("sample %d delivered in %s, exceeding the 2s bound", i, latency)
		}
	}

	t.Logf("event delivery latency samples (1s production poll): %v", latencies)
}
