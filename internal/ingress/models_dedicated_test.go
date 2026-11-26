package ingress

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

type modelsMetaChecker struct {
	meta *model.KeyMeta
}

func (c modelsMetaChecker) Name() string { return "models-meta" }

func (c modelsMetaChecker) Check(_ *http.Request, rc *model.RequestContext) error {
	rc.KeyID = c.meta.KeyID
	rc.Meta = c.meta
	return nil
}

type modelsProviderResolver map[string]configsync.ProviderInfo

func (r modelsProviderResolver) Resolve(providerID string) (configsync.ProviderInfo, bool) {
	info, ok := r[providerID]
	return info, ok
}

type modelsDecryptor struct {
	plaintext string
	err       error
	calls     atomic.Int64
}

func (d *modelsDecryptor) Decrypt(_ context.Context, _ string) (string, error) {
	d.calls.Add(1)
	if d.err != nil {
		return "", d.err
	}
	return d.plaintext, nil
}

func newModelsAuthChain(meta *model.KeyMeta) *auth.Chain {
	chain := auth.NewChain()
	chain.Register(modelsMetaChecker{meta: meta})
	return chain
}

func dedicatedModelsCredential(endpoints ...model.DedicatedUpstreamEndpoint) *model.DedicatedUpstreamCredential {
	if len(endpoints) == 0 {
		endpoints = []model.DedicatedUpstreamEndpoint{{
			ClientProtocol:   "openai",
			ProviderID:       "glm-openai",
			ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough,
		}}
	}
	return &model.DedicatedUpstreamCredential{
		UpstreamKeyID:          "uk-dedicated-1",
		Ciphertext:             "kms:local:ciphertext",
		CiphertextVersion:      1,
		CiphertextSHA256:       "sha256:models-ciphertext",
		KMSKeyID:               "kms-key-models",
		Status:                 model.DedicatedUpstreamStatusActive,
		ExpiresAt:              time.Now().Add(time.Hour).Unix(),
		UpdatedAt:              "2026-06-17T00:00:00Z",
		FallbackAllowed:        false,
		FallbackAllowedPresent: true,
		Endpoints:              endpoints,
	}
}

func modelsCatalogWithPlatformModels() *model.ModelCatalog {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("glm-platform-alias", []model.ModelRoute{{ProviderID: "glm-openai", UpstreamName: "glm-4.6", Priority: 1}})
	catalog.InjectSingleModel("kimi-k2", []model.ModelRoute{{ProviderID: "moonshot", UpstreamName: "kimi-k2", Priority: 1}})
	catalog.InjectSingleModel("MiniMax-M1", []model.ModelRoute{{ProviderID: "minimax", UpstreamName: "MiniMax-M1", Priority: 1}})
	return catalog
}

func modelsProvider(baseURL string) configsync.ProviderInfo {
	return configsync.ProviderInfo{
		ID:      "glm-openai",
		Status:  "active",
		BaseURL: baseURL,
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
	}
}

func dedicatedModelsServer(t *testing.T, upstreamStatus int, upstreamBody string) (*Server, *httptest.Server, *modelsDecryptor, *atomic.Int64) {
	t.Helper()
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("upstream method = %s, want GET", r.Method)
		}
		if r.URL.Path != "/api/coding/paas/v4/models" {
			t.Errorf("upstream path = %s, want /api/coding/paas/v4/models", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer upstream-secret" {
			t.Errorf("upstream Authorization = %q, want Bearer upstream-secret", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(upstreamStatus)
		_, _ = w.Write([]byte(upstreamBody))
	}))
	t.Cleanup(upstream.Close)

	decryptor := &modelsDecryptor{plaintext: "upstream-secret"}
	cache := model.NewDedicatedCredentialCache(decryptor, model.DedicatedCredentialCacheOptions{
		TTL:         model.TestDedicatedCacheTTL,
		NegativeTTL: model.TestDedicatedNegativeCacheTTL,
		MaxEntries:  8,
	})
	meta := &model.KeyMeta{
		KeyID:             "rk-dedicated-models",
		Status:            model.KeyStatusActive,
		DedicatedUpstream: dedicatedModelsCredential(),
	}
	srv := NewServer(testConfig(), nil, newModelsAuthChain(meta), ServerOptions{
		Catalog:                  modelsCatalogWithPlatformModels(),
		DedicatedCredentialCache: cache,
		ProviderResolver:         modelsProviderResolver{"glm-openai": modelsProvider(upstream.URL + "/api/coding/paas/v4")},
	})
	return srv, upstream, decryptor, &upstreamCalls
}

