package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func newCrossProviderGateway(primaryURL string, backupURL string) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: primaryURL, Priority: 1},
		{ProviderID: "backup", UpstreamName: "gpt-4o", BaseURL: backupURL, Priority: 2},
	})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("backup", []model.PoolKey{{ID: "k2", ProviderID: "backup", Plaintext: "secret-2", Status: "enabled", Priority: 1}})

	adapters := upstream.NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	adapters.RegisterRequest("backup", chat.NewOpenAI())
	adapters.RegisterResponse("backup", chat.NewOpenAI())

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, nil, adapters, nil)
	dispatcher.SetDisclosurePolicy(configsync.DisclosurePolicy{Mode: "debug"})

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

func newFallbackPermissionGateway(primaryURL string, fallbackURL string, chain *auth.Chain) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: primaryURL, Priority: 1,
	}})
	catalog.InjectSingleModel("gpt-4-turbo", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4-turbo", BaseURL: fallbackURL, Priority: 1,
	}})
	catalog.FallbackModels["gpt-4o"] = "gpt-4-turbo"
	allowFallback := true
	catalog.SetRoutePolicyDefaults(map[string]model.RoutePolicy{
		"gpt-4o": {AllowFallback: &allowFallback},
	}, model.RoutePolicy{})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	planner.SetMaxFallbackDepth(1)
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, nil, adapters, nil)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, chain)
	return srv.Handler()
}

func newModelFallbackGateway(primaryURL string, fallbackURL string, defaultAllowFallback *bool) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: primaryURL, Priority: 1,
	}})
	catalog.InjectSingleModel("gpt-4o-mini", []model.ModelRoute{{
		ProviderID: "backup", UpstreamName: "gpt-4o-mini", BaseURL: fallbackURL, Priority: 1,
	}})
	catalog.FallbackModels["gpt-4o"] = "gpt-4o-mini"
	if defaultAllowFallback != nil {
		catalog.SetRoutePolicyDefaults(map[string]model.RoutePolicy{
			"gpt-4o": {AllowFallback: defaultAllowFallback},
		}, model.RoutePolicy{})
	}

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("backup", []model.PoolKey{{ID: "k2", ProviderID: "backup", Plaintext: "secret-2", Status: "enabled", Priority: 1}})

	adapters := upstream.NewAdapterRegistry()
	adapters.RegisterRequest("openai", chat.NewOpenAI())
	adapters.RegisterResponse("openai", chat.NewOpenAI())
	adapters.RegisterRequest("backup", chat.NewOpenAI())
	adapters.RegisterResponse("backup", chat.NewOpenAI())

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	planner.SetMaxFallbackDepth(1)
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, nil, adapters, nil)
	dispatcher.SetDisclosurePolicy(configsync.DisclosurePolicy{Mode: "debug"})

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

type degradeTargetChecker struct {
	target string
}

func (c degradeTargetChecker) Check(_ *http.Request, rc *model.RequestContext) error {
	rc.Hints.DegradeTarget = c.target
	return nil
}

func (c degradeTargetChecker) Name() string { return "degrade_target_injector" }

func newDegradeTargetGateway(primaryURL string, degradeURL string, chain *auth.Chain) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: primaryURL, Priority: 1,
	}})
	catalog.InjectSingleModel("gpt-4o-mini", []model.ModelRoute{{
		ProviderID: "backup", UpstreamName: "gpt-4o-mini", BaseURL: degradeURL, Priority: 1,
	}})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1}})
	pool.SetProviderKeys("backup", []model.PoolKey{{ID: "k2", ProviderID: "backup", Plaintext: "secret-2", Status: "enabled", Priority: 1}})

	adapters := upstream.NewDefaultAdapterRegistry(nil)
	adapters.RegisterRequest("backup", chat.NewOpenAI())
	adapters.RegisterResponse("backup", chat.NewOpenAI())

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, nil, adapters, nil)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, chain)
	return srv.Handler()
}

