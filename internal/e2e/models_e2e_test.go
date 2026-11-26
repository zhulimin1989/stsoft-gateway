package e2e

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
)

func newModelsGateway(catalog *model.ModelCatalog, chain *auth.Chain) http.Handler {
	srv := ingress.NewServer(testGatewayConfig(), nil, chain, ingress.ServerOptions{Catalog: catalog})
	return srv.Handler()
}

// /v1/models E2E coverage.
func TestE2E_Models_NoAuthReturnsAll(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:    "openai",
		UpstreamName:  "gpt-4o-2024-08-06",
		Priority:      1,
		ContextWindow: 128000,
		MaxOutput:     16384,
		Capabilities:  []string{"chat", "vision"},
		CreatedAt:     1700000000,
	}})
	catalog.InjectSingleModel("claude-3-5-sonnet", []model.ModelRoute{{
		ProviderID:    "anthropic",
		UpstreamName:  "claude-3-5-sonnet-20241022",
		Priority:      1,
		ContextWindow: 200000,
		MaxOutput:     8192,
		Capabilities:  []string{"chat", "function_calling"},
		CreatedAt:     1700000001,
	}})

	gateway := newIPv4TestServer(t, newModelsGateway(catalog, nil))
	defer gateway.Close()

	resp, err := http.Get(gateway.URL + "/v1/models")
	if err != nil {
		t.Fatalf("models request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	data, _ := payload["data"].([]any)
	if len(data) != 2 {
		t.Fatalf("expected 2 models without auth, got %d", len(data))
	}
}

// 当 auth chain 已挂载时,无 Authorization header 或 Bearer 不在 store 中
// 都必须直接 401,不能 silent 回全 catalog —— 与 /v1/chat/completions
// 行为一致,符合 OpenAI 兼容预期 (key 错才好让客户端 SDK 报清楚)。
func TestE2E_Models_InvalidKeyReturns401(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o", Priority: 1}})

	// Store has ONE valid key; the request below uses a different one.
	meta := &model.KeyMeta{
		KeyID:      "key-valid",
		ScopeAttrs: map[string]string{"tenant_id": "tenant-1"},
		Status:     model.KeyStatusActive,
	}
	hash := e2eKeyHash("valid-key")
	store := &e2eKeyStore{data: map[string]*model.KeyMeta{hash: meta}}

	chain := auth.NewChain()
	chain.Register(auth.NewKeyValidator(e2eTestHMACSecret, store))
	chain.Register(auth.NewStatusChecker())

	gateway := newIPv4TestServer(t, newModelsGateway(catalog, chain))
	defer gateway.Close()

	// (a) 缺 Authorization header → 401
	resp, err := http.Get(gateway.URL + "/v1/models")
	if err != nil {
		t.Fatalf("missing-auth request failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("missing Authorization header: expected 401, got %d", resp.StatusCode)
	}

	// (b) Bearer 不存在的 key → 401
	req, _ := http.NewRequest(http.MethodGet, gateway.URL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer not-in-store")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("bad-key request failed: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bearer key not in store: expected 401, got %d", resp2.StatusCode)
	}
}

func TestE2E_Models_FilteredByKey(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o", Priority: 1}})
	catalog.InjectSingleModel("claude-3-5-sonnet", []model.ModelRoute{{ProviderID: "anthropic", UpstreamName: "claude-3-5-sonnet", Priority: 1}})

	meta := &model.KeyMeta{
		KeyID:         "key-models",
		ScopeAttrs:    map[string]string{"tenant_id": "tenant-1"},
		Status:        model.KeyStatusActive,
		AllowedModels: []string{"gpt-4o"},
	}
	hash := e2eKeyHash("models-key")
	store := &e2eKeyStore{data: map[string]*model.KeyMeta{hash: meta}}

	chain := auth.NewChain()
	chain.Register(auth.NewKeyValidator(e2eTestHMACSecret, store))
	chain.Register(auth.NewStatusChecker())

	gateway := newIPv4TestServer(t, newModelsGateway(catalog, chain))
	defer gateway.Close()

	req, _ := http.NewRequest(http.MethodGet, gateway.URL+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer models-key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("models request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	data, _ := payload["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("expected 1 filtered model, got %d", len(data))
	}
	entry := data[0].(map[string]any)
	if entry["id"] != "gpt-4o" {
		t.Fatalf("expected only gpt-4o visible, got %+v", entry)
	}
}

func TestE2E_Models_ProviderMetadataPresent(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:    "openai",
		UpstreamName:  "gpt-4o-2024-08-06",
		Priority:      1,
		ContextWindow: 128000,
		MaxOutput:     16384,
		Capabilities:  []string{"chat", "vision", "function_calling"},
		CreatedAt:     1700000000,
	}})
	catalog.DefaultStrategies["gpt-4o"] = "weight"
	catalog.FallbackModels["gpt-4o"] = "gpt-4o-mini"

	gateway := newIPv4TestServer(t, newModelsGateway(catalog, nil))
	defer gateway.Close()

	resp, err := http.Get(gateway.URL + "/v1/models")
	if err != nil {
		t.Fatalf("models request failed: %v", err)
	}
	defer resp.Body.Close()

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	data := payload["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("expected 1 model, got %d", len(data))
	}
	entry := data[0].(map[string]any)
	if entry["owned_by"] != "openai" {
		t.Fatalf("expected owned_by=openai, got %+v", entry["owned_by"])
	}
	if entry["context_window"].(float64) != 128000 {
		t.Fatalf("expected context_window=128000, got %+v", entry["context_window"])
	}
	if entry["max_output_tokens"].(float64) != 16384 {
		t.Fatalf("expected max_output_tokens=16384, got %+v", entry["max_output_tokens"])
	}
	// 2026-05-26: /v1/models trimmed to OpenAI standard + 3 non-leak
	// model-attribute extensions (capabilities / context_window /
	// max_output_tokens). Internal routing fields (default_strategy /
	// fallback_model / routes / providers / alias_target) leaked the
	// supply chain and were stripped. Pin the negative assertion so
	// regressions surface here, not in a customer's vendor audit.
	for _, banned := range []string{"default_strategy", "fallback_model", "routes", "providers", "alias_target"} {
		if _, present := entry[banned]; present {
			t.Errorf("/v1/models must not expose internal field %q; got %v", banned, entry[banned])
		}
	}
	caps, _ := entry["capabilities"].([]any)
	if len(caps) != 3 {
		t.Fatalf("expected capabilities to be present, got %+v", entry["capabilities"])
	}
}

