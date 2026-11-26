package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

type partialStreamTransport struct{}

func (partialStreamTransport) Do(context.Context, model.AttemptPlan, *model.RequestContext) *model.UpstreamResult {
	return &model.UpstreamResult{StatusCode: http.StatusMethodNotAllowed, Error: errors.New("unexpected non-stream call")}
}

func (partialStreamTransport) Stream(_ context.Context, _ model.AttemptPlan, rc *model.RequestContext, w http.ResponseWriter) *model.UpstreamResult {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"))
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}

	rc.InputTokens = 12
	rc.OutputTokens = 4
	rc.TotalTokens = 16
	rc.TokenSource = "estimated"
	rc.DisconnectStage = "stream_mid"

	return &model.UpstreamResult{
		StatusCode: http.StatusOK,
		Streamed:   true,
		Error:      io.ErrClosedPipe,
	}
}

func streamingAdapterRegistry() *upstream.AdapterRegistry {
	reg := testAdapterRegistry()
	reg.RegisterRequest("anthropic", chat.NewAnthropic())
	reg.RegisterResponse("anthropic", chat.NewAnthropic())
	return reg
}

func streamingFormatterRegistry() *respkg.FormatterRegistry {
	reg := respkg.NewFormatterRegistry()
	reg.Register("openai", respkg.NewOpenAIFormatter())
	reg.Register("anthropic", respkg.NewAnthropicFormatter())
	return reg
}

func newAnthropicGateway(upstreamURL string, keys []model.PoolKey) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("claude-3-5-sonnet", []model.ModelRoute{{
		ProviderID: "anthropic", UpstreamName: "claude-3-5-sonnet", BaseURL: upstreamURL, AuthType: "x-api-key", Priority: 1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("anthropic", keys)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	adapters := streamingAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, streamingFormatterRegistry())

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

func newPartialStreamGateway() http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://partial-stream", Priority: 1,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
	})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	dispatcher := dispatch.NewDispatcher(planner, gates, partialStreamTransport{}, catalog, pool, nil, nil, nil, nil)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

