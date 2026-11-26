package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

type dedicatedPassthroughUpstreamCall struct {
	Method string
	Path   string
	Auth   string
	Model  string
}

type dedicatedPassthroughUpstreamRecorder struct {
	mu    sync.Mutex
	calls []dedicatedPassthroughUpstreamCall
}

func (r *dedicatedPassthroughUpstreamRecorder) record(call dedicatedPassthroughUpstreamCall) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *dedicatedPassthroughUpstreamRecorder) snapshot() []dedicatedPassthroughUpstreamCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]dedicatedPassthroughUpstreamCall, len(r.calls))
	copy(out, r.calls)
	return out
}

func TestE2E_DedicatedChatPassesThroughModelsAndAllowedModels(t *testing.T) {
	const unrestrictedToken = "rk-dedicated-open"
	const restrictedToken = "rk-dedicated-restricted"
	const ordinaryToken = "sk-ordinary"
	const upstreamModelsBody = `{"object":"list","data":[{"id":"glm-4.6","object":"model","owned_by":"zhipu"},{"id":"glm-5-turbo","object":"model","owned_by":"zhipu"},{"id":"glm-5-air","object":"model","owned_by":"zhipu"}]}`

	recorder := &dedicatedPassthroughUpstreamRecorder{}
	upstreamServer := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/coding/paas/v4/models":
			recorder.record(dedicatedPassthroughUpstreamCall{Method: r.Method, Path: r.URL.Path, Auth: r.Header.Get("Authorization")})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(upstreamModelsBody))
		case r.Method == http.MethodPost:
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			recorder.record(dedicatedPassthroughUpstreamCall{
				Method: r.Method,
				Path:   r.URL.Path,
				Auth:   r.Header.Get("Authorization"),
				Model:  body.Model,
			})
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(openAIChatCompletionResponse("chatcmpl-dedicated-model", body.Model, []any{
				map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": "dedicated ok"},
					"finish_reason": "stop",
				},
			}, map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5}))
		default:
			http.Error(w, "unexpected upstream path", http.StatusNotFound)
		}
	}))
	defer upstreamServer.Close()

	events := &reliabilityEventCapture{}
	gateway := newIPv4TestServer(t, newDedicatedModelPassthroughGateway(t, upstreamServer.URL, events, unrestrictedToken, restrictedToken, ordinaryToken))
	defer gateway.Close()

	status, body := postChatWithBearer(t, gateway.URL, unrestrictedToken, "glm-5-turbo")
	if status != http.StatusOK {
		t.Fatalf("dedicated glm-5-turbo status = %d body=%s", status, body)
	}
	t.Logf("dedicated glm-5-turbo response: status=%d body=%s", status, body)
	assertLatestChatCall(t, recorder, dedicatedPassthroughUpstreamCall{
		Method: http.MethodPost,
		Path:   "/api/coding/paas/v4/chat/completions",
		Auth:   "Bearer dedicated-secret",
		Model:  "glm-5-turbo",
	})
	event := waitForRequestEvents(t, events, 1)[0]
	if event.Request.CredentialSource != model.CredentialSourceDedicatedUpstream ||
		event.Request.ProviderID != "glm-openai" ||
		event.Request.DedicatedProviderID != "glm-openai" ||
		event.Request.UpstreamModel != "glm-5-turbo" {
		t.Fatalf("dedicated RequestEvent missing passthrough facts: request=%+v", event.Request)
	}
	if event.Request.FallbackToPool == nil || *event.Request.FallbackToPool {
		t.Fatalf("dedicated RequestEvent must record fallback_to_pool=false: request=%+v", event.Request)
	}
	t.Logf("dedicated RequestEvent: provider=%s dedicated_provider=%s upstream_model=%s credential_source=%s fallback_to_pool=%v upstream_protocol=%s resolved_api_type=%s",
		event.Request.ProviderID,
		event.Request.DedicatedProviderID,
		event.Request.UpstreamModel,
		event.Request.CredentialSource,
		*event.Request.FallbackToPool,
		event.Request.UpstreamProtocol,
		event.Request.ResolvedApiType,
	)

	status, body = postChatWithBearer(t, gateway.URL, unrestrictedToken, "glm-not-in-platform-catalog")
	if status != http.StatusOK {
		t.Fatalf("dedicated catalog-absent status = %d body=%s", status, body)
	}
	t.Logf("dedicated catalog-absent response: status=%d body=%s", status, body)
	assertLatestChatCall(t, recorder, dedicatedPassthroughUpstreamCall{
		Method: http.MethodPost,
		Path:   "/api/coding/paas/v4/chat/completions",
		Auth:   "Bearer dedicated-secret",
		Model:  "glm-not-in-platform-catalog",
	})

	modelsStatus, modelsBody := getModelsWithBearer(t, gateway.URL, restrictedToken)
	if modelsStatus != http.StatusOK {
		t.Fatalf("restricted /v1/models status=%d body=%s", modelsStatus, modelsBody)
	}
	modelIDs := modelIDsFromDedicatedPassthroughBody(t, modelsBody)
	if len(modelIDs) != 1 || modelIDs[0] != "glm-5-turbo" {
		t.Fatalf("restricted /v1/models should expose only allowed model, ids=%v body=%s", modelIDs, modelsBody)
	}
	t.Logf("restricted /v1/models response: status=%d ids=%v body=%s", modelsStatus, modelIDs, modelsBody)

	beforeRejectCalls := len(recorder.snapshot())
	status, body = postChatWithBearer(t, gateway.URL, restrictedToken, "glm-5-air")
	if status != http.StatusForbidden || !strings.Contains(body, `"code":"model_not_allowed"`) {
		t.Fatalf("restricted disallowed chat should return model_not_allowed 403, status=%d body=%s", status, body)
	}
	t.Logf("restricted disallowed chat response: status=%d body=%s", status, body)
	if afterRejectCalls := len(recorder.snapshot()); afterRejectCalls != beforeRejectCalls {
		t.Fatalf("disallowed dedicated chat must not call upstream, before=%d after=%d", beforeRejectCalls, afterRejectCalls)
	}

	status, body = postChatWithBearer(t, gateway.URL, ordinaryToken, "gpt-4o")
	if status != http.StatusOK {
		t.Fatalf("ordinary chat status = %d body=%s", status, body)
	}
	t.Logf("ordinary chat response: status=%d body=%s", status, body)
	assertLatestChatCall(t, recorder, dedicatedPassthroughUpstreamCall{
		Method: http.MethodPost,
		Path:   "/v1/chat/completions",
		Auth:   "Bearer ordinary-pool-secret",
		Model:  "gpt-4o",
	})
}

