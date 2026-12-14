package httpapi_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/zelodroid/control-plane/internal/config"
	"github.com/zelodroid/control-plane/internal/httpapi"
)

// This test guards the hand-authored control-plane/api/openapi.json against
// drift from the live chi router in internal/httpapi/api.go. It asserts route
// parity and $ref integrity only; full OpenAPI 3.1 schema conformance remains a
// separate, deliberately unclaimed item.
type openapiDocument struct {
	OpenAPI    string                                `json:"openapi"`
	Paths      map[string]map[string]json.RawMessage `json:"paths"`
	Components struct {
		Schemas         map[string]json.RawMessage `json:"schemas"`
		Responses       map[string]json.RawMessage `json:"responses"`
		Parameters      map[string]json.RawMessage `json:"parameters"`
		SecuritySchemes map[string]json.RawMessage `json:"securitySchemes"`
	} `json:"components"`
}

func openAPIPath(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test source file")
	}
	// file = .../control-plane/internal/httpapi/openapi_drift_test.go
	controlPlaneDir := filepath.Dir(filepath.Dir(filepath.Dir(file)))
	return filepath.Join(controlPlaneDir, "api", "openapi.json")
}

func readOpenAPI(t *testing.T) []byte {
	t.Helper()
	path := openAPIPath(t)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}

func loadOpenAPIDocument(t *testing.T) *openapiDocument {
	t.Helper()
	var doc openapiDocument
	if err := json.Unmarshal(readOpenAPI(t), &doc); err != nil {
		t.Fatalf("openapi.json is not valid JSON: %v", err)
	}
	if doc.OpenAPI != "3.1.0" {
		t.Fatalf("openapi = %q, want 3.1.0", doc.OpenAPI)
	}
	return &doc
}

// discardAPI builds the real handler graph without any live dependencies. The
// route tree never touches the pool, issuer or Firebase verifier, so nil is safe
// for enumeration.
func discardAPI() *httpapi.API {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return httpapi.New(config.Config{}, nil, logger, nil, nil)
}

var httpMethods = map[string]bool{
	"get": true, "put": true, "post": true, "delete": true,
	"options": true, "head": true, "patch": true, "trace": true,
}

func specOperations(doc *openapiDocument) map[string]bool {
	operations := make(map[string]bool)
	for path, methods := range doc.Paths {
		for method := range methods {
			if !httpMethods[method] {
				continue
			}
			operations[strings.ToUpper(method)+" "+path] = true
		}
	}
	return operations
}

func routerOperations(t *testing.T, api *httpapi.API) map[string]bool {
	t.Helper()
	mux, ok := api.Router().(*chi.Mux)
	if !ok {
		t.Fatalf("Router() returned %T, want *chi.Mux", api.Router())
	}
	operations := make(map[string]bool)
	if err := chi.Walk(mux, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		operations[method+" "+route] = true
		return nil
	}); err != nil {
		t.Fatalf("walk router: %v", err)
	}
	return operations
}

func TestOpenAPIRouterDrift(t *testing.T) {
	doc := loadOpenAPIDocument(t)
	router := routerOperations(t, discardAPI())
	spec := specOperations(doc)

	var missing, extra []string
	for operation := range spec {
		if !router[operation] {
			missing = append(missing, operation)
		}
	}
	for operation := range router {
		if !spec[operation] {
			extra = append(extra, operation)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)

	if len(missing) == 0 && len(extra) == 0 {
		t.Logf("route set matches the chi router: %d operations across %d paths", len(spec), len(doc.Paths))
		return
	}
	t.Fatalf(
		"OpenAPI/router drift (%d spec operations, %d router operations)\n  in openapi.json but absent from router: %s\n  in router but absent from openapi.json: %s",
		len(spec), len(router), strings.Join(missing, ", "), strings.Join(extra, ", "),
	)
}

func collectRefs(value any, refs map[string]bool) {
	switch node := value.(type) {
	case map[string]any:
		if ref, ok := node["$ref"].(string); ok {
			refs[ref] = true
		}
		for _, child := range node {
			collectRefs(child, refs)
		}
	case []any:
		for _, child := range node {
			collectRefs(child, refs)
		}
	}
}

func resolvesWithinComponents(doc *openapiDocument, ref string) bool {
	const prefix = "#/components/"
	if !strings.HasPrefix(ref, prefix) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(ref, prefix), "/")
	if len(parts) != 2 {
		return false
	}
	section, name := parts[0], parts[1]
	var names map[string]json.RawMessage
	switch section {
	case "schemas":
		names = doc.Components.Schemas
	case "responses":
		names = doc.Components.Responses
	case "parameters":
		names = doc.Components.Parameters
	case "securitySchemes":
		names = doc.Components.SecuritySchemes
	default:
		return false
	}
	_, ok := names[name]
	return ok
}

func TestOpenAPIReferencesResolve(t *testing.T) {
	doc := loadOpenAPIDocument(t)

	var root any
	if err := json.Unmarshal(readOpenAPI(t), &root); err != nil {
		t.Fatalf("openapi.json is not valid JSON: %v", err)
	}
	refs := make(map[string]bool)
	collectRefs(root, refs)

	var unresolved []string
	for ref := range refs {
		if !resolvesWithinComponents(doc, ref) {
			unresolved = append(unresolved, ref)
		}
	}
	sort.Strings(unresolved)
	if len(unresolved) > 0 {
		t.Fatalf("%d unresolved $ref target(s): %s", len(unresolved), strings.Join(unresolved, ", "))
	}
	t.Logf("all %d $ref targets resolve to #/components/...", len(refs))
}
