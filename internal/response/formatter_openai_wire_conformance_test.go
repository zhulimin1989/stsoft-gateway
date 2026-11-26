package response

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-25 wire-shape conformance for OpenAI Chat Completions
// non-streaming responses. Same pattern as the Anthropic suite.
//
// OpenAI's official non-streaming response always includes:
//   - id, object="chat.completion", created (unix ts), model
//   - choices[].{index, message, finish_reason, logprobs}
//   - choices[].message.{role, content} (content=null OK on tool_use)
//   - usage.{prompt_tokens, completion_tokens, total_tokens}
//
// The Python openai SDK and other clients build their internal pydantic
// model with `created: int` required and `logprobs: Optional[X]`
// present-but-nullable. Field absence trips strict mode / type
// inference and downstream SDK code that indexes the field.
//
// Today's static analysis of formatter_openai.go (which is a direct
// json.Marshal(StandardResponse)) shows StandardResponse has NO
// `Created` field at all, and StandardChoice has NO `logprobs` field
// either. StandardMessage.Content has omitempty so tool_use-only
// assistant messages drop the content key entirely (real API: null).

func TestOpenAIFormatter_AlwaysEmitsCreated(t *testing.T) {
	f := NewOpenAIFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	if _, present := parsed["created"]; !present {
		t.Fatalf("created field must always be present (real OpenAI emits unix ts); raw=%s", data)
	}
	if v, ok := parsed["created"].(float64); !ok || v <= 0 {
		t.Errorf("created must be a positive number; got %v (type=%T); raw=%s", parsed["created"], parsed["created"], data)
	}
}

func TestOpenAIFormatter_AlwaysEmitsObject(t *testing.T) {
	f := NewOpenAIFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	if v, _ := parsed["object"].(string); v != "chat.completion" {
		t.Errorf(`object must be "chat.completion"; got %v; raw=%s`, parsed["object"], data)
	}
}

func TestOpenAIFormatter_ChoicesEmitLogprobs(t *testing.T) {
	// Real OpenAI emits logprobs: null when not requested. SDK reads
	// resp.choices[0].logprobs and expects either an object or null,
	// not the field being absent.
	f := NewOpenAIFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	choices, ok := parsed["choices"].([]any)
	if !ok || len(choices) == 0 {
		t.Fatalf("choices array missing; raw=%s", data)
	}
	for i, c := range choices {
		ch := c.(map[string]any)
		if _, present := ch["logprobs"]; !present {
			t.Errorf("choices[%d].logprobs key must be present (null OK); raw=%s", i, data)
		}
	}
}

func TestOpenAIFormatter_ToolUseOnly_MessageContentIsNull(t *testing.T) {
	// When the assistant message is purely tool_calls (no text), real
	// OpenAI emits `content: null`, not absent. The Python SDK accesses
	// `message.content` directly; absence vs null produces different
	// runtime types in many SDKs.
	f := NewOpenAIFormatter()
	std := &model.StandardResponse{
		ID:    "chatcmpl-tooluse",
		Model: "gpt-4o",
		Choices: []model.StandardChoice{{
			Index:        0,
			FinishReason: "tool_calls",
			Message: model.StandardMessage{
				Role: "assistant",
				ToolCalls: []model.ToolCall{{
					ID:       "call_1",
					Type:     "function",
					Function: model.FunctionCall{Name: "get_weather", Arguments: `{"city":"Tokyo"}`},
				}},
			},
		}},
	}
	data, err := f.FormatResponse(std)
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	choices := parsed["choices"].([]any)
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	if _, present := msg["content"]; !present {
		t.Fatalf("message.content key must be present (null OK on tool_use-only); raw=%s", data)
	}
}

