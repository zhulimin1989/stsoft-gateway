package model

import (
	"encoding/json"
	"testing"
)

// GuardrailPolicy uses `max_output_tokens` as the canonical (and only) wire
// name for the upper-bound-on-client-max_tokens guardrail. The legacy alias
// `max_max_tokens` was retired on 2026-05-14 — control-server MUST emit
// the canonical name. Payloads carrying the old name silently fall through
// encoding/json (unknown field), leaving the guardrail at the zero default.

func TestGuardrailPolicy_AcceptsCanonicalName(t *testing.T) {
	raw := []byte(`{"max_messages": 5, "max_output_tokens": 4096}`)
	var g GuardrailPolicy
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if g.MaxMessages != 5 || g.MaxOutputTokens != 4096 {
		t.Errorf("got %+v", g)
	}
}

// TestGuardrailPolicy_IgnoresLegacyName ensures the retired `max_max_tokens`
// alias no longer leaks into MaxOutputTokens. This catches accidental
// re-introduction of a legacy unmarshal path; control-server writers must
// migrate to the canonical name before deploying this version.
func TestGuardrailPolicy_IgnoresLegacyName(t *testing.T) {
	raw := []byte(`{"max_messages": 5, "max_max_tokens": 4096}`)
	var g GuardrailPolicy
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if g.MaxOutputTokens != 0 {
		t.Errorf("legacy max_max_tokens must be ignored (got %d), upgrade control-server to write max_output_tokens", g.MaxOutputTokens)
	}
	if g.MaxMessages != 5 {
		t.Errorf("max_messages should still be parsed: got %d", g.MaxMessages)
	}
}

func TestGuardrailPolicy_MarshalEmitsCanonicalOnly(t *testing.T) {
	// Writer side should not emit the legacy name.
	g := GuardrailPolicy{MaxOutputTokens: 4096}
	b, err := json.Marshal(g)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	s := string(b)
	if !contains(s, `"max_output_tokens":4096`) {
		t.Errorf("expected canonical name in output, got %s", s)
	}
	if contains(s, "max_max_tokens") {
		t.Errorf("legacy name must not appear in marshalled output, got %s", s)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