func newDeepSeekStreamGatewayWithEmitter(upstreamURL string, emitter *e2eCaptureEmitter) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("deepseek-chat", []model.ModelRoute{{
		ProviderID: "deepseek", UpstreamName: "deepseek-chat", BaseURL: upstreamURL, Priority: 1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("deepseek", []model.PoolKey{{
		ID: "deepseek-k1", ProviderID: "deepseek", Plaintext: "secret", Status: "enabled", Priority: 1,
	}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, emitter, nil, adapters, nil)
	return ingress.NewServer(testGatewayConfig(), dispatcher, nil).Handler()
}

// Streaming E2E coverage across supported protocols.
func TestE2E_Stream_OpenAI(t *testing.T) {
	var legacyRequestID, gatewayRequestID string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The legacy X-Request-ID header is no longer forwarded to upstream
		// by default — outbound id is opaque unless the provider opts in via
		// model.AttemptPlan.EmitGatewayRequestID, in which case it lives on
		// X-Gateway-Request-ID. Default-built test plans don't opt in so
		// both headers should be empty.
		legacyRequestID = r.Header.Get("X-Request-ID")
		gatewayRequestID = r.Header.Get("X-Gateway-Request-ID")
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, openAIChatCompletionChunkData("chatcmpl-stream-openai", "gpt-4o", []any{
			map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": "hello"}},
		}, nil))
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	reqBody := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(reqBody))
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

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(body)
	if !strings.Contains(bodyText, "\"hello\"") {
		t.Fatalf("expected stream body to contain hello chunk, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "data: [DONE]") {
		t.Fatalf("expected stream body to contain [DONE], got %q", bodyText)
	}

	clientRequestID := resp.Header.Get("X-Request-ID")
	if clientRequestID == "" {
		t.Fatal("expected gateway X-Request-ID header to be set on client-facing response")
	}
	// Outbound to upstream: both headers must be empty since this test's
	// AttemptPlan doesn't set EmitGatewayRequestID. Catching either being
	// non-empty would catch a regression to the old "always send" behavior.
	if legacyRequestID != "" {
		t.Fatalf("legacy X-Request-ID must not be forwarded to upstream, got %q", legacyRequestID)
	}
	if gatewayRequestID != "" {
		t.Fatalf("X-Gateway-Request-ID is opt-in per provider and must be empty by default, got %q", gatewayRequestID)
	}
}

func TestE2E_Stream_DeepSeekDoneThenConnectionCancellationRemainsSuccess(t *testing.T) {
	upstreamReleased := make(chan struct{})
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("upstream response writer does not implement http.Flusher")
			return
		}
		_, _ = io.WriteString(w, `data: {"id":"deepseek-terminal","object":"chat.completion.chunk","model":"deepseek-chat","choices":[{"index":0,"delta":{"content":"done"},"finish_reason":"tool_calls"}]}`+"\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
		// DeepSeek has finished at the protocol layer but the HTTP body remains
		// open until Gateway closes/cancels it. The old Gateway waited here and
		// later rewrote normal_end to failure when Read returned context canceled.
		<-r.Context().Done()
		close(upstreamReleased)
	}))
	defer up.Close()

	emitter := &e2eCaptureEmitter{}
	gateway := newIPv4TestServer(t, newDeepSeekStreamGatewayWithEmitter(up.URL, emitter))
	defer gateway.Close()

	client := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(
		`{"model":"deepseek-chat","stream":true,"messages":[{"role":"user","content":"use a tool"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("terminal DeepSeek stream did not complete promptly: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("data: [DONE]")) {
		t.Fatalf("status=%d body=%q, want successful terminal stream", resp.StatusCode, body)
	}

	select {
	case <-upstreamReleased:
	case <-time.After(time.Second):
		t.Fatal("Gateway kept reading the upstream connection after [DONE]")
	}
	if len(emitter.request) != 1 {
		t.Fatalf("RequestEvents=%d, want 1", len(emitter.request))
	}
	requestEvent := emitter.request[0]
	if requestEvent.Usage.Status != "success" || requestEvent.Usage.StatusCode != http.StatusOK ||
		requestEvent.Usage.FinishReason != "tool_calls" || requestEvent.Error != nil {
		t.Fatalf("actual RequestEvent=%+v, want success/200/tool_calls without error", requestEvent)
	}
	if len(emitter.usage) != 1 || emitter.usage[0].Status != "success" ||
		emitter.usage[0].StreamEndReason != model.StreamEndNormal {
		t.Fatalf("actual UsageEvents=%+v, want success with normal_end", emitter.usage)
	}
}

func TestE2E_Stream_OpenAI_IncludeUsageChunk(t *testing.T) {
	var gotBody map[string]any

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, openAIChatCompletionChunkData("chatcmpl-stream-usage", "gpt-4o", []any{
			map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": "hello usage"}},
		}, nil))
		flusher.Flush()
		_, _ = io.WriteString(w, openAIChatCompletionChunkData("chatcmpl-stream-usage", "gpt-4o", []any{}, map[string]int{
			"prompt_tokens":     10,
			"completion_tokens": 5,
			"total_tokens":      15,
		}))
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	reqBody := `{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(reqBody))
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

	streamOptions, _ := gotBody["stream_options"].(map[string]any)
	if streamOptions["include_usage"] != true {
		t.Fatalf("expected upstream stream_options.include_usage=true, got %+v", gotBody)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}

	var usageChunks int
	var doneChunks int
	var sawText bool
	for _, block := range strings.Split(string(body), "\n\n") {
		block = strings.TrimSpace(block)
		if block == "" || !strings.HasPrefix(block, "data: ") {
			continue
		}
		payload := strings.TrimPrefix(block, "data: ")
		if payload == "[DONE]" {
			doneChunks++
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			t.Fatalf("decode SSE chunk %q: %v", payload, err)
		}
		if usage, ok := chunk["usage"].(map[string]any); ok {
			usageChunks++
			if usage["prompt_tokens"] != float64(10) || usage["completion_tokens"] != float64(5) || usage["total_tokens"] != float64(15) {
				t.Fatalf("unexpected usage chunk: %+v", usage)
			}
			choicesRaw, ok := chunk["choices"]
			if !ok {
				t.Fatalf("usage-only final chunk must keep explicit choices field, got %+v", chunk)
			}
			choices, ok := choicesRaw.([]any)
			if !ok {
				t.Fatalf("usage-only final chunk must encode choices as array, got %T in %+v", choicesRaw, chunk)
			}
			if len(choices) != 0 {
				t.Fatalf("usage-only final chunk must keep choices empty, got %+v", chunk)
			}
			continue
		}
		choices, _ := chunk["choices"].([]any)
		if len(choices) == 1 {
			choice, _ := choices[0].(map[string]any)
			delta, _ := choice["delta"].(map[string]any)
			if delta["content"] == "hello usage" {
				sawText = true
			}
		}
	}

	if !sawText {
		t.Fatalf("expected streamed text chunk, got %q", string(body))
	}
	if usageChunks != 1 {
		t.Fatalf("expected exactly 1 usage chunk, got %d in %q", usageChunks, string(body))
	}
	if doneChunks != 1 {
		t.Fatalf("expected exactly 1 [DONE] chunk, got %d in %q", doneChunks, string(body))
	}
}

