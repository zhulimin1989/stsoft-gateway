package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// TestE2E_OpenAIToolHistoryToAnthropicUpstream walks a 4-turn OpenAI
// conversation that carries a prior assistant.tool_calls + tool-role
// response and asserts the gateway translates the history into
// Anthropic's tool_use / tool_result content-block shape before
// forwarding upstream. Regression guard for the GW-tool-history bug
// where pre-fix code dropped tool_calls and forwarded role:"tool" raw.
func TestE2E_OpenAIToolHistoryToAnthropicUpstream(t *testing.T) {
	t.Skip("pending explicit bridge translator; default path must not auto-bridge tool history")

	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "msg_2",
			"type":    "message",
			"model":   "claude-3-5-sonnet",
			"role":    "assistant",
			"content": []any{map[string]any{"type": "text", "text": "it's sunny in nyc too"}},
			"usage":   map[string]int{"input_tokens": 10, "output_tokens": 5},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "anthropic",
		UpstreamName: "claude-3-5-sonnet",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	// 4-turn OpenAI conversation with prior tool history.
	body := `{
		"model":"gpt-4o",
		"messages":[
			{"role":"user","content":"weather in SF?"},
			{"role":"assistant","content":"","tool_calls":[{"id":"call_get_weather","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"SF\"}"}}]},
			{"role":"tool","tool_call_id":"call_get_weather","content":"sunny"},
			{"role":"user","content":"what about NYC?"}
		]
	}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	// Verify the upstream Anthropic body has the converted shape.
	messages, _ := gotBody["messages"].([]any)
	if len(messages) != 4 {
		t.Fatalf("expected 4 messages forwarded to anthropic, got %d (%+v)", len(messages), gotBody)
	}

	// [1] assistant with tool_use content block (not role:"tool"!)
	asst, _ := messages[1].(map[string]any)
	if asst["role"] != "assistant" {
		t.Fatalf("expected msg[1] role=assistant, got %v", asst["role"])
	}
	asstContent, ok := asst["content"].([]any)
	if !ok || len(asstContent) == 0 {
		t.Fatalf("assistant message missing content array — tool_calls were dropped: %+v", asst)
	}
	sawToolUse := false
	for _, c := range asstContent {
		block, _ := c.(map[string]any)
		if block["type"] == "tool_use" {
			sawToolUse = true
			if block["name"] != "get_weather" {
				t.Errorf("tool_use name = %v, want get_weather", block["name"])
			}
			input, _ := block["input"].(map[string]any)
			if input["city"] != "SF" {
				t.Errorf("tool_use input = %v, want {city:SF}", block["input"])
			}
		}
	}
	if !sawToolUse {
		t.Fatalf("upstream anthropic body missing tool_use block — REGRESSION: %+v", asst)
	}

	// [2] tool-role must become user with tool_result block
	tool, _ := messages[2].(map[string]any)
	if tool["role"] != "user" {
		t.Fatalf("expected msg[2] role=user (tool result rides on user), got %v — REGRESSION", tool["role"])
	}
	toolContent, _ := tool["content"].([]any)
	if len(toolContent) != 1 {
		t.Fatalf("expected single tool_result block, got %+v", toolContent)
	}
	trBlock, _ := toolContent[0].(map[string]any)
	if trBlock["type"] != "tool_result" {
		t.Errorf("expected type=tool_result, got %v", trBlock["type"])
	}
	if trBlock["tool_use_id"] != "call_get_weather" {
		t.Errorf("tool_use_id = %v, want call_get_weather", trBlock["tool_use_id"])
	}
	if trBlock["content"] != "sunny" {
		t.Errorf("tool_result content = %v, want sunny", trBlock["content"])
	}
}

// TestE2E_OpenAIToolHistoryToGeminiUpstream is the Gemini counterpart
// of the Anthropic test. Guards against the same regression where
// assistant.tool_calls + role:"tool" were silently dropped or forwarded
// as Gemini-incomprehensible JSON.
func TestE2E_OpenAIToolHistoryToGeminiUpstream(t *testing.T) {
	t.Skip("pending explicit bridge translator; default path must not auto-bridge tool history")

	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		// Minimal Gemini response with one candidate emitting plain text.
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"content": map[string]any{
						"role":  "model",
						"parts": []any{map[string]any{"text": "nyc is also sunny"}},
					},
					"finishReason": "STOP",
					"index":        0,
				},
			},
			"usageMetadata": map[string]int{
				"promptTokenCount":     10,
				"candidatesTokenCount": 5,
				"totalTokenCount":      15,
			},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-2.0-flash",
		BaseURL:      up.URL,
		AuthType:     "x-goog-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"gpt-4o",
		"messages":[
			{"role":"user","content":"weather in SF?"},
			{"role":"assistant","content":"","tool_calls":[{"id":"call_get_weather","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"SF\"}"}}]},
			{"role":"tool","tool_call_id":"call_get_weather","content":"sunny"},
			{"role":"user","content":"what about NYC?"}
		]
	}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d (gemini body bug? %+v)", resp.StatusCode, gotBody)
	}

	contents, _ := gotBody["contents"].([]any)
	if len(contents) != 4 {
		t.Fatalf("expected 4 gemini contents, got %d (%+v)", len(contents), gotBody)
	}

	// [1] assistant with tool_calls → role:"model" + functionCall part
	asst, _ := contents[1].(map[string]any)
	if asst["role"] != "model" {
		t.Fatalf("expected msg[1] role=model, got %v — REGRESSION", asst["role"])
	}
	asstParts, _ := asst["parts"].([]any)
	sawFunctionCall := false
	for _, p := range asstParts {
		part, _ := p.(map[string]any)
		fc, hasFC := part["functionCall"].(map[string]any)
		if !hasFC {
			continue
		}
		sawFunctionCall = true
		if fc["name"] != "get_weather" {
			t.Errorf("functionCall name = %v, want get_weather", fc["name"])
		}
		args, _ := fc["args"].(map[string]any)
		if args["city"] != "SF" {
			t.Errorf("functionCall args = %v, want {city:SF}", fc["args"])
		}
	}
	if !sawFunctionCall {
		t.Fatalf("upstream gemini body missing functionCall part — REGRESSION: %+v", asst)
	}

	// [2] tool-role → role:"user" + functionResponse part
	tool, _ := contents[2].(map[string]any)
	if tool["role"] != "user" {
		t.Fatalf("expected msg[2] role=user (Gemini tool response rides on user), got %v — REGRESSION", tool["role"])
	}
	toolParts, _ := tool["parts"].([]any)
	if len(toolParts) != 1 {
		t.Fatalf("expected single functionResponse part, got %+v", toolParts)
	}
	frBlock, _ := toolParts[0].(map[string]any)
	fr, hasFR := frBlock["functionResponse"].(map[string]any)
	if !hasFR {
		t.Fatalf("missing functionResponse in part — REGRESSION: %+v", frBlock)
	}
	if fr["name"] != "get_weather" {
		t.Errorf("functionResponse name = %v, want recovered from call_get_weather", fr["name"])
	}
	response, _ := fr["response"].(map[string]any)
	if response["result"] != "sunny" {
		t.Errorf("functionResponse response = %v, want {result:sunny}", fr["response"])
	}
}
