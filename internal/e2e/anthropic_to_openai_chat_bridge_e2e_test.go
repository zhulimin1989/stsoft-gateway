package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

func TestE2E_AnthropicMessagesToOpenAICompatBridge_Text(t *testing.T) {
	var upstreamCalls atomic.Int32
	var gotPath string
	var gotBody map[string]any
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-bridge-text", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "hello"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicToOpenAIBridgeGateway(up.URL))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(
		`{"model":"claude-3-5-sonnet","max_tokens":32,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`,
	))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("mock upstream calls=%d, want 1", upstreamCalls.Load())
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("upstream path=%q, want /v1/chat/completions", gotPath)
	}
	assertOpenAIUserTextMessage(t, gotBody, "hi")
}

func TestE2E_AnthropicMessagesToOpenAICompatBridge_DefaultAllowsHighLoss(t *testing.T) {
	var upstreamCalls atomic.Int32
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-bridge-default", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "hello"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5}))
	}))
	defer up.Close()

	emitter := &e2eCaptureEmitter{}
	gateway := newIPv4TestServer(t, newAnthropicToOpenAIBridgeGatewayWithoutProductPolicyWithEmitter(up.URL, emitter))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(
		`{"model":"claude-3-5-sonnet","max_tokens":32,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`,
	))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("X-Gateway-Protocol-Reason"); got != model.ProtocolStrategyReasonBridgeHighLossAllowed {
		t.Fatalf("X-Gateway-Protocol-Reason=%q, want %q body=%s", got, model.ProtocolStrategyReasonBridgeHighLossAllowed, body)
	}
	if got := resp.Header.Get("X-Gateway-Protocol-Bridge-Lossy-Tier"); got != "high" {
		t.Fatalf("X-Gateway-Protocol-Bridge-Lossy-Tier=%q, want high", got)
	}
	if got := resp.Header.Get("X-Gateway-Protocol-Max-Loss"); got != "" {
		t.Fatalf("X-Gateway-Protocol-Max-Loss=%q, want empty after loss budget removal", got)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("mock upstream calls=%d, want 1", upstreamCalls.Load())
	}
	if len(emitter.request) == 0 {
		t.Fatalf("expected RequestEvent to be emitted")
	}
	event := emitter.request[len(emitter.request)-1]
	decision := event.Decision
	if decision.EffectiveMaxAllowedLoss != "" ||
		decision.Bridge != "anthropic_to_openai_chat" ||
		decision.BridgeLossyTier != "high" ||
		!decision.Degraded ||
		decision.DegradationSource != model.ProtocolStrategyDegradationNoNative ||
		decision.ReasonCode != model.ProtocolStrategyReasonBridgeHighLossAllowed {
		t.Fatalf("unexpected protocol strategy event fields: %+v", decision)
	}
	evidence, _ := json.Marshal(map[string]any{
		"request_id":                 event.RequestID,
		"effective_max_allowed_loss": decision.EffectiveMaxAllowedLoss,
		"bridge":                     decision.Bridge,
		"bridge_lossy_tier":          decision.BridgeLossyTier,
		"degraded":                   decision.Degraded,
		"degradation_source":         decision.DegradationSource,
		"reason_code":                decision.ReasonCode,
	})
	t.Logf("protocol_strategy_request_event=%s", evidence)
}