func TestOpenAIFormatter_FullWireShape_TerminalMessage(t *testing.T) {
	f := NewOpenAIFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)

	for _, k := range []string{"id", "object", "created", "model", "choices", "usage"} {
		if _, present := parsed[k]; !present {
			t.Errorf("missing top-level field %q; raw=%s", k, data)
		}
	}
	choices, ok := parsed["choices"].([]any)
	if !ok || len(choices) == 0 {
		t.Fatalf("choices missing or empty; raw=%s", data)
	}
	for i, c := range choices {
		ch := c.(map[string]any)
		for _, k := range []string{"index", "message", "finish_reason", "logprobs"} {
			if _, present := ch[k]; !present {
				t.Errorf("choices[%d].%s missing; raw=%s", i, k, data)
			}
		}
		msg := ch["message"].(map[string]any)
		if _, present := msg["role"]; !present {
			t.Errorf("choices[%d].message.role missing; raw=%s", i, data)
		}
		if _, present := msg["content"]; !present {
			t.Errorf("choices[%d].message.content missing (null OK); raw=%s", i, data)
		}
	}
	usage, ok := parsed["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage not an object; raw=%s", data)
	}
	for _, k := range []string{"prompt_tokens", "completion_tokens", "total_tokens"} {
		if _, present := usage[k]; !present {
			t.Errorf("usage.%s missing; raw=%s", k, data)
		}
	}
}

func TestOpenAIFormatter_UsageDetailsAlwaysPresent(t *testing.T) {
	// Modern OpenAI API always emits prompt_tokens_details and
	// completion_tokens_details on responses (even when their nested
	// values are 0). SDKs that read resp.usage.prompt_tokens_details.cached_tokens
	// expect the parent object to exist.
	f := NewOpenAIFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	usage := parsed["usage"].(map[string]any)
	if _, present := usage["prompt_tokens_details"]; !present {
		t.Errorf("usage.prompt_tokens_details key missing (must always present, sub-keys may be 0); raw=%s", data)
	}
	if _, present := usage["completion_tokens_details"]; !present {
		t.Errorf("usage.completion_tokens_details key missing; raw=%s", data)
	}
	// And nested cached_tokens / reasoning_tokens default 0.
	if details, ok := usage["prompt_tokens_details"].(map[string]any); ok {
		if _, present := details["cached_tokens"]; !present {
			t.Errorf("usage.prompt_tokens_details.cached_tokens missing; raw=%s", data)
		}
	}
	if details, ok := usage["completion_tokens_details"].(map[string]any); ok {
		if _, present := details["reasoning_tokens"]; !present {
			t.Errorf("usage.completion_tokens_details.reasoning_tokens missing; raw=%s", data)
		}
	}
}

// ----------------------------------------------------------------------
// Streaming final-usage-chunk conformance (2026-05-25)
// ----------------------------------------------------------------------
//
// Background: prior conformance covered non-streaming FormatResponse and
// proved usage.prompt_tokens_details / completion_tokens_details are
// always emitted there (TestOpenAIFormatter_UsageDetailsAlwaysPresent
// above). The streaming SSE path uses a SEPARATE wire struct —
// openAIChunkUsageWire / openAIPromptTokensDetailsWire /
// openAICompletionTokensDetailsWire — that was NOT pinned by any
// conformance assertion. These tests close that gap.
//
// OpenAI official spec for /v1/chat/completions stream + stream_options.
// include_usage=true: the LAST data chunk before [DONE] carries a usage
// object with the same shape as the non-streaming response. Quoting the
// prompt-caching docs:
//
//   "All requests, including those with fewer than 1024 tokens, will
//    display a cached_tokens field of the usage.prompt_tokens_details
//    object indicating how many of the prompt tokens were a cache hit.
//    For requests under 1024 tokens, cached_tokens will be zero."
//
// Source: cookbook.openai.com/examples/prompt_caching101 + the actual
// API behavior verified against api.openai.com 2026-05-25.
//
// The realistic OpenAI streaming final-usage chunk wire shape (from
// official wire — NOT hand-assembled):
//
//   data: {"id":"chatcmpl-...","object":"chat.completion.chunk",
//          "created":1710000000,"model":"gpt-4o","choices":[],
//          "usage":{"prompt_tokens":10,"completion_tokens":5,
//                   "total_tokens":15,
//                   "prompt_tokens_details":{"cached_tokens":0,
//                                            "audio_tokens":0},
//                   "completion_tokens_details":{"reasoning_tokens":0,
//                                                "audio_tokens":0,
//                                                "accepted_prediction_tokens":0,
//                                                "rejected_prediction_tokens":0}}}
//
// The two cases below cover both cached>0 (real cache hit) and cached=0
// (no hit). Both must emit the parent objects + the leaf cached_tokens /
// reasoning_tokens keys — clients that index resp.usage.
// prompt_tokens_details.cached_tokens expect the path to exist.

