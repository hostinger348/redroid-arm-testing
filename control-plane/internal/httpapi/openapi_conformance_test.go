package httpapi_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// openAPISchemaID is the canonical OpenAPI 3.1 document schema. The matching
// meta-schema is vendored next to openapi.json so the check runs fully offline.
const openAPISchemaID = "https://spec.openapis.org/oas/3.1/schema/2022-10-07"

// TestOpenAPISchemaConformance validates the hand-authored openapi.json against
// the official OpenAPI 3.1 schema, not merely its shape. This closes the T-074
// "full validation" gap that the earlier structural/route-parity checks left.
func TestOpenAPISchemaConformance(t *testing.T) {
	schemaFile, err := os.Open(filepath.Join(filepath.Dir(openAPIPath(t)), "openapi-3.1.schema.json"))
	if err != nil {
		t.Fatalf("open OpenAPI 3.1 meta-schema: %v", err)
	}
	defer schemaFile.Close()

	metaSchema, err := jsonschema.UnmarshalJSON(schemaFile)
	if err != nil {
		t.Fatalf("decode OpenAPI 3.1 meta-schema: %v", err)
	}

	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource(openAPISchemaID, metaSchema); err != nil {
		t.Fatalf("register OpenAPI 3.1 meta-schema: %v", err)
	}
	schema, err := compiler.Compile(openAPISchemaID)
	if err != nil {
		t.Fatalf("compile OpenAPI 3.1 meta-schema: %v", err)
	}

	docFile, err := os.Open(openAPIPath(t))
	if err != nil {
		t.Fatalf("open openapi.json: %v", err)
	}
	defer docFile.Close()

	doc, err := jsonschema.UnmarshalJSON(docFile)
	if err != nil {
		t.Fatalf("decode openapi.json: %v", err)
	}

	if err := schema.Validate(doc); err != nil {
		t.Fatalf("openapi.json fails OpenAPI 3.1 schema validation: %v", err)
	}
}

type namedSchema struct {
	name  string
	value any
}

// TestOpenAPISchemaObjectsConform validates every embedded Schema Object as a
// JSON Schema 2020-12 document (OpenAPI 3.1's default dialect). The base schema
// above only requires schema objects to be objects or booleans, so this second
// pass proves the schema interiors are well-formed too.
func TestOpenAPISchemaObjectsConform(t *testing.T) {
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	meta2020, err := compiler.Compile("https://json-schema.org/draft/2020-12/schema")
	if err != nil {
		t.Fatalf("compile JSON Schema 2020-12 meta-schema: %v", err)
	}

	decoded, err := jsonschema.UnmarshalJSON(bytes.NewReader(readOpenAPI(t)))
	if err != nil {
		t.Fatalf("decode openapi.json: %v", err)
	}
	doc, ok := decoded.(map[string]any)
	if !ok {
		t.Fatalf("openapi.json root is not an object")
	}

	var schemas []namedSchema
	if components, ok := doc["components"].(map[string]any); ok {
		if table, ok := components["schemas"].(map[string]any); ok {
			for name, value := range table {
				schemas = append(schemas, namedSchema{name: "components.schemas." + name, value: value})
			}
		}
	}
	collectEmbeddedSchemas(doc, &schemas)

	failed := 0
	for _, item := range schemas {
		if err := meta2020.Validate(item.value); err != nil {
			t.Errorf("%s is not a valid JSON Schema 2020-12: %v", item.name, err)
			failed++
		}
	}
	if failed > 0 {
		t.Fatalf("%d embedded Schema Object(s) failed JSON Schema 2020-12 validation", failed)
	}
	t.Logf("validated %d embedded Schema Objects against JSON Schema 2020-12 (OpenAPI 3.1 default dialect)", len(schemas))
}

// collectEmbeddedSchemas finds Schema Objects that appear as the value of a
// "schema" key anywhere in the document (parameter/media-type/header schemas).
// Their subschemas are validated recursively by the 2020-12 meta-schema.
func collectEmbeddedSchemas(node any, out *[]namedSchema) {
	switch n := node.(type) {
	case map[string]any:
		for key, value := range n {
			if key == "schema" {
				*out = append(*out, namedSchema{name: "inline schema", value: value})
			}
			collectEmbeddedSchemas(value, out)
		}
	case []any:
		for _, value := range n {
			collectEmbeddedSchemas(value, out)
		}
	}
}
