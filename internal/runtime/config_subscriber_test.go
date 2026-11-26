package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

// mockSubRedis provides controllable Pub/Sub for testing.
type mockSubRedis struct {
	mu             sync.Mutex
	channels       map[string]chan string
	closed         bool
	hashes         map[string]map[string]string
	sets           map[string]map[string]struct{}
	data           map[string]string
	subscribeErrs  map[string][]error
	subscribeCalls map[string]int
}

func newMockSubRedis() *mockSubRedis {
	return &mockSubRedis{
		channels:       make(map[string]chan string),
		hashes:         make(map[string]map[string]string),
		sets:           make(map[string]map[string]struct{}),
		data:           make(map[string]string),
		subscribeErrs:  make(map[string][]error),
		subscribeCalls: make(map[string]int),
	}
}

func (m *mockSubRedis) sadd(key string, members ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sets[key] == nil {
		m.sets[key] = make(map[string]struct{})
	}
	for _, mem := range members {
		m.sets[key][mem] = struct{}{}
	}
}

func (m *mockSubRedis) Subscribe(_ context.Context, channel string) (<-chan string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subscribeCalls[channel]++
	if errs := m.subscribeErrs[channel]; len(errs) > 0 {
		err := errs[0]
		m.subscribeErrs[channel] = errs[1:]
		return nil, err
	}
	if m.closed {
		ch := make(chan string)
		close(ch)
		return ch, nil
	}
	ch := make(chan string, 10)
	m.channels[channel] = ch
	return ch, nil
}

func (m *mockSubRedis) setSubscribeErrors(channel string, errs ...error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.subscribeErrs[channel] = append([]error(nil), errs...)
}

func (m *mockSubRedis) subscribeCount(channel string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.subscribeCalls[channel]
}

func (m *mockSubRedis) waitForSubscriber(channel string, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(1 * time.Millisecond)
	defer ticker.Stop()

	for {
		m.mu.Lock()
		_, ok := m.channels[channel]
		m.mu.Unlock()
		if ok {
			return nil
		}

		select {
		case <-deadline.C:
			return fmt.Errorf("subscriber for %s did not register within %v", channel, timeout)
		case <-ticker.C:
		}
	}
}

func (m *mockSubRedis) publish(channel, msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	if ch, ok := m.channels[channel]; ok {
		ch <- msg
	}
}

func (m *mockSubRedis) closeAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	for _, ch := range m.channels {
		close(ch)
	}
}

func (m *mockSubRedis) hset(key, field, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hashes[key] == nil {
		m.hashes[key] = make(map[string]string)
	}
	m.hashes[key][field] = value
}

func (m *mockSubRedis) HGet(_ context.Context, key, field string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h, ok := m.hashes[key]; ok {
		if v, ok := h[field]; ok {
			return v, nil
		}
	}
	return "", fmt.Errorf("redis: nil")
}

func (m *mockSubRedis) HGetAll(_ context.Context, key string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h, ok := m.hashes[key]; ok {
		r := make(map[string]string, len(h))
		for k, v := range h {
			r[k] = v
		}
		return r, nil
	}
	return map[string]string{}, nil
}

func (m *mockSubRedis) HSet(_ context.Context, key, field, value string) error {
	m.hset(key, field, value)
	return nil
}
func (m *mockSubRedis) HDel(_ context.Context, key, field string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h, ok := m.hashes[key]; ok {
		delete(h, field)
	}
	return nil
}
func (m *mockSubRedis) Del(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, key)
	return nil
}

// Scan emulates Redis SCAN MATCH for the per-key health mirror schema
// introduced in PR-22AS (gw:health:state:{scope}:{key}).
func (m *mockSubRedis) Scan(_ context.Context, _ uint64, pattern string, _ int64) ([]string, uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// pattern ends with "*" — strip and prefix-match keys.
	prefix := strings.TrimSuffix(pattern, "*")
	out := make([]string, 0)
	for k := range m.data {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out, 0, nil
}
func (m *mockSubRedis) Get(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[key]
	if !ok {
		return "", fmt.Errorf("redis: nil")
	}
	return v, nil
}
func (m *mockSubRedis) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
	return nil, nil
}
func (m *mockSubRedis) Set(_ context.Context, k, v string, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[k] = v
	return nil
}
func (m *mockSubRedis) Incr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *mockSubRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) { return 0, nil }
func (m *mockSubRedis) Decr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *mockSubRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "0-1", nil
}
func (m *mockSubRedis) Ping(_ context.Context) error { return nil }
func (m *mockSubRedis) Publish(_ context.Context, channel string, msg string) error {
	m.publish(channel, msg)
	return nil
}
func (m *mockSubRedis) PTTL(_ context.Context, _ string) (int64, error) { return -2, nil }
func (m *mockSubRedis) Close() error                                    { return nil }

type mockIPBlocklistUpdater struct {
	mu    sync.Mutex
	calls [][]string
}

type mockCacheInvalidator struct {
	mu    sync.Mutex
	calls int
}

func (m *mockCacheInvalidator) InvalidateAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
}

func (m *mockCacheInvalidator) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *mockIPBlocklistUpdater) UpdateBlocklist(ips []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := append([]string(nil), ips...)
	m.calls = append(m.calls, cp)
}

func (m *mockIPBlocklistUpdater) snapshotCalls() [][]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([][]string, len(m.calls))
	for i := range m.calls {
		out[i] = append([]string(nil), m.calls[i]...)
	}
	return out
}

func waitForCondition(t *testing.T, timeout time.Duration, check func() bool, message string) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(1 * time.Millisecond)
	defer ticker.Stop()

	for {
		if check() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatal(message)
		case <-ticker.C:
		}
	}
}

type manualConfigSubscriberTicker struct {
	ch chan time.Time
}

func newManualConfigSubscriberTicker() *manualConfigSubscriberTicker {
	return &manualConfigSubscriberTicker{ch: make(chan time.Time, 8)}
}

func (t *manualConfigSubscriberTicker) Chan() <-chan time.Time {
	return t.ch
}

func (t *manualConfigSubscriberTicker) Stop() {}

func (t *manualConfigSubscriberTicker) Tick() {
	t.ch <- time.Now()
}

func setupSubscriber(redis *mockSubRedis) (*ConfigSubscriber, *model.ModelCatalog, *model.KeyPool, *auth.RedisKeyMetaStore) {
	loader := configsync.NewConfigLoader(redis)

	gwConfig := &configsync.GatewayConfig{
		ModelCatalog:      make(map[string]configsync.ModelCatalogEntry),
		Routes:            make(map[string]configsync.RouteConfig),
		Providers:         make(map[string]configsync.ProviderInfo),
		KeyPools:          make(map[string]configsync.KeyPoolConfig),
		ProductPolicies:   make(map[string]configsync.ProductRuntimePolicy),
		ProductRouteIndex: configsync.EmptyProductRouteIndex(),
		Platform:          &configsync.PlatformConfig{},
		Security:          &configsync.SecurityPolicy{},
	}

	catalog := model.NewModelCatalog()
	keyPool := model.NewKeyPool()
	keyMetaStore := auth.NewRedisKeyMetaStore(redis, 100, 300000)

	sub := NewConfigSubscriber(redis, loader, gwConfig, catalog, keyPool, keyMetaStore, nil)
	return sub, catalog, keyPool, keyMetaStore
}

