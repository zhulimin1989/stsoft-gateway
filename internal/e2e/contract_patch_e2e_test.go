package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// p0EventCapture is a minimal observe.EventEmitter sink used by the
// contract-patch e2e tests. Tests below don't assert on event contents —
// they only need a non-nil emitter so dispatch wires up cleanly — so this
// is a counting sink rather than a full recorder.
type p0EventCapture struct {
	mu       sync.Mutex
	usage    int
	requests int
	ops      int
	raw      int
}

func (c *p0EventCapture) EmitUsage(_ *model.UsageEvent) {
	c.mu.Lock()
	c.usage++
	c.mu.Unlock()
}
func (c *p0EventCapture) EmitRequest(_ *model.RequestEvent) {
	c.mu.Lock()
	c.requests++
	c.mu.Unlock()
}
func (c *p0EventCapture) EmitOps(_ *model.OpsEvent) {
	c.mu.Lock()
	c.ops++
	c.mu.Unlock()
}
func (c *p0EventCapture) EmitRawBody(_ *model.RawBodyEvent) {
	c.mu.Lock()
	c.raw++
	c.mu.Unlock()
}

var _ observe.EventEmitter = (*p0EventCapture)(nil)

// End-to-end coverage for the same-wire fast_path contract patch landed in
// internal/response/contract_patch.go (commit edce6dc). Pair with the unit
// tests in internal/response/responder_test.go — those drive WriteResult
// directly; these drive the full ingress → dispatch → upstream → response
// loop through real HTTP so the patch behavior is verified at the same
// surface a client SDK would see.

// newOpenAIChatFastPathGateway returns a gateway handler with fast_path ON
// and a complete adapter+formatter registry. The OpenAI-compat e2e test in
// cache_usage_e2e_test.go uses formatters=nil which silently disables
// fast_path (see responder.go:365 — both adapters and formatters must be
// non-nil); this helper avoids that pit and is the canonical fast_path
// scaffold for OpenAI inbound.
func newOpenAIChatFastPathGateway(logicalModel string, route model.ModelRoute, keys []model.PoolKey, emitter observe.EventEmitter) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel(logicalModel, []model.ModelRoute{route})

	pool := model.NewKeyPool()
	pool.SetProviderKeys(route.ProviderID, keys)

	// Two non-obvious bits:
	//   1. OpenAICompatibleProfile(ProviderID) lets the OpenAI adapter handle
	//      a non-"openai" provider name (kimi/deepseek/...) — without it the
	//      dispatch step rejects with upstream_unavailable.
	//   2. responder.go:365 gates fast_path on adapters!=nil && formatters!=nil.
	//      streamingFormatterRegistry() provides openai+anthropic formatters,
	//      satisfying that check so the fast_path branch (and our contract
	//      patch) is actually reached.
	profiles := providerprofile.NewRegistry()
	profiles.Register(providerprofile.OpenAICompatibleProfile(route.ProviderID))
	adapters := upstream.NewDefaultAdapterRegistry(profiles)
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, emitter, nil, adapters, streamingFormatterRegistry())
	dispatcher.SetResponseFastPath(true)
	return ingress.NewServer(testGatewayConfig(), dispatcher, nil, ingress.ServerOptions{Emitter: emitter}).Handler()
}

