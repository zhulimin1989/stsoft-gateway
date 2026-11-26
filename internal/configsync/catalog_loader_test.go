package configsync

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func boolPtr(v bool) *bool { return &v }

type mockHashRedis struct {
	mu     sync.Mutex
	data   map[string]string
	hashes map[string]map[string]string
	sets   map[string]map[string]struct{}
}

func newMockHashRedis() *mockHashRedis {
	return &mockHashRedis{
		data:   make(map[string]string),
		hashes: make(map[string]map[string]string),
		sets:   make(map[string]map[string]struct{}),
	}
}

func (m *mockHashRedis) sadd(key string, members ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sets[key] == nil {
		m.sets[key] = make(map[string]struct{})
	}
	for _, mem := range members {
		m.sets[key][mem] = struct{}{}
	}
}

func (m *mockHashRedis) hset(key, field, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hashes[key] == nil {
		m.hashes[key] = make(map[string]string)
	}
	m.hashes[key][field] = value
}

func (m *mockHashRedis) sset(key, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = value
}

func (m *mockHashRedis) HGetAll(_ context.Context, key string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.hashes[key]
	if h == nil {
		return map[string]string{}, nil
	}
	r := make(map[string]string, len(h))
	for k, v := range h {
		r[k] = v
	}
	return r, nil
}

func (m *mockHashRedis) HGet(_ context.Context, key, field string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.hashes[key]
	if h == nil {
		return "", fmt.Errorf("redis: nil")
	}
	v, ok := h[field]
	if !ok {
		return "", fmt.Errorf("redis: nil")
	}
	return v, nil
}

func (m *mockHashRedis) HSet(_ context.Context, key, field, value string) error {
	m.hset(key, field, value)
	return nil
}
func (m *mockHashRedis) HDel(_ context.Context, key, field string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h, ok := m.hashes[key]; ok {
		delete(h, field)
	}
	return nil
}
func (m *mockHashRedis) Del(_ context.Context, _ string) error { return nil }
func (m *mockHashRedis) Get(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[key]
	if !ok {
		return "", fmt.Errorf("redis: nil")
	}
	return v, nil
}
func (m *mockHashRedis) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
	return nil, nil
}
func (m *mockHashRedis) Set(_ context.Context, k, v string, _ int) error            { m.sset(k, v); return nil }
func (m *mockHashRedis) Incr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *mockHashRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) { return 0, nil }
func (m *mockHashRedis) Decr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *mockHashRedis) Ping(_ context.Context) error                               { return nil }
func (m *mockHashRedis) Publish(_ context.Context, _ string, _ string) error        { return nil }
func (m *mockHashRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return make(chan string), nil
}
func (m *mockHashRedis) PTTL(_ context.Context, _ string) (int64, error) { return -2, nil }
func (m *mockHashRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "0-1", nil
}
func (m *mockHashRedis) Close() error { return nil }

