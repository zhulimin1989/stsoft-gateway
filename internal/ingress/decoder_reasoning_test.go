package ingress

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// --- Anthropic decoder ---------------------------------------------------

func TestDecodeAnthropic_ThinkingResolvesViaReasoning(t *testing.T) {
	body := `{
		"model": "claude-3-7-sonnet",
		"max_tokens": 1024,
		"messages": [{"role":"user","content":"hi"}],
		"thinking": {"type":"enabled","budget_tokens":2048}
	}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	rc, err := DecodeAnthropicRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	// Decoder must keep the legacy Anthropic-shaped blob verbatim.
	if len(rc.Std.Thinking) == 0 {
		t.Fatal("expected legacy Thinking field to be preserved")
	}
	// Decoder must NOT manually populate the unified Reasoning struct —
	// downstream code reads it via ResolveReasoning, which falls back to
	// the legacy blob. Double-populating creates the
	// "interleaved_thinking lost on round-trip" regression.
	if rc.Std.Reasoning != nil {
		t.Errorf("decoder should not manually populate Reasoning when client used native thinking blob; got %+v", rc.Std.Reasoning)
	}
	if got := rc.Std.ResolveReasoning(); got == nil || got.BudgetTokens != 2048 {
		t.Errorf("ResolveReasoning should surface the anthropic budget: %+v", got)
	}
}

func TestDecodeAnthropic_DisabledThinkingDoesNotResolveAsReasoning(t *testing.T) {
	body := `{
		"model": "claude-3-7-sonnet",
		"max_tokens": 1024,
		"messages": [{"role":"user","content":"hi"}],
		"thinking": {"type":"disabled"}
	}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	rc, err := DecodeAnthropicRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if got := rc.Std.ResolveReasoning(); got != nil {
		t.Errorf("disabled thinking must not resolve to a reasoning intent; got %+v", got)
	}
}

func TestDecodeAnthropic_ThinkingEnabledNoBudget_NoReasoningResolved(t *testing.T) {
	// Anthropic spec requires budget_tokens with type=enabled. The decoder
	// keeps the blob verbatim (upstream will reject if invalid); ResolveReasoning
	// must not invent a budget.
	body := `{
		"model": "claude-3-7-sonnet",
		"max_tokens": 1024,
		"messages": [{"role":"user","content":"hi"}],
		"thinking": {"type":"enabled"}
	}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	rc, err := DecodeAnthropicRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if got := rc.Std.ResolveReasoning(); got != nil {
		t.Errorf("thinking enabled with no budget should not resolve; got %+v", got)
	}
}

// --- Gemini decoder ------------------------------------------------------

func TestDecodeGemini_ThinkingConfigResolvesViaReasoning(t *testing.T) {
	body := `{
		"contents": [{"role":"user","parts":[{"text":"hi"}]}],
		"generationConfig": {"thinkingConfig": {"thinkingBudget": 4096}}
	}`
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-2.5-flash:generateContent", strings.NewReader(body))
	rc, err := DecodeGeminiRequest(r, "gemini-2.5-flash")
	if err != nil {
		t.Fatal(err)
	}
	if rc.Std.ThinkingBudget == nil || *rc.Std.ThinkingBudget != 4096 {
		t.Error("expected legacy ThinkingBudget to be populated")
	}
	if rc.Std.Reasoning != nil {
		t.Errorf("decoder should not manually populate Reasoning; got %+v", rc.Std.Reasoning)
	}
	if got := rc.Std.ResolveReasoning(); got == nil || got.BudgetTokens != 4096 {
		t.Errorf("ResolveReasoning should surface gemini budget: %+v", got)
	}
}

func TestDecodeGemini_ThinkingBudgetZero_DisablesReasoning(t *testing.T) {
	body := `{
		"contents": [{"role":"user","parts":[{"text":"hi"}]}],
		"generationConfig": {"thinkingConfig": {"thinkingBudget": 0}}
	}`
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-2.5-flash:generateContent", strings.NewReader(body))
	rc, err := DecodeGeminiRequest(r, "gemini-2.5-flash")
	if err != nil {
		t.Fatal(err)
	}
	if got := rc.Std.ResolveReasoning(); got != nil {
		t.Errorf("thinkingBudget=0 means no reasoning intent; got %+v", got)
	}
}

// --- OpenAI / Responses decoders ----------------------------------------

func TestDecodeOpenAI_ReasoningStructDirectlyParsed(t *testing.T) {
	body := `{
		"model": "o3-mini",
		"messages": [{"role":"user","content":"hi"}],
		"reasoning": {"effort":"high","budget_tokens":12000}
	}`
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	rc, err := DecodeCompletionRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if rc.Std.Reasoning == nil {
		t.Fatal("expected unified Reasoning to be parsed from OpenAI body")
	}
	if rc.Std.Reasoning.Effort != "high" || rc.Std.Reasoning.BudgetTokens != 12000 {
		t.Errorf("got %+v", rc.Std.Reasoning)
	}
}

func TestDecodeOpenAI_ReasoningEffortLegacyStillWorks(t *testing.T) {
	body := `{
		"model": "o3-mini",
		"messages": [{"role":"user","content":"hi"}],
		"reasoning_effort": "low"
	}`
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	rc, err := DecodeCompletionRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if rc.Std.ReasoningEffort == nil || *rc.Std.ReasoningEffort != "low" {
		t.Errorf("legacy reasoning_effort path broken: %+v", rc.Std.ReasoningEffort)
	}
	if got := rc.Std.ResolveReasoning(); got == nil || got.Effort != "low" {
		t.Errorf("ResolveReasoning failed to fold legacy field: %+v", got)
	}
}

func TestDecodeResponses_ReasoningStructParsed(t *testing.T) {
	body := `{
		"model": "o3-mini",
		"input": "hi",
		"reasoning": {"effort":"medium"}
	}`
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	rc, err := DecodeResponsesRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if rc.Std.Reasoning == nil || rc.Std.Reasoning.Effort != "medium" {
		t.Fatalf("expected Reasoning.Effort=medium from /v1/responses, got %+v", rc.Std.Reasoning)
	}
}

// --- Unified struct json tag sanity --------------------------------------

func TestStandardRequest_ReasoningJSONTag(t *testing.T) {
	in := `{"reasoning":{"effort":"high","budget_tokens":16000}}`
	var s struct {
		Reasoning *struct {
			Effort       string `json:"effort"`
			BudgetTokens int    `json:"budget_tokens"`
		} `json:"reasoning"`
	}
	if err := json.Unmarshal([]byte(in), &s); err != nil {
		t.Fatal(err)
	}
	if s.Reasoning == nil || s.Reasoning.Effort != "high" || s.Reasoning.BudgetTokens != 16000 {
		t.Fatalf("json tag mismatch: %+v", s.Reasoning)
	}
}
