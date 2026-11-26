package distributed

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
	"github.com/tokenplatform/gateway/internal/upstream"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func propagationProtocolBindings() []configsync.ProtocolBinding {
	return []configsync.ProtocolBinding{{
		Name:               "openai-chat",
		OutboundProtocol:   "openai",
		PathPrefix:         "/v1",
		AuthScheme:         "bearer",
		TranslatorKey:      "passthrough",
		CapabilityProfiles: []string{"openai.chat_completions.full"},
		Accepts: []configsync.BindingAccept{{
			Protocol:        "openai",
			Capabilities:    []string{"chat"},
			RequestContract: "chat_completions",
		}},
	}}
}

type propagationRedisMock struct {
	mu       sync.Mutex
	channels map[string][]chan string
	hashes   map[string]map[string]string
	data     map[string]string
	closed   bool
}

func newPropagationRedisMock() *propagationRedisMock {
	return &propagationRedisMock{
		channels: make(map[string][]chan string),
		hashes:   make(map[string]map[string]string),
		data:     make(map[string]string),
	}
}

func (m *propagationRedisMock) Subscribe(_ context.Context, channel string) (<-chan string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch := make(chan string, 10)
	if m.closed {
		close(ch)
		return ch, nil
	}
	m.channels[channel] = append(m.channels[channel], ch)
	return ch, nil
}

func (m *propagationRedisMock) publish(channel, msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	for _, ch := range m.channels[channel] {
		ch <- msg
	}
}

func (m *propagationRedisMock) closeAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	for _, subs := range m.channels {
		for _, ch := range subs {
			close(ch)
		}
	}
}

func (m *propagationRedisMock) hset(key, field, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hashes[key] == nil {
		m.hashes[key] = make(map[string]string)
	}
	m.hashes[key][field] = value
}

func (m *propagationRedisMock) HGet(_ context.Context, key, field string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h, ok := m.hashes[key]; ok {
		if v, ok := h[field]; ok {
			return v, nil
		}
	}
	return "", fmt.Errorf("redis: nil")
}

func (m *propagationRedisMock) HGetAll(_ context.Context, key string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]string)
	for k, v := range m.hashes[key] {
		out[k] = v
	}
	return out, nil
}

func (m *propagationRedisMock) HSet(_ context.Context, key, field, value string) error {
	m.hset(key, field, value)
	return nil
}

func (m *propagationRedisMock) HDel(_ context.Context, key, field string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if h, ok := m.hashes[key]; ok {
		delete(h, field)
	}
	return nil
}

func (m *propagationRedisMock) Del(_ context.Context, _ string) error { return nil }

func (m *propagationRedisMock) Get(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[key]
	if !ok {
		return "", fmt.Errorf("redis: nil")
	}
	return v, nil
}

func (m *propagationRedisMock) Set(_ context.Context, key, value string, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = value
	return nil
}

func (m *propagationRedisMock) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
	return nil, nil
}

func (m *propagationRedisMock) Incr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *propagationRedisMock) IncrBy(_ context.Context, _ string, _ int64) (int64, error) {
	return 0, nil
}
func (m *propagationRedisMock) Decr(_ context.Context, _ string) (int64, error)     { return 0, nil }
func (m *propagationRedisMock) Ping(_ context.Context) error                        { return nil }
func (m *propagationRedisMock) Publish(_ context.Context, _ string, _ string) error { return nil }
func (m *propagationRedisMock) PTTL(_ context.Context, _ string) (int64, error)     { return -2, nil }
func (m *propagationRedisMock) Close() error                                        { return nil }

