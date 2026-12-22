package agent

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/zelodroid/control-plane/logredact"
)

// TestWorkerLoggerRedactsSecrets proves the worker's collection-time logger
// never persists bearer tokens, service keys or proxy credentials.
func TestWorkerLoggerRedactsSecrets(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(logredact.Handler(slog.NewJSONHandler(&buf, nil)))
	logger.Info("command dispatch failed",
		"authorization", "Bearer eyJhbGciOiJSUzI1NiJ9.payload.sig",
		"service_key", "fleet_sa_workerkey123",
		"proxy_password", "hunter2")
	out := buf.String()
	for _, leaked := range []string{"eyJhbGciOiJSUzI1NiJ9", "fleet_sa_workerkey123", "hunter2"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("secret %q leaked into worker log: %s", leaked, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("expected redaction markers: %s", out)
	}
}