// 正常场景：model_update 通知
func TestConfigSubscriber_ModelUpdate(t *testing.T) {
	redis := newMockSubRedis()

	// Seed new model data in Redis
	catEntry, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "new-model", MaxOutput: 4096})
	routeEntry, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "new-model",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "new-model-v1", Priority: 1, Status: "active"},
		},
	})
	providerEntry, _ := json.Marshal(configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()})

	redis.hset(configsync.KeyModelCatalog, "new-model", string(catEntry))
	redis.hset(configsync.KeyRoutes, "new-model", string(routeEntry))
	redis.hset(configsync.KeyProviders, "openai", string(providerEntry))

	sub, catalog, _, _ := setupSubscriber(redis)
	sub.gwConfig.Providers["openai"] = configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()}

	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); redis.closeAll(); sub.Wait() }()
	sub.Start(ctx)
	if err := redis.waitForSubscriber(configsync.ChannelConfigUpdate, time.Second); err != nil {
		t.Fatal(err)
	}

	// Publish update
	msg, _ := json.Marshal(UpdateMessage{Type: "model_update", ModelID: "new-model"})
	redis.publish(configsync.ChannelConfigUpdate, string(msg))
	waitForCondition(t, time.Second, func() bool {
		return len(catalog.Resolve("new-model")) == 1
	}, "expected 1 route for new-model after pubsub update")
}

func TestConfigSubscriber_ModelUpdate_RefreshesFallbackMapping(t *testing.T) {
	redis := newMockSubRedis()

	primaryCat, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "gpt-4o", MaxOutput: 4096})
	primaryRoute, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "gpt-4o",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o", Priority: 1, Status: "active"},
		},
		FallbackModel: "gpt-4o-mini",
	})
	fallbackCat, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "gpt-4o-mini", MaxOutput: 4096})
	fallbackRoute, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "gpt-4o-mini",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o-mini", Priority: 1, Status: "active"},
		},
	})
	providerEntry, _ := json.Marshal(configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()})

	redis.hset(configsync.KeyModelCatalog, "gpt-4o", string(primaryCat))
	redis.hset(configsync.KeyRoutes, "gpt-4o", string(primaryRoute))
	redis.hset(configsync.KeyModelCatalog, "gpt-4o-mini", string(fallbackCat))
	redis.hset(configsync.KeyRoutes, "gpt-4o-mini", string(fallbackRoute))
	redis.hset(configsync.KeyProviders, "openai", string(providerEntry))

	sub, catalog, _, _ := setupSubscriber(redis)
	sub.gwConfig.Providers["openai"] = configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()}

	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); redis.closeAll(); sub.Wait() }()
	sub.Start(ctx)
	if err := redis.waitForSubscriber(configsync.ChannelConfigUpdate, time.Second); err != nil {
		t.Fatal(err)
	}

	msg, _ := json.Marshal(UpdateMessage{Type: "model_update", ModelID: "gpt-4o"})
	redis.publish(configsync.ChannelConfigUpdate, string(msg))
	waitForCondition(t, time.Second, func() bool {
		return catalog.GetFallbackModel("gpt-4o") == "gpt-4o-mini"
	}, "expected fallback model mapping to refresh via config subscription")
}

func TestConfigSubscriber_ModelUpdate_SkipsStaleRevision(t *testing.T) {
	redis := newMockSubRedis()

	providerEntry, _ := json.Marshal(configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()})
	redis.hset(configsync.KeyProviders, "openai", string(providerEntry))

	staleModel, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "gpt-4o", MaxOutput: 4096})
	staleRoute, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "gpt-4o",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o-v2", Priority: 1, Status: "active"},
		},
	})
	redis.hset(configsync.KeyModelCatalog, "gpt-4o", string(staleModel))
	redis.hset(configsync.KeyRoutes, "gpt-4o", string(staleRoute))

	sub, catalog, _, _ := setupSubscriber(redis)
	sub.gwConfig.Providers["openai"] = configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()}
	sub.gwConfig.ModelCatalog["gpt-4o"] = configsync.ModelCatalogEntry{ModelID: "gpt-4o", MaxOutput: 4096}
	sub.gwConfig.Routes["gpt-4o"] = configsync.RouteConfig{
		ModelID: "gpt-4o",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o-v1", Priority: 1, Status: "active"},
		},
	}
	currentCatalog := sub.loader.BuildModelCatalog(sub.gwConfig)
	catalog.Swap(currentCatalog.AllModels(), currentCatalog.FallbackModels, currentCatalog.DefaultStrategies)
	catalog.SetRoutePolicyDefaults(currentCatalog.DefaultRoutePolicies, currentCatalog.PlatformRoutePolicy)
	sub.revisions.Topology = 5

	msg, _ := json.Marshal(UpdateMessage{Type: "model_update", ModelID: "gpt-4o", Revision: 4})
	sub.handleConfigUpdate(context.Background(), string(msg))

	routes := catalog.Resolve("gpt-4o")
	if len(routes) != 1 || routes[0].UpstreamName != "gpt-4o-v1" {
		t.Fatalf("expected stale revision to be ignored, got %+v", routes)
	}
	if sub.revisions.Topology != 5 {
		t.Fatalf("expected topology revision unchanged at 5, got %d", sub.revisions.Topology)
	}
}

func TestConfigSubscriber_FullReload_SkipsStaleMessageRevisions(t *testing.T) {
	redis := newMockSubRedis()

	providerEntry, _ := json.Marshal(configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()})
	redis.hset(configsync.KeyProviders, "openai", string(providerEntry))
	redis.data[configsync.KeyTopologyRevision] = "8"
	redis.data[configsync.KeyCredentialRevision] = "0"
	redis.data[configsync.KeyPlatformRevision] = "0"
	redis.data[configsync.KeySecurityRevision] = "0"

	// Redis already contains a different snapshot. A stale full_reload message must not force
	// the subscriber to read and apply it when local revisions are newer than the message.
	redisCatalog, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "gpt-4o", MaxOutput: 4096})
	redisRoute, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "gpt-4o",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o-v2", Priority: 1, Status: "active"},
		},
	})
	redis.hset(configsync.KeyModelCatalog, "gpt-4o", string(redisCatalog))
	redis.hset(configsync.KeyRoutes, "gpt-4o", string(redisRoute))

	sub, catalog, _, _ := setupSubscriber(redis)
	sub.gwConfig.Providers["openai"] = configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()}
	sub.gwConfig.ModelCatalog["gpt-4o"] = configsync.ModelCatalogEntry{ModelID: "gpt-4o", MaxOutput: 4096}
	sub.gwConfig.Routes["gpt-4o"] = configsync.RouteConfig{
		ModelID: "gpt-4o",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o-v1", Priority: 1, Status: "active"},
		},
	}
	currentCatalog := sub.loader.BuildModelCatalog(sub.gwConfig)
	catalog.Swap(currentCatalog.AllModels(), currentCatalog.FallbackModels, currentCatalog.DefaultStrategies)
	catalog.SetRoutePolicyDefaults(currentCatalog.DefaultRoutePolicies, currentCatalog.PlatformRoutePolicy)
	sub.revisions.Topology = 9

	msg, _ := json.Marshal(UpdateMessage{
		Type: "full_reload",
		Revisions: map[string]int64{
			"topology":   8,
			"credential": 0,
			"platform":   0,
			"security":   0,
		},
	})
	sub.handleConfigUpdate(context.Background(), string(msg))

	routes := catalog.Resolve("gpt-4o")
	if len(routes) != 1 || routes[0].UpstreamName != "gpt-4o-v1" {
		t.Fatalf("expected stale full_reload to be ignored, got %+v", routes)
	}
	if sub.revisions.Topology != 9 {
		t.Fatalf("expected topology revision unchanged at 9, got %d", sub.revisions.Topology)
	}
}