func dedicatedModelsServerWithMeta(t *testing.T, upstreamStatus int, upstreamBody string, meta *model.KeyMeta) (*Server, *httptest.Server, *modelsDecryptor, *atomic.Int64) {
	t.Helper()
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("upstream method = %s, want GET", r.Method)
		}
		if r.URL.Path != "/api/coding/paas/v4/models" {
			t.Errorf("upstream path = %s, want /api/coding/paas/v4/models", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer upstream-secret" {
			t.Errorf("upstream Authorization = %q, want Bearer upstream-secret", got)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(upstreamStatus)
		_, _ = w.Write([]byte(upstreamBody))
	}))
	t.Cleanup(upstream.Close)

	decryptor := &modelsDecryptor{plaintext: "upstream-secret"}
	cache := model.NewDedicatedCredentialCache(decryptor, model.DedicatedCredentialCacheOptions{
		TTL:         model.TestDedicatedCacheTTL,
		NegativeTTL: model.TestDedicatedNegativeCacheTTL,
		MaxEntries:  8,
	})
	srv := NewServer(testConfig(), nil, newModelsAuthChain(meta), ServerOptions{
		Catalog:                  modelsCatalogWithPlatformModels(),
		DedicatedCredentialCache: cache,
		ProviderResolver:         modelsProviderResolver{"glm-openai": modelsProvider(upstream.URL + "/api/coding/paas/v4")},
	})
	return srv, upstream, decryptor, &upstreamCalls
}

func modelIDsFromBody(t *testing.T, body string) []string {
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

func containsModel(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func TestModels_DedicatedKeyProxiesUpstreamModels(t *testing.T) {
	upstreamBody := `{"object":"list","data":[{"id":"glm-4.6","object":"model","owned_by":"zhipu"},{"id":"glm-4.7","object":"model","owned_by":"zhipu"}]}`
	srv, _, decryptor, upstreamCalls := dedicatedModelsServer(t, http.StatusOK, upstreamBody)

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 body=%s", w.Code, w.Body.String())
	}
	if got := strings.TrimSpace(w.Body.String()); got != upstreamBody {
		t.Fatalf("dedicated /v1/models must pass through upstream JSON\n got: %s\nwant: %s", got, upstreamBody)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", upstreamCalls.Load())
	}
	if decryptor.calls.Load() != 1 {
		t.Fatalf("decrypt calls = %d, want 1 via shared cache", decryptor.calls.Load())
	}
}

func TestModels_DedicatedKeyDoesNotReturnPlatformCatalog(t *testing.T) {
	srv, _, _, _ := dedicatedModelsServer(t, http.StatusOK, `{"object":"list","data":[{"id":"glm-4.6","object":"model"}]}`)

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 body=%s", w.Code, w.Body.String())
	}
	ids := modelIDsFromBody(t, w.Body.String())
	for _, leaked := range []string{"kimi-k2", "MiniMax-M1", "glm-platform-alias"} {
		if containsModel(ids, leaked) {
			t.Fatalf("dedicated /v1/models leaked platform model %q in ids=%v", leaked, ids)
		}
	}
	if !containsModel(ids, "glm-4.6") {
		t.Fatalf("dedicated /v1/models did not return upstream model, ids=%v", ids)
	}
}

func TestModels_DedicatedAllowedModelsFiltersUpstreamModels(t *testing.T) {
	meta := &model.KeyMeta{
		KeyID:             "rk-dedicated-models",
		Status:            model.KeyStatusActive,
		AllowedModels:     []string{"glm-5-turbo"},
		DedicatedUpstream: dedicatedModelsCredential(),
	}
	srv, _, _, _ := dedicatedModelsServerWithMeta(t, http.StatusOK, `{"object":"list","data":[{"id":"glm-4.6","object":"model"},{"id":"glm-5-turbo","object":"model"},{"id":"glm-5-air","object":"model"}]}`, meta)

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 body=%s", w.Code, w.Body.String())
	}
	ids := modelIDsFromBody(t, w.Body.String())
	if len(ids) != 1 || ids[0] != "glm-5-turbo" {
		t.Fatalf("dedicated allowed_models should filter upstream list to glm-5-turbo, ids=%v body=%s", ids, w.Body.String())
	}
}

func TestModels_DedicatedEmptyAllowedModelsReturnsAllUpstreamModels(t *testing.T) {
	meta := &model.KeyMeta{
		KeyID:             "rk-dedicated-models",
		Status:            model.KeyStatusActive,
		AllowedModels:     nil,
		DedicatedUpstream: dedicatedModelsCredential(),
	}
	srv, _, _, _ := dedicatedModelsServerWithMeta(t, http.StatusOK, `{"object":"list","data":[{"id":"glm-4.6","object":"model"},{"id":"glm-5-turbo","object":"model"},{"id":"glm-5-air","object":"model"}]}`, meta)

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 body=%s", w.Code, w.Body.String())
	}
	ids := modelIDsFromBody(t, w.Body.String())
	for _, want := range []string{"glm-4.6", "glm-5-turbo", "glm-5-air"} {
		if !containsModel(ids, want) {
			t.Fatalf("dedicated empty allowed_models should return upstream model %q, ids=%v body=%s", want, ids, w.Body.String())
		}
	}
}