func TestE2E_AnthropicMessagesToKimiOpenAICompatBridge_ToolLoop(t *testing.T) {
	var upstreamCalls atomic.Int32
	var gotBody map[string]any
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-bridge-tool-loop", "kimi-k2.6", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "sunny"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 9, "completion_tokens": 3, "total_tokens": 12}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicToOpenAIBridgeGateway(up.URL))
	defer gateway.Close()

	reqBody := `{
		"model":"claude-3-5-sonnet",
		"max_tokens":64,
		"messages":[
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]}
		]
	}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("mock upstream calls=%d, want 1", upstreamCalls.Load())
	}

	msgs := e2eSlice(t, gotBody["messages"], "messages")
	if len(msgs) != 2 {
		t.Fatalf("upstream messages len=%d, want 2: %+v", len(msgs), msgs)
	}
	assistant := e2eMap(t, msgs[0], "messages[0]")
	toolCalls := e2eSlice(t, assistant["tool_calls"], "messages[0].tool_calls")
	call := e2eMap(t, toolCalls[0], "messages[0].tool_calls[0]")
	fn := e2eMap(t, call["function"], "messages[0].tool_calls[0].function")
	if assistant["role"] != "assistant" || call["id"] != "toolu_1" || fn["name"] != "get_weather" {
		t.Fatalf("assistant tool_calls not mapped correctly: %+v", assistant)
	}
	tool := e2eMap(t, msgs[1], "messages[1]")
	if tool["role"] != "tool" || tool["tool_call_id"] != "toolu_1" || tool["content"] != "sunny" {
		t.Fatalf("tool result message not mapped correctly: %+v", tool)
	}
	assertNoOrphanOpenAIToolMessages(t, msgs)
}

func TestE2E_AnthropicMessagesToOpenAICompatWithoutBridgeRejected(t *testing.T) {
	var upstreamCalls atomic.Int32
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"should-not-call","choices":[]}`)
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicToOpenAINoBridgeGateway(up.URL))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(
		`{"model":"claude-3-5-sonnet","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`,
	))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d body=%s", resp.StatusCode, body)
	}
	assertAnthropicGatewayErrorEnvelope(t, body, "invalid_request_error", "capability_not_supported")
	if upstreamCalls.Load() != 0 {
		t.Fatalf("mock upstream calls=%d, want 0", upstreamCalls.Load())
	}
}

func TestE2E_AnthropicMessagesToOpenAICompatBridge_StreamOptionsRejectedBeforeUpstream(t *testing.T) {
	var upstreamCalls atomic.Int32
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"should-not-call","choices":[]}`)
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicToOpenAIBridgeGateway(up.URL))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(
		`{"model":"claude-3-5-sonnet","max_tokens":32,"stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`,
	))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d body=%s", resp.StatusCode, body)
	}
	var payload struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode Anthropic error response: %v body=%s", err, body)
	}
	if payload.Type != "error" || payload.Error.Type != "invalid_request_error" || payload.Error.Code != "unsupported_anthropic_bridge_field" {
		t.Fatalf("unexpected Anthropic error response: %+v body=%s", payload, body)
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("mock upstream calls=%d, want 0", upstreamCalls.Load())
	}
}

func TestE2E_AnthropicMessagesToOpenAICompatBridge_PendingToolUseInterruptedRejected(t *testing.T) {
	var upstreamCalls atomic.Int32
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"should-not-call","choices":[]}`)
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicToOpenAIBridgeGateway(up.URL))
	defer gateway.Close()

	reqBody := `{
		"model":"claude-3-5-sonnet",
		"max_tokens":64,
		"messages":[
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}]},
			{"role":"user","content":[{"type":"text","text":"some unrelated text"}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]}
		]
	}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d body=%s", resp.StatusCode, body)
	}
	assertAnthropicGatewayError(t, body, "invalid_request_error", "anthropic_bridge_tool_loop_interrupted")
	if upstreamCalls.Load() != 0 {
		t.Fatalf("mock upstream calls=%d, want 0", upstreamCalls.Load())
	}
}

