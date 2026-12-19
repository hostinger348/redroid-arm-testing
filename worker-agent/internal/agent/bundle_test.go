package agent

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBundleInstallUsesInstallMultiple(t *testing.T) {
	previous := runCommand
	defer func() { runCommand = previous }()
	var calls []string
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		call := name + " " + strings.Join(args, " ")
		calls = append(calls, call)
		if name == "docker" {
			return []byte("127.0.0.1:5555\n"), nil
		}
		return []byte("Success\n"), nil
	}
	var bundle bytes.Buffer
	writer := zip.NewWriter(&bundle)
	for _, name := range []string{"base.apk", "split_config.arm64_v8a.apk"} {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(name + "-bytes")); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	raw := bundle.Bytes()
	digest := sha256.Sum256(raw)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/apk") {
			_, _ = w.Write(raw)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	a := New(Config{ControlPlaneURL: server.URL})
	RegisterRuntime(a, RuntimeConfig{})
	a.http = server.Client()
	a.workerID = "worker-fixture"
	payload, _ := json.Marshal(map[string]string{"device_id": "d1439398-d3f3-426f-a4e9-43c65994d43c", "package_name": "com.example.a", "file_sha256": hex.EncodeToString(digest[:]), "bundle": "true"})
	result, err := a.executors.Execute(context.Background(), Command{ID: "command-1", Type: "apps.install", Payload: payload})
	if err != nil || result["installed"] != true {
		t.Fatalf("bundle install: %v, %v", result, err)
	}
	var install string
	for _, call := range calls {
		if strings.Contains(call, "install-multiple") {
			install = call
		}
	}
	if install == "" || !strings.Contains(install, "base.apk") || !strings.Contains(install, "split_config.arm64_v8a.apk") {
		t.Fatalf("install-multiple call missing members: %v", calls)
	}
	bad, _ := json.Marshal(map[string]string{"device_id": "d1439398-d3f3-426f-a4e9-43c65994d43c", "package_name": "com.example.a", "file_sha256": strings.Repeat("0", 64), "bundle": "true"})
	if _, err := a.executors.Execute(context.Background(), Command{ID: "command-2", Type: "apps.install", Payload: bad}); err == nil {
		t.Fatal("tampered bundle hash accepted")
	}
}