// TestE2E_Models_OrphanWithoutRoute_Excluded pins BUG-6 (2026-05-21):
// a model entry with empty routes and no alias target is not callable
// and must NOT appear in /v1/models. This happens when:
//   - publisher/billing wrote ModelCatalogEntry but not RouteConfig
//     (asymmetric publish — glm-4.7 incident 2026-05-21)
//   - BuildModelCatalog kept the entry as a pure alias whose
//     route.AliasTarget was set but providers list was empty / all
//     filtered out
//
// Either way, listing the orphan misleads OpenAI/Anthropic SDK clients
// into routing requests that then 404 with model_not_found.
func TestE2E_Models_OrphanWithoutRoute_Excluded(t *testing.T) {
	catalog := model.NewModelCatalog()
	// Healthy model — should appear.
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		Priority:     1,
	}})
	// Orphan: present in Models but no routes; no alias target either.
	// Mirrors the BuildModelCatalog edge case where route.AliasTarget==""
	// but len(routes)==0 still slipped through (defensive: even if upstream
	// guards tighten, /v1/models must be its own line of defense).
	catalog.InjectSingleModel("glm-4.7-orphan", []model.ModelRoute{})

	gateway := newIPv4TestServer(t, newModelsGateway(catalog, nil))
	defer gateway.Close()

	resp, err := http.Get(gateway.URL + "/v1/models")
	if err != nil {
		t.Fatalf("models request failed: %v", err)
	}
	defer resp.Body.Close()

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	data := payload["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("expected 1 model (gpt-4o only; orphan must be filtered), got %d: %+v", len(data), data)
	}
	entry := data[0].(map[string]any)
	if entry["id"] != "gpt-4o" {
		t.Fatalf("expected id=gpt-4o, got %+v", entry["id"])
	}
}

// TestE2E_Models_AliasResolvesToCallableTarget_Listed: an alias whose
// target IS callable must be listed (the alias is reachable via
// catalog.ResolveAlias on dispatch).
func TestE2E_Models_AliasResolvesToCallableTarget_Listed(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		Priority:     1,
	}})
	// Alias entry: AliasModels points to a callable target.
	catalog.InjectSingleModel("gpt-4o-latest", []model.ModelRoute{})
	catalog.AliasModels["gpt-4o-latest"] = "gpt-4o"

	gateway := newIPv4TestServer(t, newModelsGateway(catalog, nil))
	defer gateway.Close()

	resp, err := http.Get(gateway.URL + "/v1/models")
	if err != nil {
		t.Fatalf("models request failed: %v", err)
	}
	defer resp.Body.Close()

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	data := payload["data"].([]any)
	if len(data) != 2 {
		t.Fatalf("expected 2 (gpt-4o + gpt-4o-latest alias), got %d: %+v", len(data), data)
	}
}

// TestE2E_Models_AliasWithDanglingTarget_Excluded: an alias whose
// target is ALSO empty (or missing) must be filtered too — listing it
// would expose a model that 404s on dispatch.
func TestE2E_Models_AliasWithDanglingTarget_Excluded(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		Priority:     1,
	}})
	// Alias entry pointing at a non-callable target.
	catalog.InjectSingleModel("alias-to-orphan", []model.ModelRoute{})
	catalog.InjectSingleModel("dead-target", []model.ModelRoute{})
	catalog.AliasModels["alias-to-orphan"] = "dead-target"

	gateway := newIPv4TestServer(t, newModelsGateway(catalog, nil))
	defer gateway.Close()

	resp, err := http.Get(gateway.URL + "/v1/models")
	if err != nil {
		t.Fatalf("models request failed: %v", err)
	}
	defer resp.Body.Close()

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	data := payload["data"].([]any)
	if len(data) != 1 {
		t.Fatalf("expected 1 (gpt-4o only; dangling alias + orphan target must both be filtered), got %d: %+v", len(data), data)
	}
	entry := data[0].(map[string]any)
	if entry["id"] != "gpt-4o" {
		t.Fatalf("expected id=gpt-4o, got %+v", entry["id"])
	}
}