func seedAll(redis *mockHashRedis) {
	// model_catalog
	e1, _ := json.Marshal(ModelCatalogEntry{ModelID: "gpt-4o", Capabilities: []string{"chat", "vision"}, ContextWindow: 128000, MaxOutput: 16384, OwnedBy: "openai"})
	e2, _ := json.Marshal(ModelCatalogEntry{ModelID: "deepseek-chat", Capabilities: []string{"chat"}, MaxOutput: 8192, OwnedBy: "deepseek"})
	redis.hset(KeyModelCatalog, "gpt-4o", string(e1))
	redis.hset(KeyModelCatalog, "deepseek-chat", string(e2))

	// routes
	r1, _ := json.Marshal(RouteConfig{ModelID: "gpt-4o", Providers: []RouteEntry{
		{ProviderID: "openai", UpstreamModel: "gpt-4o-2024-08-06", Priority: 1, Status: "active", ComplianceTags: []string{"zdr", "region:us"}},
	}, ProviderStrategy: "fixed_order", DefaultPolicy: RoutePolicyConfig{RequiredCapabilities: []string{"vision"}, ComplianceTags: []string{"zdr"}}})
	r2, _ := json.Marshal(RouteConfig{ModelID: "deepseek-chat", Providers: []RouteEntry{
		{ProviderID: "deepseek", UpstreamModel: "deepseek-chat", Priority: 1, Status: "active"},
	}})
	redis.hset(KeyRoutes, "gpt-4o", string(r1))
	redis.hset(KeyRoutes, "deepseek-chat", string(r2))

	// providers
	p1, _ := json.Marshal(testOpenAIProvider("openai", "OpenAI", "https://api.openai.com"))
	p2, _ := json.Marshal(testOpenAIProvider("deepseek", "DeepSeek", "https://api.deepseek.com"))
	redis.hset(KeyProviders, "openai", string(p1))
	redis.hset(KeyProviders, "deepseek", string(p2))

	// keypool — V2 split storage: gw:keypool:{provider_id} per-entry HASH +
	// gw:keypool_meta provider→meta. One provider with two entries.
	meta1, _ := json.Marshal(KeyPoolMeta{ProviderID: "openai", Strategy: "fixed_priority"})
	redis.hset(KeyKeyPoolMeta, "openai", string(meta1))
	ok1, _ := json.Marshal(KeyPoolEntry{KeyID: "ok1", Plaintext: "sk-test1", Priority: 1, Status: "enabled"})
	ok2, _ := json.Marshal(KeyPoolEntry{KeyID: "ok2", Plaintext: "sk-test2", Priority: 2, Status: "enabled"})
	redis.hset(KeyPoolKey("openai"), "ok1", string(ok1))
	redis.hset(KeyPoolKey("openai"), "ok2", string(ok2))

	// platform config
	pc, _ := json.Marshal(PlatformConfig{PlatformRPM: 50000, PlatformCC: 5000, DefaultTimeout: 60000, StreamTimeout: 300000, MaxBodySize: 10485760, DefaultRoutePolicy: RoutePolicyConfig{RequiredParams: []string{"response_format"}}})
	redis.sset(KeyPlatformConfig, string(pc))

	// security policy: T44 切换到 Set 双源（publisher SADD gw:revoked_keys + gw:ip_blocklist）
	// seedAll starts both Sets empty; tests that need members call redis.sadd() directly.
	_ = redis // sadd 是 no-op when empty; placeholder for symmetry
}

func testOpenAIProvider(id, name, baseURL string) ProviderInfo {
	return ProviderInfo{
		ID:      id,
		Name:    name,
		BaseURL: baseURL,
		Status:  "active",
		ProtocolBindings: []ProtocolBinding{{
			Name:             "openai-chat",
			OutboundProtocol: "openai",
			AuthScheme:       "bearer",
			TranslatorKey:    "passthrough",
			Accepts: []BindingAccept{{
				Protocol:        "openai",
				Capabilities:    []string{"chat"},
				RequestContract: "chat_completions",
			}},
		}},
		DefaultProtocolBinding: "openai-chat",
	}
}

// === 正常场景 ===

func TestLoadAll_Success(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)

	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cfg.ModelCatalog) != 2 {
		t.Errorf("expected 2 models, got %d", len(cfg.ModelCatalog))
	}
	if len(cfg.Routes) != 2 {
		t.Errorf("expected 2 routes, got %d", len(cfg.Routes))
	}
	if len(cfg.Providers) != 2 {
		t.Errorf("expected 2 providers, got %d", len(cfg.Providers))
	}
	if len(cfg.KeyPools) != 1 {
		t.Errorf("expected 1 keypool, got %d", len(cfg.KeyPools))
	}
	if cfg.Platform == nil || cfg.Platform.PlatformRPM != 50000 {
		t.Error("platform config not loaded")
	}
	if cfg.Security == nil {
		t.Error("security policy not loaded")
	}
}