// chunkUsage extracts the `usage` object from a FormatEvent JSON
// response. Test helper to avoid type-asserting in every test.
func chunkUsage(t *testing.T, data []byte) map[string]any {
	t.Helper()
	if !bytes.HasPrefix(data, []byte("data: ")) {
		t.Fatalf("FormatEvent output missing SSE 'data: ' prefix: %s", data)
	}
	jsonPart := bytes.TrimSpace(bytes.TrimPrefix(data, []byte("data: ")))
	var parsed map[string]any
	if err := json.Unmarshal(jsonPart, &parsed); err != nil {
		t.Fatalf("FormatEvent invalid JSON: %v\nraw=%s", err, jsonPart)
	}
	usage, ok := parsed["usage"].(map[string]any)
	if !ok {
		t.Fatalf("chunk missing usage object; raw=%s", jsonPart)
	}
	return usage
}

func TestOpenAIChunkUsageWire_AlwaysEmitsPromptTokensDetails_CachedZero(t *testing.T) {
	f := NewOpenAIFormatter()
	// Non-cache-hit case: cached_tokens=0. OpenAI spec says the parent
	// object + the leaf key must both still appear.
	event := &model.StandardStreamEvent{
		ID:     "chatcmpl-zero-cache",
		Model:  "gpt-4o",
		Object: "chat.completion.chunk",
		Usage: &model.StandardUsage{
			PromptTokens:     10,
			CompletionTokens: 5,
			TotalTokens:      15,
			// PromptTokensDetails intentionally nil — represents the
			// upstream returning `prompt_tokens_details: {cached_tokens: 0}`
			// (the OpenAI default for sub-1024-token prompts).
		},
	}
	data, err := f.FormatEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	usage := chunkUsage(t, data)

	details, present := usage["prompt_tokens_details"]
	if !present {
		t.Fatalf("usage.prompt_tokens_details MUST be present even when cached_tokens=0 (OpenAI streaming spec); raw=%s", data)
	}
	detailsMap, ok := details.(map[string]any)
	if !ok {
		t.Fatalf("usage.prompt_tokens_details must be object, got %T; raw=%s", details, data)
	}
	if _, present := detailsMap["cached_tokens"]; !present {
		t.Fatalf("usage.prompt_tokens_details.cached_tokens MUST be present (sub-key) even when 0; raw=%s", data)
	}
}

func TestOpenAIChunkUsageWire_AlwaysEmitsCompletionTokensDetails_ReasoningZero(t *testing.T) {
	f := NewOpenAIFormatter()
	event := &model.StandardStreamEvent{
		ID:     "chatcmpl-zero-reasoning",
		Model:  "gpt-4o",
		Object: "chat.completion.chunk",
		Usage: &model.StandardUsage{
			PromptTokens:     10,
			CompletionTokens: 5,
			TotalTokens:      15,
			// CompletionTokensDetails nil — represents non-reasoning model
			// (gpt-4o etc) where reasoning_tokens is always 0.
		},
	}
	data, err := f.FormatEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	usage := chunkUsage(t, data)

	details, present := usage["completion_tokens_details"]
	if !present {
		t.Fatalf("usage.completion_tokens_details MUST be present even when reasoning_tokens=0 (OpenAI streaming spec); raw=%s", data)
	}
	detailsMap, ok := details.(map[string]any)
	if !ok {
		t.Fatalf("usage.completion_tokens_details must be object, got %T; raw=%s", details, data)
	}
	if _, present := detailsMap["reasoning_tokens"]; !present {
		t.Fatalf("usage.completion_tokens_details.reasoning_tokens MUST be present (sub-key) even when 0; raw=%s", data)
	}
}

// Cache-hit case verifies the existing happy path still works after the
// always-emit fix doesn't regress when cached_tokens > 0.
func TestOpenAIChunkUsageWire_EmitsPromptTokensDetails_CachedNonZero(t *testing.T) {
	f := NewOpenAIFormatter()
	event := &model.StandardStreamEvent{
		ID:     "chatcmpl-cache-hit",
		Model:  "gpt-4o",
		Object: "chat.completion.chunk",
		Usage: &model.StandardUsage{
			PromptTokens:     2006,
			CompletionTokens: 300,
			TotalTokens:      2306,
			PromptTokensDetails: &model.StandardPromptTokenDetails{
				CachedTokens: 1920,
			},
		},
	}
	data, err := f.FormatEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	usage := chunkUsage(t, data)
	detailsMap, ok := usage["prompt_tokens_details"].(map[string]any)
	if !ok {
		t.Fatalf("cached>0 case: prompt_tokens_details must be present; raw=%s", data)
	}
	// JSON numbers decode as float64 by default; that's fine here.
	if v, _ := detailsMap["cached_tokens"].(float64); v != 1920 {
		t.Fatalf("cached_tokens=%v, want 1920; raw=%s", detailsMap["cached_tokens"], data)
	}
}

