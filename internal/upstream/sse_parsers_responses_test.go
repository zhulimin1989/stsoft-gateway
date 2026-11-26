package upstream

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// G6 (2026-05-22): OpenAI Responses Native SSE arrives at sse_transport.go's
// per-chunk parseChunk hook via selectStreamParser. Before this fix,
// selectStreamParser had no case for ProtocolOpenAIResponses, fell through
// to parseFallbackStreamChunk, and the three fallback parsers (Anthropic /
// Gemini / OpenAI) recognized neither response.completed's nested
// response.usage block nor response.output_text.delta's top-level delta
// field. Result: rc.InputTokens / OutputTokens / TotalTokens stayed 0 and
// SSEOutputChars stayed 0, breaking UsageEvent billing for Native Responses
// streaming.

// Zhipu GLM and GLM Coding share the OpenAI wire shape — selectStreamParser
// should route them directly to parseOpenAIStreamChunk instead of paying
// the 3x Unmarshal cost in parseFallbackStreamChunk (which tries Anthropic
// → Gemini → OpenAI sequentially). Behaviour-only assertion: confirm
// dispatch produces correct OpenAI-shape token extraction.
func TestSelectStreamParser_RoutesGLMToOpenAIParser(t *testing.T) {
	for _, proto := range []string{bindingspec.OutboundGLM, bindingspec.OutboundGLMCoding} {
		t.Run(proto, func(t *testing.T) {
			parser := selectStreamParser(proto)
			if parser == nil {
				t.Fatalf("expected non-nil parser for %q", proto)
			}
			rc := model.NewRequestContext(60000)
			// OpenAI-shape final chunk (GLM uses this format).
			data := []byte(`{"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":22,"total_tokens":33}}`)
			_ = parser(data, rc)
			if rc.TotalTokens != 33 {
				t.Errorf("%s routed to wrong parser — TotalTokens=%d, want 33", proto, rc.TotalTokens)
			}
			if rc.TokenSource != "provider" {
				t.Errorf("%s — TokenSource=%q, want provider", proto, rc.TokenSource)
			}
		})
	}
}

func TestSelectStreamParser_ReturnsResponsesParserForOpenAIResponsesProtocol(t *testing.T) {
	parser := selectStreamParser(bindingspec.OutboundOpenAIResponses)
	if parser == nil {
		t.Fatal("expected non-nil parser for openai_responses protocol")
	}
	// Sanity: this parser must actually populate usage from a
	// response.completed envelope. The downstream tests below pin the
	// shape; here we just confirm dispatch picks the right function.
	rc := model.NewRequestContext(60000)
	payload := []byte(`{"type":"response.completed","response":{"id":"resp_x","status":"completed","model":"gpt-4o","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}`)
	_ = parser(payload, rc)
	if rc.TotalTokens != 15 {
		t.Fatalf("dispatch routed to wrong parser — TotalTokens=%d, want 15", rc.TotalTokens)
	}
}