func TestBuildModelCatalog(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)

	cfg, _ := loader.LoadAll(context.Background())
	catalog := loader.BuildModelCatalog(cfg)

	routes := catalog.Resolve("gpt-4o")
	if len(routes) != 1 {
		t.Fatalf("expected 1 route for gpt-4o, got %d", len(routes))
	}
	if routes[0].ProviderID != "openai" {
		t.Errorf("expected openai, got %s", routes[0].ProviderID)
	}
	if routes[0].BaseURL != "https://api.openai.com" {
		t.Errorf("expected openai base url, got %s", routes[0].BaseURL)
	}
	if routes[0].UpstreamName != "gpt-4o-2024-08-06" {
		t.Errorf("expected upstream name, got %s", routes[0].UpstreamName)
	}
	if routes[0].MaxOutput != 16384 {
		t.Errorf("expected max_output=16384, got %d", routes[0].MaxOutput)
	}
	if routes[0].ContextWindow != 128000 {
		t.Errorf("expected context_window=128000, got %d", routes[0].ContextWindow)
	}
	if len(routes[0].Capabilities) != 2 {
		t.Errorf("expected capabilities propagated, got %v", routes[0].Capabilities)
	}
	// T60 follow-up: ModelCatalogEntry.OwnedBy (original vendor) must
	// reach the ModelRoute so /v1/models reports the publisher-supplied
	// value, not the routing-target ProviderID.
	if routes[0].OwnedBy != "openai" {
		t.Errorf("expected OwnedBy=openai propagated from ModelCatalogEntry, got %q", routes[0].OwnedBy)
	}
	if catalog.GetDefaultStrategy("gpt-4o") != "fixed_order" {
		t.Errorf("expected default strategy fixed_order, got %q", catalog.GetDefaultStrategy("gpt-4o"))
	}
	if len(routes[0].ComplianceTags) != 2 {
		t.Errorf("expected compliance tags propagated, got %v", routes[0].ComplianceTags)
	}
	modelPolicy := catalog.GetDefaultRoutePolicy("gpt-4o")
	if len(modelPolicy.RequiredCapabilities) != 1 || modelPolicy.RequiredCapabilities[0] != "vision" {
		t.Errorf("expected default route policy propagated, got %+v", modelPolicy)
	}
	platformPolicy := catalog.GetPlatformRoutePolicy()
	if len(platformPolicy.RequiredParams) != 1 || platformPolicy.RequiredParams[0] != "response_format" {
		t.Errorf("expected platform route policy propagated, got %+v", platformPolicy)
	}
}

func TestBuildModelCatalog_RouteCapabilitiesOverrideCatalog(t *testing.T) {
	cfg := &GatewayConfig{
		ModelCatalog: map[string]ModelCatalogEntry{
			"gpt-4o": {
				ModelID:       "gpt-4o",
				Capabilities:  []string{"chat", "vision", "reasoning"},
				ContextWindow: 128000,
				MaxOutput:     4096,
				OwnedBy:       "openai",
			},
		},
		Routes: map[string]RouteConfig{
			"gpt-4o": {
				ModelID: "gpt-4o",
				Providers: []RouteEntry{
					{
						ProviderID:    "openai",
						UpstreamModel: "gpt-4o-2024-08-06",
						Status:        "active",
						Capabilities:  []string{"chat", "function_calling", "chat"},
					},
				},
			},
		},
		Providers: map[string]ProviderInfo{
			"openai": testOpenAIProvider("openai", "OpenAI", "https://api.openai.com"),
		},
	}

	catalog := NewConfigLoader(nil).BuildModelCatalog(cfg)
	routes := catalog.Resolve("gpt-4o")
	if len(routes) != 1 {
		t.Fatalf("expected 1 route, got %d", len(routes))
	}
	want := []string{"chat", "tools"}
	if !reflect.DeepEqual(routes[0].Capabilities, want) {
		t.Fatalf("route capabilities should override catalog capabilities: got %+v want %+v", routes[0].Capabilities, want)
	}
}

func TestBuildModelCatalog_EmptyRouteCapabilitiesFallsBackToCatalog(t *testing.T) {
	cfg := &GatewayConfig{
		ModelCatalog: map[string]ModelCatalogEntry{
			"gpt-4o": {
				ModelID:      "gpt-4o",
				Capabilities: []string{"chat", "vision"},
			},
		},
		Routes: map[string]RouteConfig{
			"gpt-4o": {
				ModelID: "gpt-4o",
				Providers: []RouteEntry{
					{
						ProviderID:    "openai",
						UpstreamModel: "gpt-4o-2024-08-06",
						Status:        "active",
						Capabilities:  []string{},
					},
				},
			},
		},
		Providers: map[string]ProviderInfo{
			"openai": testOpenAIProvider("openai", "OpenAI", "https://api.openai.com"),
		},
	}

	catalog := NewConfigLoader(nil).BuildModelCatalog(cfg)
	routes := catalog.Resolve("gpt-4o")
	if len(routes) != 1 {
		t.Fatalf("expected 1 route, got %d", len(routes))
	}
	want := []string{"chat", "vision"}
	if !reflect.DeepEqual(routes[0].Capabilities, want) {
		t.Fatalf("empty route capabilities should fall back to catalog: got %+v want %+v", routes[0].Capabilities, want)
	}
}

