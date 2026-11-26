package observe_test

// JSON-schema contract tests for the events the gateway emits to Kafka.
//
// Why this exists: gateway owns these event contracts. Downstream consumers
// sync the schemas from this repository and rely on JSON field names lining up
// at runtime. A silent rename or removal on either side would only surface when
// a consumer fails to unmarshal a real message — too late.
//
// Audit Phase 7B (2026-05-24): ErrorEvent / ProcessEvent contracts removed —
// those event types retired.
//
// What this guards: the gateway's struct shape (JSON tag names, nesting,
// required-vs-optional, type kinds) is pinned to schema files under
// `contracts/`. Any change to the structs that alters the wire shape causes
// these tests to fail with a diff. The .schema.json files are designed to be
// synced verbatim from the gateway — they are the cross-repository contract.
//
// Updating after an intentional schema change:
//
//	GATEWAY_UPDATE_SCHEMAS=1 go test ./internal/observe/... -run TestEventSchemaContracts
//
// The reviewer must check that downstream consumers are updated in lockstep
// before the schema bump merges.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

const (
	schemaURI        = "https://json-schema.org/draft/2020-12/schema"
	contractsDir     = "contracts"
	updateEnv        = "GATEWAY_UPDATE_SCHEMAS"
	jsonSchemaIndent = "  "
)

func TestEventSchemaContracts(t *testing.T) {
	for _, c := range eventSchemaContracts() {
		t.Run(c.title, func(t *testing.T) {
			t.Parallel()

			actual := structSchema(reflect.TypeOf(c.v).Elem())
			actual["$schema"] = schemaURI
			actual["title"] = c.title
			actual["event_type"] = c.eventType
			actual["version"] = c.version
			actual["min_supported_version"] = c.minSupportedVersion

			actualBytes, err := json.MarshalIndent(actual, "", jsonSchemaIndent)
			if err != nil {
				t.Fatalf("marshal schema: %v", err)
			}
			actualBytes = append(actualBytes, '\n')

			path := filepath.Join(contractsDir, c.file)

			if os.Getenv(updateEnv) == "1" {
				if err := os.MkdirAll(contractsDir, 0o755); err != nil {
					t.Fatalf("mkdir %s: %v", contractsDir, err)
				}
				if err := os.WriteFile(path, actualBytes, 0o644); err != nil {
					t.Fatalf("write %s: %v", path, err)
				}
				t.Logf("seeded %s", path)
				return
			}

			expected, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v\n\nIf this is a new contract, run:\n  %s=1 go test ./internal/observe/... -run TestEventSchemaContracts", path, err, updateEnv)
			}

			if !bytes.Equal(actualBytes, expected) {
				t.Errorf("schema drift in %s.\n\nThe Go struct shape no longer matches the pinned contract.\nIf the change is intentional and downstream consumers have been coordinated in lockstep, refresh the contract:\n  %s=1 go test ./internal/observe/... -run TestEventSchemaContracts\n\n--- expected (%s) ---\n%s\n--- got ---\n%s",
					c.title, updateEnv, path, expected, actualBytes)
			}
		})
	}
}

func TestEventSchemaMetadataMatchesGoConstants(t *testing.T) {
	for _, c := range eventSchemaContracts() {
		t.Run(c.title, func(t *testing.T) {
			path := filepath.Join(contractsDir, c.file)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}

			var schema map[string]any
			if err := json.Unmarshal(raw, &schema); err != nil {
				t.Fatalf("unmarshal %s: %v", path, err)
			}

			assertSchemaString(t, schema, "event_type", c.eventType)
			assertSchemaString(t, schema, "version", c.version)
			assertSchemaString(t, schema, "min_supported_version", c.minSupportedVersion)
		})
	}
}

