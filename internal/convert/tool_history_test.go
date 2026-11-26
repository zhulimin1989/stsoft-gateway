package convert

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// makeStdReqWithToolHistory builds a 4-turn OpenAI-style conversation
// that exercises the assistant-tool-calls + tool-result pattern:
//
//	user      → "weather in SF?"
//	assistant → tool_calls[get_weather(city=SF)]
//	tool      → tool_call_id=call_get_weather, content="sunny"
//	user      → "what about NYC?"
//
// The first three messages cover every tool-history transition that
// caused the regression.
func makeStdReqWithToolHistory() *model.StandardRequest {
	return &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"weather in SF?"`)},
			{
				Role:    "assistant",
				Content: json.RawMessage(`""`),
				ToolCalls: []model.ToolCall{{
					ID:   "call_get_weather",
					Type: "function",
					Function: model.FunctionCall{
						Name:      "get_weather",
						Arguments: `{"city":"SF"}`,
					},
				}},
			},
			{
				Role:       "tool",
				ToolCallID: "call_get_weather",
				Content:    json.RawMessage(`"sunny"`),
			},
			{Role: "user", Content: json.RawMessage(`"what about NYC?"`)},
		},
	}
}

// -------------------- Anthropic --------------------

func TestStandardToAnthropic_ToolHistoryRejectIsAPIError400(t *testing.T) {
	cases := []struct {
		name    string
		message model.StandardMessage
	}{
		{
			name: "assistant tool_calls",
			message: model.StandardMessage{
				Role:    "assistant",
				Content: json.RawMessage(`""`),
				ToolCalls: []model.ToolCall{{
					ID:       "call_get_weather",
					Type:     "function",
					Function: model.FunctionCall{Name: "get_weather", Arguments: `{"city":"SF"}`},
				}},
			},
		},
		{
			name: "role tool",
			message: model.StandardMessage{
				Role:       "tool",
				ToolCallID: "call_get_weather",
				Content:    json.RawMessage(`"sunny"`),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			std := &model.StandardRequest{
				Model:    "claude-3-5-sonnet",
				Messages: []model.StandardMessage{tc.message},
			}

			_, err := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-5-sonnet"})
			assertCrossProtocolToolHistoryRejected(t, err)
		})
	}
}

func TestStandardToAnthropic_OpenAIToolCallsRejectedByDefault(t *testing.T) {
	std := &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "assistant",
			Content: json.RawMessage(`""`),
			ToolCalls: []model.ToolCall{{
				ID:       "call_get_weather",
				Type:     "function",
				Function: model.FunctionCall{Name: "get_weather", Arguments: `{"city":"SF"}`},
			}},
		}},
	}

	_, err := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-5-sonnet"})
	assertCrossProtocolToolHistoryRejected(t, err)
}

func TestStandardToAnthropic_OpenAIRoleToolRejectedByDefault(t *testing.T) {
	std := &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:       "tool",
			ToolCallID: "call_get_weather",
			Content:    json.RawMessage(`"sunny"`),
		}},
	}

	_, err := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-5-sonnet"})
	assertCrossProtocolToolHistoryRejected(t, err)
}

func TestStandardToAnthropic_NativeAnthropicContentPasses(t *testing.T) {
	std := &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"text","text":"hi"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"abc"}}]`),
		}},
	}

	body, err := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-5-sonnet"})
	if err != nil {
		t.Fatalf("StandardToAnthropic: %v", err)
	}
	if !strings.Contains(string(body), `"source":{"type":"base64","media_type":"image/png","data":"abc"}`) {
		t.Fatalf("expected native Anthropic image source preserved, body=%s", body)
	}
}