func TestConfigSubscriber_ModelUpdate_LoadsRedisRevisionWhenMessageMissing(t *testing.T) {
	redis := newMockSubRedis()

	catEntry, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "new-model", MaxOutput: 4096})
	routeEntry, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "new-model",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "new-model-v1", Priority: 1, Status: "active"},
		},
	})
	providerEntry, _ := json.Marshal(configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()})

	redis.hset(configsync.KeyModelCatalog, "new-model", string(catEntry))
	redis.hset(configsync.KeyRoutes, "new-model", string(routeEntry))
	redis.hset(configsync.KeyProviders, "openai", string(providerEntry))
	redis.data[configsync.KeyTopologyRevision] = "7"

	sub, catalog, _, _ := setupSubscriber(redis)
	sub.gwConfig.Providers["openai"] = configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()}

	msg, _ := json.Marshal(UpdateMessage{Type: "model_update", ModelID: "new-model"})
	sub.handleConfigUpdate(context.Background(), string(msg))

	routes := catalog.Resolve("new-model")
	if len(routes) != 1 {
		t.Fatalf("expected 1 route for new-model, got %d", len(routes))
	}
	if sub.revisions.Topology != 7 {
		t.Fatalf("expected topology revision from Redis to be tracked, got %d", sub.revisions.Topology)
	}
}

func TestConfigSubscriber_RefreshAll_AppliesPostLoadHook(t *testing.T) {
	redis := newMockSubRedis()

	catEntry, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "gpt-4o", MaxOutput: 4096})
	routeEntry, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "gpt-4o",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o", Priority: 1, Status: "active"},
		},
	})
	providerEntry, _ := json.Marshal(configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()})

	redis.hset(configsync.KeyModelCatalog, "gpt-4o", string(catEntry))
	redis.hset(configsync.KeyRoutes, "gpt-4o", string(routeEntry))
	redis.hset(configsync.KeyProviders, "openai", string(providerEntry))

	sub, catalog, _, _ := setupSubscriber(redis)
	sub.SetPostLoadHook(func(cfg *configsync.GatewayConfig) error {
		info := cfg.Providers["openai"]
		info.BaseURL = "http://127.0.0.1:18080/openai"
		cfg.Providers["openai"] = info
		return nil
	})

	if err := sub.refreshAll(context.Background(), true); err != nil {
		t.Fatalf("refreshAll: %v", err)
	}

	routes := catalog.Resolve("gpt-4o")
	if len(routes) != 1 {
		t.Fatalf("expected 1 route after refresh, got %d", len(routes))
	}
	if routes[0].BaseURL != "http://127.0.0.1:18080/openai" {
		t.Fatalf("expected post-load hook to override base url, got %q", routes[0].BaseURL)
	}
	if got := catalog.GetFallbackModel("gpt-4o"); got != "" {
		t.Fatalf("expected no fallback mapping for gpt-4o, got %q", got)
	}
	if sub.gwConfig.Providers["openai"].BaseURL != "http://127.0.0.1:18080/openai" {
		t.Fatalf("expected gwConfig snapshot updated after refresh, got %q", sub.gwConfig.Providers["openai"].BaseURL)
	}
}

// Phase 2 (revision-first, safe mode) — refreshAll must:
//   - SKIP the expensive LoadAll when no domain revision advanced (force=false),
//   - reload when a domain revision advances,
//   - always reload when forced (the periodic full-audit backstop / full_reload).
//
// This walks all three states using the mock redis and the provider BaseURL
// as the observable "did we reload?" signal.
func TestConfigSubscriber_RevisionFirst_SkipReloadForce(t *testing.T) {
	redis := newMockSubRedis()
	ctx := context.Background()

	seed := func(baseURL string) {
		catEntry, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "gpt-4o", MaxOutput: 4096})
		routeEntry, _ := json.Marshal(configsync.RouteConfig{
			ModelID: "gpt-4o",
			Providers: []configsync.RouteEntry{
				{ProviderID: "openai", UpstreamModel: "gpt-4o", Priority: 1, Status: "active"},
			},
		})
		providerEntry, _ := json.Marshal(configsync.ProviderInfo{ID: "openai", BaseURL: baseURL, Status: "active", ProtocolBindings: runtimeTestBindings()})
		redis.hset(configsync.KeyModelCatalog, "gpt-4o", string(catEntry))
		redis.hset(configsync.KeyRoutes, "gpt-4o", string(routeEntry))
		redis.hset(configsync.KeyProviders, "openai", string(providerEntry))
	}
	baseURLNow := func(catalog *model.ModelCatalog) string {
		routes := catalog.Resolve("gpt-4o")
		if len(routes) == 0 {
			return ""
		}
		return routes[0].BaseURL
	}

	seed("http://A")
	_ = redis.Set(ctx, configsync.KeyTopologyRevision, "1", 0)

	sub, catalog, _, _ := setupSubscriber(redis)

	// Baseline: forced reload commits revision 1 + baseURL A.
	if err := sub.refreshAll(ctx, true); err != nil {
		t.Fatalf("initial refresh: %v", err)
	}
	if got := baseURLNow(catalog); got != "http://A" {
		t.Fatalf("after initial refresh want http://A, got %q", got)
	}

	// State 1 — data changed in Redis but revision UNCHANGED (still 1).
	// revision-first (force=false) must SKIP LoadAll → catalog stays A.
	seed("http://B")
	if err := sub.refreshAll(ctx, false); err != nil {
		t.Fatalf("revision-first refresh: %v", err)
	}
	if got := baseURLNow(catalog); got != "http://A" {
		t.Fatalf("revision unchanged must skip reload: want http://A, got %q", got)
	}

	// State 2 — forced reload picks up B despite unchanged revision (this is
	// the safe-mode full-audit / full_reload path).
	if err := sub.refreshAll(ctx, true); err != nil {
		t.Fatalf("forced refresh: %v", err)
	}
	if got := baseURLNow(catalog); got != "http://B" {
		t.Fatalf("forced reload must pick up change: want http://B, got %q", got)
	}

	// State 3 — revision ADVANCES (→2) with a new change; revision-first
	// (force=false) must now reload.
	seed("http://C")
	_ = redis.Set(ctx, configsync.KeyTopologyRevision, "2", 0)
	if err := sub.refreshAll(ctx, false); err != nil {
		t.Fatalf("advanced-revision refresh: %v", err)
	}
	if got := baseURLNow(catalog); got != "http://C" {
		t.Fatalf("advanced revision must reload: want http://C, got %q", got)
	}
}

