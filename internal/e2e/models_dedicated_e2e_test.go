package e2e

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
)

type e2eModelsProviderResolver map[string]configsync.ProviderInfo

func (r e2eModelsProviderResolver) Resolve(providerID string) (configsync.ProviderInfo, bool) {
	info, ok := r[providerID]
	return info, ok
}

func TestE2E_Models_DedicatedPassthroughAndOrdinaryKey(t *testing.T) {
	const dedicatedToken = "rk-e2e-dedicated"
	const ordinaryToken = "sk-e2e-normal"
	const upstreamBody = `{"object":"list","data":[{"id":"glm-4.6","object":"model","owned_by":"zhipu"},{"id":"glm-4.7","object":"model","owned_by":"zhipu"}]}`

	var upstreamCalls atomic.Int64
	upstream := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if r.URL.Path != "/api/coding/paas/v4/models" {
			t.Fatalf("upstream path = %s, want /api/coding/paas/v4/models", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer dedicated-secret" {
			t.Fatalf("upstream Authorization = %q, want Bearer dedicated-secret", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(upstreamBody))
	}))
	defer upstream.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o", Priority: 1}})
	catalog.InjectSingleModel("kimi-k2", []model.ModelRoute{{ProviderID: "moonshot", UpstreamName: "kimi-k2", Priority: 1}})
	catalog.InjectSingleModel("MiniMax-M1", []model.ModelRoute{{ProviderID: "minimax", UpstreamName: "MiniMax-M1", Priority: 1}})

	dedicatedMeta := &model.KeyMeta{
		KeyID:  "key-dedicated-models",
		Status: model.KeyStatusActive,
		DedicatedUpstream: &model.DedicatedUpstreamCredential{
			UpstreamKeyID:          "uk-e2e-models",
			Ciphertext:             "kms:local:e2e-models",
			CiphertextVersion:      1,
			CiphertextSHA256:       "sha256:e2e-models",
			KMSKeyID:               "kms-key-e2e-models",
			Status:                 model.DedicatedUpstreamStatusActive,
			ExpiresAt:              1893456000,
			UpdatedAt:              "2026-06-17T00:00:00Z",
			FallbackAllowed:        false,
			FallbackAllowedPresent: true,
			Endpoints: []model.DedicatedUpstreamEndpoint{{
				ClientProtocol:   "openai",
				ProviderID:       "glm-openai",
				ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough,
			}},
		},
	}
	ordinaryMeta := &model.KeyMeta{
		KeyID:         "key-ordinary-models",
		Status:        model.KeyStatusActive,
		AllowedModels: []string{"gpt-4o", "kimi-k2"},
	}
	store := &e2eKeyStore{data: map[string]*model.KeyMeta{
		e2eKeyHash(dedicatedToken): dedicatedMeta,
		e2eKeyHash(ordinaryToken):  ordinaryMeta,
	}}
	chain := auth.NewChain()
	chain.Register(auth.NewKeyValidator(e2eTestHMACSecret, store))
	chain.Register(auth.NewStatusChecker())

	decryptor := &e2eDedicatedDecryptor{plaintext: "dedicated-secret"}
	cache := model.NewDedicatedCredentialCache(decryptor, model.DedicatedCredentialCacheOptions{
		TTL:         model.TestDedicatedCacheTTL,
		NegativeTTL: model.TestDedicatedNegativeCacheTTL,
		MaxEntries:  8,
	})
	resolver := e2eModelsProviderResolver{
		"glm-openai": {
			ID:      "glm-openai",
			Status:  "active",
			BaseURL: upstream.URL + "/api/coding/paas/v4",
			ProtocolBindings: []configsync.ProtocolBinding{{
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
			}},
		},
	}

	srv := ingress.NewServer(testGatewayConfig(), nil, chain, ingress.ServerOptions{
		Catalog:                  catalog,
		DedicatedCredentialCache: cache,
		ProviderResolver:         resolver,
	})
	gateway := newIPv4TestServer(t, srv.Handler())
	defer gateway.Close()

	dedicatedStatus, dedicatedBody := getModelsWithBearer(t, gateway.URL, dedicatedToken)
	t.Logf("dedicated /v1/models response: status=%d body=%s", dedicatedStatus, dedicatedBody)
	if dedicatedStatus != http.StatusOK {
		t.Fatalf("dedicated status = %d, want 200", dedicatedStatus)
	}
	if dedicatedBody != upstreamBody {
		t.Fatalf("dedicated body must be upstream JSON\n got: %s\nwant: %s", dedicatedBody, upstreamBody)
	}
	for _, platformModel := range []string{"kimi-k2", "MiniMax-M1", "gpt-4o"} {
		if strings.Contains(dedicatedBody, platformModel) {
			t.Fatalf("dedicated response leaked platform model %q: %s", platformModel, dedicatedBody)
		}
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("dedicated request should call upstream once, got %d", upstreamCalls.Load())
	}

	ordinaryStatus, ordinaryBody := getModelsWithBearer(t, gateway.URL, ordinaryToken)
	t.Logf("ordinary /v1/models response: status=%d body=%s", ordinaryStatus, ordinaryBody)
	if ordinaryStatus != http.StatusOK {
		t.Fatalf("ordinary status = %d, want 200", ordinaryStatus)
	}
	if !strings.Contains(ordinaryBody, "gpt-4o") || !strings.Contains(ordinaryBody, "kimi-k2") {
		t.Fatalf("ordinary key should use catalog allowed_models, body=%s", ordinaryBody)
	}
	if strings.Contains(ordinaryBody, "glm-4.6") || strings.Contains(ordinaryBody, "glm-4.7") {
		t.Fatalf("ordinary key should not use dedicated upstream response, body=%s", ordinaryBody)
	}
}

func getModelsWithBearer(t *testing.T, gatewayURL, token string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, gatewayURL+"/v1/models", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("models request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, strings.TrimSpace(string(body))
}
