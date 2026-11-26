package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// ambiguousOpenAIChatBinding builds an openai-chat binding the resolver
// considers identical to any other with the same priority — used to provoke
// runtime ambiguous_binding.
func ambiguousOpenAIChatBinding(name string) configsync.ProtocolBinding {
	return configsync.ProtocolBinding{
		Name:             name,
		Priority:         100,
		OutboundProtocol: "openai",
		PathPrefix:       "/v1",
		AuthScheme:       "bearer",
		TranslatorKey:    "passthrough",
		Accepts: []configsync.BindingAccept{{
			Protocol:        "openai",
			Capabilities:    []string{"chat"},
			RequestContract: "chat_completions",
		}},
	}
}

func bridgePolicyPrunedGateway(t *testing.T, upstreamURL string, emitter *e2eCaptureEmitter) http.Handler {
	t.Helper()
	return prunedBindingGateway(t, upstreamURL, emitter, configsync.ProtocolBinding{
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
	})
}

// prunedBindingGateway builds a gateway whose provider carries one binding the
// load-time validator must prune (passed by the caller) plus one healthy
// openai-chat binding, with default_protocol_binding pointed at the bad one.
func prunedBindingGateway(t *testing.T, upstreamURL string, emitter *e2eCaptureEmitter, badBinding configsync.ProtocolBinding) http.Handler {
	t.Helper()
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "mixed", UpstreamName: "gpt-4o", BaseURL: upstreamURL, Priority: 1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("mixed", []model.PoolKey{{ID: "k1", ProviderID: "mixed", Plaintext: "sk-test", Status: "enabled", Priority: 1}})

	provider := configsync.ProviderInfo{
		ID:      "mixed",
		BaseURL: upstreamURL,
		Status:  "active",
		ProtocolBindings: []configsync.ProtocolBinding{badBinding, {
			Name:               "openai-chat",
			OutboundProtocol:   bindingspec.OutboundOpenAI,
			PathPrefix:         "/v1",
			AuthScheme:         bindingspec.AuthBearer,
			TranslatorKey:      bindingspec.TranslatorPassthrough,
			CapabilityProfiles: []string{"openai.chat_completions.full"},
			Accepts: []configsync.BindingAccept{{
				Protocol:        bindingspec.InboundOpenAI,
				Capabilities:    []string{bindingspec.CapabilityChat},
				RequestContract: bindingspec.ContractChatCompletions,
			}},
		}},
		DefaultProtocolBinding: badBinding.Name,
	}
	provider, skipped, err := configsync.ValidateProviderProtocolBindingsRegistryForLoad(provider)
	if err != nil {
		t.Fatalf("load-time provider validation: %v", err)
	}
	if skipped != 1 {
		t.Fatalf("skipped bindings=%d, want 1", skipped)
	}
	if provider.DefaultProtocolBinding != "" {
		t.Fatalf("default_protocol_binding=%q, want cleared", provider.DefaultProtocolBinding)
	}

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{"mixed": provider})
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, emitter, nil, adapters, nil)
	opts := ingress.ServerOptions{}
	if emitter != nil {
		opts.Emitter = emitter
	}
	return ingress.NewServer(testGatewayConfig(), dispatcher, nil, opts).Handler()
}