func TestConfigSubscriber_PeriodicRefresh_UsesInjectedTicker(t *testing.T) {
	redis := newMockSubRedis()

	catEntry, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "gpt-4o", MaxOutput: 4096})
	routeEntry, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "gpt-4o",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o", Priority: 1, Status: "active"},
		},
	})
	providerEntry, _ := json.Marshal(configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()})
	redis.hset(configsync.KeyModelCatalog, "gpt-4o", string(catEntry))
	redis.hset(configsync.KeyRoutes, "gpt-4o", string(routeEntry))
	redis.hset(configsync.KeyProviders, "openai", string(providerEntry))

	sub, catalog, _, _ := setupSubscriber(redis)
	ticker := newManualConfigSubscriberTicker()
	sub.newTicker = func(time.Duration) configSubscriberTicker { return ticker }

	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); sub.Wait() }()

	sub.wg.Add(1)
	go func() { defer sub.wg.Done(); sub.periodicRefresh(ctx) }()

	ticker.Tick()
	waitForCondition(t, time.Second, func() bool {
		return len(catalog.Resolve("gpt-4o")) == 1
	}, "expected periodic refresh to apply snapshot after injected tick")
}

func TestConfigSubscriber_SubscribeConfig_RetriesWithInjectedBackoff(t *testing.T) {
	redis := newMockSubRedis()
	redis.setSubscribeErrors(configsync.ChannelConfigUpdate, fmt.Errorf("boom"))

	sub, catalog, _, _ := setupSubscriber(redis)
	afterCalls := make(chan time.Duration, 4)
	sub.after = func(d time.Duration) <-chan time.Time {
		afterCalls <- d
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		return ch
	}

	catEntry, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "retry-model", MaxOutput: 4096})
	routeEntry, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "retry-model",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "retry-model-v1", Priority: 1, Status: "active"},
		},
	})
	providerEntry, _ := json.Marshal(configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()})
	redis.hset(configsync.KeyModelCatalog, "retry-model", string(catEntry))
	redis.hset(configsync.KeyRoutes, "retry-model", string(routeEntry))
	redis.hset(configsync.KeyProviders, "openai", string(providerEntry))
	sub.gwConfig.Providers["openai"] = configsync.ProviderInfo{ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings()}

	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); redis.closeAll(); sub.Wait() }()
	sub.Start(ctx)

	select {
	case d := <-afterCalls:
		if d != time.Second {
			t.Fatalf("expected first backoff 1s, got %v", d)
		}
	case <-time.After(time.Second):
		t.Fatal("expected subscribe retry backoff to be invoked")
	}

	if err := redis.waitForSubscriber(configsync.ChannelConfigUpdate, time.Second); err != nil {
		t.Fatal(err)
	}
	if got := redis.subscribeCount(configsync.ChannelConfigUpdate); got < 2 {
		t.Fatalf("expected retry to attempt subscribe twice, got %d", got)
	}

	msg, _ := json.Marshal(UpdateMessage{Type: "model_update", ModelID: "retry-model"})
	redis.publish(configsync.ChannelConfigUpdate, string(msg))
	waitForCondition(t, time.Second, func() bool {
		return len(catalog.Resolve("retry-model")) == 1
	}, "expected config subscriber to recover after subscribe retry")
}

// Test-Audit-Findings #35: provider_update / provider_delete were the
// only high-impact reload events without subscriber-level coverage. The
// path goes ConfigSubscriber.handleConfigUpdate → ReloadProviders →
// applyPostLoadHook → commitTopology; if any leg silently drops the new
// provider data, downstream routing reads stale provider info even after
// the publisher emitted the event.

func TestConfigSubscriber_ProviderUpdate_ReloadsProviders(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, _ := setupSubscriber(redis)

	// Seed two providers in Redis (publisher pre-existing config) and one
	// of them also in the in-memory gwConfig.
	existing, _ := json.Marshal(configsync.ProviderInfo{
		ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings(),
	})
	added, _ := json.Marshal(configsync.ProviderInfo{
		ID: "anthropic", BaseURL: "https://api.anthropic.com", Status: "active", ProtocolBindings: runtimeTestBindings(),
	})
	redis.hset(configsync.KeyProviders, "openai", string(existing))
	redis.hset(configsync.KeyProviders, "anthropic", string(added))
	sub.gwConfig.Providers["openai"] = configsync.ProviderInfo{
		ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings(),
	}

	msg, _ := json.Marshal(UpdateMessage{Type: "provider_update", ProviderID: "anthropic"})
	sub.handleConfigUpdate(context.Background(), string(msg))

	if _, ok := sub.gwConfig.Providers["anthropic"]; !ok {
		t.Fatalf("anthropic provider must be present after provider_update reload, got %+v", sub.gwConfig.Providers)
	}
	if got := sub.gwConfig.Providers["anthropic"].BaseURL; got != "https://api.anthropic.com" {
		t.Fatalf("provider field mismatch: BaseURL=%q", got)
	}
	if _, ok := sub.gwConfig.Providers["openai"]; !ok {
		t.Fatal("existing openai provider must survive reload")
	}
}

func TestConfigSubscriber_ProviderDelete_DropsProvider(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, _ := setupSubscriber(redis)

	// Publisher state: only openai remains; anthropic was HDEL'd.
	existing, _ := json.Marshal(configsync.ProviderInfo{
		ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings(),
	})
	redis.hset(configsync.KeyProviders, "openai", string(existing))
	sub.gwConfig.Providers["openai"] = configsync.ProviderInfo{
		ID: "openai", BaseURL: "https://api.openai.com", Status: "active", ProtocolBindings: runtimeTestBindings(),
	}
	sub.gwConfig.Providers["anthropic"] = configsync.ProviderInfo{
		ID: "anthropic", BaseURL: "https://api.anthropic.com", Status: "active", ProtocolBindings: runtimeTestBindings(),
	}

	msg, _ := json.Marshal(UpdateMessage{Type: "provider_delete", ProviderID: "anthropic"})
	sub.handleConfigUpdate(context.Background(), string(msg))

	if _, ok := sub.gwConfig.Providers["anthropic"]; ok {
		t.Fatal("anthropic provider must be dropped after provider_delete reload")
	}
	if _, ok := sub.gwConfig.Providers["openai"]; !ok {
		t.Fatal("openai provider must survive provider_delete of a sibling")
	}
}

