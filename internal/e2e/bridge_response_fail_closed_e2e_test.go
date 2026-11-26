package e2e

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

func TestE2E_AnthropicClientDoesNotReceiveRawOpenAIChunksOnBridgeTransformError(t *testing.T) {
	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("test response writer must support http.Flusher")
			return
		}
		_, _ = io.WriteString(w, `data: {"object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":`) // malformed OpenAI SSE frame
		flusher.Flush()
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newAnthropicToOpenAIBridgeGateway(up.URL))
	defer gateway.Close()

	reqBody := `{"model":"claude-3-5-sonnet","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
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
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	bodyText := string(body)

	// 2026-10-15 early-flush contract: headers are committed to the client
	// the moment the upstream answers 2xx, so a bridge transform failure
	// discovered on the first (malformed) frame can no longer synthesize a
	// 502 envelope — the client sees the committed 200 stream torn down
	// with no payload. The fail-closed property this test locks is that
	// the raw OpenAI bytes never reach the Anthropic client.
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected committed 200 stream (torn down on transform error), got %d body=%s", resp.StatusCode, bodyText)
	}
	if strings.Contains(bodyText, "data:") {
		t.Fatalf("transform failure must tear the stream down before any frame reaches the client; body=%s", bodyText)
	}
	for _, leak := range []string{`"choices"`, "chat.completion.chunk", `"delta"`} {
		if strings.Contains(bodyText, leak) {
			t.Fatalf("Anthropic client response leaked raw OpenAI marker %q in body=%s", leak, bodyText)
		}
	}
	if strings.Contains(bodyText, "overloaded_error") {
		t.Fatalf("bridge transform error must not be reported as overloaded_error; body=%s", bodyText)
	}
}

const (
	e2eProtocolStrategyProductID = "prod_protocol_strategy"
	e2eProtocolStrategyBearer    = "protocol-strategy-key"
)

func newAnthropicToOpenAIBridgeGateway(upstreamURL string) http.Handler {
	policy := e2eHighLossProductPolicy()
	return newAnthropicToOpenAIBridgeGatewayWithProductPolicy(upstreamURL, &policy)
}

func newAnthropicToOpenAIBridgeGatewayWithProductPolicy(upstreamURL string, policy *configsync.ProductRuntimePolicy) http.Handler {
	return newAnthropicToOpenAIBridgeGatewayWithProductPolicyAndEmitter(upstreamURL, policy, nil)
}

func newAnthropicToOpenAIBridgeGatewayWithoutProductPolicyWithEmitter(upstreamURL string, emitter observe.EventEmitter) http.Handler {
	return newAnthropicToOpenAIBridgeGatewayWithProductPolicyAndEmitter(upstreamURL, nil, emitter)
}

func newAnthropicToOpenAIBridgeGatewayWithProductPolicyAndEmitter(upstreamURL string, policy *configsync.ProductRuntimePolicy, emitter observe.EventEmitter) http.Handler {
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
			ID:               "openai",
			BaseURL:          upstreamURL,
			Status:           "active",
			ProtocolBindings: e2eProtocolBindings([]string{"openai"}),
		},
	})
	var chain *auth.Chain
	autoAuthorize := false
	if policy != nil {
		planner.SetProductRouteIndex(e2eProtocolStrategyProductRouteIndex(*policy))
		chain = e2eProtocolStrategyAuthChain(policy.ProductID)
		autoAuthorize = true
	}
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, emitter, nil, adapters, respkg.NewDefaultFormatterRegistry())

	var opts []ingress.ServerOptions
	if emitter != nil {
		opts = append(opts, ingress.ServerOptions{Emitter: emitter})
	}
	srv := ingress.NewServer(testGatewayConfig(), dispatcher, chain, opts...)
	handler := srv.Handler()
	if !autoAuthorize {
		return handler
	}
	return e2eProtocolStrategyAuthorizeHandler(handler)
}

func e2eHighLossProductPolicy() configsync.ProductRuntimePolicy {
	return configsync.ProductRuntimePolicy{
		SchemaVersion:                   configsync.ProductRuntimePolicySchemaVersion,
		Revision:                        1,
		ProductID:                       e2eProtocolStrategyProductID,
		Status:                          "active",
		ProtocolStrategy:                "auto", // retired product loss switch (ADR-0015 S1), parsed but ignored
		AllowHighLossBridgeWhenNoNative: true,
	}
}

func e2eProtocolStrategyAuthChain(productID string) *auth.Chain {
	meta := &model.KeyMeta{
		KeyID:      "key-protocol-strategy",
		Status:     model.KeyStatusActive,
		ScopeAttrs: map[string]string{"product_id": productID},
	}
	store := &e2eKeyStore{data: map[string]*model.KeyMeta{e2eKeyHash(e2eProtocolStrategyBearer): meta}}
	chain := auth.NewChain()
	chain.Register(auth.NewKeyValidator(e2eTestHMACSecret, store))
	chain.Register(auth.NewStatusChecker())
	return chain
}

func e2eProtocolStrategyAuthorizeHandler(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			r.Header.Set("Authorization", "Bearer "+e2eProtocolStrategyBearer)
		}
		handler.ServeHTTP(w, r)
	})
}

func e2eProtocolStrategyProductRouteIndex(policy configsync.ProductRuntimePolicy) *configsync.ProductRouteIndex {
	cfg := &configsync.GatewayConfig{
		ProductPolicies: map[string]configsync.ProductRuntimePolicy{
			policy.ProductID: policy,
		},
	}
	idx, err := configsync.CompileProductRouteIndex(cfg)
	if err != nil {
		panic(err)
	}
	if rejections := idx.Rejections(); len(rejections) > 0 {
		panic(rejections)
	}
	return idx
}