func TestStandardToAnthropic_PreservesToolCalls(t *testing.T) {
	t.Skip("pending explicit bridge translator; default path must not auto-bridge tool history")

	body, err := StandardToAnthropic(makeStdReqWithToolHistory(), Options{UpstreamModel: "claude-3-5-sonnet"})
	if err != nil {
		t.Fatalf("StandardToAnthropic: %v", err)
	}
	var decoded struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("unmarshal body: %v\nbody=%s", err, body)
	}

	if len(decoded.Messages) != 4 {
		t.Fatalf("expected 4 messages, got %d (%s)", len(decoded.Messages), body)
	}

	// Message [1] assistant must carry a tool_use block.
	if decoded.Messages[1].Role != "assistant" {
		t.Errorf("msg[1] role = %s, want assistant", decoded.Messages[1].Role)
	}
	var asstBlocks []map[string]any
	if err := json.Unmarshal(decoded.Messages[1].Content, &asstBlocks); err != nil {
		t.Fatalf("assistant content not an array: %v\ncontent=%s", err, decoded.Messages[1].Content)
	}
	var sawToolUse bool
	for _, b := range asstBlocks {
		if b["type"] == "tool_use" {
			sawToolUse = true
			if b["id"] != "call_get_weather" {
				t.Errorf("tool_use id = %v, want call_get_weather", b["id"])
			}
			if b["name"] != "get_weather" {
				t.Errorf("tool_use name = %v, want get_weather", b["name"])
			}
			input, ok := b["input"].(map[string]any)
			if !ok || input["city"] != "SF" {
				t.Errorf("tool_use input = %v, want {city:SF}", b["input"])
			}
		}
	}
	if !sawToolUse {
		t.Fatalf("assistant content missing tool_use block: %+v", asstBlocks)
	}

	// Message [2] OpenAI's role=tool must become role=user + tool_result.
	if decoded.Messages[2].Role != "user" {
		t.Errorf("msg[2] role = %s, want user (tool result rides on user)", decoded.Messages[2].Role)
	}
	var toolResultBlocks []map[string]any
	if err := json.Unmarshal(decoded.Messages[2].Content, &toolResultBlocks); err != nil {
		t.Fatalf("tool result content not an array: %v", err)
	}
	if len(toolResultBlocks) != 1 || toolResultBlocks[0]["type"] != "tool_result" {
		t.Fatalf("expected single tool_result block, got %+v", toolResultBlocks)
	}
	if toolResultBlocks[0]["tool_use_id"] != "call_get_weather" {
		t.Errorf("tool_use_id = %v, want call_get_weather", toolResultBlocks[0]["tool_use_id"])
	}
	if toolResultBlocks[0]["content"] != "sunny" {
		t.Errorf("tool_result content = %v, want sunny", toolResultBlocks[0]["content"])
	}
}

func TestStandardToAnthropic_AssistantTextAndToolCallCoexist(t *testing.T) {
	t.Skip("pending explicit bridge translator; default path must not auto-bridge tool history")

	std := &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "assistant",
			Content: json.RawMessage(`"thinking about the weather..."`),
			ToolCalls: []model.ToolCall{{
				ID:       "call_get_weather",
				Function: model.FunctionCall{Name: "get_weather", Arguments: `{"city":"SF"}`},
			}},
		}},
	}
	body, err := StandardToAnthropic(std, Options{UpstreamModel: "claude-3-5-sonnet"})
	if err != nil {
		t.Fatalf("StandardToAnthropic: %v", err)
	}
	if !strings.Contains(string(body), `"type":"text"`) || !strings.Contains(string(body), `"type":"tool_use"`) {
		t.Fatalf("expected both text and tool_use blocks, body=%s", body)
	}
}

// -------------------- Gemini --------------------

func TestStandardToGemini_ToolHistoryRejectIsAPIError400(t *testing.T) {
	cases := []struct {
		name    string
		message model.StandardMessage
	}{
		{
			name: "assistant tool_calls",
			message: model.StandardMessage{
				Role: "assistant",
				ToolCalls: []model.ToolCall{{
					ID:       "call_get_weather",
					Type:     "function",
					Function: model.FunctionCall{Name: "get_weather", Arguments: `{"city":"SF"}`},
				}},
			},
		},
		{
			name: "role tool",
			message: model.StandardMessage{
				Role:       "tool",
				ToolCallID: "call_get_weather",
				Content:    json.RawMessage(`"sunny"`),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			std := &model.StandardRequest{
				Model:    "gemini-2.0-flash",
				Messages: []model.StandardMessage{tc.message},
			}

			_, err := StandardToGemini(std, Options{UpstreamModel: "gemini-2.0-flash"})
			assertCrossProtocolToolHistoryRejected(t, err)
		})
	}
}

func TestStandardToGemini_OpenAIToolCallsRejectedByDefault(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gemini-2.0-flash",
		Messages: []model.StandardMessage{{
			Role: "assistant",
			ToolCalls: []model.ToolCall{{
				ID:       "call_get_weather",
				Type:     "function",
				Function: model.FunctionCall{Name: "get_weather", Arguments: `{"city":"SF"}`},
			}},
		}},
	}

	_, err := StandardToGemini(std, Options{UpstreamModel: "gemini-2.0-flash"})
	assertCrossProtocolToolHistoryRejected(t, err)
}

func TestStandardToGemini_OpenAIRoleToolRejectedByDefault(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gemini-2.0-flash",
		Messages: []model.StandardMessage{{
			Role:       "tool",
			ToolCallID: "call_get_weather",
			Content:    json.RawMessage(`"sunny"`),
		}},
	}

	_, err := StandardToGemini(std, Options{UpstreamModel: "gemini-2.0-flash"})
	assertCrossProtocolToolHistoryRejected(t, err)
}

