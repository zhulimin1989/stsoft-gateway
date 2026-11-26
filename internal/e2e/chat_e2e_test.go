package e2e

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

type ipv4TestServer struct {
	URL      string
	server   *http.Server
	listener net.Listener
}

func newIPv4TestServer(t *testing.T, handler http.Handler) *ipv4TestServer {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("loopback listen unavailable in this environment: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() {
		_ = srv.Serve(listener)
	}()
	return &ipv4TestServer{
		URL:      "http://" + listener.Addr().String(),
		server:   srv,
		listener: listener,
	}
}

func (s *ipv4TestServer) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.server.Shutdown(ctx)
	_ = s.listener.Close()
}

func testGatewayConfig() *infra.Config {
	return &infra.Config{
		Server: infra.ServerConfig{Port: 8080, ReadTimeoutMs: 60000, WriteTimeoutMs: 300000},
		Limits: infra.LimitsConfig{MaxBodySize: 10485760, LocalQPS: 1000},
	}
}

func testAdapterRegistry() *upstream.AdapterRegistry {
	return upstream.NewDefaultAdapterRegistry(nil)
}

func newOpenAIGateway(upstreamURL string, keys []model.PoolKey) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: upstreamURL, Priority: 1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

func newProviderChatGateway(logicalModel string, route model.ModelRoute, keys []model.PoolKey) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel(logicalModel, []model.ModelRoute{defaultRouteCapsIfEmpty(route)})

	pool := model.NewKeyPool()
	pool.SetProviderKeys(route.ProviderID, keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

func newAliasGateway(upstreamURL string, keys []model.PoolKey) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: upstreamURL, Priority: 1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})
	catalog.AliasModels["gpt-4o-latest"] = "gpt-4o"

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

// Chat E2E coverage for OpenAI-style inbound requests.
func TestE2E_OpenAIInboundToOpenAICompat(t *testing.T) {
	var gotAuth string
	var gotPath string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-123", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "hello from upstream"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 5, "completion_tokens": 7, "total_tokens": 12}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotAuth != "Bearer secret-1" {
		t.Fatalf("expected upstream auth header, got %q", gotAuth)
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("expected upstream path /v1/chat/completions, got %q", gotPath)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices, _ := payload["choices"].([]any)
	if len(choices) == 0 {
		t.Fatalf("expected choices in response, got %+v", payload)
	}
}

func TestE2E_OpenAIInboundToAzureChat(t *testing.T) {
	var gotPath string
	var gotAPIKey string
	var gotAuth string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		gotAPIKey = r.Header.Get("api-key")
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-azure", "gpt-4o-deployment", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "hello from azure"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 6, "completion_tokens": 4, "total_tokens": 10}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newProviderChatGateway(
		"gpt-4o",
		model.ModelRoute{
			ProviderID:   "azure",
			UpstreamName: "gpt-4o-deployment",
			BaseURL:      up.URL,
			AuthType:     "x-api-key",
			APIVersion:   "2024-10-21",
			Priority:     1,
		},
		[]model.PoolKey{{ID: "k1", ProviderID: "azure", Plaintext: "azure-secret", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"max_completion_tokens":32}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/openai/deployments/gpt-4o-deployment/chat/completions?api-version=2024-10-21" {
		t.Fatalf("expected Azure deployment path, got %q", gotPath)
	}
	if gotAPIKey != "azure-secret" {
		t.Fatalf("expected api-key auth upstream, got %q", gotAPIKey)
	}
	if gotAuth != "" {
		t.Fatalf("Authorization must stay empty for Azure, got %q", gotAuth)
	}
	if gotBody["model"] != "gpt-4o-deployment" {
		t.Fatalf("expected deployment model upstream, got %+v", gotBody["model"])
	}
	if _, exists := gotBody["max_completion_tokens"]; exists {
		t.Fatalf("Azure upstream must not receive max_completion_tokens, got %+v", gotBody)
	}
	if gotBody["max_tokens"] != float64(32) {
		t.Fatalf("Azure upstream max_tokens = %+v, want 32", gotBody["max_tokens"])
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

func TestE2E_OpenAIInboundToDoubaoChat(t *testing.T) {
	var gotPath string
	var gotAuth string
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-doubao", "doubao-pro-32k", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "hello from doubao"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 7, "completion_tokens": 5, "total_tokens": 12}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newProviderChatGateway(
		"gpt-4o",
		model.ModelRoute{
			ProviderID:   "doubao",
			UpstreamName: "doubao-pro-32k",
			BaseURL:      up.URL,
			AuthType:     "bearer",
			Priority:     1,
		},
		[]model.PoolKey{{ID: "k1", ProviderID: "doubao", Plaintext: "doubao-secret", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotPath != "/api/v3/chat/completions" {
		t.Fatalf("expected Doubao Ark V3 path, got %q", gotPath)
	}
	if gotAuth != "Bearer doubao-secret" {
		t.Fatalf("expected Bearer auth upstream, got %q", gotAuth)
	}
	if gotBody["model"] != "doubao-pro-32k" {
		t.Fatalf("expected Doubao upstream model substitution, got %+v", gotBody["model"])
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices, _ := payload["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("expected one choice in response, got %+v", payload)
	}
	if payload["model"] != "gpt-4o" {
		t.Fatalf("expected client-visible logical model echo, got %+v", payload["model"])
	}
	usage, _ := payload["usage"].(map[string]any)
	if usage["total_tokens"] != float64(12) {
		t.Fatalf("expected usage.total_tokens=12, got %+v", payload)
	}
}

// TestE2E_OpenAIInbound_MaxTokensRewritten pins BUG-1 end-to-end: even when
// inbound and upstream are both OpenAI-shaped, the gateway must not let the
// zero-copy fast path leak legacy `max_tokens` to modern upstreams. The
// upstream request body must carry `max_completion_tokens` instead.
func TestE2E_OpenAIInbound_MaxTokensRewritten(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")

	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-max-tokens", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "short"},
				"finish_reason": "length",
			},
		}, map[string]int{"prompt_tokens": 4, "completion_tokens": 5, "total_tokens": 9}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}],"max_tokens":20}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	if _, exists := gotBody["max_tokens"]; exists {
		t.Fatalf("upstream must not receive legacy max_tokens, got %+v", gotBody)
	}
	if got := int(gotBody["max_completion_tokens"].(float64)); got != 20 {
		t.Fatalf("max_completion_tokens = %d, want 20", got)
	}
}

