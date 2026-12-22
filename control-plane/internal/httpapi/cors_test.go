package httpapi_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zelodroid/control-plane/internal/config"
	"github.com/zelodroid/control-plane/internal/httpapi"
)

func corsServer(t *testing.T, origins ...string) *httptest.Server {
	t.Helper()
	api := httpapi.New(config.Config{CORSOrigins: origins}, nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil)
	server := httptest.NewServer(api.Router())
	t.Cleanup(server.Close)
	return server
}

func TestCORSPreflightAllowedOrigin(t *testing.T) {
	server := corsServer(t, "https://zelodroid-cloud.web.app")
	request, err := http.NewRequest(http.MethodOptions, server.URL+"/v1/auth/firebase/exchange", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", "https://zelodroid-cloud.web.app")
	request.Header.Set("Access-Control-Request-Method", "POST")
	request.Header.Set("Access-Control-Request-Headers", "content-type")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", response.StatusCode)
	}
	if got := response.Header.Get("Access-Control-Allow-Origin"); got != "https://zelodroid-cloud.web.app" {
		t.Fatalf("Allow-Origin = %q", got)
	}
	if got := response.Header.Get("Access-Control-Allow-Headers"); got == "" {
		t.Fatal("Allow-Headers missing")
	}
}

func TestCORSRejectsUnlistedOrigin(t *testing.T) {
	server := corsServer(t, "https://zelodroid-cloud.web.app")
	request, err := http.NewRequest(http.MethodOptions, server.URL+"/v1/auth/firebase/exchange", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", "https://evil.example")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if got := response.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("unlisted origin received Allow-Origin %q", got)
	}
}

func TestCORSActualRequestCarriesOrigin(t *testing.T) {
	server := corsServer(t, "https://zelodroid-cloud.web.app")
	request, err := http.NewRequest(http.MethodOptions, server.URL+"/v1/licenses", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Origin", "https://zelodroid-cloud.web.app")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight before auth must not require credentials, got %d", response.StatusCode)
	}
	if response.Header.Get("Access-Control-Allow-Origin") != "https://zelodroid-cloud.web.app" {
		t.Fatal("Allow-Origin missing on preflight")
	}
}