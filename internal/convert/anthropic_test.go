package convert

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestStandardToAnthropic_NilReturnsError(t *testing.T) {
	if _, err := StandardToAnthropic(nil, Options{}); err == nil {
		t.Fatal("expected error for nil StandardRequest")
	}
}

func TestStandardToAnthropic_AppliesTransitionalDefaultWhenCatalogUnknown(t *testing.T) {
	// Client didn't send max_tokens AND ModelCatalog didn't carry MaxOutput
	// for this upstream — fall back to the 8192 transitional cap.
	std := &model.StandardRequest{Model: "claude"}
	body, err := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-5-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got["max_tokens"].(float64) != float64(TransitionalAnthropicMaxTokens()) {
		t.Errorf("expected transitional max_tokens=%d, got %v", TransitionalAnthropicMaxTokens(), got["max_tokens"])
	}
}

func TestStandardToAnthropic_PreservesUserMaxTokens(t *testing.T) {
	// Client supplied max_tokens — must be passed through verbatim regardless
	// of UpstreamMaxOutput. The gateway should not override what the client
	// explicitly asked for (even if the catalog value is larger).
	std := &model.StandardRequest{MaxTokens: 256}
	body, _ := StandardToAnthropic(std, Options{
		UpstreamModel:     "claude",
		UpstreamMaxOutput: 64000, // explicit > catalog; client wins
	})
	if !strings.Contains(string(body), `"max_tokens":256`) {
		t.Errorf("expected max_tokens preserved, got %s", body)
	}
}

func TestStandardToAnthropic_CapsAtModelMaxOutputWhenSmaller(t *testing.T) {
	// Client didn't send max_tokens and ModelCatalog says model tops at 4096
	// (e.g. Claude 3 Haiku) — must respect the lower model cap rather than
	// blindly sending the 8192 transitional default and getting 400 from
	// Anthropic for exceeding the model's hard limit.
	std := &model.StandardRequest{Model: "claude-3-haiku"}
	body, _ := StandardToAnthropic(std, Options{
		UpstreamModel:     "claude-3-haiku",
		UpstreamMaxOutput: 4096,
	})
	if !strings.Contains(string(body), `"max_tokens":4096`) {
		t.Errorf("expected max_tokens capped at model max 4096, got %s", body)
	}
}

func TestStandardToAnthropic_UsesTransitionalWhenCatalogLarger(t *testing.T) {
	// Client didn't send max_tokens and the model supports 64K — we still
	// only fill 8192 (the transitional cap), NOT the model's full max.
	// Going to 64K would re-introduce the OpenRouter budget-reservation
	// trap on our quota pre-reserve path. The model can output more if
	// the client explicitly asks for it.
	std := &model.StandardRequest{Model: "claude-3-7-sonnet"}
	body, _ := StandardToAnthropic(std, Options{
		UpstreamModel:     "claude-3-7-sonnet",
		UpstreamMaxOutput: 64000,
	})
	if !strings.Contains(string(body), `"max_tokens":`+itoaTest(TransitionalAnthropicMaxTokens())) {
		t.Errorf("expected max_tokens=%d (transitional cap), got %s", TransitionalAnthropicMaxTokens(), body)
	}
}

func TestSetTransitionalAnthropicMaxTokens_OverridesFallback(t *testing.T) {
	// Verify the yaml-driven override actually changes the fallback value
	// when client + catalog both omit max_tokens.
	original := TransitionalAnthropicMaxTokens()
	defer SetTransitionalAnthropicMaxTokens(original)

	SetTransitionalAnthropicMaxTokens(16384)
	if got := TransitionalAnthropicMaxTokens(); got != 16384 {
		t.Fatalf("override didn't take: got %d, want 16384", got)
	}

	std := &model.StandardRequest{Model: "claude"}
	body, _ := StandardToAnthropic(std, Options{UpstreamModel: "claude"})
	if !strings.Contains(string(body), `"max_tokens":16384`) {
		t.Errorf("StandardToAnthropic should see the override, got %s", body)
	}

	// Non-positive override is a no-op (keeps current).
	SetTransitionalAnthropicMaxTokens(0)
	if got := TransitionalAnthropicMaxTokens(); got != 16384 {
		t.Errorf("override of 0 should be ignored, got %d", got)
	}
	SetTransitionalAnthropicMaxTokens(-5)
	if got := TransitionalAnthropicMaxTokens(); got != 16384 {
		t.Errorf("override of negative should be ignored, got %d", got)
	}
}

// itoaTest is a local int→string helper to keep the test file dependency-free.
func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for n > 0 {
		pos--
		buf[pos] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[pos:])
}