// Fallback E2E coverage for keys, providers, and models.
func TestE2E_Fallback_SecondKeySucceeds(t *testing.T) {
	var calls int32

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callNum := atomic.AddInt32(&calls, 1)
		if callNum == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte(`{"error":{"message":"boom"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "fallback ok"}},
			},
			"usage": map[string]int{"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8},
		})
	}))
	defer up.Close()

	gateway := newIPv4TestServer(t, newOpenAIGateway(up.URL, []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
		{ID: "k2", ProviderID: "openai", Plaintext: "secret-2", Status: "enabled", Priority: 2},
	}))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after fallback, got %d", resp.StatusCode)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("expected two upstream attempts, got %d", got)
	}

	var payload map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	choices, _ := payload["choices"].([]any)
	if len(choices) == 0 {
		t.Fatalf("expected choices in fallback response, got %+v", payload)
	}
}

func TestE2E_Fallback_CrossProviderSucceeds(t *testing.T) {
	var primaryCalls int32
	var backupCalls int32

	primary := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&primaryCalls, 1)
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":{"message":"primary down"}}`))
	}))
	defer primary.Close()

	backup := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&backupCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "backup ok"}},
			},
			"usage": map[string]int{"prompt_tokens": 4, "completion_tokens": 2, "total_tokens": 6},
		})
	}))
	defer backup.Close()

	gateway := newIPv4TestServer(t, newCrossProviderGateway(primary.URL, backup.URL))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after cross-provider fallback, got %d", resp.StatusCode)
	}
	if atomic.LoadInt32(&primaryCalls) != 1 {
		t.Fatalf("expected one primary attempt, got %d", primaryCalls)
	}
	if atomic.LoadInt32(&backupCalls) != 1 {
		t.Fatalf("expected one backup attempt, got %d", backupCalls)
	}
	if resp.Header.Get("X-Provider") != "backup" {
		t.Fatalf("expected X-Provider=backup, got %q", resp.Header.Get("X-Provider"))
	}
}

func TestE2E_Fallback_ModelFallbackDefaultDeny(t *testing.T) {
	var primaryCalls int32
	var fallbackCalls int32

	primary := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&primaryCalls, 1)
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":{"message":"primary down"}}`))
	}))
	defer primary.Close()

	fallback := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&fallbackCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "model fallback ok"}},
			},
			"usage": map[string]int{"prompt_tokens": 4, "completion_tokens": 2, "total_tokens": 6},
		})
	}))
	defer fallback.Close()

	gateway := newIPv4TestServer(t, newModelFallbackGateway(primary.URL, fallback.URL, nil))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		t.Fatalf("expected default-deny model fallback to stay on primary and fail, got %d", resp.StatusCode)
	}
	if atomic.LoadInt32(&primaryCalls) != 1 || atomic.LoadInt32(&fallbackCalls) != 0 {
		t.Fatalf("expected only primary attempt under default deny, got primary=%d fallback=%d", primaryCalls, fallbackCalls)
	}
}

func TestE2E_Fallback_ModelFallbackAllowedByRequestHeader(t *testing.T) {
	var primaryCalls int32
	var fallbackCalls int32

	primary := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&primaryCalls, 1)
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":{"message":"primary down"}}`))
	}))
	defer primary.Close()

	fallback := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&fallbackCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "model fallback ok"}},
			},
			"usage": map[string]int{"prompt_tokens": 4, "completion_tokens": 2, "total_tokens": 6},
		})
	}))
	defer fallback.Close()

	gateway := newIPv4TestServer(t, newModelFallbackGateway(primary.URL, fallback.URL, nil))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Route-Allow-Fallback", "true")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after explicit model fallback opt-in, got %d", resp.StatusCode)
	}
	if atomic.LoadInt32(&primaryCalls) != 1 || atomic.LoadInt32(&fallbackCalls) != 1 {
		t.Fatalf("expected one primary and one fallback model call, got primary=%d fallback=%d", primaryCalls, fallbackCalls)
	}
	if resp.Header.Get("X-Provider") != "backup" || resp.Header.Get("X-Model-ID") != "gpt-4o-mini" {
		t.Fatalf("expected fallback provider/model headers, got provider=%q model=%q", resp.Header.Get("X-Provider"), resp.Header.Get("X-Model-ID"))
	}
}

func TestE2E_Fallback_RequestHeaderFalseOverridesModelDefault(t *testing.T) {
	var primaryCalls int32
	var fallbackCalls int32

	primary := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&primaryCalls, 1)
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":{"message":"primary down"}}`))
	}))
	defer primary.Close()

	fallback := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&fallbackCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "should not happen"}},
			},
			"usage": map[string]int{"prompt_tokens": 4, "completion_tokens": 2, "total_tokens": 6},
		})
	}))
	defer fallback.Close()

	allowFallback := true
	gateway := newIPv4TestServer(t, newModelFallbackGateway(primary.URL, fallback.URL, &allowFallback))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Route-Allow-Fallback", "false")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		t.Fatalf("expected request header false to disable model fallback, got %d", resp.StatusCode)
	}
	if atomic.LoadInt32(&primaryCalls) != 1 || atomic.LoadInt32(&fallbackCalls) != 0 {
		t.Fatalf("expected only primary attempt after explicit disable, got primary=%d fallback=%d", primaryCalls, fallbackCalls)
	}
}