func setupPropagationInstance(redis *propagationRedisMock) (*runtime.ConfigSubscriber, *configsync.ConfigLoader, *configsync.GatewayConfig, *model.ModelCatalog, *model.KeyPool, *auth.RedisKeyMetaStore) {
	// PlaintextDecryptor mirrors production wiring for tests that exercise
	// Redis-driven KeyPool reload: KeyPoolEntry.Plaintext has `json:"-"`,
	// so plaintext never rides the wire — every test that wants its loaded
	// PoolKey to come out with a non-empty Plaintext must seed Ciphertext
	// instead. Tests that inject keys directly via SwapKeys(...) are unaffected.
	loader := configsync.NewConfigLoader(redis, &infra.PlaintextDecryptor{})
	gwConfig := &configsync.GatewayConfig{
		ModelCatalog: make(map[string]configsync.ModelCatalogEntry),
		Routes:       make(map[string]configsync.RouteConfig),
		Providers:    make(map[string]configsync.ProviderInfo),
		KeyPools:     make(map[string]configsync.KeyPoolConfig),
		Platform:     &configsync.PlatformConfig{},
		Security:     &configsync.SecurityPolicy{},
	}
	catalog := model.NewModelCatalog()
	keyPool := model.NewKeyPool()
	keyMetaStore := auth.NewRedisKeyMetaStore(redis, 100, 300000)
	sub := runtime.NewConfigSubscriber(redis, loader, gwConfig, catalog, keyPool, keyMetaStore, nil)
	return sub, loader, gwConfig, catalog, keyPool, keyMetaStore
}

func waitForPropagation(t *testing.T, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}

func loadAllIntoState(t *testing.T, loader *configsync.ConfigLoader, gwConfig *configsync.GatewayConfig, catalog *model.ModelCatalog, keyPool *model.KeyPool) {
	t.Helper()
	cfg, err := loader.LoadAll(context.Background())
	if err != nil {
		t.Fatalf("load all config: %v", err)
	}
	*gwConfig = *cfg
	newCatalog := loader.BuildModelCatalog(cfg)
	catalog.Swap(newCatalog.AllModels(), newCatalog.FallbackModels, newCatalog.DefaultStrategies)
	keyPool.SwapKeys(loader.BuildKeyPool(cfg).ProviderKeys())
}

// Distributed config propagation and convergence coverage.
func TestDistributed_KeyRevokePropagatesToAllInstances(t *testing.T) {
	redis := newPropagationRedisMock()

	activeJSON, _ := json.Marshal(model.KeyMeta{
		SchemaVersion: model.PolicySchemaVersion,
		KeyID:         "k1",
		Status:        model.KeyStatusActive,
	})
	revokedJSON, _ := json.Marshal(model.KeyMeta{
		SchemaVersion: model.PolicySchemaVersion,
		KeyID:         "k1",
		Status:        model.KeyStatusRevoked,
	})
	redis.hset(configsync.KeyKeymeta, "hash-1", string(activeJSON))

	subA, _, _, _, _, storeA := setupPropagationInstance(redis)
	subB, _, _, _, _, storeB := setupPropagationInstance(redis)

	if meta, _ := storeA.GetByHash("hash-1"); meta == nil || meta.Status != model.KeyStatusActive {
		t.Fatalf("expected storeA warm with active meta, got %+v", meta)
	}
	if meta, _ := storeB.GetByHash("hash-1"); meta == nil || meta.Status != model.KeyStatusActive {
		t.Fatalf("expected storeB warm with active meta, got %+v", meta)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		redis.closeAll()
		subA.Wait()
		subB.Wait()
	}()
	subA.Start(ctx)
	subB.Start(ctx)
	time.Sleep(50 * time.Millisecond)

	redis.hset(configsync.KeyKeymeta, "hash-1", string(revokedJSON))
	msg, _ := json.Marshal(runtime.UpdateMessage{Type: "key_revoke", KeyHash: "hash-1"})
	redis.publish(configsync.ChannelSecurityUpdate, string(msg))

	waitForPropagation(t, func() bool {
		metaA, _ := storeA.GetByHash("hash-1")
		metaB, _ := storeB.GetByHash("hash-1")
		return metaA != nil && metaA.Status == model.KeyStatusRevoked &&
			metaB != nil && metaB.Status == model.KeyStatusRevoked
	})
}