// F6 / design §15.4 + §23.8: an Anthropic count_tokens request routed to a
// provider whose binding cannot express count_tokens must be rejected INSIDE
// the gateway — the upstream must never be contacted (fake outbound count = 0),
// so it can't 404 / mis-bill. Pre-binding designs could leak count_tokens to a
// GLM upstream; the binding resolver now fails closed.
func TestE2E_CountTokens_NonAnthropicProvider_RejectedLocally(t *testing.T) {
	var upstreamHits int
	var mu sync.Mutex
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		upstreamHits++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	// zhipu provider declares only GLM chat bindings (no count_tokens). zhipu
	// supports "anthropic" inbound in protocol_bindings, so the request clears the
	// condition-1 protocol filter and reaches binding resolution, which then
	// fails closed because no binding accepts count_tokens.
	gateway := newIPv4TestServer(t, newMultiBindingGateway(up.URL,
		[]string{"glm", "glm_coding"},
		[]model.PoolKey{{ID: "k1", ProviderID: "zhipu", Plaintext: "testid.testsecret", Status: "enabled", Priority: 1}},
	))
	defer gateway.Close()

	body := `{"model":"glm-4","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/messages/count_tokens", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("count_tokens on a non-count_tokens provider must be rejected, got 200 body=%s", b)
	}
	if resp.StatusCode != http.StatusUnprocessableEntity {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("count_tokens unsupported must return 422, got %d body=%s", resp.StatusCode, b)
	}
	var payload struct {
		Error struct {
			Code     string         `json:"code"`
			Metadata map[string]any `json:"metadata"`
		} `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode error response: %v", err)
	}
	if payload.Error.Code != "capability_not_supported" {
		t.Fatalf("error code=%q want capability_not_supported", payload.Error.Code)
	}
	if got := payload.Error.Metadata["missing_capability"]; got != "count_tokens" {
		t.Fatalf("missing_capability: got %v want count_tokens; payload=%+v", got, payload)
	}
	mu.Lock()
	defer mu.Unlock()
	if upstreamHits != 0 {
		t.Fatalf("upstream must NOT be contacted for an unsupported capability, got %d hits", upstreamHits)
	}
}

// F8 / design §7.3: even if an ambiguous binding config slips past startup
// validation, the request-time resolver must fail closed (ambiguous_binding)
// rather than pick a binding at random or contact an upstream.
func TestE2E_AmbiguousBinding_FailsClosedAtRuntime(t *testing.T) {
	var upstreamHits int
	var mu sync.Mutex
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		upstreamHits++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1, Capabilities: e2eDefaultRouteCapabilities,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "sk-test", Status: "enabled", Priority: 1}})

	// Two openai-chat bindings at identical priority + specificity → no unique
	// winner. Installed directly on the snapshot to bypass startup validation
	// and exercise the request-time guard.
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		"openai": {ID: "openai", BaseURL: up.URL, ProtocolBindings: []configsync.ProtocolBinding{
			ambiguousOpenAIChatBinding("a"),
			ambiguousOpenAIChatBinding("b"),
		}},
	})
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)
	gateway := newIPv4TestServer(t, ingress.NewServer(testGatewayConfig(), dispatcher, nil).Handler())
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("ambiguous binding must fail closed, got 200 body=%s", b)
	}
	mu.Lock()
	defer mu.Unlock()
	if upstreamHits != 0 {
		t.Fatalf("ambiguous binding must not contact upstream, got %d hits", upstreamHits)
	}
}