func TestStandardToAnthropic_ExtractsSystemFromMessages(t *testing.T) {
	std := &model.StandardRequest{
		Messages: []model.StandardMessage{
			{Role: "system", Content: json.RawMessage(`"you are helpful"`)},
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
	body, err := StandardToAnthropic(std, Options{UpstreamModel: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if !strings.Contains(s, `"system":"you are helpful"`) {
		t.Errorf("expected system field hoisted, got %s", s)
	}
	// system message must NOT appear in messages array
	type wire struct {
		Messages []model.StandardMessage `json:"messages"`
	}
	var w wire
	if err := json.Unmarshal(body, &w); err != nil {
		t.Fatal(err)
	}
	for _, m := range w.Messages {
		if m.Role == "system" {
			t.Errorf("system message should be removed from messages, got %+v", m)
		}
	}
}

// 2026-05-26 #57: this test originally pinned the BUG (only the last
// system message survived). The bug silently dropped the first system
// — typically the persona/role definition — which broke safety
// constraints and persona behaviour when an OpenAI client interleaved
// multiple system messages. Renamed + assertions updated to pin the
// correct contract: every system message is preserved in original
// order, joined with "\n\n" for plain-string cases.
func TestStandardToAnthropic_MultipleSystemMessagesAllPreserved(t *testing.T) {
	std := &model.StandardRequest{
		Messages: []model.StandardMessage{
			{Role: "system", Content: json.RawMessage(`"first"`)},
			{Role: "user", Content: json.RawMessage(`"hi"`)},
			{Role: "system", Content: json.RawMessage(`"second"`)},
		},
	}
	body, _ := StandardToAnthropic(std, Options{UpstreamModel: "claude"})
	if !strings.Contains(string(body), `"system":"first\n\nsecond"`) {
		t.Errorf("expected both system messages joined with \\n\\n, got %s", body)
	}
}

func TestStandardToAnthropic_ConvertsToolsList(t *testing.T) {
	std := &model.StandardRequest{
		Tools: []model.StandardTool{{
			Type: "function",
			Function: model.ToolFunction{
				Name:        "get_weather",
				Description: "lookup weather",
				Parameters:  json.RawMessage(`{"type":"object"}`),
			},
		}},
	}
	body, _ := StandardToAnthropic(std, Options{UpstreamModel: "claude"})
	if !strings.Contains(string(body), `"tools":`) {
		t.Errorf("expected tools to be present, got %s", body)
	}
}

func TestStandardToAnthropic_SanitizesToolNamesConsistently(t *testing.T) {
	std := &model.StandardRequest{
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`"weather in SF?"`),
		}},
		Tools: []model.StandardTool{{
			Type: "function",
			Function: model.ToolFunction{
				Name:       "weather.lookup/v1",
				Parameters: json.RawMessage(`{"properties":{"city":{"type":"string"}}}`),
			},
		}},
		ToolChoice: json.RawMessage(`{"type":"function","function":{"name":"weather.lookup/v1"}}`),
	}
	body, err := StandardToAnthropic(std, Options{UpstreamModel: "claude"})
	if err != nil {
		t.Fatalf("StandardToAnthropic: %v", err)
	}
	s := string(body)
	if strings.Contains(s, "weather.lookup/v1") {
		t.Fatalf("raw OpenAI tool name should not be sent to Anthropic, got %s", s)
	}
	if !strings.Contains(s, `"name":"weather_lookup_v1"`) {
		t.Fatalf("expected sanitized tool name in tools/tool_choice, got %s", s)
	}
	if !strings.Contains(s, `"input_schema":{"properties":{"city":{"type":"string"}},"type":"object"}`) {
		t.Fatalf("expected input_schema type default, got %s", s)
	}
}

func TestStandardToAnthropic_DefaultsMissingInputSchema(t *testing.T) {
	std := &model.StandardRequest{
		Tools: []model.StandardTool{{
			Type:     "function",
			Function: model.ToolFunction{Name: "lookup"},
		}},
	}
	body, err := StandardToAnthropic(std, Options{UpstreamModel: "claude"})
	if err != nil {
		t.Fatalf("StandardToAnthropic: %v", err)
	}
	if !strings.Contains(string(body), `"input_schema":{"type":"object","properties":{}}`) {
		t.Fatalf("expected default input_schema object, got %s", body)
	}
}

func TestStandardToAnthropic_MapsParallelToolCallsFalse(t *testing.T) {
	parallel := false
	std := &model.StandardRequest{
		ParallelToolCalls: &parallel,
		ToolChoice:        json.RawMessage(`"auto"`),
	}
	body, err := StandardToAnthropic(std, Options{UpstreamModel: "claude"})
	if err != nil {
		t.Fatalf("StandardToAnthropic: %v", err)
	}
	s := string(body)
	if !strings.Contains(s, `"tool_choice":{"type":"auto","disable_parallel_tool_use":true}`) {
		t.Fatalf("expected Anthropic serial tool-use mapping, got %s", s)
	}
}

func TestStandardToAnthropic_MapsUserToAnthropicMetadataUserID(t *testing.T) {
	std := &model.StandardRequest{
		User:     "user-123",
		Metadata: map[string]string{"trace": "do-not-forward", "user_id": "fallback"},
	}
	body, err := StandardToAnthropic(std, Options{UpstreamModel: "claude"})
	if err != nil {
		t.Fatalf("StandardToAnthropic: %v", err)
	}
	s := string(body)
	if !strings.Contains(s, `"metadata":{"user_id":"user-123"}`) {
		t.Fatalf("expected only official metadata.user_id to be forwarded, got %s", s)
	}
	if strings.Contains(s, "do-not-forward") {
		t.Fatalf("arbitrary metadata must not be forwarded to Anthropic, got %s", s)
	}
}

func TestStandardToAnthropic_PassesThroughThinkingAndStop(t *testing.T) {
	std := &model.StandardRequest{
		Stop:     []string{"END"},
		Thinking: json.RawMessage(`{"type":"enabled","budget_tokens":1024}`),
	}
	body, _ := StandardToAnthropic(std, Options{UpstreamModel: "claude"})
	s := string(body)
	if !strings.Contains(s, `"stop_sequences":["END"]`) {
		t.Errorf("expected stop renamed to stop_sequences, got %s", s)
	}
	if !strings.Contains(s, `"thinking":{"type":"enabled","budget_tokens":1024}`) {
		t.Errorf("expected thinking passthrough, got %s", s)
	}
}