func TestDistributed_CatalogUpdatePropagatesToAllInstances(t *testing.T) {
	redis := newPropagationRedisMock()

	modelJSON, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "gpt-4o-mini", MaxOutput: 8192})
	routeJSON, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "gpt-4o-mini",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o-mini-2026", Priority: 1, Status: "active"},
		},
	})
	providerInfo := configsync.ProviderInfo{
		ID: "openai", BaseURL: "https://api.openai.test", Status: "active", ProtocolBindings: propagationProtocolBindings(),
	}
	providerJSON, _ := json.Marshal(providerInfo)

	redis.hset(configsync.KeyModelCatalog, "gpt-4o-mini", string(modelJSON))
	redis.hset(configsync.KeyRoutes, "gpt-4o-mini", string(routeJSON))
	redis.hset(configsync.KeyProviders, "openai", string(providerJSON))

	subA, _, gwConfigA, catalogA, _, _ := setupPropagationInstance(redis)
	subB, _, gwConfigB, catalogB, _, _ := setupPropagationInstance(redis)
	gwConfigA.Providers["openai"] = providerInfo
	gwConfigB.Providers["openai"] = providerInfo

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		redis.closeAll()
		subA.Wait()
		subB.Wait()
	}()
	subA.Start(ctx)
	subB.Start(ctx)
	time.Sleep(50 * time.Millisecond)

	msg, _ := json.Marshal(runtime.UpdateMessage{Type: "model_update", ModelID: "gpt-4o-mini"})
	redis.publish(configsync.ChannelConfigUpdate, string(msg))

	waitForPropagation(t, func() bool {
		routesA := catalogA.Resolve("gpt-4o-mini")
		routesB := catalogB.Resolve("gpt-4o-mini")
		return len(routesA) == 1 && len(routesB) == 1 &&
			routesA[0].UpstreamName == "gpt-4o-mini-2026" &&
			routesB[0].UpstreamName == "gpt-4o-mini-2026"
	})
}

func TestDistributed_FallbackModelUpdatePropagatesToAllInstances(t *testing.T) {
	redis := newPropagationRedisMock()

	primaryModelJSON, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "gpt-4o", MaxOutput: 4096})
	primaryRouteJSON, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "gpt-4o",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o", Priority: 1, Status: "active"},
		},
		FallbackModel: "gpt-4o-mini",
	})
	fallbackModelJSON, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "gpt-4o-mini", MaxOutput: 4096})
	fallbackRouteJSON, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "gpt-4o-mini",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o-mini", Priority: 1, Status: "active"},
		},
	})
	providerInfo := configsync.ProviderInfo{
		ID: "openai", BaseURL: "https://api.openai.test", Status: "active", ProtocolBindings: propagationProtocolBindings(),
	}
	providerJSON, _ := json.Marshal(providerInfo)

	redis.hset(configsync.KeyModelCatalog, "gpt-4o", string(primaryModelJSON))
	redis.hset(configsync.KeyRoutes, "gpt-4o", string(primaryRouteJSON))
	redis.hset(configsync.KeyModelCatalog, "gpt-4o-mini", string(fallbackModelJSON))
	redis.hset(configsync.KeyRoutes, "gpt-4o-mini", string(fallbackRouteJSON))
	redis.hset(configsync.KeyProviders, "openai", string(providerJSON))

	subA, _, gwConfigA, catalogA, _, _ := setupPropagationInstance(redis)
	subB, _, gwConfigB, catalogB, _, _ := setupPropagationInstance(redis)
	gwConfigA.Providers["openai"] = providerInfo
	gwConfigB.Providers["openai"] = providerInfo

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		redis.closeAll()
		subA.Wait()
		subB.Wait()
	}()
	subA.Start(ctx)
	subB.Start(ctx)
	time.Sleep(50 * time.Millisecond)

	msg, _ := json.Marshal(runtime.UpdateMessage{Type: "model_update", ModelID: "gpt-4o"})
	redis.publish(configsync.ChannelConfigUpdate, string(msg))

	waitForPropagation(t, func() bool {
		return catalogA.GetFallbackModel("gpt-4o") == "gpt-4o-mini" &&
			catalogB.GetFallbackModel("gpt-4o") == "gpt-4o-mini"
	})
}