func TestConfigSubscriber_ProductPolicyUpdateReloadsProductRouteIndex(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, _ := setupSubscriber(redis)
	seedSubscriberProductRouteRefs(redis, sub)

	policy := subscriberProductPolicyFixture()
	raw, _ := json.Marshal(policy)
	redis.hset(configsync.KeyProductPolicies, policy.ProductID, string(raw))

	msg, _ := json.Marshal(UpdateMessage{Type: "product_policy_update", ProductID: policy.ProductID, Revision: 1})
	sub.handleConfigUpdate(context.Background(), string(msg))

	if sub.gwConfig.ProductRouteIndex == nil {
		t.Fatal("ProductRouteIndex must be installed after product_policy_update")
	}
	graph, ok := sub.gwConfig.ProductRouteIndex.Get(policy.ProductID)
	if !ok {
		t.Fatalf("compiled product graph missing after product_policy_update: %+v", sub.gwConfig.ProductRouteIndex)
	}
	if graph.PolicyRevision != policy.Revision {
		t.Fatalf("PolicyRevision=%d, want %d", graph.PolicyRevision, policy.Revision)
	}
}

func seedSubscriberProductRouteRefs(redis *mockSubRedis, sub *ConfigSubscriber) {
	const (
		providerID = "pc_101"
		modelID    = "kimi-k2.6"
	)
	provider := configsync.ProviderInfo{
		ID:               providerID,
		BaseURL:          "https://pc-101.example.test",
		Status:           "active",
		ProtocolBindings: runtimeTestBindings(),
	}
	modelEntry := configsync.ModelCatalogEntry{ModelID: modelID, MaxOutput: 4096}
	route := configsync.RouteConfig{
		ModelID: modelID,
		Providers: []configsync.RouteEntry{
			{ProviderID: providerID, UpstreamModel: modelID, Priority: 1, Status: "active"},
		},
	}
	pool := configsync.KeyPoolConfig{
		Meta: configsync.KeyPoolMeta{ProviderID: providerID, Strategy: "priority"},
	}

	providerRaw, _ := json.Marshal(provider)
	modelRaw, _ := json.Marshal(modelEntry)
	routeRaw, _ := json.Marshal(route)
	poolMetaRaw, _ := json.Marshal(pool.Meta)
	redis.hset(configsync.KeyProviders, providerID, string(providerRaw))
	redis.hset(configsync.KeyModelCatalog, modelID, string(modelRaw))
	redis.hset(configsync.KeyRoutes, modelID, string(routeRaw))
	redis.hset(configsync.KeyKeyPoolMeta, providerID, string(poolMetaRaw))

	sub.gwConfig.Providers[providerID] = provider
	sub.gwConfig.ModelCatalog[modelID] = modelEntry
	sub.gwConfig.Routes[modelID] = route
	sub.gwConfig.KeyPools[providerID] = pool
}

func subscriberProductPolicyFixture() configsync.ProductRuntimePolicy {
	return configsync.ProductRuntimePolicy{
		SchemaVersion:         configsync.ProductRuntimePolicySchemaVersion,
		Revision:              77,
		ProductID:             "prod_subscriber",
		Status:                "active",
		RouteGraphRequired:    true,
		RouteGraphEnforcement: configsync.ProductRouteEnforcementShadow,
		RouteGraph: configsync.ProductRouteGraph{
			SchemaVersion: configsync.ProductRouteGraphSchemaVersion,
			DefaultTarget: configsync.ProductRouteTarget{
				TargetType: configsync.ProductRouteTargetProductChannel,
				TargetID:   "pc_101",
			},
			ProductChannels: []configsync.ProductRouteChannel{
				{
					ID:            "pc_101",
					ChannelID:     "kimi-main",
					ProviderID:    "pc_101",
					AllowedModels: []string{"kimi-*"},
					Priority:      1,
					Weight:        100,
					Status:        "active",
				},
			},
			Assignments: []configsync.ProductRouteAssignment{
				{
					ID:           "asg_user_only",
					ProductID:    "prod_subscriber",
					SubjectType:  configsync.ProductRouteSubjectUser,
					SubjectID:    "usr_101",
					ModelPattern: "kimi-*",
					TargetType:   configsync.ProductRouteTargetProductChannel,
					TargetID:     "pc_101",
					Mode:         configsync.ProductRouteAssignmentOnly,
					Priority:     10,
				},
			},
		},
	}
}

func TestConfigSubscriber_PlatformUpdate_ReloadsPlatformConfig(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, _ := setupSubscriber(redis)
	var hookCfg *configsync.PlatformConfig
	sub.SetPlatformHook(func(cfg *configsync.PlatformConfig) {
		hookCfg = cfg
	})

	platformJSON, _ := json.Marshal(configsync.PlatformConfig{
		DefaultTimeout:    4321,
		StreamTimeout:     8765,
		FirstTokenTimeout: 2222,
		MaxBodySize:       123456,
	})
	redis.data[configsync.KeyPlatformConfig] = string(platformJSON)

	msg, _ := json.Marshal(UpdateMessage{Type: "platform_update"})
	sub.handleConfigUpdate(context.Background(), string(msg))

	if sub.gwConfig.Platform == nil {
		t.Fatal("expected platform config to be loaded")
	}
	if sub.gwConfig.Platform.DefaultTimeout != 4321 {
		t.Fatalf("expected DefaultTimeout 4321, got %d", sub.gwConfig.Platform.DefaultTimeout)
	}
	if sub.gwConfig.Platform.StreamTimeout != 8765 {
		t.Fatalf("expected StreamTimeout 8765, got %d", sub.gwConfig.Platform.StreamTimeout)
	}
	if sub.gwConfig.Platform.MaxBodySize != 123456 {
		t.Fatalf("expected MaxBodySize 123456, got %d", sub.gwConfig.Platform.MaxBodySize)
	}
	if hookCfg == nil || hookCfg.DefaultTimeout != 4321 {
		t.Fatalf("expected platform hook to receive reloaded config, got %+v", hookCfg)
	}
}