func TestBuildModelCatalog_PreservesRouteAPIVersionAndAnthropicBeta(t *testing.T) {
	redis := newMockHashRedis()

	e1, _ := json.Marshal(ModelCatalogEntry{
		ModelID:       "claude-3-5-sonnet",
		Capabilities:  []string{"chat"},
		ContextWindow: 200000,
		MaxOutput:     8192,
		OwnedBy:       "anthropic",
	})
	redis.hset(KeyModelCatalog, "claude-3-5-sonnet", string(e1))

	r1, _ := json.Marshal(RouteConfig{ModelID: "claude-3-5-sonnet", Providers: []RouteEntry{
		{
			ProviderID:    "anthropic",
			UpstreamModel: "claude-3-5-sonnet-20241022",
			Priority:      1,
			Status:        "active",
			APIVersion:    "2024-10-22",
			AnthropicBeta: "prompt-caching-2024-07-31",
		},
	}})
	redis.hset(KeyRoutes, "claude-3-5-sonnet", string(r1))

	provider := validProviderWithProtocolBinding()
	provider.ID = "anthropic"
	provider.Name = "Anthropic"
	provider.BaseURL = "https://api.anthropic.com"
	provider.Status = "active"
	provider.ProtocolBindings[0].Name = "anthropic-messages"
	provider.ProtocolBindings[0].OutboundProtocol = "anthropic"
	provider.ProtocolBindings[0].PathPrefix = "/v1"
	provider.ProtocolBindings[0].AuthScheme = "x-api-key"
	provider.ProtocolBindings[0].TranslatorKey = "passthrough"
	provider.ProtocolBindings[0].Accepts = []BindingAccept{{Protocol: "anthropic", Capabilities: []string{"chat"}, RequestContract: "anthropic_messages"}}
	provider.DefaultProtocolBinding = "anthropic-messages"
	p1, _ := json.Marshal(provider)
	redis.hset(KeyProviders, "anthropic", string(p1))

	loader := NewConfigLoader(redis)
	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("LoadAll: %v", err)
	}
	catalog := loader.BuildModelCatalog(cfg)
	routes := catalog.Resolve("claude-3-5-sonnet")
	if len(routes) != 1 {
		t.Fatalf("expected 1 route, got %d", len(routes))
	}
	if got := routes[0].APIVersion; got != "2024-10-22" {
		t.Fatalf("APIVersion: got %q want 2024-10-22", got)
	}
	if got := routes[0].AnthropicBeta; got != "prompt-caching-2024-07-31" {
		t.Fatalf("AnthropicBeta: got %q want prompt-caching-2024-07-31", got)
	}
}

func TestBuildModelCatalog_LoadsAliasMapping(t *testing.T) {
	redis := newMockHashRedis()

	canonical, _ := json.Marshal(ModelCatalogEntry{ModelID: "gpt-4o", MaxOutput: 4096})
	alias, _ := json.Marshal(ModelCatalogEntry{ModelID: "gpt-4o-latest", MaxOutput: 4096})
	routeCanonical, _ := json.Marshal(RouteConfig{
		ModelID: "gpt-4o",
		Providers: []RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o", Priority: 1, Status: "active"},
		},
	})
	routeAlias, _ := json.Marshal(RouteConfig{
		ModelID:     "gpt-4o-latest",
		AliasTarget: "gpt-4o",
	})
	provider, _ := json.Marshal(ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active"})

	redis.hset(KeyModelCatalog, "gpt-4o", string(canonical))
	redis.hset(KeyModelCatalog, "gpt-4o-latest", string(alias))
	redis.hset(KeyRoutes, "gpt-4o", string(routeCanonical))
	redis.hset(KeyRoutes, "gpt-4o-latest", string(routeAlias))
	redis.hset(KeyProviders, "openai", string(provider))

	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())
	catalog := loader.BuildModelCatalog(cfg)

	if got := catalog.GetAliasTarget("gpt-4o-latest"); got != "gpt-4o" {
		t.Fatalf("expected alias target gpt-4o, got %q", got)
	}
	if resolved, ok := catalog.ResolveAlias("gpt-4o-latest"); !ok || resolved != "gpt-4o" {
		t.Fatalf("expected alias resolution to gpt-4o, got %q ok=%v", resolved, ok)
	}
}