func TestModels_DedicatedOpenAIEndpointMissingFailsClosed(t *testing.T) {
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"glm-4.6"}]}`))
	}))
	defer upstream.Close()

	meta := &model.KeyMeta{
		KeyID:  "rk-dedicated-models",
		Status: model.KeyStatusActive,
		DedicatedUpstream: dedicatedModelsCredential(model.DedicatedUpstreamEndpoint{
			ClientProtocol:   "anthropic",
			ProviderID:       "glm-anthropic",
			ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough,
		}),
	}
	srv := NewServer(testConfig(), nil, newModelsAuthChain(meta), ServerOptions{
		Catalog:                  modelsCatalogWithPlatformModels(),
		DedicatedCredentialCache: model.NewDedicatedCredentialCache(&modelsDecryptor{plaintext: "upstream-secret"}, model.DedicatedCredentialCacheOptions{}),
		ProviderResolver:         modelsProviderResolver{"glm-openai": modelsProvider(upstream.URL)},
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code == http.StatusOK {
		t.Fatalf("dedicated endpoint missing must fail closed, got 200 body=%s", w.Body.String())
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("upstream calls = %d, want 0", upstreamCalls.Load())
	}
	if strings.Contains(w.Body.String(), "kimi-k2") || strings.Contains(w.Body.String(), "MiniMax-M1") {
		t.Fatalf("fail-closed response must not contain platform catalog: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "dedicated_endpoint_missing") {
		t.Fatalf("error should identify dedicated endpoint miss, body=%s", w.Body.String())
	}
}

func TestModels_DedicatedDecryptFailureFailsClosed(t *testing.T) {
	var upstreamCalls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	decryptor := &modelsDecryptor{err: errors.New("kms unavailable")}
	meta := &model.KeyMeta{
		KeyID:             "rk-dedicated-models",
		Status:            model.KeyStatusActive,
		DedicatedUpstream: dedicatedModelsCredential(),
	}
	srv := NewServer(testConfig(), nil, newModelsAuthChain(meta), ServerOptions{
		Catalog:                  modelsCatalogWithPlatformModels(),
		DedicatedCredentialCache: model.NewDedicatedCredentialCache(decryptor, model.DedicatedCredentialCacheOptions{}),
		ProviderResolver:         modelsProviderResolver{"glm-openai": modelsProvider(upstream.URL)},
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code == http.StatusOK {
		t.Fatalf("decrypt failure must fail closed, got 200 body=%s", w.Body.String())
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("upstream calls = %d, want 0", upstreamCalls.Load())
	}
	if strings.Contains(w.Body.String(), "kimi-k2") || strings.Contains(w.Body.String(), "MiniMax-M1") {
		t.Fatalf("decrypt failure must not fall back to platform catalog: %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "credential_unavailable") {
		t.Fatalf("error should identify credential failure, body=%s", w.Body.String())
	}
}

func TestModels_DedicatedUpstreamAuthAndRateLimitErrors(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		wantCode   string
		wantStatus int
	}{
		{name: "401", status: http.StatusUnauthorized, wantStatus: http.StatusUnauthorized, wantCode: "dedicated_upstream_unauthorized"},
		{name: "403", status: http.StatusForbidden, wantStatus: http.StatusForbidden, wantCode: "dedicated_upstream_forbidden"},
		{name: "429", status: http.StatusTooManyRequests, wantStatus: http.StatusTooManyRequests, wantCode: "dedicated_upstream_rate_limited"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _, _ := dedicatedModelsServer(t, tt.status, `{"error":{"message":"upstream dedicated error"}}`)

			req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
			w := httptest.NewRecorder()
			srv.mux.ServeHTTP(w, req)

			if w.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d body=%s", w.Code, tt.wantStatus, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), tt.wantCode) {
				t.Fatalf("body missing %q: %s", tt.wantCode, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "kimi-k2") || strings.Contains(w.Body.String(), "MiniMax-M1") {
				t.Fatalf("upstream dedicated error must not fall back to platform catalog: %s", w.Body.String())
			}
		})
	}
}

func TestModels_NonDedicatedKeyStillUsesCatalogAndAllowedModels(t *testing.T) {
	catalog := modelsCatalogWithPlatformModels()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o", Priority: 1}})
	meta := &model.KeyMeta{
		KeyID:         "sk-normal",
		Status:        model.KeyStatusActive,
		AllowedModels: []string{"gpt-4o"},
	}
	srv := NewServer(testConfig(), nil, newModelsAuthChain(meta), ServerOptions{Catalog: catalog})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 body=%s", w.Code, w.Body.String())
	}
	ids := modelIDsFromBody(t, w.Body.String())
	if len(ids) != 1 || ids[0] != "gpt-4o" {
		t.Fatalf("ordinary key should keep catalog allowed_models behavior, ids=%v body=%s", ids, w.Body.String())
	}
}