func TestConfigSubscriber_SecurityUpdate_ReloadsPolicyAndUpdatesBlocklist(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, _ := setupSubscriber(redis)
	updater := &mockIPBlocklistUpdater{}
	sub.ipBlocklist = updater

	// T44: SecurityPolicy is sourced from Sets, not the legacy String JSON.
	policy := configsync.SecurityPolicy{
		BlockedIPs: []string{"10.0.0.1", "10.0.0.0/24"},
	}
	for _, ip := range policy.BlockedIPs {
		redis.sadd(configsync.KeyIPBlocklist, ip)
	}

	msg, _ := json.Marshal(UpdateMessage{Type: "security_update"})
	sub.handleSecurityUpdate(context.Background(), string(msg))

	if sub.gwConfig.Security == nil {
		t.Fatal("expected security policy to be loaded")
	}
	// SMembers ordering is non-deterministic (Go map iteration); compare
	// as sets, not as ordered slices. Was flaky pre-fix.
	wantBlocked := append([]string(nil), policy.BlockedIPs...)
	gotBlocked := append([]string(nil), sub.gwConfig.Security.BlockedIPs...)
	sort.Strings(wantBlocked)
	sort.Strings(gotBlocked)
	if !reflect.DeepEqual(gotBlocked, wantBlocked) {
		t.Fatalf("expected blocked ips %+v (any order), got %+v", policy.BlockedIPs, sub.gwConfig.Security.BlockedIPs)
	}
	calls := updater.snapshotCalls()
	if len(calls) != 1 {
		t.Fatalf("expected 1 blocklist update, got %d", len(calls))
	}
	gotCall := append([]string(nil), calls[0]...)
	sort.Strings(gotCall)
	if !reflect.DeepEqual(gotCall, wantBlocked) {
		t.Fatalf("expected updater call %+v (any order), got %+v", policy.BlockedIPs, calls[0])
	}
}

// 正常场景：key_revoke 通过安全通道
func TestConfigSubscriber_KeyRevoke_SecurityChannel(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, keyMetaStore := setupSubscriber(redis)

	// Pre-populate LRU with a key
	metaJSON, _ := json.Marshal(model.KeyMeta{SchemaVersion: model.PolicySchemaVersion, KeyID: "k1", Status: "active"})
	redis.hset("gw:keymeta", "hash-to-revoke", string(metaJSON))
	keyMetaStore.GetByHash("hash-to-revoke") // warm LRU

	newMetaJSON, _ := json.Marshal(model.KeyMeta{SchemaVersion: model.PolicySchemaVersion, KeyID: "k2", Status: "suspended"})
	redis.hset("gw:keymeta", "hash-to-revoke", string(newMetaJSON))

	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); redis.closeAll(); sub.Wait() }()
	sub.Start(ctx)
	if err := redis.waitForSubscriber(configsync.ChannelSecurityUpdate, time.Second); err != nil {
		t.Fatal(err)
	}

	// Publish revocation via security channel (P0)
	msg, _ := json.Marshal(UpdateMessage{Type: "key_revoke", KeyHash: "hash-to-revoke"})
	redis.publish(configsync.ChannelSecurityUpdate, string(msg))
	waitForCondition(t, time.Second, func() bool {
		got, err := keyMetaStore.GetByHash("hash-to-revoke")
		return err == nil && got != nil && got.KeyID == "k2" && got.Status == "suspended"
	}, "expected security-channel revoke to invalidate keymeta LRU")
}

func TestConfigSubscriber_KeyRevoke_ConfigChannel_InvalidatesKeyMetaLRU(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, keyMetaStore := setupSubscriber(redis)

	oldMetaJSON, _ := json.Marshal(model.KeyMeta{SchemaVersion: model.PolicySchemaVersion, KeyID: "k-old", Status: "active"})
	redis.hset(configsync.KeyKeymeta, "hash-to-revoke", string(oldMetaJSON))
	if got, err := keyMetaStore.GetByHash("hash-to-revoke"); err != nil || got == nil || got.KeyID != "k-old" {
		t.Fatalf("warm old keymeta failed, got=%+v err=%v", got, err)
	}

	newMetaJSON, _ := json.Marshal(model.KeyMeta{SchemaVersion: model.PolicySchemaVersion, KeyID: "k-new", Status: "suspended"})
	redis.hset(configsync.KeyKeymeta, "hash-to-revoke", string(newMetaJSON))

	msg, _ := json.Marshal(UpdateMessage{Type: "key_revoke", KeyHash: "hash-to-revoke"})
	sub.handleConfigUpdate(context.Background(), string(msg))

	got, err := keyMetaStore.GetByHash("hash-to-revoke")
	if err != nil {
		t.Fatalf("GetByHash after key_revoke: %v", err)
	}
	if got == nil || got.KeyID != "k-new" || got.Status != "suspended" {
		t.Fatalf("expected reloaded keymeta after LRU invalidate, got %+v", got)
	}
}

func TestConfigSubscriber_BulkRevokedSecurityUpdate_InvalidatesAllKeyMetaLRU(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, keyMetaStore := setupSubscriber(redis)

	oldA, _ := json.Marshal(model.KeyMeta{SchemaVersion: model.PolicySchemaVersion, KeyID: "k-a-old", Status: "suspended"})
	oldB, _ := json.Marshal(model.KeyMeta{SchemaVersion: model.PolicySchemaVersion, KeyID: "k-b-old", Status: "suspended"})
	redis.hset(configsync.KeyKeymeta, "hash-a", string(oldA))
	redis.hset(configsync.KeyKeymeta, "hash-b", string(oldB))
	if got, err := keyMetaStore.GetByHash("hash-a"); err != nil || got == nil || got.KeyID != "k-a-old" {
		t.Fatalf("warm hash-a failed, got=%+v err=%v", got, err)
	}
	if got, err := keyMetaStore.GetByHash("hash-b"); err != nil || got == nil || got.KeyID != "k-b-old" {
		t.Fatalf("warm hash-b failed, got=%+v err=%v", got, err)
	}

	newA, _ := json.Marshal(model.KeyMeta{SchemaVersion: model.PolicySchemaVersion, KeyID: "k-a-new", Status: "active"})
	newB, _ := json.Marshal(model.KeyMeta{SchemaVersion: model.PolicySchemaVersion, KeyID: "k-b-new", Status: "active"})
	redis.hset(configsync.KeyKeymeta, "hash-a", string(newA))
	redis.hset(configsync.KeyKeymeta, "hash-b", string(newB))

	msg, _ := json.Marshal(UpdateMessage{Type: "revoked_keys_removed_bulk"})
	sub.handleSecurityUpdate(context.Background(), string(msg))

	gotA, err := keyMetaStore.GetByHash("hash-a")
	if err != nil {
		t.Fatalf("GetByHash hash-a after bulk revoked update: %v", err)
	}
	gotB, err := keyMetaStore.GetByHash("hash-b")
	if err != nil {
		t.Fatalf("GetByHash hash-b after bulk revoked update: %v", err)
	}
	if gotA == nil || gotA.KeyID != "k-a-new" || gotA.Status != "active" {
		t.Fatalf("expected hash-a to reload after full LRU invalidate, got %+v", gotA)
	}
	if gotB == nil || gotB.KeyID != "k-b-new" || gotB.Status != "active" {
		t.Fatalf("expected hash-b to reload after full LRU invalidate, got %+v", gotB)
	}
}

// tenant_update is now a no-op (Tenant projection removed from gateway,
// publisher V2 spec §23.1). Limit cache is still invalidated as a
// defensive fallback for older publishers that haven't migrated.
func TestConfigSubscriber_TenantUpdate_NoOp(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, _ := setupSubscriber(redis)
	limitStore := &mockCacheInvalidator{}
	sub.SetLimitStore(limitStore)

	msg, _ := json.Marshal(UpdateMessage{Type: "tenant_update", TenantID: "t-x"})
	sub.handleConfigUpdate(context.Background(), string(msg))

	if got := limitStore.count(); got != 1 {
		t.Fatalf("expected limit store invalidated once (defensive), got %d", got)
	}
}