func TestRoutePolicyConfig_ToModel_CopiesAllowFallback(t *testing.T) {
	cfg := RoutePolicyConfig{AllowFallback: boolPtr(true)}
	policy := cfg.toModel()
	if policy.AllowFallback == nil || !*policy.AllowFallback {
		t.Fatalf("expected allow_fallback=true, got %+v", policy.AllowFallback)
	}

	*cfg.AllowFallback = false
	if policy.AllowFallback == nil || !*policy.AllowFallback {
		t.Fatalf("expected toModel to clone allow_fallback pointer, got %+v", policy.AllowFallback)
	}
}

func TestBuildKeyPool(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)

	cfg, _ := loader.LoadAll(context.Background())
	pool := loader.BuildKeyPool(cfg)

	// V2: per-provider only — account dimension removed. GetKeysByAccount
	// is kept for back-compat but always returns nil on V2-built pools.
	keys := pool.GetKeys("openai")
	if len(keys) != 2 {
		t.Errorf("expected 2 keys for openai, got %d", len(keys))
	}
}

// 2026-05-20 incident retirement: strict-mode fatal-on-KMS-fail was
// retired. Both startup and runtime now insert failing keys with
// Status=decrypt_failed instead of skipping/fataling — admindebug
// shows them, planner filters them via Status==enabled, KMSRetry
// queues them for retry.
func TestBuildKeyPool_DecryptFailedKeyInsertedNotSkipped(t *testing.T) {
	dec := &stubDecryptor{}
	dec.shouldFail.Store(true) // simulate IAM revoked / wrong region / etc.

	loader := NewConfigLoader(newMockHashRedis(), dec)
	cfg := &GatewayConfig{
		KeyPools: map[string]KeyPoolConfig{
			"openai": {
				Entries: []KeyPoolEntry{
					{KeyID: "k1", Ciphertext: "enc:xxx", Status: "enabled"},
				},
			},
		},
	}

	pool := loader.BuildKeyPool(cfg)
	if pool == nil {
		t.Fatal("BuildKeyPool must always return a pool (never nil after retirement)")
	}
	// Failed key MUST be in pool (visible to admindebug) but with the
	// decrypt_failed status so the planner skips it via the existing
	// Status==enabled filter. GetKeys filters out non-enabled — we
	// inspect pool.ProviderKeys() to see all entries.
	rawKeys := pool.ProviderKeys()["openai"]
	if len(rawKeys) != 1 {
		t.Fatalf("failed key must remain in raw pool, got %d keys", len(rawKeys))
	}
	if rawKeys[0].Status != model.PoolKeyStatusDecryptFailed {
		t.Errorf("Status: got %q, want %q", rawKeys[0].Status, model.PoolKeyStatusDecryptFailed)
	}
	if rawKeys[0].StatusReason == "" {
		t.Error("StatusReason must be populated with the decrypt error")
	}
	if rawKeys[0].Plaintext != "" {
		t.Errorf("Plaintext must be empty for decrypt-failed key, got %q", rawKeys[0].Plaintext)
	}
	// Planner-facing GetKeys MUST exclude the failed key (Status==enabled filter).
	if active := pool.GetKeys("openai"); len(active) != 0 {
		t.Errorf("GetKeys must exclude decrypt_failed keys, got %d active", len(active))
	}
	if loader.KMSRetry.Size() != 1 {
		t.Errorf("KMSRetry should queue the failed key, got size %d", loader.KMSRetry.Size())
	}

	// BuildKeyPoolStrict alias must behave the same now (no fatal, no
	// error returned). Retained only for caller-API compat.
	loader2 := NewConfigLoader(newMockHashRedis(), dec)
	poolStrict, err := loader2.BuildKeyPoolStrict(cfg)
	if err != nil {
		t.Errorf("BuildKeyPoolStrict must no longer return error, got %v", err)
	}
	if poolStrict == nil || len(poolStrict.ProviderKeys()["openai"]) != 1 {
		t.Errorf("BuildKeyPoolStrict must return same pool shape as BuildKeyPool")
	}
}