func TestDistributed_StaleInstanceConvergesAfterRefresh(t *testing.T) {
	redis := newPropagationRedisMock()

	providerInfo := configsync.ProviderInfo{
		ID: "openai", BaseURL: "https://api.openai.test", Status: "active", ProtocolBindings: propagationProtocolBindings(),
	}
	providerJSON, _ := json.Marshal(providerInfo)
	redis.hset(configsync.KeyProviders, "openai", string(providerJSON))

	initialModelJSON, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "gpt-4o", MaxOutput: 4096})
	initialRouteJSON, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "gpt-4o",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o-v1", Priority: 1, Status: "active"},
		},
	})
	redis.hset(configsync.KeyModelCatalog, "gpt-4o", string(initialModelJSON))
	redis.hset(configsync.KeyRoutes, "gpt-4o", string(initialRouteJSON))

	_, loaderA, gwConfigA, catalogA, keyPoolA, _ := setupPropagationInstance(redis)
	_, loaderB, gwConfigB, catalogB, keyPoolB, _ := setupPropagationInstance(redis)
	loadAllIntoState(t, loaderA, gwConfigA, catalogA, keyPoolA)
	loadAllIntoState(t, loaderB, gwConfigB, catalogB, keyPoolB)

	if got := catalogB.Resolve("gpt-4o"); len(got) != 1 || got[0].UpstreamName != "gpt-4o-v1" {
		t.Fatalf("expected stale instance to start on v1 route, got %+v", got)
	}

	updatedRouteJSON, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "gpt-4o",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o-v2", Priority: 1, Status: "active"},
		},
	})
	redis.hset(configsync.KeyRoutes, "gpt-4o", string(updatedRouteJSON))

	if err := loaderA.ReloadModel(context.Background(), gwConfigA, "gpt-4o"); err != nil {
		t.Fatalf("incremental reload on fresh instance: %v", err)
	}
	newCatalogA := loaderA.BuildModelCatalog(gwConfigA)
	catalogA.Swap(newCatalogA.AllModels(), newCatalogA.FallbackModels, newCatalogA.DefaultStrategies)

	if got := catalogA.Resolve("gpt-4o"); len(got) != 1 || got[0].UpstreamName != "gpt-4o-v2" {
		t.Fatalf("expected fresh instance on v2 route after incremental update, got %+v", got)
	}
	if got := catalogB.Resolve("gpt-4o"); len(got) != 1 || got[0].UpstreamName != "gpt-4o-v1" {
		t.Fatalf("expected stale instance to still be on v1 before refresh, got %+v", got)
	}

	loadAllIntoState(t, loaderB, gwConfigB, catalogB, keyPoolB)

	if got := catalogB.Resolve("gpt-4o"); len(got) != 1 || got[0].UpstreamName != "gpt-4o-v2" {
		t.Fatalf("expected stale instance to converge to v2 after refresh, got %+v", got)
	}
}

