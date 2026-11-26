package convert

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// --- StandardToOpenAI ----------------------------------------------------

func TestStandardToOpenAI_UnifiedReasoningEffort_PopulatesReasoningEffort(t *testing.T) {
	std := &model.StandardRequest{
		Model:     "o3-mini",
		Reasoning: &model.Reasoning{Effort: "high"},
	}
	body, err := StandardToOpenAI(std, Options{UpstreamModel: "o3-mini"})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	if out["reasoning_effort"] != "high" {
		t.Fatalf("expected reasoning_effort=high, got %v", out["reasoning_effort"])
	}
	if _, ok := out["reasoning"]; ok {
		t.Errorf("upstream OpenAI body must not carry the unified reasoning struct: %s", body)
	}
}

func TestStandardToOpenAI_BudgetTokensDerivesEffort(t *testing.T) {
	std := &model.StandardRequest{
		Model:     "o3-mini",
		Reasoning: &model.Reasoning{BudgetTokens: 16384},
	}
	body, _ := StandardToOpenAI(std, Options{UpstreamModel: "o3-mini"})
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	if out["reasoning_effort"] != "high" {
		t.Errorf("expected high (derived from 16384 budget), got %v", out["reasoning_effort"])
	}
}

func TestStandardToOpenAI_LegacyReasoningEffort_StillForwarded(t *testing.T) {
	effort := "medium"
	std := &model.StandardRequest{Model: "o3-mini", ReasoningEffort: &effort}
	body, _ := StandardToOpenAI(std, Options{UpstreamModel: "o3-mini"})
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	if out["reasoning_effort"] != "medium" {
		t.Errorf("legacy ReasoningEffort path broke: got %v", out["reasoning_effort"])
	}
}

// --- StandardToAnthropic -------------------------------------------------

func TestStandardToAnthropic_UnifiedBudgetBuildsThinkingBlob(t *testing.T) {
	std := &model.StandardRequest{
		Model:     "claude-3-7",
		Messages:  []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Reasoning: &model.Reasoning{BudgetTokens: 8000},
	}
	body, err := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-7"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"thinking":{"type":"enabled","budget_tokens":8000}`) {
		t.Fatalf("expected anthropic thinking blob with explicit budget, got %s", body)
	}
}

func TestStandardToAnthropic_UnifiedEffortDerivesBudget(t *testing.T) {
	std := &model.StandardRequest{
		Model:     "claude-3-7",
		Messages:  []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Reasoning: &model.Reasoning{Effort: "low"},
	}
	body, _ := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-7"})
	if !strings.Contains(string(body), `"budget_tokens":4096`) {
		t.Fatalf("expected effort=low to derive 4096 budget, got %s", body)
	}
}

func TestStandardToAnthropic_LegacyThinkingPassthrough(t *testing.T) {
	std := &model.StandardRequest{
		Model:    "claude-3-7",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Thinking: json.RawMessage(`{"type":"enabled","budget_tokens":2048}`),
	}
	body, _ := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-7"})
	if !strings.Contains(string(body), `"budget_tokens":2048`) {
		t.Fatalf("legacy Thinking blob must round-trip when Reasoning is unset, got %s", body)
	}
}

// Regression: when std.Thinking carries Anthropic-only extension fields
// (e.g. interleaved_thinking) and the caller did NOT set the unified
// Reasoning struct, those fields must survive routing verbatim. An earlier
// implementation re-synthesised the blob from ResolveReasoning and silently
// dropped any field not modelled by the unified struct.
func TestStandardToAnthropic_LegacyThinkingPreservesExtensionFields(t *testing.T) {
	std := &model.StandardRequest{
		Model:    "claude-3-7",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Thinking: json.RawMessage(`{"type":"enabled","budget_tokens":2048,"interleaved_thinking":true}`),
	}
	body, _ := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-7"})
	if !strings.Contains(string(body), `"interleaved_thinking":true`) {
		t.Fatalf("anthropic-only extension field must be preserved verbatim, got %s", body)
	}
	if !strings.Contains(string(body), `"budget_tokens":2048`) {
		t.Fatalf("budget must also pass through, got %s", body)
	}
}

// When the caller DID set the unified Reasoning struct, extension fields in
// std.Thinking are sacrificed — explicit opt-in to the new API is also opt-in
// to its lossy normalisation.
func TestStandardToAnthropic_UnifiedReasoningOverridesLegacyBlob(t *testing.T) {
	std := &model.StandardRequest{
		Model:     "claude-3-7",
		Messages:  []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Reasoning: &model.Reasoning{BudgetTokens: 12000},
		Thinking:  json.RawMessage(`{"type":"enabled","budget_tokens":2048,"interleaved_thinking":true}`),
	}
	body, _ := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-7"})
	if !strings.Contains(string(body), `"budget_tokens":12000`) {
		t.Fatalf("unified Reasoning must override the legacy blob, got %s", body)
	}
	if strings.Contains(string(body), `"interleaved_thinking"`) {
		t.Fatalf("explicit unified Reasoning is opt-in to lossy synthesis; legacy extension fields should drop, got %s", body)
	}
}