func TestUsageEventSchemaPinsBillingEvidenceIdentityPatterns(t *testing.T) {
	path := filepath.Join(contractsDir, "usage_event.schema.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var schema struct {
		Properties map[string]struct {
			Pattern string `json:"pattern"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("unmarshal %s: %v", path, err)
	}
	want := map[string]string{
		"provider_account_ref": `^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`,
		"producer_build_sha":   `^[0-9a-f]{40}$`,
		"provider_usage_hash":  `^sha256:[0-9a-f]{64}$`,
	}
	for field, pattern := range want {
		if got := schema.Properties[field].Pattern; got != pattern {
			t.Errorf("%s pattern=%q, want %q", field, got, pattern)
		}
	}
}

type eventSchemaContract struct {
	title               string
	v                   any
	file                string
	eventType           string
	version             string
	minSupportedVersion string
}

func eventSchemaContracts() []eventSchemaContract {
	return []eventSchemaContract{
		{
			title:               "UsageEvent",
			v:                   &model.UsageEvent{},
			file:                "usage_event.schema.json",
			eventType:           model.UsageEventType,
			version:             model.UsageEventVersion,
			minSupportedVersion: model.UsageEventMinSupportedVersion,
		},
		{
			title:               "RequestEvent",
			v:                   &model.RequestEvent{},
			file:                "request_event.schema.json",
			eventType:           model.RequestEventType,
			version:             model.RequestEventVersion,
			minSupportedVersion: model.RequestEventMinSupportedVersion,
		},
		{
			title:               "OpsEvent",
			v:                   &model.OpsEvent{},
			file:                "ops_event.schema.json",
			eventType:           model.OpsEventType,
			version:             model.OpsEventVersion,
			minSupportedVersion: model.OpsEventMinSupportedVersion,
		},
		{
			title:               "RawBodyEvent",
			v:                   &model.RawBodyEvent{},
			file:                "raw_body_event.schema.json",
			eventType:           model.RawBodyEventType,
			version:             model.RawBodyEventVersion,
			minSupportedVersion: model.RawBodyEventMinSupportedVersion,
		},
	}
}

func assertSchemaString(t *testing.T, schema map[string]any, key, want string) {
	t.Helper()
	got, ok := schema[key].(string)
	if !ok {
		t.Fatalf("%s metadata missing or non-string: %#v", key, schema[key])
	}
	if got != want {
		t.Fatalf("%s = %q, want %q", key, got, want)
	}
}

// structSchema produces a minimal JSON Schema (Draft 2020-12) describing the
// wire shape of a Go struct. Only the subset needed to pin the events contract
// is implemented: type / properties / required / items / additionalProperties /
// format=date-time for time.Time.
func structSchema(t reflect.Type) map[string]any {
	if t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		// non-struct callers should not happen; degrade gracefully
		return schemaForType(t)
	}

	props := map[string]any{}
	var required []string

	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name, omitempty := parseJSONTag(tag)
		if name == "" {
			continue
		}
		schema := schemaForType(f.Type)
		if pattern := f.Tag.Get("jsonschema_pattern"); pattern != "" {
			schema["pattern"] = pattern
		}
		if f.Type.Kind() == reflect.Ptr && !omitempty {
			schema = nullableSchema(schema)
		}
		props[name] = schema
		// A field is "required" on the wire if it serializes even when zero.
		// Pointer fields and omitempty fields are optional.
		if !omitempty && f.Type.Kind() != reflect.Ptr {
			required = append(required, name)
		}
	}

	sort.Strings(required)

	node := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		node["required"] = required
	}
	return node
}

func schemaForType(t reflect.Type) map[string]any {
	if t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t == reflect.TypeOf(time.Time{}) {
		return map[string]any{"type": "string", "format": "date-time"}
	}
	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice, reflect.Array:
		return map[string]any{"type": "array", "items": schemaForType(t.Elem())}
	case reflect.Map:
		node := map[string]any{"type": "object"}
		if t.Elem().Kind() != reflect.Interface {
			node["additionalProperties"] = schemaForType(t.Elem())
		}
		return node
	case reflect.Interface:
		// any / interface{} matches anything.
		return map[string]any{}
	case reflect.Struct:
		return structSchema(t)
	}
	return map[string]any{}
}

func nullableSchema(node map[string]any) map[string]any {
	out := make(map[string]any, len(node)+1)
	for k, v := range node {
		out[k] = v
	}
	if typ, ok := out["type"].(string); ok {
		out["type"] = []string{typ, "null"}
		return out
	}
	out["anyOf"] = []any{map[string]any{"type": "null"}}
	return out
}

func parseJSONTag(tag string) (name string, omitempty bool) {
	parts := strings.Split(tag, ",")
	name = parts[0]
	for _, opt := range parts[1:] {
		if opt == "omitempty" {
			omitempty = true
		}
	}
	return
}