func TestE2E_AnthropicMessagesToOpenAICompatBridge_MultiToolResultsImmediatelyAllowed(t *testing.T) {
	var upstreamCalls atomic.Int32
	var gotBody map[string]any
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-bridge-multi-tool", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "done"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 12, "completion_tokens": 2, "total_tokens": 14}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicToOpenAIBridgeGateway(up.URL))
	defer gateway.Close()

	reqBody := `{
		"model":"claude-3-5-sonnet",
		"max_tokens":64,
		"messages":[
			{"role":"assistant","content":[
				{"type":"tool_use","id":"toolu_weather","name":"get_weather","input":{"city":"SF"}},
				{"type":"tool_use","id":"toolu_time","name":"get_time","input":{"tz":"UTC"}}
			]},
			{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"toolu_weather","content":"sunny"},
				{"type":"tool_result","tool_use_id":"toolu_time","content":"12:00"}
			]}
		]
	}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s upstream=%+v", resp.StatusCode, body, gotBody)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("mock upstream calls=%d, want 1", upstreamCalls.Load())
	}

	msgs := e2eSlice(t, gotBody["messages"], "messages")
	if len(msgs) != 3 {
		t.Fatalf("upstream messages len=%d, want assistant + two tool messages: %+v", len(msgs), msgs)
	}
	assistant := e2eMap(t, msgs[0], "messages[0]")
	toolCalls := e2eSlice(t, assistant["tool_calls"], "messages[0].tool_calls")
	if len(toolCalls) != 2 {
		t.Fatalf("assistant.tool_calls len=%d, want 2: %+v", len(toolCalls), assistant)
	}
	firstTool := e2eMap(t, msgs[1], "messages[1]")
	secondTool := e2eMap(t, msgs[2], "messages[2]")
	if firstTool["role"] != "tool" || firstTool["tool_call_id"] != "toolu_weather" {
		t.Fatalf("first role=tool message mismatch: %+v", firstTool)
	}
	if secondTool["role"] != "tool" || secondTool["tool_call_id"] != "toolu_time" {
		t.Fatalf("second role=tool message mismatch: %+v", secondTool)
	}
	assertNoOrphanOpenAIToolMessages(t, msgs)
}

func TestE2E_AnthropicMessagesToOpenAICompatBridge_UserInterjectionToolLoop(t *testing.T) {
	var upstreamCalls atomic.Int32
	var gotBody map[string]any
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-bridge-tool-interjection", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "ok"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 12, "completion_tokens": 2, "total_tokens": 14}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicToOpenAIBridgeGateway(up.URL))
	defer gateway.Close()

	reqBody := `{
		"model":"claude-3-5-sonnet",
		"max_tokens":64,
		"messages":[
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_weather","name":"get_weather","input":{"city":"SF"}}]},
			{"role":"user","content":[
				{"type":"tool_result","tool_use_id":"toolu_weather","content":"sunny"},
				{"type":"text","text":"换个城市查"}
			]}
		]
	}`
	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s upstream=%+v", resp.StatusCode, body, gotBody)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("mock upstream calls=%d, want 1", upstreamCalls.Load())
	}

	msgs := e2eSlice(t, gotBody["messages"], "messages")
	if len(msgs) != 3 {
		t.Fatalf("upstream messages len=%d, want assistant + tool + user: %+v", len(msgs), msgs)
	}
	assistant := e2eMap(t, msgs[0], "messages[0]")
	toolCalls := e2eSlice(t, assistant["tool_calls"], "messages[0].tool_calls")
	if len(toolCalls) != 1 {
		t.Fatalf("assistant.tool_calls len=%d, want 1: %+v", len(toolCalls), assistant)
	}
	tool := e2eMap(t, msgs[1], "messages[1]")
	if tool["role"] != "tool" || tool["tool_call_id"] != "toolu_weather" {
		t.Fatalf("role=tool message mismatch: %+v", tool)
	}
	user := e2eMap(t, msgs[2], "messages[2]")
	if user["role"] != "user" || user["content"] != "换个城市查" {
		t.Fatalf("tail user message mismatch: %+v", user)
	}
	assertNoOrphanOpenAIToolMessages(t, msgs)
}

func TestE2E_AnthropicMessagesToOpenAICompatBridge_OrphanToolResultRejected(t *testing.T) {
	var upstreamCalls atomic.Int32
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"should-not-call","choices":[]}`)
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicToOpenAIBridgeGateway(up.URL))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(
		`{"model":"claude-3-5-sonnet","max_tokens":32,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]}]}`,
	))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d body=%s", resp.StatusCode, body)
	}
	assertAnthropicGatewayError(t, body, "invalid_request_error", "anthropic_bridge_tool_result_orphan")
	if upstreamCalls.Load() != 0 {
		t.Fatalf("mock upstream calls=%d, want 0", upstreamCalls.Load())
	}
}