func TestE2E_Stream_OpenAI_MeteringForcesUsageWithoutChangingClientWire(t *testing.T) {
	var gotBody map[string]any
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("upstream response writer does not implement http.Flusher")
			return
		}
		_, _ = io.WriteString(w, openAIChatCompletionChunkData("chatcmpl-metering", "gpt-4o", []any{
			map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": "authoritative"}},
		}, nil))
		flusher.Flush()
		_, _ = io.WriteString(w, openAIChatCompletionChunkData("chatcmpl-metering", "gpt-4o", []any{}, map[string]int{
			"prompt_tokens":     2500,
			"completion_tokens": 5,
			"total_tokens":      2505,
		}))
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	emitter := &e2eCaptureEmitter{}
	gateway := newIPv4TestServer(t, newOpenAIGatewayWithEmitter(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
	}, emitter))
	defer gateway.Close()

	properties := make(map[string]any, 96)
	for i := 0; i < 96; i++ {
		properties[fmt.Sprintf("field_%03d", i)] = map[string]any{
			"type":        "string",
			"description": strings.Repeat("schema-heavy-field-", 8),
		}
	}
	requestWire := map[string]any{
		"model":  "gpt-4o",
		"stream": true,
		"messages": []any{
			map[string]any{"role": "system", "content": "Use the supplied tool schema exactly."},
			map[string]any{"role": "user", "content": "Run the tool."},
		},
		"tools": []any{map[string]any{
			"type": "function",
			"function": map[string]any{
				"name":        "large_schema_tool",
				"description": "Large schema used to prove provider usage wins over content-length estimation.",
				"parameters":  map[string]any{"type": "object", "properties": properties},
			},
		}},
	}
	reqBody, err := json.Marshal(requestWire)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", bytes.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}

	streamOptions, _ := gotBody["stream_options"].(map[string]any)
	if streamOptions["include_usage"] != true {
		t.Fatalf("upstream request did not force include_usage=true: %+v", gotBody)
	}
	if tools, _ := gotBody["tools"].([]any); len(tools) != 1 {
		t.Fatalf("tools were dropped while shaping metering request: %+v", gotBody["tools"])
	}
	if strings.Contains(string(body), `"usage"`) {
		t.Fatalf("client omitted stream_options, so provider-only usage chunk must be consumed; body=%s", body)
	}
	if !strings.Contains(string(body), `"authoritative"`) || !strings.Contains(string(body), "data: [DONE]") {
		t.Fatalf("client stream lifecycle changed: %s", body)
	}

	if len(emitter.usage) != 1 {
		t.Fatalf("usage events=%d, want 1", len(emitter.usage))
	}
	usage := emitter.usage[0]
	if usage.TokenSource != "provider" || usage.PromptTokens != 2500 || usage.CompletionTokens != 5 || usage.TotalTokens != 2505 {
		t.Fatalf("actual UsageEvent=%+v, want provider 2500/5/2505", usage)
	}
}

func TestE2E_Stream_OpenAIStreamingTools(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, openAIChatCompletionChunkData("chatcmpl-tools-stream", "gpt-4o", []any{
			map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "tool_calls": []any{
				map[string]any{"index": 0, "id": "call_1", "type": "function", "function": map[string]any{"name": "lookup", "arguments": "{\"q\":\"weather\"}"}},
			}}},
		}, nil))
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	reqBody := `{
		"model":"gpt-4o",
		"stream":true,
		"messages":[{"role":"user","content":"weather in tokyo?"}],
		"tools":[{"type":"function","function":{"name":"lookup","description":"lookup info","parameters":{"type":"object"}}}]
	}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(reqBody))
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

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(body)
	for _, token := range []string{`"tool_calls"`, `"lookup"`, `"arguments"`, `data: [DONE]`} {
		if !strings.Contains(bodyText, token) {
			t.Fatalf("expected streaming tools body to contain %q, got %q", token, bodyText)
		}
	}
}

func TestE2E_Stream_Anthropic(t *testing.T) {
	var gotAPIKey string
	var gotPath string

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAPIKey = r.Header.Get("x-api-key")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)

		_, _ = io.WriteString(w, "event: message_start\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_123\",\"model\":\"claude-3-5-sonnet\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: content_block_delta\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello anthropic\"}}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "event: message_stop\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"message_stop\"}\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "anthropic", Plaintext: "anthropic-secret", Status: "enabled", Priority: 1},
	}))
	defer gateway.Close()

	reqBody := `{"model":"claude-3-5-sonnet","stream":true,"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/messages", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", "client-key")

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
	if gotAPIKey != "anthropic-secret" {
		t.Fatalf("expected upstream x-api-key, got %q", gotAPIKey)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("expected anthropic upstream path /v1/messages, got %q", gotPath)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	bodyText := string(body)
	if !strings.Contains(bodyText, "event: content_block_delta") {
		t.Fatalf("expected transformed anthropic delta event, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "hello anthropic") {
		t.Fatalf("expected anthropic stream body to contain text delta, got %q", bodyText)
	}
	if !strings.Contains(bodyText, "event: message_stop") {
		t.Fatalf("expected anthropic stream body to contain message_stop, got %q", bodyText)
	}
}

// TestE2E_Stream_DisconnectChargesPartial verifies that a stream that closes
// mid-flight still emits a partial response body. Settlement is now driven by
// the unified finalizer (verified in dispatch/finalizer_test.go); this E2E
// only asserts the wire-level behavior.
func TestE2E_Stream_DisconnectChargesPartial(t *testing.T) {
	gateway := newIPv4TestServer(t, newPartialStreamGateway())
	defer gateway.Close()

	reqBody := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway stream request failed: %v", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read stream body: %v", err)
	}
	if !strings.Contains(string(body), `"content":"partial"`) {
		t.Fatalf("expected partial streamed chunk, got %q", string(body))
	}
}