// response.output_text.delta carries the per-token text fragments. Parser
// must return the rune count so sse_transport.go's SSEOutputChars
// accumulator can fall back to chars/4 if the stream is interrupted
// before response.completed arrives.
func TestParseOpenAIResponsesStreamChunk_OutputTextDelta(t *testing.T) {
	rc := model.NewRequestContext(60000)
	data := []byte(`{"type":"response.output_text.delta","sequence_number":3,"item_id":"msg_1","content_index":0,"delta":"Hello"}`)

	n := parseOpenAIResponsesStreamChunk(data, rc)

	if n != 5 {
		t.Errorf("expected rune count 5 for 'Hello', got %d", n)
	}
	// Delta events MUST NOT touch token fields — usage only lands on
	// response.completed.
	if rc.TotalTokens != 0 || rc.InputTokens != 0 || rc.OutputTokens != 0 {
		t.Errorf("delta event leaked into token fields: in=%d out=%d total=%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

// CJK rune count check — runes, not bytes (chars/4 estimate goes wildly
// wrong with bytes on multi-byte text).
func TestParseOpenAIResponsesStreamChunk_OutputTextDelta_CJK(t *testing.T) {
	rc := model.NewRequestContext(60000)
	data := []byte(`{"type":"response.output_text.delta","delta":"你好世界"}`)

	n := parseOpenAIResponsesStreamChunk(data, rc)

	if n != 4 {
		t.Errorf("expected rune count 4 for '你好世界', got %d", n)
	}
}

// response.completed is the terminal envelope. Parser must:
//   - extract input/output/total tokens
//   - set TokenSource="provider"
//   - push input_tokens_details.cached_tokens → TokenExtras["cached_tokens"]
//   - push output_tokens_details.reasoning_tokens → TokenExtras["reasoning_tokens"]
//   - capture response.id → rc.ResponseID (session affinity write-back depends on it)
//   - map response.status → rc.FinishReason via mapResponsesStatus
func TestParseOpenAIResponsesStreamChunk_Completed_FullUsage(t *testing.T) {
	rc := model.NewRequestContext(60000)
	data := []byte(`{
		"type": "response.completed",
		"sequence_number": 42,
		"response": {
			"id": "resp_abc123",
			"object": "response",
			"status": "completed",
			"model": "gpt-4o-2024-08-06",
			"usage": {
				"input_tokens": 100,
				"output_tokens": 50,
				"total_tokens": 150,
				"input_tokens_details": {"cached_tokens": 30},
				"output_tokens_details": {"reasoning_tokens": 8}
			}
		}
	}`)

	n := parseOpenAIResponsesStreamChunk(data, rc)

	if n != 0 {
		t.Errorf("completed envelope has no delta text — rune count must be 0, got %d", n)
	}
	if rc.InputTokens != 100 {
		t.Errorf("InputTokens=%d, want 100", rc.InputTokens)
	}
	if rc.OutputTokens != 50 {
		t.Errorf("OutputTokens=%d, want 50", rc.OutputTokens)
	}
	if rc.TotalTokens != 150 {
		t.Errorf("TotalTokens=%d, want 150", rc.TotalTokens)
	}
	if rc.TokenSource != "provider" {
		t.Errorf("TokenSource=%q, want provider", rc.TokenSource)
	}
	if got := rc.TokenExtra("cached_tokens"); got != 30 {
		t.Errorf("cached_tokens=%d, want 30", got)
	}
	if got := rc.TokenExtra("reasoning_tokens"); got != 8 {
		t.Errorf("reasoning_tokens=%d, want 8", got)
	}
	if rc.ResponseID != "resp_abc123" {
		t.Errorf("ResponseID=%q, want resp_abc123", rc.ResponseID)
	}
	if rc.FinishReason != "stop" {
		t.Errorf("FinishReason=%q, want stop (mapResponsesStatus(\"completed\"))", rc.FinishReason)
	}
	if rc.NativeFinishReason != "completed" {
		t.Errorf("NativeFinishReason=%q, want completed (raw status preserved)", rc.NativeFinishReason)
	}
}

// "incomplete" status (max_output_tokens reached) maps to OpenAI "length".
func TestParseOpenAIResponsesStreamChunk_Completed_IncompleteMapsToLength(t *testing.T) {
	rc := model.NewRequestContext(60000)
	data := []byte(`{
		"type": "response.completed",
		"response": {
			"id": "resp_inc",
			"status": "incomplete",
			"model": "gpt-4o",
			"usage": {"input_tokens": 10, "output_tokens": 4096, "total_tokens": 4106}
		}
	}`)

	parseOpenAIResponsesStreamChunk(data, rc)

	if rc.FinishReason != "length" {
		t.Errorf("FinishReason=%q, want length (incomplete → length)", rc.FinishReason)
	}
	if rc.TotalTokens != 4106 {
		t.Errorf("TotalTokens=%d, want 4106", rc.TotalTokens)
	}
}

// response.failed is the terminal-with-error envelope. Parser must set
// FinishReason="error" so the consumer can distinguish a soft-error from
// a stream truncation.
func TestParseOpenAIResponsesStreamChunk_Failed(t *testing.T) {
	rc := model.NewRequestContext(60000)
	data := []byte(`{
		"type": "response.failed",
		"response": {
			"id": "resp_failed",
			"status": "failed",
			"model": "gpt-4o",
			"error": {"code": "server_error", "message": "boom"}
		}
	}`)

	parseOpenAIResponsesStreamChunk(data, rc)

	if rc.FinishReason != "error" {
		t.Errorf("FinishReason=%q, want error", rc.FinishReason)
	}
	if rc.ResponseID != "resp_failed" {
		t.Errorf("ResponseID=%q, want resp_failed", rc.ResponseID)
	}
}

// response.created / response.in_progress are lifecycle events — they
// must NOT clobber rc fields. response.id is fine to capture though
// (some adapters set it here so session-affinity write-back has a value
// even if the stream is cut before completed).
func TestParseOpenAIResponsesStreamChunk_LifecycleEventsArePassiveButCaptureID(t *testing.T) {
	rc := model.NewRequestContext(60000)
	data := []byte(`{
		"type": "response.created",
		"response": {"id": "resp_xyz", "status": "in_progress", "model": "gpt-4o"}
	}`)

	parseOpenAIResponsesStreamChunk(data, rc)

	if rc.TotalTokens != 0 || rc.InputTokens != 0 || rc.OutputTokens != 0 {
		t.Errorf("lifecycle event must not touch tokens; got in=%d out=%d total=%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.FinishReason != "" {
		t.Errorf("lifecycle event must not set FinishReason; got %q", rc.FinishReason)
	}
	// ResponseID capture on created is helpful — pin behaviour either way.
	if rc.ResponseID != "resp_xyz" {
		t.Errorf("ResponseID=%q, want resp_xyz captured from response.created", rc.ResponseID)
	}
}

// Unknown event types (forward-compat for future Responses event kinds
// like response.image_generation_call.*) must be silent — return 0 runes,
// don't touch rc.
func TestParseOpenAIResponsesStreamChunk_UnknownEventType_Silent(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.InputTokens = 99 // sentinel — parser must not clobber
	data := []byte(`{"type":"response.image_generation_call.completed","item_id":"img_1"}`)

	n := parseOpenAIResponsesStreamChunk(data, rc)

	if n != 0 {
		t.Errorf("unknown type must return 0 runes, got %d", n)
	}
	if rc.InputTokens != 99 {
		t.Errorf("unknown type leaked into rc.InputTokens: %d", rc.InputTokens)
	}
}

// Garbage JSON must not panic; return 0 silently.
func TestParseOpenAIResponsesStreamChunk_InvalidJSON_Silent(t *testing.T) {
	rc := model.NewRequestContext(60000)
	data := []byte(`{invalid`)

	n := parseOpenAIResponsesStreamChunk(data, rc)

	if n != 0 {
		t.Errorf("invalid JSON must return 0, got %d", n)
	}
}

// Zero-usage completion still counts as "provider" source — the consumer's
// downstream filter (hasUsageFact) will skip it correctly, but we should
// not falsely report estimated.
func TestParseOpenAIResponsesStreamChunk_Completed_ZeroUsageDoesNotSetSource(t *testing.T) {
	rc := model.NewRequestContext(60000)
	data := []byte(`{
		"type": "response.completed",
		"response": {
			"id": "resp_zero",
			"status": "completed",
			"model": "gpt-4o",
			"usage": {"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}
		}
	}`)

	parseOpenAIResponsesStreamChunk(data, rc)

	// All-zero usage — same convention as the other parsers (only flip
	// TokenSource when we actually got non-zero numbers).
	if rc.TokenSource == "provider" {
		t.Errorf("zero usage should not flip TokenSource to provider; got %q", rc.TokenSource)
	}
}
