package model

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
)

// Request field inventory — the systemic answer to "stop adding request fields
// one by one" (design 2026-06-02 §12.6 unknown-field policy).
//
// The set of request fields the gateway actually models is DERIVED from the
// StandardRequest struct's json tags via reflection, so it self-updates: add a
// field to StandardRequest and it automatically leaves the "unmodeled" set; no
// second list to maintain. Any top-level key in a client body that is NOT in
// this set is a field the gateway will silently drop on the convert path
// (same-protocol fast-path RawBody passthrough is unaffected). Turning that
// silent drop into an observable fact is the point of UnmodeledRequestFields.
//
// This is intentionally NOT wired onto the per-request hot path by default: it
// would require a second unmarshal of the body. It backs (a) the executable
// field-inventory test that pins exactly which OpenRouter-style fields we drop,
// and (b) opt-in debug/conformance tracing. Production runtime FieldDisposition
// wiring is the doc's mid-term step, gated behind debug mode.

var (
	knownRequestFieldsOnce sync.Once
	knownRequestFields     map[string]struct{}
)

// KnownRequestFields returns the set of top-level request body keys the gateway
// models (StandardRequest json tags). Cached; the returned map must not be
// mutated.
func KnownRequestFields() map[string]struct{} {
	knownRequestFieldsOnce.Do(func() {
		knownRequestFields = jsonTagSet(reflect.TypeFor[StandardRequest]())
	})
	return knownRequestFields
}

// UnmodeledRequestFields returns the top-level keys present in a raw request
// body that the gateway does not model (and will therefore drop on the convert
// path). Order follows first-seen in the JSON object decode (Go map iteration
// is unordered, so callers that need determinism should sort). Returns nil on
// unparseable bodies — malformed JSON is the decoder's concern, not this
// detector's.
func UnmodeledRequestFields(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil
	}
	known := KnownRequestFields()
	var out []string
	for k := range obj {
		if _, ok := known[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}

// jsonTagSet reflects a struct's json tag names (excluding "-" and untagged
// fields) into a set. Only the field name before the first comma is used.
func jsonTagSet(t reflect.Type) map[string]struct{} {
	set := make(map[string]struct{}, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if name == "" || name == "-" {
			continue
		}
		set[name] = struct{}{}
	}
	return set
}