// Partial failure: one decryptable + one failing → pool holds both,
// with status differentiating them.
func TestBuildKeyPool_PartialFailure_BothKeysVisibleWithDistinctStatus(t *testing.T) {
	dec := &stubDecryptor{}
	dec.shouldFail.Store(true)

	loader := NewConfigLoader(newMockHashRedis(), dec)
	cfg := &GatewayConfig{
		KeyPools: map[string]KeyPoolConfig{
			"openai": {
				Entries: []KeyPoolEntry{
					{KeyID: "k1", Ciphertext: "enc:bad", Status: "enabled"},
					{KeyID: "k2", Plaintext: "sk-already-decrypted", Status: "enabled"},
				},
			},
		},
	}
	pool := loader.BuildKeyPool(cfg)
	if pool == nil {
		t.Fatal("BuildKeyPool must always return a pool")
	}
	rawKeys := pool.ProviderKeys()["openai"]
	if len(rawKeys) != 2 {
		t.Fatalf("both keys must remain in raw pool, got %d", len(rawKeys))
	}
	byID := map[string]model.PoolKey{}
	for _, k := range rawKeys {
		byID[k.ID] = k
	}
	if byID["k1"].Status != model.PoolKeyStatusDecryptFailed {
		t.Errorf("k1 (failed): status got %q, want %q", byID["k1"].Status, model.PoolKeyStatusDecryptFailed)
	}
	if byID["k2"].Status != "enabled" {
		t.Errorf("k2 (decrypted ok): status got %q, want enabled", byID["k2"].Status)
	}
	if byID["k2"].Plaintext != "sk-already-decrypted" {
		t.Errorf("k2 plaintext must be preserved, got %q", byID["k2"].Plaintext)
	}
	if loader.KMSRetry.Size() != 1 {
		t.Errorf("only the failed k1 should be in retry queue, got size %d", loader.KMSRetry.Size())
	}
}

// Recovery case: KMS works on first attempt in strict mode → no error,
// pool populated normally.
func TestBuildKeyPool_StrictModeSucceedsWhenKMSWorks(t *testing.T) {
	dec := &stubDecryptor{}
	// shouldFail defaults to false — Decrypt returns "plain-<ciphertext>"

	loader := NewConfigLoader(newMockHashRedis(), dec)
	cfg := &GatewayConfig{
		KeyPools: map[string]KeyPoolConfig{
			"openai": {
				Entries: []KeyPoolEntry{
					{KeyID: "k1", Ciphertext: "enc:abc", Status: "enabled"},
				},
			},
		},
	}
	pool, err := loader.BuildKeyPoolStrict(cfg)
	if err != nil {
		t.Fatalf("strict mode should not error when KMS works: %v", err)
	}
	keys := pool.GetKeys("openai")
	if len(keys) != 1 {
		t.Fatalf("expected 1 key, got %d", len(keys))
	}
	// infra.DecryptKeyValue strips the "enc:" prefix before calling the
	// decryptor; stub returns "plain-<ciphertext>" so post-decrypt is
	// "plain-abc" (not "plain-enc:abc").
	if keys[0].Plaintext != "plain-abc" {
		t.Errorf("decrypted plaintext wrong: %q", keys[0].Plaintext)
	}
}

// === 异常场景 ===