func TestE2E_AnthropicMessagesToOpenAICompatBridge_ResponseShape(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-bridge-response", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "hello anthropic client"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 3, "completion_tokens": 4, "total_tokens": 7}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicToOpenAIBridgeGateway(up.URL))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(
		`{"model":"claude-3-5-sonnet","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`,
	))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}
	if strings.Contains(string(body), `"choices"`) {
		t.Fatalf("Anthropic client received OpenAI choices: %s", body)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode response: %v body=%s", err, body)
	}
	if payload["type"] != "message" || payload["role"] != "assistant" {
		t.Fatalf("expected Anthropic message shape, got %+v", payload)
	}
}

func TestE2E_AnthropicMessagesToOpenAICompatBridge_StreamingTextSSE(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("test server response writer does not implement http.Flusher")
		}
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-bridge-stream","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"role":"assistant","content":"hello"}}]}`+"\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-bridge-stream","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":1,"total_tokens":5}}`+"\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	bodyText := postAnthropicBridgeStream(t, up.URL, `{"model":"claude-3-5-sonnet","max_tokens":32,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	want := []string{"message_start", "content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}
	if got := anthropicSSEEventNames(bodyText); !stringSlicesEqual(got, want) {
		t.Fatalf("Anthropic SSE event order mismatch\ngot:  %+v\nwant: %+v\nbody:\n%s", got, want, bodyText)
	}
	assertNoRawOpenAIStreamLeak(t, bodyText)
}

