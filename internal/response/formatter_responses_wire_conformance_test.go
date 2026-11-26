package response

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-25 wire-shape conformance for OpenAI Responses API
// non-streaming responses. Same pattern as the other suites.
//
// Real OpenAI Responses (`/v1/responses`) non-stream response always emits:
//   - id, object="response", created_at (unix int), status, model, output, usage
//   - usage.{input_tokens, output_tokens, total_tokens}
//   - usage.input_tokens_details (always present, sub-key cached_tokens=0 default)
//   - usage.output_tokens_details (always present, sub-key reasoning_tokens=0 default)
//
// SDKs (openai-python, openclaw, codex CLI) build pydantic models with
// these as required-or-nullable; absent keys trip strict validation.

func TestResponsesFormatter_AlwaysEmitsCreatedAt(t *testing.T) {
	f := NewResponsesFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	if _, present := parsed["created_at"]; !present {
		t.Fatalf("created_at field must always be present; raw=%s", data)
	}
	if v, ok := parsed["created_at"].(float64); !ok || v <= 0 {
		t.Errorf("created_at must be positive int; got %v (type=%T); raw=%s", parsed["created_at"], parsed["created_at"], data)
	}
}

func TestResponsesFormatter_AlwaysEmitsObjectResponse(t *testing.T) {
	f := NewResponsesFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	if v, _ := parsed["object"].(string); v != "response" {
		t.Errorf(`object must be "response"; got %v`, parsed["object"])
	}
}

func TestResponsesFormatter_UsageInputTokensDetailsAlwaysPresent(t *testing.T) {
	// Real Responses API always emits usage.input_tokens_details, even
	// when cached_tokens is 0. Currently the formatter only allocates
	// when CachedTokens > 0, so SDKs that read
	// resp.usage.input_tokens_details.cached_tokens get None.
	f := NewResponsesFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	usage, ok := parsed["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage not an object; raw=%s", data)
	}
	if _, present := usage["input_tokens_details"]; !present {
		t.Fatalf("usage.input_tokens_details must always be present; raw=%s", data)
	}
	if details, ok := usage["input_tokens_details"].(map[string]any); ok {
		if _, present := details["cached_tokens"]; !present {
			t.Errorf("usage.input_tokens_details.cached_tokens must always be present (0 OK); raw=%s", data)
		}
	}
}

func TestResponsesFormatter_UsageOutputTokensDetailsAlwaysPresent(t *testing.T) {
	// Real Responses API also emits usage.output_tokens_details with
	// reasoning_tokens — even on non-reasoning models the field exists
	// as 0. Currently the formatter has no field for it at all.
	f := NewResponsesFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	usage, ok := parsed["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage not an object; raw=%s", data)
	}
	if _, present := usage["output_tokens_details"]; !present {
		t.Fatalf("usage.output_tokens_details must always be present; raw=%s", data)
	}
	if details, ok := usage["output_tokens_details"].(map[string]any); ok {
		if _, present := details["reasoning_tokens"]; !present {
			t.Errorf("usage.output_tokens_details.reasoning_tokens must always be present (0 OK); raw=%s", data)
		}
	}
}

func TestResponsesFormatter_OutputItemHasIDAndStatus(t *testing.T) {
	// Each item in `output` array MUST carry id, type, status — real
	// Responses API always emits these. Codex CLI / openclaw consume
	// the `id` per item for downstream addressing.
	f := NewResponsesFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)
	output, ok := parsed["output"].([]any)
	if !ok || len(output) == 0 {
		t.Fatalf("output array missing or empty; raw=%s", data)
	}
	for i, item := range output {
		it := item.(map[string]any)
		for _, k := range []string{"id", "type", "status"} {
			if _, present := it[k]; !present {
				t.Errorf("output[%d].%s missing; raw=%s", i, k, data)
			}
		}
	}
}

func TestResponsesFormatter_FullWireShape_TerminalMessage(t *testing.T) {
	f := NewResponsesFormatter()
	data, err := f.FormatResponse(testStdResponse())
	if err != nil {
		t.Fatal(err)
	}
	parsed := decodeFormatterOutput(t, data)

	for _, k := range []string{"id", "object", "created_at", "status", "model", "output", "usage"} {
		if _, present := parsed[k]; !present {
			t.Errorf("missing top-level field %q; raw=%s", k, data)
		}
	}
	usage := parsed["usage"].(map[string]any)
	for _, k := range []string{"input_tokens", "output_tokens", "total_tokens", "input_tokens_details", "output_tokens_details"} {
		if _, present := usage[k]; !present {
			t.Errorf("usage.%s missing; raw=%s", k, data)
		}
	}
}

func TestResponsesFormatter_ToolUseOnly_ContentNullableSemantics(t *testing.T) {
	// When the response is purely a tool/function call, the message
	// item in output must still be well-formed. This is the analog of
	// OpenAI's content=null for tool_use; for Responses API, function
	// calls live in their own output items.
	f := NewResponsesFormatter()
	std := &model.StandardResponse{
		ID:    "resp-tool",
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
	output := parsed["output"].([]any)
	hasFunctionCall := false
	for _, item := range output {
		it := item.(map[string]any)
		if it["type"] == "function_call" {
			hasFunctionCall = true
			for _, k := range []string{"id", "call_id", "name", "arguments"} {
				if _, present := it[k]; !present {
					t.Errorf("function_call item missing %q; raw=%s", k, data)
				}
			}
		}
	}
	if !hasFunctionCall {
		t.Errorf("expected function_call item in output; raw=%s", data)
	}
}