func TestLoadAll_NoCatalog(t *testing.T) {
	// Empty catalog is no longer a fatal error — the gateway starts with an empty
	// catalog and receives data via Pub/Sub once the control plane seeds Redis.
	redis := newMockHashRedis()
	loader := NewConfigLoader(redis)

	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Errorf("expected no error with empty catalog (graceful start), got: %v", err)
	}
	if cfg == nil {
		t.Fatal("expected non-nil config")
	}
	if len(cfg.ModelCatalog) != 0 {
		t.Errorf("expected empty catalog, got %d entries", len(cfg.ModelCatalog))
	}
}

func TestLoadAll_PartialFailure(t *testing.T) {
	redis := newMockHashRedis()
	// Only seed model_catalog, nothing else
	e1, _ := json.Marshal(ModelCatalogEntry{ModelID: "gpt-4o", MaxOutput: 16384})
	redis.hset(KeyModelCatalog, "gpt-4o", string(e1))
	loader := NewConfigLoader(redis)

	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("should succeed with partial data, got: %v", err)
	}
	if len(cfg.ModelCatalog) != 1 {
		t.Error("catalog should load")
	}
	if len(cfg.Routes) != 0 {
		t.Error("routes should be empty")
	}
	if cfg.Platform.DefaultTimeout != 60000 {
		t.Error("should use default platform config")
	}
}

func TestBuildModelCatalog_DisabledProvider(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	// Disable openai provider
	p, _ := json.Marshal(ProviderInfo{ID: "openai", Status: "disabled"})
	redis.hset(KeyProviders, "openai", string(p))

	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())
	catalog := loader.BuildModelCatalog(cfg)

	// gpt-4o should have no routes (provider disabled)
	routes := catalog.Resolve("gpt-4o")
	if len(routes) != 0 {
		t.Error("expected no routes for disabled provider")
	}
}

func TestBuildModelCatalog_DisabledRoute(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	// Set route entry status to disabled
	r, _ := json.Marshal(RouteConfig{ModelID: "gpt-4o", Providers: []RouteEntry{
		{ProviderID: "openai", UpstreamModel: "gpt-4o", Priority: 1, Status: "disabled"},
	}})
	redis.hset(KeyRoutes, "gpt-4o", string(r))

	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())
	catalog := loader.BuildModelCatalog(cfg)

	if len(catalog.Resolve("gpt-4o")) != 0 {
		t.Error("expected no routes for disabled route entry")
	}
}

// === 增量更新 ===

func TestReloadModel(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())

	// Add a new model
	e3, _ := json.Marshal(ModelCatalogEntry{ModelID: "claude-3-5-sonnet", MaxOutput: 8192})
	r3, _ := json.Marshal(RouteConfig{ModelID: "claude-3-5-sonnet", Providers: []RouteEntry{
		{ProviderID: "anthropic", UpstreamModel: "claude-3-5-sonnet-20241022", Priority: 1, Status: "active"},
	}})
	redis.hset(KeyModelCatalog, "claude-3-5-sonnet", string(e3))
	redis.hset(KeyRoutes, "claude-3-5-sonnet", string(r3))

	loader.ReloadModel(context.Background(), cfg, "claude-3-5-sonnet")

	if _, ok := cfg.ModelCatalog["claude-3-5-sonnet"]; !ok {
		t.Error("expected new model in catalog")
	}
	if _, ok := cfg.Routes["claude-3-5-sonnet"]; !ok {
		t.Error("expected new model in routes")
	}
}

func TestReloadModel_Delete(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())

	// Delete gpt-4o
	redis.HDel(context.Background(), KeyModelCatalog, "gpt-4o")
	redis.HDel(context.Background(), KeyRoutes, "gpt-4o")

	loader.ReloadModel(context.Background(), cfg, "gpt-4o")

	if _, ok := cfg.ModelCatalog["gpt-4o"]; ok {
		t.Error("gpt-4o should be removed from catalog")
	}
	if _, ok := cfg.Routes["gpt-4o"]; ok {
		t.Error("gpt-4o should be removed from routes")
	}
	// Other models unaffected
	if _, ok := cfg.ModelCatalog["deepseek-chat"]; !ok {
		t.Error("deepseek-chat should remain")
	}
}