func TestDistributed_ConfigHotReload_RouteChangeVisibleOnNextPublicHTTPRequest(t *testing.T) {
	redis := newPropagationRedisMock()
	var primaryCalls, backupCalls int

	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-primary",
			"object":  "chat.completion",
			"model":   "gpt-4o-v1",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "from primary"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	defer primary.Close()
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-backup",
			"object":  "chat.completion",
			"model":   "gpt-4o-v2",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "from backup"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	defer backup.Close()

	modelJSON, _ := json.Marshal(configsync.ModelCatalogEntry{ModelID: "gpt-4o", MaxOutput: 8192})
	routeJSON, _ := json.Marshal(configsync.RouteConfig{
		ModelID: "gpt-4o",
		Providers: []configsync.RouteEntry{
			{ProviderID: "openai", UpstreamModel: "gpt-4o", Priority: 1, Status: "active"},
		},
	})
	providerV1JSON, _ := json.Marshal(configsync.ProviderInfo{
		ID: "openai", BaseURL: primary.URL, Status: "active", ProtocolBindings: propagationProtocolBindings(), Revision: 1,
	})
	redis.hset(configsync.KeyModelCatalog, "gpt-4o", string(modelJSON))
	redis.hset(configsync.KeyRoutes, "gpt-4o", string(routeJSON))
	redis.hset(configsync.KeyProviders, "openai", string(providerV1JSON))

	sub, loader, gwConfig, catalog, keyPool, _ := setupPropagationInstance(redis)
	loadAllIntoState(t, loader, gwConfig, catalog, keyPool)
	keyPool.SwapKeys(map[string][]model.PoolKey{
		"openai": {{ID: "k-openai", ProviderID: "openai", Plaintext: "openai-secret", Status: "enabled", Priority: 1}},
	})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(sub)
	adapters := upstream.NewAdapterRegistry()
	openai := chat.NewOpenAI()
	adapters.RegisterRequest("openai", openai)
	adapters.RegisterResponse("openai", openai)
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, keyPool, nil, nil, adapters, nil)
	gateway := httptest.NewServer(ingress.NewServer(&infra.Config{
		Server: infra.ServerConfig{Port: 8080, ReadTimeoutMs: 60000, WriteTimeoutMs: 300000},
		Limits: infra.LimitsConfig{MaxBodySize: 10485760, LocalQPS: 1000},
	}, dispatcher, nil).Handler())
	defer gateway.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		redis.closeAll()
		sub.Wait()
	}()
	sub.Start(ctx)
	time.Sleep(50 * time.Millisecond)

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("initial gateway request: %v", err)
	}
	initialBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(initialBody), "from primary") {
		t.Fatalf("initial request should route to primary, status=%d body=%s", resp.StatusCode, initialBody)
	}
	if primaryCalls != 1 || backupCalls != 0 {
		t.Fatalf("initial route calls mismatch: primary=%d backup=%d", primaryCalls, backupCalls)
	}

	providerV2JSON, _ := json.Marshal(configsync.ProviderInfo{
		ID: "openai", BaseURL: backup.URL, Status: "active", ProtocolBindings: propagationProtocolBindings(), Revision: 2,
	})
	redis.hset(configsync.KeyProviders, "openai", string(providerV2JSON))
	msg, _ := json.Marshal(runtime.UpdateMessage{Type: "provider_update", ProviderID: "openai", Revision: 2})
	redis.publish(configsync.ChannelConfigUpdate, string(msg))

	waitForPropagation(t, func() bool {
		routes := catalog.Resolve("gpt-4o")
		return len(routes) == 1 && routes[0].BaseURL == backup.URL
	})

	resp, err = http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post-update gateway request: %v", err)
	}
	updatedBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(updatedBody), "from backup") {
		t.Fatalf("post-update request should route to backup, status=%d body=%s", resp.StatusCode, updatedBody)
	}
	if primaryCalls != 1 || backupCalls != 1 {
		t.Fatalf("hot reload must affect next public HTTP request only once, primary=%d backup=%d", primaryCalls, backupCalls)
	}
}

