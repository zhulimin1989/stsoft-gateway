package model

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStandardUsageNormalize_FillsAliases(t *testing.T) {
	u := &StandardUsage{
		PromptTokens:     12,
		CompletionTokens: 8,
		CacheHitTokens:   5,
	}

	u.Normalize()

	if u.InputTokens != 12 {
		t.Fatalf("expected InputTokens=12, got %d", u.InputTokens)
	}
	if u.OutputTokens != 8 {
		t.Fatalf("expected OutputTokens=8, got %d", u.OutputTokens)
	}
	if u.TotalTokens != 20 {
		t.Fatalf("expected TotalTokens=20, got %d", u.TotalTokens)
	}
	if u.PromptCacheHitTokens != 5 {
		t.Fatalf("expected PromptCacheHitTokens=5, got %d", u.PromptCacheHitTokens)
	}
	if u.PromptTokensDetails == nil || u.PromptTokensDetails.CachedTokens != 5 {
		t.Fatalf("expected PromptTokensDetails.cached_tokens=5, got %+v", u.PromptTokensDetails)
	}
}

func TestStandardUsageNormalize_BackfillsCacheHitFromDetails(t *testing.T) {
	u := &StandardUsage{
		InputTokens:  20,
		OutputTokens: 10,
		PromptTokensDetails: &StandardPromptTokenDetails{
			CachedTokens: 7,
		},
	}

	u.Normalize()

	if u.PromptTokens != 20 {
		t.Fatalf("expected PromptTokens=20, got %d", u.PromptTokens)
	}
	if u.CompletionTokens != 10 {
		t.Fatalf("expected CompletionTokens=10, got %d", u.CompletionTokens)
	}
	if u.TotalTokens != 30 {
		t.Fatalf("expected TotalTokens=30, got %d", u.TotalTokens)
	}
	if u.CacheHitTokens != 7 {
		t.Fatalf("expected CacheHitTokens=7, got %d", u.CacheHitTokens)
	}
	if u.PromptCacheHitTokens != 7 {
		t.Fatalf("expected PromptCacheHitTokens=7, got %d", u.PromptCacheHitTokens)
	}
}

func TestStandardToolUnmarshal_PreservesNonFunctionRaw(t *testing.T) {
	var tool StandardTool
	if err := json.Unmarshal([]byte(`{"type":"web_search_preview","search_context_size":"low"}`), &tool); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if tool.Type != "web_search_preview" || tool.IsFunction() || len(tool.Raw) == 0 {
		t.Fatalf("non-function tool not preserved: %+v", tool)
	}
	encoded, err := json.Marshal(tool)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(encoded), `"search_context_size":"low"`) {
		t.Fatalf("raw fields lost on marshal: %s", encoded)
	}
}

func TestStandardToolUnmarshal_FunctionToolStructured(t *testing.T) {
	var tool StandardTool
	if err := json.Unmarshal([]byte(`{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}`), &tool); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !tool.IsFunction() || tool.Function.Name != "lookup" || len(tool.Raw) != 0 {
		t.Fatalf("function tool not decoded structurally: %+v", tool)
	}
}