func TestReloadKeyPool(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())

	// Add a third entry under the same provider.
	ok3, _ := json.Marshal(KeyPoolEntry{KeyID: "ok3", Plaintext: "sk-3", Priority: 3, Status: "enabled"})
	redis.hset(KeyPoolKey("openai"), "ok3", string(ok3))

	if err := loader.ReloadKeyPool(context.Background(), cfg, "openai"); err != nil {
		t.Fatalf("ReloadKeyPool: %v", err)
	}
	if len(cfg.KeyPools["openai"].Entries) != 3 {
		t.Errorf("expected 3 entries, got %d", len(cfg.KeyPools["openai"].Entries))
	}
}

func TestBuildKeyPool_PerProviderEntries(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)

	cfg, _ := loader.LoadAll(context.Background())
	pool := loader.BuildKeyPool(cfg)
	keys := pool.GetKeys("openai")
	if len(keys) != 2 {
		t.Fatalf("expected 2 keys for openai, got %d", len(keys))
	}
}

func TestLoadAll_UsesPlatformDefault_WhenRedisEmpty(t *testing.T) {
	redis := newMockHashRedis()
	loader := NewConfigLoader(redis)
	loader.SetDefaultPlatform(&PlatformConfig{
		PlatformRPM:       9999,
		PlatformCC:        333,
		DefaultTimeout:    45000,
		StreamTimeout:     200000,
		FirstTokenTimeout: 15000,
		MaxBodySize:       5000000,
	})

	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Platform.PlatformRPM != 9999 {
		t.Errorf("expected PlatformRPM=9999 from default, got %d", cfg.Platform.PlatformRPM)
	}
	if cfg.Platform.DefaultTimeout != 45000 {
		t.Errorf("expected DefaultTimeout=45000 from default, got %d", cfg.Platform.DefaultTimeout)
	}
	if cfg.Platform.MaxBodySize != 5000000 {
		t.Errorf("expected MaxBodySize=5000000 from default, got %d", cfg.Platform.MaxBodySize)
	}
}

func TestLoadAll_RedisValueOverridesPlatformDefault(t *testing.T) {
	redis := newMockHashRedis()
	pc, _ := json.Marshal(PlatformConfig{PlatformRPM: 50000, DefaultTimeout: 60000, MaxBodySize: 10485760})
	redis.sset(KeyPlatformConfig, string(pc))

	loader := NewConfigLoader(redis)
	loader.SetDefaultPlatform(&PlatformConfig{
		PlatformRPM:    9999,
		DefaultTimeout: 45000,
	})

	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Platform.PlatformRPM != 50000 {
		t.Errorf("Redis value should override default, got %d", cfg.Platform.PlatformRPM)
	}
	if cfg.Platform.DefaultTimeout != 60000 {
		t.Errorf("Redis value should override default, got %d", cfg.Platform.DefaultTimeout)
	}
}

func TestReloadSecurity(t *testing.T) {
	redis := newMockHashRedis()
	seedAll(redis)
	loader := NewConfigLoader(redis)
	cfg, _ := loader.LoadAll(context.Background())

	// T44: publisher SADDs into two Sets; gateway ReloadSecurity SMEMBERS them.
	redis.sadd(KeyRevokedKeys, "hash-abc")
	redis.sadd(KeyIPBlocklist, "1.2.3.4")

	if err := loader.ReloadSecurity(context.Background(), cfg); err != nil {
		t.Fatalf("reload security: %v", err)
	}

	if len(cfg.Security.RevokedKeys) != 1 || cfg.Security.RevokedKeys[0] != "hash-abc" {
		t.Errorf("expected revoked key updated, got %+v", cfg.Security.RevokedKeys)
	}
	if len(cfg.Security.BlockedIPs) != 1 || cfg.Security.BlockedIPs[0] != "1.2.3.4" {
		t.Errorf("expected blocked IP updated, got %+v", cfg.Security.BlockedIPs)
	}
	if cfg.Security.UpdatedAt == 0 {
		t.Error("UpdatedAt should be set to reload time (non-zero)")
	}
}

func (m *mockHashRedis) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *mockHashRedis) SMembers(_ context.Context, key string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sets[key]
	if s == nil {
		return []string{}, nil
	}
	out := make([]string, 0, len(s))
	for member := range s {
		out = append(out, member)
	}
	return out, nil
}