// Defensive: round-trip the marshalled JSON back through the parser and
// assert it doesn't break. Catches a future change that emits a
// malformed JSON shape (e.g. invalid Unicode in id, control chars in
// model name, etc.). The OpenAI SDK does this implicitly when it builds
// the pydantic model; an unparseable body crashes the SDK without
// surfacing the malformed bytes.
func TestOpenAIFormatter_OutputIsValidJSON(t *testing.T) {
	f := NewOpenAIFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	var roundTripped any
	if err := json.Unmarshal(data, &roundTripped); err != nil {
		t.Fatalf("formatter produced invalid JSON: %v\nraw=%s", err, data)
	}
}

// ----------------------------------------------------------------------
// 2026-05-26 wire-shape conformance, additional coverage:
//   - choices[].message.refusal  (GPT-5+; null when not refused)
//   - top-level system_fingerprint  (Chat Completions spec)
//   - top-level service_tier  (when service_tier param sent / project tier)
//
// The Python openai SDK's ChatCompletionMessage carries `refusal:
// Optional[str]` as a declared (non-extra) attribute since 1.40+ — when the
// gateway emits a message body that omits the key entirely the pydantic
// model coerces it to a default but loses the round-trip ability used by
// downstream code that re-serializes (e.g. stored conversation history).
// system_fingerprint + service_tier are observability/billing surfaces the
// upstream returns; dropping them in transit defeats the seed-determinism
// debugging story and any pricing-tier dashboards on the client side.

func TestOpenAIFormatter_AlwaysEmitsRefusal_NullWhenAbsent(t *testing.T) {
	// Plain assistant text response — no refusal. The key must still be
	// present in choices[].message with a null value.
	f := NewOpenAIFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	choices, ok := parsed["choices"].([]any)
	if !ok || len(choices) == 0 {
		t.Fatalf("choices missing or empty; raw=%s", data)
	}
	msg, ok := choices[0].(map[string]any)["message"].(map[string]any)
	if !ok {
		t.Fatalf("choices[0].message missing; raw=%s", data)
	}
	refusalVal, present := msg["refusal"]
	if !present {
		t.Fatalf("choices[0].message.refusal key must be present (null OK when not refused); raw=%s", data)
	}
	if refusalVal != nil {
		t.Errorf("refusal must be null when assistant did not refuse; got %v; raw=%s", refusalVal, data)
	}
}

func TestOpenAIFormatter_AlwaysEmitsSystemFingerprint_NullWhenAbsent(t *testing.T) {
	// Top-level system_fingerprint key must be present. Real OpenAI emits
	// `"fp_xxx"` when the request actually went through; when the gateway
	// is mid-transform / upstream has no fingerprint, null is the right
	// fallback — but the key must still be there for SDK seed-determinism
	// debugging code paths that read it unconditionally.
	f := NewOpenAIFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	if _, present := parsed["system_fingerprint"]; !present {
		t.Fatalf("top-level system_fingerprint key must be present (null OK when upstream did not supply); raw=%s", data)
	}
}

func TestOpenAIFormatter_AlwaysEmitsServiceTier_NullWhenAbsent(t *testing.T) {
	// service_tier MAY be present per spec, but when service_tier was set
	// on the request the response carries the actually-used tier. Today's
	// wire output drops the key entirely; clients that branch on tier
	// (e.g. cost reporting) lose the signal. Standardize on always-present
	// + null when absent so the field is structurally observable.
	f := NewOpenAIFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	if _, present := parsed["service_tier"]; !present {
		t.Fatalf("top-level service_tier key must be present (null OK when upstream did not supply); raw=%s", data)
	}
}

// The "upstream supplied" path (refusal text actually appears, fingerprint
// echoed back) is covered by adapter-level ParseResponse tests in
// internal/upstream/protocol/chat/openai_test.go — once the
// StandardResponse / StandardMessage first-class fields land. Keeping them
// out of this file avoids breaking compilation during the TDD red phase.