func TestStandardToGemini_PreservesToolCalls(t *testing.T) {
	t.Skip("pending explicit bridge translator; default path must not auto-bridge tool history")

	body, err := StandardToGemini(makeStdReqWithToolHistory(), Options{UpstreamModel: "gemini-2.0-flash"})
	if err != nil {
		t.Fatalf("StandardToGemini: %v", err)
	}
	var decoded struct {
		Contents []struct {
			Role  string `json:"role"`
			Parts []struct {
				Text             string          `json:"text,omitempty"`
				FunctionCall     json.RawMessage `json:"functionCall,omitempty"`
				FunctionResponse json.RawMessage `json:"functionResponse,omitempty"`
			} `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("unmarshal body: %v\nbody=%s", err, body)
	}
	if len(decoded.Contents) != 4 {
		t.Fatalf("expected 4 contents, got %d (%s)", len(decoded.Contents), body)
	}

	// Message [1]: assistant → role=model with functionCall part
	if decoded.Contents[1].Role != "model" {
		t.Errorf("msg[1] role = %s, want model", decoded.Contents[1].Role)
	}
	var sawFunctionCall bool
	for _, p := range decoded.Contents[1].Parts {
		if len(p.FunctionCall) > 0 {
			sawFunctionCall = true
			var fc struct {
				Name string                 `json:"name"`
				Args map[string]interface{} `json:"args"`
			}
			if err := json.Unmarshal(p.FunctionCall, &fc); err != nil {
				t.Fatalf("functionCall not parseable: %v", err)
			}
			if fc.Name != "get_weather" {
				t.Errorf("functionCall name = %s, want get_weather", fc.Name)
			}
			if fc.Args["city"] != "SF" {
				t.Errorf("functionCall args city = %v, want SF", fc.Args["city"])
			}
		}
	}
	if !sawFunctionCall {
		t.Fatalf("msg[1] missing functionCall part: %+v", decoded.Contents[1].Parts)
	}

	// Message [2]: tool → role=user with functionResponse part
	if decoded.Contents[2].Role != "user" {
		t.Errorf("msg[2] role = %s, want user (Gemini tool response rides on user)", decoded.Contents[2].Role)
	}
	if len(decoded.Contents[2].Parts) != 1 || len(decoded.Contents[2].Parts[0].FunctionResponse) == 0 {
		t.Fatalf("expected single functionResponse part, got %+v", decoded.Contents[2].Parts)
	}
	var fr struct {
		Name     string          `json:"name"`
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(decoded.Contents[2].Parts[0].FunctionResponse, &fr); err != nil {
		t.Fatalf("functionResponse not parseable: %v", err)
	}
	if fr.Name != "get_weather" {
		t.Errorf("functionResponse name = %s, want recovered from tool_call_id call_get_weather", fr.Name)
	}
	if !strings.Contains(string(fr.Response), "sunny") {
		t.Errorf("functionResponse missing sunny: %s", fr.Response)
	}
}

func TestStandardToGemini_FunctionArgsAreObject(t *testing.T) {
	t.Skip("pending explicit bridge translator; default path must not auto-bridge tool history")

	// Gemini rejects string args; verify we parsed JSON.
	std := &model.StandardRequest{
		Model: "gemini-2.0-flash",
		Messages: []model.StandardMessage{{
			Role: "assistant",
			ToolCalls: []model.ToolCall{{
				ID:       "call_f",
				Function: model.FunctionCall{Name: "f", Arguments: `{"k":"v"}`},
			}},
		}},
	}
	body, err := StandardToGemini(std, Options{UpstreamModel: "gemini-2.0-flash"})
	if err != nil {
		t.Fatalf("StandardToGemini: %v", err)
	}
	if !strings.Contains(string(body), `"args":{"k":"v"}`) {
		t.Fatalf("args not parsed as object: %s", body)
	}
}

func TestStandardToGemini_BadFunctionArgsFallbackToEmpty(t *testing.T) {
	t.Skip("pending explicit bridge translator; default path must not auto-bridge tool history")

	std := &model.StandardRequest{
		Model: "gemini-2.0-flash",
		Messages: []model.StandardMessage{{
			Role: "assistant",
			ToolCalls: []model.ToolCall{{
				ID:       "call_f",
				Function: model.FunctionCall{Name: "f", Arguments: `not-json`},
			}},
		}},
	}
	body, err := StandardToGemini(std, Options{UpstreamModel: "gemini-2.0-flash"})
	if err != nil {
		t.Fatalf("StandardToGemini: %v", err)
	}
	if !strings.Contains(string(body), `"args":{}`) {
		t.Fatalf("invalid args should produce empty object, got: %s", body)
	}
}

func assertCrossProtocolToolHistoryRejected(t *testing.T, err error) {
	t.Helper()
	assertCrossProtocolAPIError(t, err, 400, "invalid_request_error", "cross_protocol_tool_history_not_allowed")
}