func TestE2E_BridgePolicyFailureSkipsBindingNotProvider(t *testing.T) {
	var upstreamHits int
	var mu sync.Mutex
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		upstreamHits++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-bridge-policy", "gpt-4o", []any{
			map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"},
		}, map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}))
	}))
	defer up.Close()

	emitter := &e2eCaptureEmitter{}
	gateway := newIPv4TestServer(t, bridgePolicyPrunedGateway(t, up.URL, emitter))
	defer gateway.Close()

	openAIResp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("openai request failed: %v", err)
	}
	defer func() { _ = openAIResp.Body.Close() }()
	if openAIResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(openAIResp.Body)
		t.Fatalf("same-protocol binding must still route, got %d body=%s", openAIResp.StatusCode, body)
	}

	anthropicResp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(`{"model":"gpt-4o","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("anthropic request failed: %v", err)
	}
	defer func() { _ = anthropicResp.Body.Close() }()
	body, _ := io.ReadAll(anthropicResp.Body)
	if anthropicResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("pruned cross-protocol binding must return 422, got %d body=%s", anthropicResp.StatusCode, body)
	}
	var payload struct {
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode error response: %v body=%s", err, body)
	}
	if payload.Error.Type != "invalid_request_error" || payload.Error.Code != "capability_not_supported" {
		t.Fatalf("error envelope type/code=%q/%q, want invalid_request_error/capability_not_supported; body=%s", payload.Error.Type, payload.Error.Code, body)
	}
	if !requestEventHasBindingError(emitter, "binding_not_available") {
		t.Fatalf("cross-protocol request body=%s, want request event binding_error=binding_not_available; events=%+v", body, emitter.request)
	}
	mu.Lock()
	defer mu.Unlock()
	if upstreamHits != 1 {
		t.Fatalf("only same-protocol request should contact upstream, got %d hits", upstreamHits)
	}
}

// ADR-0016 blast-radius regression: a publisher artifact carrying an
// anthropic+passthrough binding at the glm_coding endpoint — a tuple the
// PathTemplate table cannot express — must NOT take down the whole provider.
// Load prunes only that binding; the healthy sibling binding keeps routing and
// requests that needed the pruned binding fail closed per-request.
func TestE2E_UnexpressibleBindingSkipsBindingNotProvider(t *testing.T) {
	var upstreamHits int
	var mu sync.Mutex
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		upstreamHits++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-unexpressible", "gpt-4o", []any{
			map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"},
		}, map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}))
	}))
	defer up.Close()

	emitter := &e2eCaptureEmitter{}
	gateway := newIPv4TestServer(t, prunedBindingGateway(t, up.URL, emitter, configsync.ProtocolBinding{
		Name:               "anthropic-passthrough-at-glm-coding",
		OutboundProtocol:   bindingspec.OutboundGLMCoding,
		PathPrefix:         "/api/anthropic",
		AuthScheme:         bindingspec.AuthBearer,
		TranslatorKey:      bindingspec.TranslatorPassthrough,
		CapabilityProfiles: []string{"openai.chat_completions.full"},
		Accepts: []configsync.BindingAccept{{
			Protocol:        bindingspec.InboundAnthropic,
			Capabilities:    []string{bindingspec.CapabilityChat},
			RequestContract: bindingspec.ContractAnthropicMessages,
		}},
	}))
	defer gateway.Close()

	openAIResp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("openai request failed: %v", err)
	}
	defer func() { _ = openAIResp.Body.Close() }()
	if openAIResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(openAIResp.Body)
		t.Fatalf("healthy sibling binding must still route, got %d body=%s", openAIResp.StatusCode, body)
	}

	anthropicResp, err := http.Post(gateway.URL+"/v1/messages", "application/json", strings.NewReader(`{"model":"gpt-4o","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("anthropic request failed: %v", err)
	}
	defer func() { _ = anthropicResp.Body.Close() }()
	body, _ := io.ReadAll(anthropicResp.Body)
	if anthropicResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("pruned unexpressible binding must return 422, got %d body=%s", anthropicResp.StatusCode, body)
	}
	if !requestEventHasBindingError(emitter, "binding_not_available") {
		t.Fatalf("anthropic request body=%s, want request event binding_error=binding_not_available; events=%+v", body, emitter.request)
	}
	mu.Lock()
	defer mu.Unlock()
	if upstreamHits != 1 {
		t.Fatalf("only the healthy-binding request should contact upstream, got %d hits", upstreamHits)
	}
}

func requestEventHasBindingError(emitter *e2eCaptureEmitter, want string) bool {
	if emitter == nil || len(emitter.request) == 0 {
		return false
	}
	for i := len(emitter.request) - 1; i >= 0; i-- {
		event := emitter.request[i]
		for _, step := range event.Decision.Steps {
			if step.Attributes["binding_error"] == want {
				return true
			}
		}
		for _, attempt := range event.Decision.Attempts {
			if attempt.Attributes["binding_error"] == want {
				return true
			}
		}
	}
	return false
}