// F6 (audit): tenant_revoke is now a no-op on the gateway side; previously
// this test discarded the limitStore and could not actually verify
// "no invalidation". Now it wires the spy and asserts count() == 0.
func TestConfigSubscriber_TenantRevoke_NoOp(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, _ := setupSubscriber(redis)
	limitStore := &mockCacheInvalidator{}
	sub.SetLimitStore(limitStore)

	msg, _ := json.Marshal(UpdateMessage{Type: "tenant_revoke", TenantID: "t-x"})
	sub.handleSecurityUpdate(context.Background(), string(msg))

	if got := limitStore.count(); got != 0 {
		t.Fatalf("tenant_revoke must NOT invalidate limit store (per-key revocation drives propagation), got %d", got)
	}
}

// F7 (audit): duplicate-but-weaker. The fuller
// TestConfigSubscriber_KeyUpdate_InvalidatesLimitStore below covers the
// same handler with proper assertions. Removed the legacy "no panic"
// variant.

func TestConfigSubscriber_KeyUpdate_InvalidatesLimitStore(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, _ := setupSubscriber(redis)
	limitStore := &mockCacheInvalidator{}
	sub.SetLimitStore(limitStore)

	sub.handleConfigUpdate(context.Background(), `{"type":"key_update","key_hash":"khash"}`)

	if got := limitStore.count(); got != 1 {
		t.Fatalf("expected limit store invalidated once, got %d", got)
	}
}

// F8 (audit): invalid JSON / unknown type previously only verified "no
// panic". Now also confirms that no state mutation happened — the
// limitStore should remain untouched (handler must reject the malformed
// payload silently, not fall through to an inadvertent invalidation).
func TestConfigSubscriber_InvalidJSON_DoesNotMutateLimitStore(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, _ := setupSubscriber(redis)
	limitStore := &mockCacheInvalidator{}
	sub.SetLimitStore(limitStore)

	sub.handleConfigUpdate(context.Background(), "not-json")

	if got := limitStore.count(); got != 0 {
		t.Fatalf("invalid JSON must NOT trigger any cache invalidation, got %d", got)
	}
}

func TestConfigSubscriber_UnknownType_DoesNotMutateLimitStore(t *testing.T) {
	redis := newMockSubRedis()
	sub, _, _, _ := setupSubscriber(redis)
	limitStore := &mockCacheInvalidator{}
	sub.SetLimitStore(limitStore)

	msg, _ := json.Marshal(UpdateMessage{Type: "unknown_type"})
	sub.handleConfigUpdate(context.Background(), string(msg))

	if got := limitStore.count(); got != 0 {
		t.Fatalf("unknown type must NOT trigger any cache invalidation, got %d", got)
	}
}

func TestConfigSubscriber_FullReload_AppliesSnapshotAndFlushesKeyMetaLRU(t *testing.T) {
	redis := newMockSubRedis()
	sub, catalog, keyPool, keyMetaStore := setupSubscriber(redis)
	updater := &mockIPBlocklistUpdater{}
	sub.ipBlocklist = updater

	oldMetaJSON, _ := json.Marshal(model.KeyMeta{SchemaVersion: model.PolicySchemaVersion, KeyID: "k-old", Status: "active"})
	redis.hset(configsync.KeyKeymeta, "hash-full", string(oldMetaJSON))
	if got, err := keyMetaStore.GetByHash("hash-full"); err != nil || got == nil || got.KeyID != "k-old" {
		t.Fatalf("warm old keymeta failed, got=%+v err=%v", got, err)
	}

	catEntry, _ := json.Marshal(configsync.ModelCatalogEntry{
		ModelID:       "gpt-4o",
		DisplayName:   "GPT-4o",
		Capabilities:  []string{"chat"},
		ContextWindow: 128000,
		MaxOutput:     16384,
		OwnedBy:       "openai",
	})
	routeEntry, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "gpt-4o",
		Providers: []configsync.RouteEntry{{
			ProviderID:    "openai",
			UpstreamModel: "gpt-4o",
			Priority:      1,
			Weight:        100,
			Status:        "active",
		}},
		ProviderStrategy: "fixed_order",
	})
	providerEntry, _ := json.Marshal(configsync.ProviderInfo{
		ID:               "openai",
		BaseURL:          "https://api.openai.com",
		Status:           "active",
		ProtocolBindings: runtimeTestBindings(),
	})
	// V2 split storage: meta in gw:keypool_meta, entries in gw:keypool:{provider_id}.
	keyPoolMetaJSON, _ := json.Marshal(configsync.KeyPoolMeta{
		ProviderID: "openai",
		Strategy:   "fixed_priority",
	})
	keyPoolEntryJSON, _ := json.Marshal(configsync.KeyPoolEntry{
		KeyID:     "openai-key-001",
		Plaintext: "sk-test",
		Priority:  1,
		Weight:    100,
		RPMLimit:  500,
		TPMLimit:  200000,
		Status:    "enabled",
	})
	platformEntry, _ := json.Marshal(configsync.PlatformConfig{
		DefaultTimeout: 7777,
		MaxBodySize:    654321,
	})
	// T44: SecurityPolicy now sourced from gw:ip_blocklist Set, not String JSON.
	_ = configsync.SecurityPolicy{BlockedIPs: []string{"10.0.0.1"}} // doc reference only
	newMetaJSON, _ := json.Marshal(model.KeyMeta{SchemaVersion: model.PolicySchemaVersion, KeyID: "k-new", Status: "suspended"})

	redis.hset(configsync.KeyModelCatalog, "gpt-4o", string(catEntry))
	redis.hset(configsync.KeyRoutes, "gpt-4o", string(routeEntry))
	redis.hset(configsync.KeyProviders, "openai", string(providerEntry))
	redis.hset(configsync.KeyKeyPoolMeta, "openai", string(keyPoolMetaJSON))
	redis.hset(configsync.KeyPoolKey("openai"), "openai-key-001", string(keyPoolEntryJSON))
	redis.data[configsync.KeyPlatformConfig] = string(platformEntry)
	redis.sadd(configsync.KeyIPBlocklist, "10.0.0.1")
	redis.hset(configsync.KeyKeymeta, "hash-full", string(newMetaJSON))
	redis.data[configsync.KeyTopologyRevision] = "1"
	redis.data[configsync.KeyCredentialRevision] = "1"
	redis.data[configsync.KeyPlatformRevision] = "1"
	redis.data[configsync.KeySecurityRevision] = "1"

	msg, _ := json.Marshal(UpdateMessage{
		Type: "full_reload",
		Revisions: map[string]int64{
			"topology":   1,
			"credential": 1,
			"platform":   1,
			"security":   1,
		},
	})
	sub.handleConfigUpdate(context.Background(), string(msg))

	routes := catalog.Resolve("gpt-4o")
	if len(routes) != 1 || routes[0].BaseURL != "https://api.openai.com" {
		t.Fatalf("expected refreshed catalog route, got %+v", routes)
	}
	keys := keyPool.GetKeys("openai", "gpt-4o")
	if len(keys) != 1 || keys[0].ID != "openai-key-001" {
		t.Fatalf("expected refreshed keypool, got %+v", keys)
	}
	if sub.gwConfig.Platform == nil || sub.gwConfig.Platform.DefaultTimeout != 7777 {
		t.Fatalf("expected refreshed platform config, got %+v", sub.gwConfig.Platform)
	}
	if calls := updater.snapshotCalls(); len(calls) != 1 || !reflect.DeepEqual(calls[0], []string{"10.0.0.1"}) {
		t.Fatalf("expected blocklist refresh during full reload, got %+v", calls)
	}
	got, err := keyMetaStore.GetByHash("hash-full")
	if err != nil {
		t.Fatalf("GetByHash after full_reload: %v", err)
	}
	if got == nil || got.KeyID != "k-new" || got.Status != "suspended" {
		t.Fatalf("expected full_reload to flush keymeta LRU, got %+v", got)
	}
}