// Compatible vendor (provider name != "openai") whose upstream omits
// optional contract fields must have those fields patched in before the
// client sees the body. This is the SDK-contract guarantee the fast path
// previously broke when forwarding raw.
func TestE2E_OpenAICompatibleVendor_FastPathPatchesMissingUsageDetails(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-compat",
			"object":  "chat.completion",
			"model":   "kimi-k2.6-upstream",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
			// usage omits prompt_tokens_details + completion_tokens_details —
			// strict SDKs treat these as required.
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	defer up.Close()

	events := &p0EventCapture{}
	gateway := newIPv4TestServer(t, newOpenAIChatFastPathGateway(
		"kimi-k2.6",
		model.ModelRoute{ProviderID: "kimi", UpstreamName: "kimi-k2.6-upstream", BaseURL: up.URL, AuthType: "bearer", Priority: 1, Capabilities: []string{"chat"}},
		[]model.PoolKey{{ID: "k-kimi", ProviderID: "kimi", Plaintext: "kimi-secret", Status: "enabled", Priority: 1}},
		events,
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"kimi-k2.6","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	usage, ok := payload["usage"].(map[string]any)
	if !ok {
		t.Fatalf("response missing usage: %+v", payload)
	}
	promptDetails, ok := usage["prompt_tokens_details"].(map[string]any)
	if !ok {
		t.Fatalf("compat vendor fast_path must inject prompt_tokens_details: usage=%+v", usage)
	}
	if promptDetails["cached_tokens"] != float64(0) {
		t.Fatalf("prompt_tokens_details.cached_tokens=%v, want 0", promptDetails["cached_tokens"])
	}
	completionDetails, ok := usage["completion_tokens_details"].(map[string]any)
	if !ok {
		t.Fatalf("compat vendor fast_path must inject completion_tokens_details: usage=%+v", usage)
	}
	if completionDetails["reasoning_tokens"] != float64(0) {
		t.Fatalf("completion_tokens_details.reasoning_tokens=%v, want 0", completionDetails["reasoning_tokens"])
	}
}

// Provider registered under the literal "openai" name must ALSO get the
// additive contract patch when the upstream usage block omits the nested
// detail objects. This is the e2e counterpart to
// internal/response/responder_test.go::TestResponderWriteResult_FastPath_
// OpenAIOfficialPatchesMissingFields. Drives the full ingress → dispatch →
// upstream → response loop through real HTTP so SDK-facing wire shape is
// pinned at the same layer a client would observe. Root cause: 2026-05-25
// 缓存命中测试报告 found sub2api-style proxies registered under
// provider_id="openai" returning usage blocks without prompt_tokens_details,
// crashing strict SDKs. The old "trusted skip" assumption was unsafe — see
// contract_patch.go for the full rationale.
func TestE2E_OpenAIProviderName_FastPathPatchesMissingUsageDetails(t *testing.T) {
	upstreamBody := `{"id":"chatcmpl-openai-name","object":"chat.completion","model":"gpt-5","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, upstreamBody)
	}))
	defer up.Close()

	events := &p0EventCapture{}
	gateway := newIPv4TestServer(t, newOpenAIChatFastPathGateway(
		"gpt-5",
		model.ModelRoute{ProviderID: "openai", UpstreamName: "gpt-5-upstream", BaseURL: up.URL, AuthType: "bearer", Priority: 1, Capabilities: []string{"chat"}},
		[]model.PoolKey{{ID: "k-openai-name", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}},
		events,
	))
	defer gateway.Close()

	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, body)
	}
	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	usage, ok := payload["usage"].(map[string]any)
	if !ok {
		t.Fatalf("response missing usage: %+v", payload)
	}
	promptDetails, ok := usage["prompt_tokens_details"].(map[string]any)
	if !ok {
		t.Fatalf("provider_id=openai fast_path must inject prompt_tokens_details: usage=%+v", usage)
	}
	if promptDetails["cached_tokens"] != float64(0) {
		t.Fatalf("prompt_tokens_details.cached_tokens=%v, want 0", promptDetails["cached_tokens"])
	}
	completionDetails, ok := usage["completion_tokens_details"].(map[string]any)
	if !ok {
		t.Fatalf("provider_id=openai fast_path must inject completion_tokens_details: usage=%+v", usage)
	}
	if completionDetails["reasoning_tokens"] != float64(0) {
		t.Fatalf("completion_tokens_details.reasoning_tokens=%v, want 0", completionDetails["reasoning_tokens"])
	}
}
