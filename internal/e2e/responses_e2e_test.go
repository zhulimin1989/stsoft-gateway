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

func TestE2E_ResponsesInboundToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotPath string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_resp_1",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": "hello from responses"},
			},
			"stop_reason": "end_turn",
			"usage": map[string]int{
				"input_tokens":                6,
				"output_tokens":               4,
				"cache_read_input_tokens":     2,
				"cache_creation_input_tokens": 1,
			},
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

	body := `{"model":"gpt-4o","instructions":"be concise","input":"hi"}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("expected anthropic upstream path, got %q", gotPath)
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("expected one non-system upstream message, got %+v", gotBody)
	}
	if gotBody["system"] != "be concise" {
		t.Fatalf("expected instructions mapped to anthropic system, got %+v", gotBody["system"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["object"] != "response" {
		t.Fatalf("expected response object, got %+v", payload["object"])
	}
	if payload["output_text"] != "hello from responses" {
		t.Fatalf("expected output_text, got %+v", payload["output_text"])
	}
	usage := payload["usage"].(map[string]any)
	if usage["input_tokens"].(float64) != 9 || usage["output_tokens"].(float64) != 4 || usage["total_tokens"].(float64) != 13 {
		t.Fatalf("unexpected usage: %+v", usage)
	}
	inputDetails := usage["input_tokens_details"].(map[string]any)
	if inputDetails["cached_tokens"].(float64) != 2 {
		t.Fatalf("expected cached_tokens=2, got %+v", inputDetails)
	}
}

func TestE2E_ResponsesStream_OpenAIUpstream(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = io.WriteString(w, openAIChatCompletionChunkData("resp_1", "gpt-4o", []any{
			map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": "hello"}},
		}, nil))
		flusher.Flush()
		_, _ = io.WriteString(w, openAIChatCompletionChunkData("resp_1", "gpt-4o", []any{}, map[string]int{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5}))
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":"hi","stream":true}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/responses", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
	if got := resp.Header.Get("X-Model-ID"); got != "gpt-4o" {
		t.Fatalf("expected X-Model-ID=gpt-4o on Responses stream, got %q", got)
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(bodyBytes)
	if !strings.Contains(bodyText, `"type":"response.output_text.delta"`) {
		t.Fatalf("expected output_text.delta event, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `"type":"response.completed"`) {
		t.Fatalf("expected response.completed event, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `"output_text":"hello"`) {
		t.Fatalf("expected completed response to include output_text, got %q", bodyText)
	}
}

func TestE2E_ResponsesAgenticToolHistoryToOpenAICompat(t *testing.T) {
	var upstreamCalls atomic.Int32
	var gotBody map[string]any
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode upstream body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "chatcmpl_tool",
			"object": "chat.completion",
			"model":  "gpt-4o",
			"choices": []any{map[string]any{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": nil,
					"tool_calls": []any{map[string]any{
						"id":   "call_2",
						"type": "function",
						"function": map[string]any{
							"name":      "lookup",
							"arguments": `{"city":"NYC"}`,
						},
					}},
				},
				"finish_reason": "tool_calls",
			}},
			"usage": map[string]int{"prompt_tokens": 11, "completion_tokens": 3, "total_tokens": 14},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"gpt-4o",
		"input":[
			{"type":"message","role":"user","content":"weather in SF?"},
			{"type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"SF\"}"},
			{"type":"function_call_output","call_id":"call_1","output":"sunny"},
			{"type":"message","role":"user","content":"now NYC"}
		]
	}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, responseBody)
	}
	if calls := upstreamCalls.Load(); calls != 1 {
		t.Fatalf("upstream calls=%d, want 1", calls)
	}

	messages, _ := gotBody["messages"].([]any)
	if len(messages) != 4 {
		t.Fatalf("expected 4 upstream messages, got %+v", gotBody)
	}
	assistant, _ := messages[1].(map[string]any)
	toolCalls, _ := assistant["tool_calls"].([]any)
	if assistant["role"] != "assistant" || len(toolCalls) != 1 {
		t.Fatalf("expected assistant tool_calls message, got %+v", assistant)
	}
	firstToolCall, _ := toolCalls[0].(map[string]any)
	if firstToolCall["id"] != "call_1" {
		t.Fatalf("expected call_1 tool call, got %+v", firstToolCall)
	}
	tool, _ := messages[2].(map[string]any)
	if tool["role"] != "tool" || tool["tool_call_id"] != "call_1" || tool["content"] != "sunny" {
		t.Fatalf("expected adjacent tool output, got %+v", tool)
	}
	assertNoOrphanOpenAIToolMessages(t, messages)

	var payload map[string]any
	if err := json.Unmarshal(responseBody, &payload); err != nil {
		t.Fatalf("decode gateway response: %v body=%s", err, responseBody)
	}
	output, _ := payload["output"].([]any)
	if len(output) == 0 {
		t.Fatalf("expected Responses output, got %+v", payload)
	}
	functionCall, _ := output[0].(map[string]any)
	if functionCall["type"] != "function_call" || functionCall["call_id"] != "call_2" || functionCall["name"] != "lookup" {
		t.Fatalf("expected function_call response item, got %+v", functionCall)
	}
}

func TestE2E_ResponsesParallelToolLoopToOpenAICompatUpstream(t *testing.T) {
	var upstreamCalls atomic.Int32
	var gotBody map[string]any
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode upstream body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl_parallel", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "done"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 13, "completion_tokens": 2, "total_tokens": 15}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{
		"model":"gpt-4o",
		"input":[
			{"type":"message","role":"user","content":"plan the trip"},
			{"type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"SF\"}"},
			{"type":"function_call","call_id":"call_2","name":"get_flights","arguments":{"from":"SFO","to":"JFK"}},
			{"type":"function_call_output","call_id":"call_1","output":"sunny"},
			{"type":"function_call_output","call_id":"call_2","output":"flight UA123"}
		]
	}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, responseBody)
	}
	if calls := upstreamCalls.Load(); calls != 1 {
		t.Fatalf("upstream calls=%d, want 1", calls)
	}

	messages, _ := gotBody["messages"].([]any)
	if len(messages) != 4 {
		t.Fatalf("expected 4 upstream messages, got %+v", gotBody)
	}
	assistant, _ := messages[1].(map[string]any)
	toolCalls, _ := assistant["tool_calls"].([]any)
	if assistant["role"] != "assistant" || len(toolCalls) != 2 {
		t.Fatalf("expected one assistant message with two tool calls, got %+v", assistant)
	}
	for i, wantID := range []string{"call_1", "call_2"} {
		call, _ := toolCalls[i].(map[string]any)
		if call["id"] != wantID {
			t.Fatalf("tool_calls[%d]=%+v, want id=%s", i, call, wantID)
		}
	}
	for i, wantID := range []string{"call_1", "call_2"} {
		tool, _ := messages[i+2].(map[string]any)
		if tool["role"] != "tool" || tool["tool_call_id"] != wantID {
			t.Fatalf("messages[%d]=%+v, want adjacent tool output for %s", i+2, tool, wantID)
		}
	}
	assertNoOrphanOpenAIToolMessages(t, messages)
}

func TestE2E_ResponsesStream_InjectsSyntheticUsageWhenUpstreamOmitsIt(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = io.WriteString(w, openAIChatCompletionChunkData("resp_2", "gpt-4o", []any{
			map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": "hello"}, "finish_reason": "stop"},
		}, nil))
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":"hi","stream":true}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/responses", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}

	var completed map[string]any
	for _, line := range strings.Split(string(bodyBytes), "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
			continue
		}
		if event["type"] == "response.completed" {
			completed = event
			break
		}
	}
	if completed == nil {
		t.Fatalf("expected response.completed event, got %q", string(bodyBytes))
	}

	response := completed["response"].(map[string]any)
	if response["output_text"] != "hello" {
		t.Fatalf("expected output_text=hello, got %+v", response["output_text"])
	}
	usage := response["usage"].(map[string]any)
	// Family-weighted "hi" (2) plus OpenAI ChatML framing (1 message * 3
	// + 3 base). Output stays the byte/4 floor of "hello" (1).
	if usage["input_tokens"].(float64) != 8 || usage["output_tokens"].(float64) != 1 || usage["total_tokens"].(float64) != 9 {
		t.Fatalf("expected synthetic usage 8/1/9, got %+v", usage)
	}
}

// ============================================================================
// Responses inbound → Gemini upstream（matrix pair responses→gemini）
// ============================================================================

// OpenAI Responses /v1/responses → Gemini generateContent。客户端发
// {"input":"...", "instructions":"..."}，gateway 翻译成 Gemini contents +
// systemInstruction，Gemini 响应回填成 Responses {output_text}。
func TestE2E_ResponsesInboundToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotPath string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"index": 0,
					"content": map[string]any{
						"role":  "model",
						"parts": []any{map[string]any{"text": "hello from gemini via responses"}},
					},
					"finishReason": "STOP",
				},
			},
			"usageMetadata": map[string]int{"promptTokenCount": 5, "candidatesTokenCount": 7, "totalTokenCount": 12},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","instructions":"be concise","input":"hi"}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1beta/models/gemini-1.5-pro:generateContent" {
		t.Fatalf("expected Gemini upstream path, got %q", gotPath)
	}
	// instructions 应映射到 Gemini systemInstruction
	if _, ok := gotBody["systemInstruction"]; !ok {
		t.Fatalf("expected instructions mapped to systemInstruction, got %+v", gotBody)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["object"] != "response" {
		t.Fatalf("expected response object, got %+v", payload["object"])
	}
	if payload["output_text"] != "hello from gemini via responses" {
		t.Fatalf("expected output_text from gemini, got %+v", payload["output_text"])
	}
}

// Responses 流式 → Gemini streamGenerateContent。Gemini SSE 重打成
// Responses 协议的 response.output_text.delta + response.completed 事件。
func TestE2E_ResponsesStream_GeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello\"}]}}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\" world\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":3,\"candidatesTokenCount\":4,\"totalTokenCount\":7}}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":"hi","stream":true}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/responses", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(bodyBytes)
	if !strings.Contains(bodyText, `"type":"response.output_text.delta"`) {
		t.Fatalf("expected output_text.delta event, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `"type":"response.completed"`) {
		t.Fatalf("expected response.completed event, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "hello") || !strings.Contains(bodyText, "world") {
		t.Fatalf("expected text deltas in response stream, got %q", bodyText)
	}
}

// Responses tools → Gemini functionDeclarations。Gemini functionCall 回填
// 成 Responses 协议的 output[].type=function_call。
func TestE2E_ResponsesInboundToolsToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"index": 0,
					"content": map[string]any{
						"role": "model",
						"parts": []any{
							map[string]any{
								"functionCall": map[string]any{
									"name": "get_weather",
									"args": map[string]any{"location": "Tokyo"},
								},
							},
						},
					},
					"finishReason": "STOP",
				},
			},
			"usageMetadata": map[string]int{"promptTokenCount": 4, "candidatesTokenCount": 3, "totalTokenCount": 7},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	// Responses 协议 tools 字段形态与 Chat Completions 一致
	body := `{"model":"gpt-4o","input":"weather?","tools":[{"type":"function","name":"get_weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}]}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	tools, _ := gotBody["tools"].([]any)
	if len(tools) == 0 {
		t.Fatalf("expected Gemini tools[] payload, got %+v", gotBody)
	}
	fnDecls, _ := tools[0].(map[string]any)["functionDeclarations"].([]any)
	if len(fnDecls) == 0 || fnDecls[0].(map[string]any)["name"] != "get_weather" {
		t.Fatalf("expected functionDeclaration get_weather, got %+v", tools[0])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["object"] != "response" {
		t.Fatalf("expected response object, got %+v", payload["object"])
	}
	output, _ := payload["output"].([]any)
	hasFnCall := false
	for _, item := range output {
		im, _ := item.(map[string]any)
		if im["type"] == "function_call" && im["name"] == "get_weather" {
			args, _ := im["arguments"].(string)
			if !strings.Contains(args, "Tokyo") {
				t.Fatalf("expected function_call arguments to contain Tokyo, got %q", args)
			}
			hasFnCall = true
		}
	}
	if !hasFnCall {
		t.Fatalf("expected Responses function_call output, got %+v", output)
	}
}

// Responses 流式 + tools。Gemini streaming functionCall 转成 Responses
// 协议的 response.function_call_arguments.delta / response.completed 序列。
// task #107 把 ResponsesFormatter 改成 stateful，跨协议流式 tool call 解锁。
func TestE2E_ResponsesStreamTools_GeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, `data: {"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"location":"Tokyo"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":3,"totalTokenCount":7}}`+"\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":"weather?","stream":true,"tools":[{"type":"function","name":"get_weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/responses", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(bodyBytes)
	if !strings.Contains(bodyText, "get_weather") {
		t.Fatalf("expected tool name in Responses stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "Tokyo") {
		t.Fatalf("expected tool args in Responses stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `"type":"response.completed"`) {
		t.Fatalf("expected response.completed event, got %q", bodyText)
	}
}

// Responses JSON mode → Gemini 上游。跨协议结构化输出翻译尚未落地，本测试
// 只验证 e2e 流通：上游返回 JSON 文本，gateway 包成 Responses output_text。
func TestE2E_ResponsesInboundJSONModeToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"index": 0,
					"content": map[string]any{
						"role":  "model",
						"parts": []any{map[string]any{"text": `{"city":"Tokyo","temp":22}`}},
					},
					"finishReason": "STOP",
				},
			},
			"usageMetadata": map[string]int{"promptTokenCount": 4, "candidatesTokenCount": 8, "totalTokenCount": 12},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":"weather Tokyo","response_format":{"type":"json_object"}}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !strings.Contains(payload["output_text"].(string), `"city":"Tokyo"`) {
		t.Fatalf("expected JSON content in Responses output_text, got %+v", payload["output_text"])
	}
}

// Responses vision → Gemini upstream。Responses content type=input_image
// 走 OpenAI multimodal 形态，gateway 转成 Gemini parts.inlineData。
func TestE2E_ResponsesInboundVisionToGeminiUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"index": 0,
					"content": map[string]any{
						"role":  "model",
						"parts": []any{map[string]any{"text": "an apple"}},
					},
					"finishReason": "STOP",
				},
			},
			"usageMetadata": map[string]int{"promptTokenCount": 50, "candidatesTokenCount": 3, "totalTokenCount": 53},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "gemini",
		UpstreamName: "gemini-1.5-pro",
		BaseURL:      up.URL,
		AuthType:     "x-api-key",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "gemini", Plaintext: "gemini-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	// Responses 协议的 input 数组中带 input_image 的 multimodal 形态
	body := `{"model":"gpt-4o","input":[{"role":"user","content":[{"type":"input_text","text":"what is in this?"},{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkAAIAAAoAAv/lxKUAAAAASUVORK5CYII="}]}]}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	contents, _ := gotBody["contents"].([]any)
	if len(contents) == 0 {
		t.Fatalf("expected Gemini contents, got %+v", gotBody)
	}
	parts, _ := contents[0].(map[string]any)["parts"].([]any)
	hasInline := false
	for _, p := range parts {
		if pm, ok := p.(map[string]any); ok {
			if inline, ok := pm["inlineData"].(map[string]any); ok {
				if inline["mimeType"] == "image/png" {
					if data, _ := inline["data"].(string); strings.HasPrefix(data, "iVBORw0KGgo") {
						hasInline = true
						break
					}
				}
			}
		}
	}
	if !hasInline {
		t.Fatalf("expected Responses input_image translated to Gemini inlineData, got parts=%+v", parts)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["object"] != "response" {
		t.Fatalf("expected response object, got %+v", payload["object"])
	}
}

// ============================================================================
// Responses inbound → OpenAI upstream（matrix pair responses→openai）
// 替换 committedCompatibilityCoverage 里之前的 5 条虚 evidence 名。
// 既有 TestE2E_ResponsesStream_OpenAIUpstream 是真测试，本批补 chat / tools /
// streaming_tools (#107 skip) / json_mode / vision。
// ============================================================================

func TestE2E_ResponsesInboundToOpenAIUpstream(t *testing.T) {
	var gotPath string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-resp-1", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "hello from openai via responses"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 4, "completion_tokens": 6, "total_tokens": 10}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","instructions":"be concise","input":"hi"}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("expected OpenAI upstream path, got %q", gotPath)
	}
	// instructions 应映射成 system message
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) == 0 {
		t.Fatalf("expected upstream messages, got %+v", gotBody)
	}
	hasSystem := false
	for _, m := range msgs {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "system" {
			hasSystem = true
		}
	}
	if !hasSystem {
		t.Fatalf("expected instructions mapped to system message, got %+v", msgs)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload["object"] != "response" {
		t.Fatalf("expected response object, got %+v", payload["object"])
	}
	if payload["output_text"] != "hello from openai via responses" {
		t.Fatalf("expected output_text, got %+v", payload["output_text"])
	}
}

func TestE2E_ResponsesInboundToolsToOpenAIUpstream(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-resp-tool", "gpt-4o", []any{
			map[string]any{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": nil,
					"tool_calls": []any{
						map[string]any{
							"id":   "call_1",
							"type": "function",
							"function": map[string]any{
								"name":      "get_weather",
								"arguments": `{"location":"Tokyo"}`,
							},
						},
					},
				},
				"finish_reason": "tool_calls",
			},
		}, map[string]int{"prompt_tokens": 4, "completion_tokens": 3, "total_tokens": 7}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":"weather?","tools":[{"type":"function","name":"get_weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}]}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	tools, _ := gotBody["tools"].([]any)
	if len(tools) == 0 {
		t.Fatalf("expected OpenAI upstream tools, got %+v", gotBody)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	output, _ := payload["output"].([]any)
	hasFnCall := false
	for _, item := range output {
		im, _ := item.(map[string]any)
		if im["type"] == "function_call" && im["name"] == "get_weather" {
			args, _ := im["arguments"].(string)
			if !strings.Contains(args, "Tokyo") {
				t.Fatalf("expected function_call args to contain Tokyo, got %q", args)
			}
			hasFnCall = true
		}
	}
	if !hasFnCall {
		t.Fatalf("expected Responses function_call output, got %+v", output)
	}
}

func TestE2E_ResponsesStreamTools_OpenAIUpstream(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		// OpenAI streaming tool_call: 先吐 name + 空 args，再 partial JSON
		_, _ = io.WriteString(w, openAIChatCompletionChunkData("chatcmpl-1", "gpt-4o", []any{
			map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"index": 0, "id": "call_1", "type": "function", "function": map[string]any{"name": "get_weather", "arguments": ""}},
			}}},
		}, nil))
		flusher.Flush()
		_, _ = io.WriteString(w, openAIChatCompletionChunkData("chatcmpl-1", "gpt-4o", []any{
			map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{
				map[string]any{"index": 0, "function": map[string]any{"arguments": "{\"location\":\"Tokyo\"}"}},
			}}},
		}, nil))
		flusher.Flush()
		_, _ = io.WriteString(w, openAIChatCompletionChunkData("chatcmpl-1", "gpt-4o", []any{
			map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"},
		}, map[string]int{"prompt_tokens": 4, "completion_tokens": 3, "total_tokens": 7}))
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":"weather?","stream":true,"tools":[{"type":"function","name":"get_weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/responses", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(bodyBytes)
	if !strings.Contains(bodyText, `"type":"response.output_item.added"`) {
		t.Fatalf("expected output_item.added event, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `"type":"response.function_call_arguments.delta"`) {
		t.Fatalf("expected function_call_arguments.delta event, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `"type":"response.function_call_arguments.done"`) {
		t.Fatalf("expected function_call_arguments.done event, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "get_weather") {
		t.Fatalf("expected tool name in stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "Tokyo") {
		t.Fatalf("expected tool args in stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `"type":"response.completed"`) {
		t.Fatalf("expected response.completed event, got %q", bodyText)
	}
}

func TestE2E_ResponsesInboundJSONModeToOpenAIUpstream(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-resp-json", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": `{"city":"Tokyo","temp":22}`},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 4, "completion_tokens": 8, "total_tokens": 12}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":"weather Tokyo","response_format":{"type":"json_object"}}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !strings.Contains(payload["output_text"].(string), `"city":"Tokyo"`) {
		t.Fatalf("expected JSON content in Responses output_text, got %+v", payload["output_text"])
	}
}

func TestE2E_ResponsesInboundVisionToOpenAIUpstream(t *testing.T) {
	var upstreamCalls atomic.Int32

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-resp-vision", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "an apple"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 50, "completion_tokens": 3, "total_tokens": 53}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":[{"role":"user","content":[{"type":"input_text","text":"what is in this?"},{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkAAIAAAoAAv/lxKUAAAAASUVORK5CYII="}]}]}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, respBody)
	}
	if got := resp.Header.Get("X-Gateway-Protocol-Reason"); got != model.ProtocolStrategyReasonBridgeLowLoss {
		t.Fatalf("X-Gateway-Protocol-Reason=%q, want %q body=%s", got, model.ProtocolStrategyReasonBridgeLowLoss, respBody)
	}
	if got := resp.Header.Get("X-Gateway-Protocol-Bridge-Lossy-Tier"); got != "low" {
		t.Fatalf("X-Gateway-Protocol-Bridge-Lossy-Tier=%q, want low", got)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("mock upstream calls=%d, want 1", upstreamCalls.Load())
	}
	var payload map[string]any
	if err := json.Unmarshal(respBody, &payload); err != nil {
		t.Fatalf("decode response: %v body=%s", err, respBody)
	}
	if payload["output_text"] != "an apple" {
		t.Fatalf("output_text=%v, want an apple body=%s", payload["output_text"], respBody)
	}
}

func TestResponsesCompatible_IncompleteFunctionCallHistoryRejectedBeforeUpstream(t *testing.T) {
	var upstreamCalls atomic.Int32
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-should-not-call", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "should not be called"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},{"type":"function_call","call_id":"call_1","name":"get_weather","arguments":"{}"}]}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d body=%s", resp.StatusCode, responseBody)
	}
	assertResponsesGatewayError(t, responseBody, "invalid_request_error", "invalid_param")
	if !strings.Contains(string(responseBody), "assistant tool_calls must be followed by matching tool messages") {
		t.Fatalf("expected tool lifecycle error, got %s", responseBody)
	}
	if calls := upstreamCalls.Load(); calls != 0 {
		t.Fatalf("mock upstream calls = %d, want 0", calls)
	}
	for _, leak := range []string{`"role":"user"`, `"content":""`} {
		if strings.Contains(string(responseBody), leak) {
			t.Fatalf("error response must not contain fake empty user message trace %q: %s", leak, responseBody)
		}
	}
}

func TestResponsesCompatible_TextInputStillWorks(t *testing.T) {
	var upstreamCalls atomic.Int32
	var gotBody map[string]any
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-resp-text", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "plain text ok"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 3, "completion_tokens": 3, "total_tokens": 6}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newCrossProtocolGateway("gpt-4o", model.ModelRoute{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      up.URL,
		AuthType:     "bearer",
		Priority:     1,
	}, []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, responseBody)
	}
	if calls := upstreamCalls.Load(); calls != 1 {
		t.Fatalf("mock upstream calls = %d, want 1", calls)
	}
	messages, _ := gotBody["messages"].([]any)
	if len(messages) != 1 {
		t.Fatalf("expected one upstream message, got %+v", gotBody)
	}
	msg, _ := messages[0].(map[string]any)
	if msg["role"] != "user" {
		t.Fatalf("expected upstream user role, got %+v", msg)
	}
	parts, _ := msg["content"].([]any)
	if len(parts) != 1 {
		t.Fatalf("expected one upstream content part, got %+v", msg["content"])
	}
	part, _ := parts[0].(map[string]any)
	if part["type"] != "text" || part["text"] != "hello" {
		t.Fatalf("expected text content forwarded, got %+v", parts)
	}
	var payload map[string]any
	if err := json.Unmarshal(responseBody, &payload); err != nil {
		t.Fatalf("decode response: %v body=%s", err, responseBody)
	}
	if payload["output_text"] != "plain text ok" {
		t.Fatalf("expected output_text from compatible path, got %+v", payload)
	}
}

func assertResponsesGatewayError(t *testing.T, body []byte, wantType, wantCode string) {
	t.Helper()
	var payload struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode Responses error response: %v body=%s", err, body)
	}
	if payload.Error.Type != wantType {
		t.Fatalf("error.type=%q, want %q; body=%s", payload.Error.Type, wantType, body)
	}
	if payload.Error.Code != wantCode {
		t.Fatalf("error.code=%q, want %q; body=%s", payload.Error.Code, wantCode, body)
	}
}

// ============================================================================
// Responses inbound → Anthropic upstream（matrix pair responses→anthropic）
// 替换 committedCompatibilityCoverage 里之前的 5 条虚 evidence 名。
// 既有 TestE2E_ResponsesInboundToAnthropicUpstream 是真测试（chat），本批补
// stream / tools / streaming_tools (#107 skip) / json_mode / vision。
// ============================================================================

func TestE2E_ResponsesStream_AnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"role\":\"assistant\",\"model\":\"claude-3-5-sonnet\",\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\" world\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		flusher.Flush()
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

	body := `{"model":"gpt-4o","input":"hi","stream":true}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/responses", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(bodyBytes)
	if !strings.Contains(bodyText, `"type":"response.output_text.delta"`) {
		t.Fatalf("expected output_text.delta event, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `"type":"response.completed"`) {
		t.Fatalf("expected response.completed event, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "hello") || !strings.Contains(bodyText, "world") {
		t.Fatalf("expected text deltas in stream, got %q", bodyText)
	}
}

func TestE2E_ResponsesInboundToolsToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_resp_tool",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{
					"type":  "tool_use",
					"id":    "toolu_1",
					"name":  "get_weather",
					"input": map[string]any{"location": "Tokyo"},
				},
			},
			"stop_reason": "tool_use",
			"usage":       map[string]int{"input_tokens": 4, "output_tokens": 3},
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

	body := `{"model":"gpt-4o","input":"weather?","tools":[{"type":"function","name":"get_weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}]}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	// Anthropic upstream tools 形态：[{name, input_schema}]
	tools, _ := gotBody["tools"].([]any)
	if len(tools) == 0 {
		t.Fatalf("expected Anthropic upstream tools, got %+v", gotBody)
	}
	if tools[0].(map[string]any)["name"] != "get_weather" {
		t.Fatalf("expected tools[0].name=get_weather, got %+v", tools[0])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	output, _ := payload["output"].([]any)
	hasFnCall := false
	for _, item := range output {
		im, _ := item.(map[string]any)
		if im["type"] == "function_call" && im["name"] == "get_weather" {
			args, _ := im["arguments"].(string)
			if !strings.Contains(args, "Tokyo") {
				t.Fatalf("expected function_call args to contain Tokyo, got %q", args)
			}
			hasFnCall = true
		}
	}
	if !hasFnCall {
		t.Fatalf("expected Responses function_call output, got %+v", output)
	}
}

func TestE2E_ResponsesStreamTools_AnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"role\":\"assistant\",\"model\":\"claude-3-5-sonnet\",\"usage\":{\"input_tokens\":4,\"output_tokens\":1}}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"get_weather\",\"input\":{}}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"location\\\":\\\"Tokyo\\\"}\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":3}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		flusher.Flush()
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

	body := `{"model":"gpt-4o","input":"weather?","stream":true,"tools":[{"type":"function","name":"get_weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/responses", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(bodyBytes)
	if !strings.Contains(bodyText, `"type":"response.output_item.added"`) {
		t.Fatalf("expected output_item.added in stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, `"type":"response.function_call_arguments.delta"`) {
		t.Fatalf("expected function_call_arguments.delta in stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "get_weather") {
		t.Fatalf("expected tool name in stream, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "Tokyo") {
		t.Fatalf("expected tool args in stream, got %q", bodyText)
	}
}

func TestE2E_ResponsesInboundJSONModeToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_resp_json",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": `{"city":"Tokyo","temp":22}`},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 4, "output_tokens": 8},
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

	body := `{"model":"gpt-4o","input":"weather Tokyo","response_format":{"type":"json_object"}}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !strings.Contains(payload["output_text"].(string), `"city":"Tokyo"`) {
		t.Fatalf("expected JSON content in Responses output_text, got %+v", payload["output_text"])
	}
}

func TestE2E_ResponsesInboundVisionToAnthropicUpstream(t *testing.T) {
	skipUnwhitelistedCrossProtocolSuccess(t)
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "msg_resp_vision",
			"type":  "message",
			"model": "claude-3-5-sonnet",
			"role":  "assistant",
			"content": []any{
				map[string]any{"type": "text", "text": "an apple"},
			},
			"stop_reason": "end_turn",
			"usage":       map[string]int{"input_tokens": 50, "output_tokens": 3},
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

	body := `{"model":"gpt-4o","input":[{"role":"user","content":[{"type":"input_text","text":"what is in this?"},{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkAAIAAAoAAv/lxKUAAAAASUVORK5CYII="}]}]}`
	resp, err := http.Post(gateway.URL+"/v1/responses", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	// Anthropic upstream messages[].content[] 应有 type=image 块（source.type=base64）
	messages, _ := gotBody["messages"].([]any)
	hasImage := false
	for _, m := range messages {
		mm, _ := m.(map[string]any)
		if blocks, ok := mm["content"].([]any); ok {
			for _, b := range blocks {
				bm, _ := b.(map[string]any)
				if bm["type"] == "image" {
					if src, ok := bm["source"].(map[string]any); ok {
						if src["type"] == "base64" && src["media_type"] == "image/png" {
							hasImage = true
						}
					}
				}
			}
		}
	}
	if !hasImage {
		t.Fatalf("expected Responses input_image translated to Anthropic image block, got %+v", messages)
	}
}
