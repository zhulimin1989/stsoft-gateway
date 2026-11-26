package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestE2E_AnthropicToolHistoryToOpenAICompatUpstream_Returns400Envelope(t *testing.T) {
	var upstreamCalls atomic.Int32
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-cross-protocol", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "should not be called"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k-openai", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":32,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	responseBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d body=%s", resp.StatusCode, responseBody)
	}
	assertAnthropicGatewayError(t, responseBody, "invalid_request_error", "anthropic_bridge_tool_result_orphan")
	if strings.Contains(string(responseBody), "overloaded_error") {
		t.Fatalf("deterministic cross-protocol reject must not render overloaded_error: %s", responseBody)
	}
	if calls := upstreamCalls.Load(); calls != 0 {
		t.Fatalf("mock upstream calls = %d, want 0", calls)
	}
}

func TestE2E_CrossProtocolRejectOnStreamingRequestReturns400JSON(t *testing.T) {
	var upstreamCalls atomic.Int32
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, openAIChatCompletionChunkData("chatcmpl-cross-protocol-stream", "gpt-4o", []any{
			map[string]any{"index": 0, "delta": map[string]any{"content": "should not stream"}, "finish_reason": nil},
		}, nil))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("claude-3-5-sonnet", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k-openai", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"claude-3-5-sonnet","max_tokens":32,"stream":true,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	responseBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d body=%s", resp.StatusCode, responseBody)
	}
	contentType := resp.Header.Get("Content-Type")
	if strings.Contains(contentType, "text/event-stream") {
		t.Fatalf("expected JSON error response, got Content-Type %q body=%s", contentType, responseBody)
	}
	if !strings.Contains(contentType, "application/json") {
		t.Fatalf("expected application/json Content-Type, got %q body=%s", contentType, responseBody)
	}
	assertAnthropicGatewayError(t, responseBody, "invalid_request_error", "anthropic_bridge_tool_result_orphan")
	if strings.Contains(string(responseBody), "overloaded_error") {
		t.Fatalf("deterministic cross-protocol reject must not render overloaded_error: %s", responseBody)
	}
	if calls := upstreamCalls.Load(); calls != 0 {
		t.Fatalf("mock upstream calls = %d, want 0", calls)
	}
}

func assertAnthropicGatewayError(t *testing.T, body []byte, wantType, wantCode string) {
	t.Helper()
	payload := assertAnthropicGatewayErrorEnvelope(t, body, wantType, wantCode)
	if !strings.Contains(payload.Error.Message, wantCode) {
		t.Fatalf("error.message=%q, want substring %q", payload.Error.Message, wantCode)
	}
}

func assertAnthropicGatewayErrorEnvelope(t *testing.T, body []byte, wantType, wantCode string) struct {
	Type  string `json:"type"`
	Error struct {
		Type    string `json:"type"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
} {
	t.Helper()
	var payload struct {
		Type  string `json:"type"`
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode Anthropic error response: %v body=%s", err, body)
	}
	if payload.Type != "error" {
		t.Fatalf("top-level type=%q, want error; body=%s", payload.Type, body)
	}
	if payload.Error.Type != wantType {
		t.Fatalf("error.type=%q, want %q; body=%s", payload.Error.Type, wantType, body)
	}
	if payload.Error.Code != wantCode {
		t.Fatalf("error.code=%q, want %q; body=%s", payload.Error.Code, wantCode, body)
	}
	return payload
}