func TestTruncate(t *testing.T) {
	if truncate("abcdef", 3) != "abc" {
		t.Error("expected abc")
	}
	if truncate("ab", 5) != "ab" {
		t.Error("expected ab (shorter than max)")
	}
	if truncate("", 5) != "" {
		t.Error("expected empty")
	}
}

// TestHandleHealthUpdate_MalformedPayload_NoopNoPanic verifies that malformed
// payloads are silently ignored without panicking or changing any state.
func TestHandleHealthUpdate_MalformedPayload_NoopNoPanic(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	sub := &ConfigSubscriber{scopedCB: cb}

	// None of these should panic.
	sub.handleHealthUpdate("no-colon-here")
	sub.handleHealthUpdate(":unknown-state")
	sub.handleHealthUpdate("")
	sub.handleHealthUpdate("legacy-provider:open") // unknown scope is ignored
	// PR-22AH: retired accountModel ("am") scope is silently ignored from
	// peers still on an older build; the dispatch must not fall through to
	// the generic "unknown scope" warning either.
	sub.handleHealthUpdate("am:openai:acct1:url:model:open")
}

// TestSubscribeHealth_PubSubDelivery verifies the full subscribeHealth goroutine:
// a scoped message published to channelHealthUpdate is received and applied.
func TestSubscribeHealth_PubSubDelivery(t *testing.T) {
	mockRedis := newMockSubRedis()
	cb := NewScopedCB(ScopedCBConfig{})
	sub := &ConfigSubscriber{
		redis:    mockRedis,
		scopedCB: cb,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer func() { cancel(); mockRedis.closeAll() }()

	sub.wg.Add(1)
	go func() { defer sub.wg.Done(); sub.subscribeHealth(ctx) }()
	if err := mockRedis.waitForSubscriber(channelHealthUpdate, time.Second); err != nil {
		t.Fatal(err)
	}

	const krKey = "kr:gemini:acc1:k1:url:model"
	mockRedis.publish(channelHealthUpdate, krKey+":open")
	waitForCondition(t, time.Second, func() bool {
		return !cb.keyRoute.IsHealthy(krKey)
	}, "expected key-route to be Open after pub/sub delivery")
}

func TestConfigSubscriber_SyncHealthSnapshot_AcceptsPrefixedKeys(t *testing.T) {
	redis := newMockSubRedis()
	// PR-22AS: per-key schema gw:health:state:{scope}:{key}
	_ = redis.Set(context.Background(), "gw:health:state:kr:kr:openai:acc1:key1:https://u:model", "open", 60)

	cb := NewScopedCB(ScopedCBConfig{})
	sub := &ConfigSubscriber{
		redis:    redis,
		scopedCB: cb,
	}

	if err := sub.syncHealthSnapshot(context.Background()); err != nil {
		t.Fatalf("syncHealthSnapshot: %v", err)
	}

	if cb.keyRoute.IsHealthy("kr:openai:acc1:key1:https://u:model") {
		t.Fatal("expected prefixed key from snapshot to be restored as Open")
	}
}

func TestConfigSubscriber_SyncHealthSnapshot_ClosesMissingTrackedRemoteKeys(t *testing.T) {
	redis := newMockSubRedis()
	key := "kr:openai:acc1:key1:https://u:model"
	fullRedisKey := "gw:health:state:kr:" + key
	_ = redis.Set(context.Background(), fullRedisKey, "open", 60)

	cb := NewScopedCB(ScopedCBConfig{})
	sub := &ConfigSubscriber{
		redis:    redis,
		scopedCB: cb,
	}

	if err := sub.syncHealthSnapshot(context.Background()); err != nil {
		t.Fatalf("first syncHealthSnapshot: %v", err)
	}
	if cb.keyRoute.IsHealthy(key) {
		t.Fatal("expected tracked remote key to be open after first snapshot")
	}

	_ = redis.Del(context.Background(), fullRedisKey)
	if err := sub.syncHealthSnapshot(context.Background()); err != nil {
		t.Fatalf("second syncHealthSnapshot: %v", err)
	}
	if !cb.keyRoute.IsHealthy(key) {
		t.Fatal("expected missing tracked remote key to be closed after snapshot replay")
	}
}

func TestHandleHealthUpdate_NewFormat_RoutesToScopedCB(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	s := &ConfigSubscriber{scopedCB: cb}
	s.handleHealthUpdate("kr:anthropic:acc1:k1:url:model:open")
	if cb.keyRoute.IsHealthy("kr:anthropic:acc1:k1:url:model") {
		t.Fatal("key-route should be Open after new-format update")
	}
}

func TestHandleHealthUpdate_NewFormat_NoCallback(t *testing.T) {
	cb := NewScopedCB(ScopedCBConfig{})
	var fired bool
	cb.SetTransitionCallback(func(scope, key string, old, new CircuitState, _ time.Duration) { fired = true })
	s := &ConfigSubscriber{scopedCB: cb}
	s.handleHealthUpdate("kr:anthropic:acc1:k1:url:model:open")
	if fired {
		t.Fatal("cross-node sync must not fire transition callback")
	}
}

func TestConfigSubscriber_HandleCoolingUpdate(t *testing.T) {
	redis := newMockSubRedis()
	keyPoolState := NewKeyPoolState(nil)
	sub := &ConfigSubscriber{
		redis:        redis,
		keyPoolState: keyPoolState,
	}

	sub.handleCoolingUpdate("key-cool:2500")

	if !keyPoolState.IsKeyCooling("key-cool") {
		t.Fatal("expected key-cool to be cooling after update")
	}
}

func (m *mockSubRedis) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *mockSubRedis) SMembers(_ context.Context, key string) ([]string, error) {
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
