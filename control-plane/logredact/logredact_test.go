package logredact_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/zelodroid/control-plane/logredact"
)

func TestStringRedactsCredentials(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Authorization: Bearer eyJhbGciOiJSUzI1NiJ9.payload.sig", "Authorization: Bearer [REDACTED]"},
		{"key fleet_sa_abc123XYZ used", "key [REDACTED] used"},
		{`{"password":"hunter2","proxy_password":"p@ss"}`, `{"password":"[REDACTED]","proxy_password":"[REDACTED]"}`},
		{"password=hunter2 token=abc123", "password=[REDACTED] token=[REDACTED]"},
		{"-----BEGIN PRIVATE KEY-----\nMIIEvQ==\n-----END PRIVATE KEY-----", "[REDACTED]"},
		{"<Keybox DeviceID=\"x\"><Key>secret</Key></Keybox>", "[REDACTED]"},
	}
	for _, tc := range cases {
		got := logredact.String(tc.in)
		if got != tc.want {
			t.Fatalf("String(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStringKeepsNonSecrets(t *testing.T) {
	for _, plain := range []string{
		"device.start completed for profile 6bdc5a05",
		"GET /v1/devices 200 in 42ms",
		"session_success rate 99.43 percent",
	} {
		if got := logredact.String(plain); got != plain {
			t.Fatalf("plain text altered: %q -> %q", plain, got)
		}
	}
}

func TestHandlerRedactsMessageAndAttrs(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(logredact.Handler(slog.NewJSONHandler(&buf, nil)))
	logger.Info("upstream rejected Bearer abc.def.ghi",
		"credential", "fleet_sa_secretkey",
		slog.Group("proxy", "password", "hunter2"))
	out := buf.String()
	for _, leaked := range []string{"abc.def.ghi", "fleet_sa_secretkey", "hunter2"} {
		if strings.Contains(out, leaked) {
			t.Fatalf("secret %q leaked into log: %s", leaked, out)
		}
	}
	if !strings.Contains(out, "[REDACTED]") {
		t.Fatalf("expected redaction markers: %s", out)
	}
}

func TestHandlerWithAttrsRedacted(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(logredact.Handler(slog.NewJSONHandler(&buf, nil))).With("token", "supersecretvalue")
	logger.Info("hello")
	if strings.Contains(buf.String(), "supersecretvalue") {
		t.Fatalf("WithAttrs secret leaked: %s", buf.String())
	}
}