// Cross-protocol: an OpenAI client that only sets reasoning_effort gets a
// derived budget when routed to an Anthropic upstream.
func TestStandardToAnthropic_CrossProtocol_OpenAIEffortDerivesBudget(t *testing.T) {
	effort := "high"
	std := &model.StandardRequest{
		Model:           "claude-3-7",
		Messages:        []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		ReasoningEffort: &effort, // OpenAI-style legacy field
	}
	body, _ := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-7"})
	if !strings.Contains(string(body), `"budget_tokens":16384`) {
		t.Fatalf("OpenAI effort=high should derive 16384 budget for Anthropic, got %s", body)
	}
}

// Cross-protocol: a Gemini client's ThinkingBudget round-trips to Anthropic.
func TestStandardToAnthropic_CrossProtocol_GeminiBudgetPassesThrough(t *testing.T) {
	budget := 6000
	std := &model.StandardRequest{
		Model:          "claude-3-7",
		Messages:       []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		ThinkingBudget: &budget, // Gemini-style legacy field
	}
	body, _ := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-7"})
	if !strings.Contains(string(body), `"budget_tokens":6000`) {
		t.Fatalf("Gemini ThinkingBudget should round-trip to Anthropic verbatim, got %s", body)
	}
}

func TestStandardToAnthropic_NoReasoningOmitsField(t *testing.T) {
	std := &model.StandardRequest{
		Model:    "claude-3-7",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	body, _ := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-7"})
	if strings.Contains(string(body), `"thinking"`) {
		t.Fatalf("anthropic body must omit thinking when caller didn't ask for it, got %s", body)
	}
}

// --- StandardToGemini ----------------------------------------------------

func TestStandardToGemini_UnifiedBudgetBuildsThinkingConfig(t *testing.T) {
	std := &model.StandardRequest{
		Model:     "gemini-2.5-flash",
		Messages:  []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Reasoning: &model.Reasoning{BudgetTokens: 4096},
	}
	body, err := StandardToGemini(std, Options{UpstreamModel: "gemini-2.5-flash"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"thinkingConfig":{"thinkingBudget":4096}`) {
		t.Fatalf("expected gemini thinkingConfig, got %s", body)
	}
}

func TestStandardToGemini_UnifiedEffortDerivesBudget(t *testing.T) {
	std := &model.StandardRequest{
		Model:     "gemini-2.5-flash",
		Messages:  []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Reasoning: &model.Reasoning{Effort: "minimal"},
	}
	body, _ := StandardToGemini(std, Options{UpstreamModel: "gemini-2.5-flash"})
	if !strings.Contains(string(body), `"thinkingBudget":1024`) {
		t.Fatalf("expected effort=minimal to derive 1024 budget, got %s", body)
	}
}

func TestStandardToGemini_LegacyThinkingBudget(t *testing.T) {
	budget := 6000
	std := &model.StandardRequest{
		Model:          "gemini-2.5-flash",
		Messages:       []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		ThinkingBudget: &budget,
	}
	body, _ := StandardToGemini(std, Options{UpstreamModel: "gemini-2.5-flash"})
	if !strings.Contains(string(body), `"thinkingBudget":6000`) {
		t.Fatalf("legacy ThinkingBudget must still be honoured, got %s", body)
	}
}

// --- ResolveReasoning precedence -----------------------------------------

func TestResolveReasoning_PrefersUnifiedOverLegacy(t *testing.T) {
	effort := "low"
	budget := 999
	std := &model.StandardRequest{
		Reasoning:       &model.Reasoning{Effort: "high", BudgetTokens: 12000},
		ReasoningEffort: &effort,
		ThinkingBudget:  &budget,
	}
	got := std.ResolveReasoning()
	if got == nil {
		t.Fatal("expected non-nil")
	}
	if got.Effort != "high" {
		t.Errorf("Effort: want unified high, got %q", got.Effort)
	}
	if got.BudgetTokens != 12000 {
		t.Errorf("BudgetTokens: want unified 12000, got %d", got.BudgetTokens)
	}
}

func TestResolveReasoning_FillsMissingDimensionFromLegacy(t *testing.T) {
	effort := "medium"
	std := &model.StandardRequest{
		Reasoning:       &model.Reasoning{BudgetTokens: 5000},
		ReasoningEffort: &effort, // unified Effort empty → take from legacy
	}
	got := std.ResolveReasoning()
	if got == nil || got.Effort != "medium" || got.BudgetTokens != 5000 {
		t.Fatalf("expected merged Reasoning, got %+v", got)
	}
}

func TestResolveReasoning_AnthropicLegacyThinkingBlob(t *testing.T) {
	std := &model.StandardRequest{
		Thinking: json.RawMessage(`{"type":"enabled","budget_tokens":3000}`),
	}
	got := std.ResolveReasoning()
	if got == nil || got.BudgetTokens != 3000 {
		t.Fatalf("expected anthropic-style Thinking blob to populate BudgetTokens, got %+v", got)
	}
}

func TestResolveReasoning_DisabledThinkingIgnored(t *testing.T) {
	std := &model.StandardRequest{
		Thinking: json.RawMessage(`{"type":"disabled"}`),
	}
	if got := std.ResolveReasoning(); got != nil {
		t.Fatalf("expected nil for disabled thinking, got %+v", got)
	}
}

func TestResolveReasoning_ReturnsNilWhenNothingSet(t *testing.T) {
	std := &model.StandardRequest{}
	if got := std.ResolveReasoning(); got != nil {
		t.Fatalf("expected nil, got %+v", got)
	}
}
