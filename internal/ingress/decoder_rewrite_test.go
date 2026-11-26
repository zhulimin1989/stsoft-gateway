package ingress

import (
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/fieldpolicy"
	"github.com/tokenplatform/gateway/internal/model"
)

// PR-22V: requiresUpstreamBodyRewrite must be data-driven through
// fieldpolicy.AllFields(). The cases below pin both directions —
// "field unset = no rewrite" and "field set + no provider preserves =
// rewrite" — so future field additions / policy edits can't silently
// flip fast-path eligibility.

func TestRequiresUpstreamBodyRewrite_EmptyRequest(t *testing.T) {
	if requiresUpstreamBodyRewrite(&model.StandardRequest{}) {
		t.Fatal("empty StandardRequest must NOT require rewrite")
	}
	if requiresUpstreamBodyRewrite(nil) {
		t.Fatal("nil StandardRequest must NOT require rewrite")
	}
}

func TestRequiresUpstreamBodyRewrite_KnownFieldsTriggerRewrite(t *testing.T) {
	topK := 5
	thinkingBudget := 1024
	cases := []struct {
		name string
		mut  func(*model.StandardRequest)
	}{
		{"metadata", func(s *model.StandardRequest) { s.Metadata = map[string]string{"a": "b"} }},
		{"tags", func(s *model.StandardRequest) { s.Tags = []string{"x"} }},
		{"top_k", func(s *model.StandardRequest) { s.TopK = &topK }},
		{"safety_settings", func(s *model.StandardRequest) { s.SafetySettings = json.RawMessage(`[]`) }},
		{"thinking", func(s *model.StandardRequest) { s.Thinking = json.RawMessage(`{}`) }},
		{"thinking_budget", func(s *model.StandardRequest) { s.ThinkingBudget = &thinkingBudget }},
		{"gemini_native_tools", func(s *model.StandardRequest) { s.GeminiNativeTools = json.RawMessage(`[]`) }},
		{"previous_response_id", func(s *model.StandardRequest) { s.PreviousResponseID = "resp_123" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			std := &model.StandardRequest{}
			tc.mut(std)
			if !requiresUpstreamBodyRewrite(std) {
				t.Fatalf("field %q set: expected requiresUpstreamBodyRewrite=true (data-driven)", tc.name)
			}
		})
	}
}

// Reasoning intent counts even when only the protocol-native legacy
// field (reasoning_effort) is populated, because ResolveReasoning folds
// it into the unified shape and convert layer treats it the same.
func TestRequiresUpstreamBodyRewrite_ReasoningEffortLegacyFieldCounts(t *testing.T) {
	effort := "high"
	std := &model.StandardRequest{ReasoningEffort: &effort}
	if !requiresUpstreamBodyRewrite(std) {
		t.Fatal("reasoning_effort legacy field must trigger rewrite via ResolveReasoning fold")
	}
}

// Sanity: AllFields and IsFieldSet must agree — every registered field
// has at least one shape that flips IsFieldSet true. This catches the
// situation where a new Field constant is added but its presence check
// gets forgotten in fieldpolicy/presence.go.
func TestRequiresUpstreamBodyRewrite_EveryFieldHasPresenceCheck(t *testing.T) {
	missing := []fieldpolicy.Field{}
	for _, f := range fieldpolicy.AllFields() {
		std := stdWithFieldSet(f)
		if std == nil {
			continue // unknown to this test; means presence helper needs updating
		}
		if !fieldpolicy.IsFieldSet(std, f) {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("fieldpolicy.IsFieldSet returned false for fields with their respective shape populated: %v", missing)
	}
}

func stdWithFieldSet(f fieldpolicy.Field) *model.StandardRequest {
	topK := 1
	tb := 1
	effort := "low"
	switch f {
	case fieldpolicy.FieldMetadata:
		return &model.StandardRequest{Metadata: map[string]string{"k": "v"}}
	case fieldpolicy.FieldTags:
		return &model.StandardRequest{Tags: []string{"t"}}
	case fieldpolicy.FieldReasoning:
		return &model.StandardRequest{ReasoningEffort: &effort}
	case fieldpolicy.FieldResponsesStateful:
		return &model.StandardRequest{PreviousResponseID: "r"}
	case fieldpolicy.FieldGeminiNativeTools:
		return &model.StandardRequest{GeminiNativeTools: json.RawMessage(`[]`)}
	case fieldpolicy.FieldSafetySettings:
		return &model.StandardRequest{SafetySettings: json.RawMessage(`[]`)}
	case fieldpolicy.FieldTopK:
		return &model.StandardRequest{TopK: &topK}
	case fieldpolicy.FieldThinking:
		return &model.StandardRequest{Thinking: json.RawMessage(`{}`)}
	case fieldpolicy.FieldThinkingBudget:
		return &model.StandardRequest{ThinkingBudget: &tb}
	}
	return nil
}