func TestE2E_AnthropicMessagesToOpenAICompatBridge_StreamingToolUseSSE(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("test server response writer does not implement http.Flusher")
		}
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-bridge-tool-stream","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"weather\"}"}}]}}]}`+"\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, `data: {"id":"chatcmpl-bridge-tool-stream","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":6,"completion_tokens":3,"total_tokens":9}}`+"\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	reqBody := `{
		"model":"claude-3-5-sonnet",
		"max_tokens":32,
		"stream":true,
		"messages":[{"role":"user","content":"weather?"}],
		"tools":[{"name":"lookup","input_schema":{"type":"object"}}],
		"tool_choice":{"type":"tool","name":"lookup"}
	}`
	bodyText := postAnthropicBridgeStream(t, up.URL, reqBody)
	for _, token := range []string{`event: message_start`, `event: content_block_start`, `"type":"tool_use"`, `"name":"lookup"`, `"partial_json":"{\"q\":\"weather\"}"`, `event: message_delta`, `event: message_stop`} {
		if !strings.Contains(bodyText, token) {
			t.Fatalf("expected Anthropic tool stream to contain %q, got %s", token, bodyText)
		}
	}
	assertNoRawOpenAIStreamLeak(t, bodyText)
}

func postAnthropicBridgeStream(t *testing.T, upstreamURL, reqBody string) string {
	t.Helper()
	gateway := newIPv4TestServer(t, newAnthropicToOpenAIBridgeGateway(upstreamURL))
	defer gateway.Close()

	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("expected text/event-stream, got %q body=%s", ct, body)
	}
	return string(body)
}

func assertOpenAIUserTextMessage(t *testing.T, gotBody map[string]any, want string) {
	t.Helper()
	msgs := e2eSlice(t, gotBody["messages"], "messages")
	if len(msgs) != 1 {
		t.Fatalf("expected one OpenAI message, got %+v", gotBody)
	}
	msg := e2eMap(t, msgs[0], "messages[0]")
	if msg["role"] != "user" || msg["content"] != want {
		t.Fatalf("message=%+v, want user content %q", msg, want)
	}
}

func assertNoOrphanOpenAIToolMessages(t *testing.T, messages []any) {
	t.Helper()

	pending := map[string]struct{}{}
	completed := map[string]struct{}{}
	seenToolCalls := map[string]struct{}{}
	for i, raw := range messages {
		msg := e2eMap(t, raw, "messages item")
		role, ok := msg["role"].(string)
		if !ok || role == "" {
			t.Fatalf("message[%d] missing role: messages=%+v", i, messages)
		}
		switch role {
		case "assistant":
			if len(pending) > 0 {
				t.Fatalf("message[%d] assistant appeared before pending tool results were resolved: pending=%+v messages=%+v", i, pending, messages)
			}
			rawToolCalls, hasToolCalls := msg["tool_calls"]
			if !hasToolCalls || rawToolCalls == nil {
				continue
			}
			toolCalls := e2eSlice(t, rawToolCalls, "assistant.tool_calls")
			for j, rawToolCall := range toolCalls {
				toolCall := e2eMap(t, rawToolCall, "assistant.tool_calls item")
				id, ok := toolCall["id"].(string)
				if !ok || id == "" {
					t.Fatalf("message[%d].tool_calls[%d] missing id: messages=%+v", i, j, messages)
				}
				if _, exists := seenToolCalls[id]; exists {
					t.Fatalf("message[%d].tool_calls[%d] duplicate id %q: messages=%+v", i, j, id, messages)
				}
				seenToolCalls[id] = struct{}{}
				pending[id] = struct{}{}
			}
		case "tool":
			id, ok := msg["tool_call_id"].(string)
			if !ok || id == "" {
				t.Fatalf("message[%d] role=tool missing tool_call_id: messages=%+v", i, messages)
			}
			if _, exists := completed[id]; exists {
				t.Fatalf("message[%d] duplicate role=tool result for %q: messages=%+v", i, id, messages)
			}
			if _, exists := pending[id]; !exists {
				t.Fatalf("message[%d] orphan role=tool for %q: messages=%+v", i, id, messages)
			}
			delete(pending, id)
			completed[id] = struct{}{}
		default:
			if len(pending) > 0 {
				t.Fatalf("message[%d] role=%q appeared before pending tool results were resolved: pending=%+v messages=%+v", i, role, pending, messages)
			}
		}
	}
	if len(pending) > 0 {
		t.Fatalf("messages ended with pending tool results unresolved: pending=%+v messages=%+v", pending, messages)
	}
}

func e2eSlice(t *testing.T, value any, label string) []any {
	t.Helper()
	out, ok := value.([]any)
	if !ok {
		t.Fatalf("%s has type %T: %+v", label, value, value)
	}
	return out
}

func e2eMap(t *testing.T, value any, label string) map[string]any {
	t.Helper()
	out, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s has type %T: %+v", label, value, value)
	}
	return out
}

func assertNoRawOpenAIStreamLeak(t *testing.T, bodyText string) {
	t.Helper()
	for _, leak := range []string{`"choices"`, "chat.completion.chunk", `"delta":{"content"`, `"delta":{"tool_calls"`} {
		if strings.Contains(bodyText, leak) {
			t.Fatalf("Anthropic stream leaked OpenAI marker %q in body=%s", leak, bodyText)
		}
	}
}

func newAnthropicToOpenAINoBridgeGateway(upstreamURL string) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("claude-3-5-sonnet", []model.ModelRoute{{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      upstreamURL,
		AuthType:     "bearer",
		Priority:     1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
	})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		"openai": {
			ID:      "openai",
			BaseURL: upstreamURL,
			Status:  "active",
			ProtocolBindings: []configsync.ProtocolBinding{{
				Name:               "anthropic-to-openai-without-bridge",
				OutboundProtocol:   bindingspec.OutboundOpenAI,
				PathPrefix:         "/v1",
				AuthScheme:         bindingspec.AuthBearer,
				TranslatorKey:      bindingspec.TranslatorStandardToOpenAI,
				CapabilityProfiles: []string{"openai.chat_completions.full"},
				Accepts: []configsync.BindingAccept{{
					Protocol:        bindingspec.InboundAnthropic,
					Capabilities:    []string{bindingspec.CapabilityChat},
					RequestContract: bindingspec.ContractAnthropicMessages,
				}},
			}},
		},
	})
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, respkg.NewDefaultFormatterRegistry())

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}