func TestE2E_OpenAIInboundWithTools(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-tools", "gpt-4o", []any{
			map[string]any{
				"index": 0,
				"message": map[string]any{
					"role": "assistant",
					"tool_calls": []any{
						map[string]any{
							"id":   "call_1",
							"type": "function",
							"function": map[string]any{
								"name":      "get_weather",
								"arguments": "{\"location\":\"Tokyo\"}",
							},
						},
					},
				},
				"finish_reason": "tool_calls",
			},
		}, map[string]int{"prompt_tokens": 5, "completion_tokens": 4, "total_tokens": 9}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{
		"model":"gpt-4o",
		"messages":[{"role":"user","content":"weather in tokyo?"}],
		"tools":[{"type":"function","function":{"name":"get_weather","description":"Get weather","parameters":{"type":"object"}}}],
		"tool_choice":{"type":"function","function":{"name":"get_weather"}}
	}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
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

func TestE2E_AliasModelResolvesToCanonicalRoute(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-alias", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "hello alias"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAliasGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{"model":"gpt-4o-latest","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if gotBody["model"] != "gpt-4o" {
		t.Fatalf("expected canonical model gpt-4o upstream, got %+v", gotBody["model"])
	}
	if got := resp.Header.Get("X-Model-ID"); got != "gpt-4o" {
		t.Fatalf("expected X-Model-ID=gpt-4o, got %q", got)
	}
}

func TestE2E_OpenAIInboundWithVision(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-vision", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "looks like a cat"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 8, "completion_tokens": 6, "total_tokens": 14}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{
		"model":"gpt-4o",
		"messages":[{
			"role":"user",
			"content":[
				{"type":"image_url","image_url":{"url":"https://example.com/cat.png"}},
				{"type":"text","text":"describe the image"}
			]
		}]
	}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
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

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices := payload["choices"].([]any)
	message := choices[0].(map[string]any)["message"].(map[string]any)
	if message["content"] != "looks like a cat" {
		t.Fatalf("expected normal response content, got %+v", message)
	}
}

func TestE2E_OpenAIInboundJSONMode(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-json", "gpt-4o", []any{
			map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "{\"ok\":true}"},
				"finish_reason": "stop",
			},
		}, map[string]int{"prompt_tokens": 4, "completion_tokens": 5, "total_tokens": 9}))
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	body := `{
		"model":"gpt-4o",
		"messages":[{"role":"user","content":"return strict json"}],
		"response_format":{"type":"json_object"}
	}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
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