func TestDistributed_FullReload_NewModelVisibleInModelsAndRoutingWithoutRestart(t *testing.T) {
	redis := newPropagationRedisMock()
	var initialCalls, addedCalls int

	initial := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		initialCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-initial",
			"object":  "chat.completion",
			"model":   "gpt-4o",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "initial model"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	defer initial.Close()
	added := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addedCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-added",
			"object":  "chat.completion",
			"model":   "glm-4.7",
			"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "added model"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	defer added.Close()

	seedProvider := func(providerID, baseURL string) {
		providerJSON, _ := json.Marshal(configsync.ProviderInfo{
			ID: providerID, BaseURL: baseURL, Status: "active", ProtocolBindings: propagationProtocolBindings(),
		})
		redis.hset(configsync.KeyProviders, providerID, string(providerJSON))
		metaJSON, _ := json.Marshal(configsync.KeyPoolMeta{ProviderID: providerID, Strategy: "priority"})
		// Plaintext has `json:"-"` — seed Ciphertext instead so the loader's
		// KMS-decrypt branch runs (PlaintextDecryptor wired in
		// setupPropagationInstance returns ciphertext as-is, no "enc:" prefix
		// needed per DecryptKeyValue's fallback rule).
		keyJSON, _ := json.Marshal(configsync.KeyPoolEntry{KeyID: "k-" + providerID, Ciphertext: "sk-" + providerID, Priority: 1, Weight: 1, Status: "enabled"})
		redis.hset(configsync.KeyKeyPoolMeta, providerID, string(metaJSON))
		redis.hset(configsync.KeyPoolKey(providerID), "k-"+providerID, string(keyJSON))
	}
	seedModel := func(modelID, providerID, upstream string) {
		modelJSON, _ := json.Marshal(configsync.ModelCatalogEntry{
			ModelID: modelID, DisplayName: modelID, OwnedBy: providerID, Capabilities: []string{"chat"}, ContextWindow: 8192, MaxOutput: 2048,
		})
		routeJSON, _ := json.Marshal(configsync.RouteConfig{
			ModelID: modelID,
			Providers: []configsync.RouteEntry{
				{ProviderID: providerID, UpstreamModel: upstream, Priority: 1, Weight: 1, Status: "active"},
			},
		})
		redis.hset(configsync.KeyModelCatalog, modelID, string(modelJSON))
		redis.hset(configsync.KeyRoutes, modelID, string(routeJSON))
	}

	seedProvider("openai", initial.URL)
	seedModel("gpt-4o", "openai", "gpt-4o")
	redis.data[configsync.KeyTopologyRevision] = "1"
	redis.data[configsync.KeyCredentialRevision] = "1"
	redis.data[configsync.KeyPlatformRevision] = "1"
	redis.data[configsync.KeySecurityRevision] = "1"

	sub, loader, gwConfig, catalog, keyPool, _ := setupPropagationInstance(redis)
	loadAllIntoState(t, loader, gwConfig, catalog, keyPool)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(sub)
	adapters := upstream.NewAdapterRegistry()
	openai := chat.NewOpenAI()
	adapters.RegisterRequest("openai", openai)
	adapters.RegisterResponse("openai", openai)
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, keyPool, nil, nil, adapters, nil)
	gateway := httptest.NewServer(ingress.NewServer(&infra.Config{
		Server: infra.ServerConfig{Port: 8080, ReadTimeoutMs: 60000, WriteTimeoutMs: 300000},
		Limits: infra.LimitsConfig{MaxBodySize: 10485760, LocalQPS: 1000},
	}, dispatcher, nil, ingress.ServerOptions{Catalog: catalog}).Handler())
	defer gateway.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		redis.closeAll()
		sub.Wait()
	}()
	sub.Start(ctx)
	time.Sleep(50 * time.Millisecond)

	if !modelsResponseContains(t, gateway.URL, "gpt-4o") {
		t.Fatal("/v1/models must expose the initially loaded model")
	}
	if modelsResponseContains(t, gateway.URL, "glm-4.7") {
		t.Fatal("/v1/models exposed glm-4.7 before Redis full_reload")
	}

	seedProvider("zhipu", added.URL)
	seedModel("glm-4.7", "zhipu", "glm-4.7")
	redis.data[configsync.KeyTopologyRevision] = "2"
	redis.data[configsync.KeyCredentialRevision] = "2"
	msg, _ := json.Marshal(runtime.UpdateMessage{
		Type: "full_reload",
		Revisions: map[string]int64{
			"topology":   2,
			"credential": 2,
			"platform":   1,
			"security":   1,
		},
	})
	redis.publish(configsync.ChannelConfigUpdate, string(msg))

	waitForPropagation(t, func() bool {
		return modelsResponseContains(t, gateway.URL, "glm-4.7")
	})

	body := `{"model":"glm-4.7","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post-full-reload request: %v", err)
	}
	gotBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(gotBody), "added model") {
		t.Fatalf("new model must route without process restart, status=%d body=%s", resp.StatusCode, gotBody)
	}
	if initialCalls != 0 || addedCalls != 1 {
		t.Fatalf("new model route calls mismatch: initial=%d added=%d", initialCalls, addedCalls)
	}
}

func modelsResponseContains(t *testing.T, gatewayURL, modelID string) bool {
	t.Helper()
	resp, err := http.Get(gatewayURL + "/v1/models")
	if err != nil {
		t.Fatalf("GET /v1/models: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("GET /v1/models status=%d body=%s", resp.StatusCode, body)
	}
	var decoded struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
		t.Fatalf("decode /v1/models: %v", err)
	}
	for _, entry := range decoded.Data {
		if entry.ID == modelID {
			return true
		}
	}
	return false
}

func (m *propagationRedisMock) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "", nil
}

func (m *propagationRedisMock) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *propagationRedisMock) SMembers(_ context.Context, _ string) ([]string, error) {
	return nil, nil
}