func newDedicatedModelPassthroughGateway(t *testing.T, upstreamURL string, events *reliabilityEventCapture, unrestrictedToken, restrictedToken, ordinaryToken string) http.Handler {
	t.Helper()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-5-turbo", []model.ModelRoute{{
		ProviderID:   "shared-glm",
		UpstreamName: "glm-5-turbo",
		BaseURL:      upstreamURL,
		Priority:     1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      upstreamURL,
		Priority:     1,
		Capabilities: e2eDefaultRouteCapabilities,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("shared-glm", []model.PoolKey{{ID: "shared-glm-key", ProviderID: "shared-glm", Plaintext: "shared-glm-secret", Status: model.PoolKeyStatusEnabled, Priority: 1}})
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "ordinary-pool-key", ProviderID: "openai", Plaintext: "ordinary-pool-secret", Status: model.PoolKeyStatusEnabled, Priority: 1}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		"shared-glm": {ID: "shared-glm", Status: "active", BaseURL: upstreamURL, ProtocolBindings: []configsync.ProtocolBinding{openAIChatBinding("shared-glm-openai")}},
		"openai":     {ID: "openai", Status: "active", BaseURL: upstreamURL, ProtocolBindings: []configsync.ProtocolBinding{openAIChatBinding("openai-chat")}},
		"glm-openai": {ID: "glm-openai", Status: "active", BaseURL: upstreamURL, OwnedBy: "zhipu", Visibility: configsync.ProviderVisibilityDedicatedOnly, VisibilityPresent: true, CredentialSource: model.CredentialSourceDedicatedUpstream, AllowedRouteKinds: []string{configsync.ProviderRouteKindDedicated}, ProtocolBindings: []configsync.ProtocolBinding{glmCodingOpenAIChatBinding()}},
	})

	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, events, nil, adapters, nil)
	dedicatedCache := model.NewDedicatedCredentialCache(&e2eDedicatedDecryptor{plaintext: "dedicated-secret"}, model.DedicatedCredentialCacheOptions{
		TTL:         model.TestDedicatedCacheTTL,
		NegativeTTL: model.TestDedicatedNegativeCacheTTL,
		MaxEntries:  8,
	})
	dispatcher.SetDedicatedCredentialCache(dedicatedCache)

	store := &e2eKeyStore{data: map[string]*model.KeyMeta{
		e2eKeyHash(unrestrictedToken): dedicatedPassthroughMeta("key-dedicated-open", nil),
		e2eKeyHash(restrictedToken):   dedicatedPassthroughMeta("key-dedicated-restricted", []string{"glm-5-turbo"}),
		e2eKeyHash(ordinaryToken):     {KeyID: "key-ordinary", Status: model.KeyStatusActive, AllowedModels: []string{"gpt-4o"}},
	}}
	chain := auth.NewChain()
	chain.Register(auth.NewKeyValidator(e2eTestHMACSecret, store))
	chain.Register(auth.NewStatusChecker())

	providerResolver := e2eModelsProviderResolver{
		"glm-openai": {ID: "glm-openai", Status: "active", BaseURL: upstreamURL, OwnedBy: "zhipu", Visibility: configsync.ProviderVisibilityDedicatedOnly, VisibilityPresent: true, CredentialSource: model.CredentialSourceDedicatedUpstream, AllowedRouteKinds: []string{configsync.ProviderRouteKindDedicated}, ProtocolBindings: []configsync.ProtocolBinding{glmCodingOpenAIChatBinding()}},
	}
	return ingress.NewServer(testGatewayConfig(), dispatcher, chain, ingress.ServerOptions{
		Catalog:                  catalog,
		Emitter:                  events,
		DedicatedCredentialCache: dedicatedCache,
		ProviderResolver:         providerResolver,
	}).Handler()
}

