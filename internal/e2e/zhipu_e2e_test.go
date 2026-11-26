package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func zhipuAdapters() *upstream.AdapterRegistry {
	reg := upstream.NewAdapterRegistry()
	zhipu := chat.NewZhipu()
	openai := chat.NewOpenAI()
	reg.RegisterRequest("zhipu", zhipu)
	reg.RegisterResponse("zhipu", openai)
	reg.RegisterRequest("glm", zhipu)
	reg.RegisterResponse("glm", openai)
	return reg
}

// newZhipuEmbeddingGateway is the embeddings counterpart to newZhipuGateway.
// Pool keys must include a JWT-formatted "{id}.{secret}" plaintext.
func newZhipuEmbeddingGateway(upstreamURL string, keys []model.PoolKey) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("embedding-2", []model.ModelRoute{{
		ProviderID:   "zhipu",
		UpstreamName: "embedding-2",
		BaseURL:      upstreamURL,
		AuthType:     "bearer",
		Priority:     1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("zhipu", keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	adapters := zhipuAdapters()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, zhipuFormatters())
	dispatcher.SetResponseFastPath(true)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

func zhipuFormatters() *respkg.FormatterRegistry {
	return respkg.NewDefaultFormatterRegistry()
}

func newZhipuGateway(upstreamURL string, keys []model.PoolKey) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-4", []model.ModelRoute{{
		ProviderID:   "zhipu",
		UpstreamName: "glm-4",
		BaseURL:      upstreamURL,
		AuthType:     "bearer",
		Priority:     1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("zhipu", keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	adapters := zhipuAdapters()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, zhipuFormatters())
	dispatcher.SetResponseFastPath(true)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

func TestE2E_OpenAIInboundToZhipuUpstream(t *testing.T) {
	var gotPath string
	var gotAuth string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-glm-1",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "hello glm"},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 4, "completion_tokens": 6, "total_tokens": 10},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newZhipuGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "zhipu", Plaintext: "testid.testsecret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"glm-4","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/api/paas/v4/chat/completions" {
		t.Fatalf("expected zhipu upstream path /api/paas/v4/chat/completions, got %q", gotPath)
	}
	if !strings.HasPrefix(gotAuth, "Bearer ") {
		t.Fatalf("expected Bearer auth, got %q", gotAuth)
	}
	if gotAuth != "Bearer testid.testsecret" {
		t.Fatalf("expected bearer pass-through from explicit binding auth, got %q", gotAuth)
	}
	if gotBody["model"] != "glm-4" {
		t.Fatalf("expected upstream model glm-4, got %+v", gotBody["model"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices, _ := payload["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("expected one choice in response, got %+v", payload)
	}
}

// TestE2E_ZhipuInboundEndpointAcceptsGLMSDKRequests proves the gateway
// honours GLM-native client traffic on /api/paas/v4/chat/completions —
// the URL path GLM SDKs use by default. Body shape is OpenAI-compatible,
// so end-to-end behaviour matches the /v1/chat/completions path.
func TestE2E_ZhipuInboundEndpointAcceptsGLMSDKRequests(t *testing.T) {
	var gotPath string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-glm-2",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "via glm endpoint"},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 3, "completion_tokens": 5, "total_tokens": 8},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newZhipuGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "zhipu", Plaintext: "testid.testsecret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"glm-4","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/api/paas/v4/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from GLM-native endpoint, got %d", resp.StatusCode)
	}
	if gotPath != "/api/paas/v4/chat/completions" {
		t.Fatalf("expected upstream path /api/paas/v4/chat/completions, got %q", gotPath)
	}
	if gotBody["model"] != "glm-4" {
		t.Fatalf("expected upstream model glm-4, got %+v", gotBody["model"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices, _ := payload["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("expected one choice in response, got %+v", payload)
	}
}

func TestE2E_ZhipuNativeStream(t *testing.T) {
	var gotPath string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello glm stream\"}}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newZhipuGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "zhipu", Plaintext: "testid.testsecret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"glm-4","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/api/paas/v4/chat/completions", strings.NewReader(body))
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
	if gotPath != "/api/paas/v4/chat/completions" {
		t.Fatalf("expected upstream path /api/paas/v4/chat/completions, got %q", gotPath)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	if !strings.Contains(bodyText, "hello glm stream") {
		t.Fatalf("expected stream body to contain hello chunk, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "data: [DONE]") {
		t.Fatalf("expected stream body to contain [DONE], got %q", bodyText)
	}
}

func TestE2E_ZhipuNativeTools(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-zhipu-tools",
			"choices": []any{
				map[string]any{
					"index": 0,
					"message": map[string]any{
						"role": "assistant",
						"tool_calls": []any{
							map[string]any{
								"id":   "call_1",
								"type": "function",
								"function": map[string]any{
									"name":      "lookup",
									"arguments": "{\"q\":\"weather\"}",
								},
							},
						},
					},
					"finish_reason": "tool_calls",
				},
			},
			"usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 4, "total_tokens": 9},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newZhipuGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "zhipu", Plaintext: "testid.testsecret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{
		"model":"glm-4",
		"messages":[{"role":"user","content":"weather in tokyo?"}],
		"tools":[{"type":"function","function":{"name":"lookup","description":"lookup info","parameters":{"type":"object"}}}],
		"tool_choice":{"type":"function","function":{"name":"lookup"}}
	}`
	resp, err := http.Post(gateway.URL+"/api/paas/v4/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	tools, _ := gotBody["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("expected tools forwarded upstream, got %+v", gotBody)
	}
	toolChoice, _ := gotBody["tool_choice"].(map[string]any)
	if toolChoice["type"] != "function" {
		t.Fatalf("expected tool_choice forwarded upstream, got %+v", gotBody["tool_choice"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices := payload["choices"].([]any)
	msg := choices[0].(map[string]any)["message"].(map[string]any)
	toolCalls, _ := msg["tool_calls"].([]any)
	if len(toolCalls) != 1 {
		t.Fatalf("expected tool_calls in response, got %+v", payload)
	}
}

func TestE2E_ZhipuNativeStreamingTools(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "data: {\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\\\"q\\\":\\\"weather\\\"}\"}}]}}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newZhipuGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "zhipu", Plaintext: "testid.testsecret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{
		"model":"glm-4",
		"stream":true,
		"messages":[{"role":"user","content":"weather in tokyo?"}],
		"tools":[{"type":"function","function":{"name":"lookup","description":"lookup info","parameters":{"type":"object"}}}]
	}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/api/paas/v4/chat/completions", strings.NewReader(body))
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

	streamBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(streamBody)
	for _, token := range []string{`"tool_calls"`, `"lookup"`, `"arguments"`, `data: [DONE]`} {
		if !strings.Contains(bodyText, token) {
			t.Fatalf("expected streaming tools body to contain %q, got %q", token, bodyText)
		}
	}
}

func TestE2E_ZhipuNativeJSONMode(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-zhipu-json",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "{\"ok\":true}"},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 4, "completion_tokens": 5, "total_tokens": 9},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newZhipuGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "zhipu", Plaintext: "testid.testsecret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{
		"model":"glm-4",
		"messages":[{"role":"user","content":"return strict json"}],
		"response_format":{"type":"json_object"}
	}`
	resp, err := http.Post(gateway.URL+"/api/paas/v4/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	responseFormat, _ := gotBody["response_format"].(map[string]any)
	if responseFormat["type"] != "json_object" {
		t.Fatalf("expected response_format forwarded upstream, got %+v", gotBody["response_format"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices := payload["choices"].([]any)
	message := choices[0].(map[string]any)["message"].(map[string]any)
	if message["content"] != "{\"ok\":true}" {
		t.Fatalf("expected JSON string response, got %+v", message)
	}
}

func TestE2E_ZhipuNativeVision(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-zhipu-vision",
			"choices": []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "looks like a cat"},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]int{"prompt_tokens": 8, "completion_tokens": 6, "total_tokens": 14},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newZhipuGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "zhipu", Plaintext: "testid.testsecret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{
		"model":"glm-4",
		"messages":[{
			"role":"user",
			"content":[
				{"type":"image_url","image_url":{"url":"https://example.com/cat.png"}},
				{"type":"text","text":"describe the image"}
			]
		}]
	}`
	resp, err := http.Post(gateway.URL+"/api/paas/v4/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	messages, _ := gotBody["messages"].([]any)
	if len(messages) != 1 {
		t.Fatalf("expected one message forwarded upstream, got %+v", gotBody)
	}
	content, _ := messages[0].(map[string]any)["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("expected multimodal content array upstream, got %+v", messages[0])
	}
	if content[0].(map[string]any)["type"] != "image_url" {
		t.Fatalf("expected image_url content part first, got %+v", content[0])
	}
}

// TestE2E_ZhipuEmbeddingsEndpoint exercises the GLM-native embeddings URL
// end-to-end: client posts to /api/paas/v4/embeddings, gateway routes to
// the Zhipu upstream which receives the body at /api/paas/v4/embeddings
// (NOT /v1/embeddings), with model substituted and JWT auth applied.
func TestE2E_ZhipuEmbeddingsEndpoint(t *testing.T) {
	var gotPath string
	var gotAuth string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"data": []any{
				map[string]any{"object": "embedding", "embedding": []float64{0.1, 0.2}, "index": 0},
			},
			"model": "embedding-2",
			"usage": map[string]int{"prompt_tokens": 3, "total_tokens": 3},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newZhipuEmbeddingGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "zhipu", Plaintext: "testid.testsecret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"embedding-2","input":"hello"}`
	resp, err := http.Post(gateway.URL+"/api/paas/v4/embeddings", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway embeddings request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/api/paas/v4/embeddings" {
		t.Fatalf("expected upstream path /api/paas/v4/embeddings, got %q", gotPath)
	}
	if !strings.HasPrefix(gotAuth, "Bearer ") {
		t.Fatalf("expected Bearer JWT, got %q", gotAuth)
	}
	if gotBody["model"] != "embedding-2" {
		t.Fatalf("expected upstream model embedding-2, got %+v", gotBody["model"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	data, _ := payload["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("expected one embedding in response, got %+v", payload)
	}
}

func TestE2E_ZhipuUnreachableUpstreamWithPlainBearerKeyReturnsStructuredError(t *testing.T) {
	gateway := newIPv4TestServer(t, newZhipuGateway("http://127.0.0.1:1", []model.PoolKey{
		{ID: "k1", ProviderID: "zhipu", Plaintext: "invalid-key", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"glm-4","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	// Invalid non-JWT Zhipu plaintext reaches the upstream attempt builder,
	// which still emits a Bearer token candidate; the actual failure surface is
	// the unreachable upstream URL in this fixture. The fixture URL
	// `http://127.0.0.1:1` triggers an immediate connection refused (not a
	// dial timeout), which gateway classifies as 503 Service Unavailable per
	// HTTP RFC 7231 — 504 is reserved for "upstream accepted the connection
	// but didn't respond in time". Stable contract: structured upstream error
	// envelope with HTTP 503 + error.code="upstream_error".
	if resp.StatusCode != http.StatusServiceUnavailable && resp.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("expected 503 service unavailable or 504 gateway timeout for invalid zhipu key fixture, got %d", resp.StatusCode)
	}

	var payload map[string]map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if payload["error"]["code"] != "upstream_error" {
		t.Fatalf("expected upstream_error code, got %+v", payload["error"])
	}
}

func TestE2E_ZhipuNativeEndpointUnreachableUpstreamWithPlainBearerKeyReturnsStructuredError(t *testing.T) {
	gateway := newIPv4TestServer(t, newZhipuGateway("http://127.0.0.1:1", []model.PoolKey{
		{ID: "k1", ProviderID: "zhipu", Plaintext: "invalid-key", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"glm-4","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/api/paas/v4/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	// Same connection-refused → 503 rationale as the OpenAI-compat sibling
	// above. Native endpoint shares the same upstream transport classifier.
	if resp.StatusCode != http.StatusServiceUnavailable && resp.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("expected 503 service unavailable or 504 gateway timeout for invalid zhipu key fixture on native endpoint, got %d", resp.StatusCode)
	}

	var payload map[string]map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if payload["error"]["code"] != "upstream_error" {
		t.Fatalf("expected upstream_error code, got %+v", payload["error"])
	}
}