func TestE2E_Fallback_ModelFallbackRejectedByPermission(t *testing.T) {
	var calls int32

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":{"message":"boom"}}`))
	}))
	defer up.Close()

	meta := &model.KeyMeta{
		KeyID:                 "key-fallback",
		ScopeAttrs:            map[string]string{"tenant_id": "tenant-1"},
		Status:                model.KeyStatusActive,
		EnforceModelWhitelist: true, // 2026-05-16 (B 方案): list 仅 enforce=true 时生效
		AllowedModels:         []string{"gpt-4o"},
	}
	hash := e2eKeyHash("fallback-key")
	store := &e2eKeyStore{data: map[string]*model.KeyMeta{hash: meta}}
	chain := auth.NewChain()
	chain.Register(auth.NewKeyValidator(e2eTestHMACSecret, store))
	chain.Register(auth.NewStatusChecker())
	chain.Register(auth.NewModelPermissionChecker())

	gateway := newIPv4TestServer(t, newFallbackPermissionGateway(up.URL, up.URL, chain))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer fallback-key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		t.Fatalf("expected fallback model to be blocked by permissions, got %d", resp.StatusCode)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("expected only primary model attempt, got %d calls", calls)
	}
}

func TestE2E_DegradeTarget_DefaultDenyIgnored(t *testing.T) {
	var primaryCalls int32
	var degradeCalls int32

	primary := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&primaryCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "primary ok"}},
			},
			"usage": map[string]int{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
		})
	}))
	defer primary.Close()

	degrade := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&degradeCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "degraded"}},
			},
			"usage": map[string]int{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
		})
	}))
	defer degrade.Close()

	chain := auth.NewChain()
	chain.Register(degradeTargetChecker{target: "gpt-4o-mini"})

	gateway := newIPv4TestServer(t, newDegradeTargetGateway(primary.URL, degrade.URL, chain))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	resp, err := http.Post(gateway.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected primary request to succeed when degrade target is ignored, got %d", resp.StatusCode)
	}
	if atomic.LoadInt32(&primaryCalls) != 1 || atomic.LoadInt32(&degradeCalls) != 0 {
		t.Fatalf("expected only primary route under default deny, got primary=%d degrade=%d", primaryCalls, degradeCalls)
	}
	if got := resp.Header.Get("X-Model-ID"); got != "gpt-4o" {
		t.Fatalf("expected X-Model-ID=gpt-4o when degrade ignored, got %q", got)
	}
}

func TestE2E_DegradeTarget_AllowedByRequestHeader(t *testing.T) {
	var primaryCalls int32
	var degradeCalls int32

	primary := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&primaryCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "primary should not be used"}},
			},
			"usage": map[string]int{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
		})
	}))
	defer primary.Close()

	degrade := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&degradeCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{
				map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "degraded"}},
			},
			"usage": map[string]int{"prompt_tokens": 3, "completion_tokens": 2, "total_tokens": 5},
		})
	}))
	defer degrade.Close()

	chain := auth.NewChain()
	chain.Register(degradeTargetChecker{target: "gpt-4o-mini"})

	gateway := newIPv4TestServer(t, newDegradeTargetGateway(primary.URL, degrade.URL, chain))
	defer gateway.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req, _ := http.NewRequest(http.MethodPost, gateway.URL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Route-Allow-Fallback", "true")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected explicit opt-in degrade to succeed, got %d", resp.StatusCode)
	}
	if atomic.LoadInt32(&primaryCalls) != 0 || atomic.LoadInt32(&degradeCalls) != 1 {
		t.Fatalf("expected only degrade target route after opt-in, got primary=%d degrade=%d", primaryCalls, degradeCalls)
	}
	if got := resp.Header.Get("X-Model-ID"); got != "gpt-4o-mini" {
		t.Fatalf("expected X-Model-ID=gpt-4o-mini after degrade, got %q", got)
	}
}