func dedicatedPassthroughMeta(keyID string, allowed []string) *model.KeyMeta {
	return &model.KeyMeta{
		KeyID:         keyID,
		Status:        model.KeyStatusActive,
		AllowedModels: allowed,
		DedicatedUpstream: &model.DedicatedUpstreamCredential{
			UpstreamKeyID:          "uk-" + keyID,
			Ciphertext:             "kms:local:" + keyID,
			CiphertextVersion:      1,
			CiphertextSHA256:       "sha256:" + keyID,
			KMSKeyID:               "kms-key-" + keyID,
			Status:                 model.DedicatedUpstreamStatusActive,
			ExpiresAt:              1893456000,
			UpdatedAt:              "2026-06-17T00:00:00Z",
			FallbackAllowed:        false,
			FallbackAllowedPresent: true,
			Endpoints: []model.DedicatedUpstreamEndpoint{{
				ClientProtocol:   bindingspec.InboundOpenAI,
				ProviderID:       "glm-openai",
				ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough,
			}},
		},
	}
}

func glmCodingOpenAIChatBinding() configsync.ProtocolBinding {
	return configsync.ProtocolBinding{
		Name:             "glm-coding-openai-chat",
		Priority:         100,
		OutboundProtocol: bindingspec.OutboundGLMCoding,
		PathPrefix:       "/api/coding/paas/v4",
		AuthScheme:       bindingspec.AuthBearer,
		TranslatorKey:    bindingspec.TranslatorPassthrough,
		Accepts: []configsync.BindingAccept{{
			Protocol:        bindingspec.InboundOpenAI,
			Capabilities:    []string{bindingspec.CapabilityChat},
			RequestContract: bindingspec.ContractChatCompletions,
		}},
		CapabilityProfiles: []string{"openai.chat_completions.full"},
	}
}

func openAIChatBinding(name string) configsync.ProtocolBinding {
	return configsync.ProtocolBinding{
		Name:             name,
		Priority:         100,
		OutboundProtocol: bindingspec.OutboundOpenAI,
		PathPrefix:       "/v1",
		AuthScheme:       bindingspec.AuthBearer,
		TranslatorKey:    bindingspec.TranslatorPassthrough,
		Accepts: []configsync.BindingAccept{{
			Protocol:        bindingspec.InboundOpenAI,
			Capabilities:    []string{bindingspec.CapabilityChat},
			RequestContract: bindingspec.ContractChatCompletions,
		}},
		CapabilityProfiles: []string{"openai.chat_completions.full"},
	}
}

func postChatWithBearer(t *testing.T, gatewayURL, token, modelID string) (int, string) {
	t.Helper()
	body := `{"model":"` + modelID + `","messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, gatewayURL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build chat request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("chat request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read chat body: %v", err)
	}
	return resp.StatusCode, strings.TrimSpace(string(respBody))
}

func assertLatestChatCall(t *testing.T, recorder *dedicatedPassthroughUpstreamRecorder, want dedicatedPassthroughUpstreamCall) {
	t.Helper()
	calls := recorder.snapshot()
	if len(calls) == 0 {
		t.Fatal("no upstream calls recorded")
	}
	got := calls[len(calls)-1]
	if got.Method != want.Method || got.Path != want.Path || got.Auth != want.Auth || got.Model != want.Model {
		t.Fatalf("latest upstream call mismatch\n got: %+v\nwant: %+v\nall: %+v", got, want, calls)
	}
}

func modelIDsFromDedicatedPassthroughBody(t *testing.T, body string) []string {
	t.Helper()
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("decode models body: %v body=%s", err, body)
	}
	ids := make([]string, 0, len(payload.Data))
	for _, entry := range payload.Data {
		ids = append(ids, entry.ID)
	}
	return ids
}
