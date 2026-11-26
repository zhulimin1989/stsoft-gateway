package e2e

import (
	"context"
	"encoding/json"
	"io"
	"math/rand"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
	"github.com/tokenplatform/gateway/internal/upstream"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

type reliabilityEventCapture struct {
	mu       sync.Mutex
	requests []*model.RequestEvent
	usage    []*model.UsageEvent
	ops      []*model.OpsEvent
	raw      []*model.RawBodyEvent
}

func (c *reliabilityEventCapture) EmitUsage(ev *model.UsageEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.usage = append(c.usage, ev)
}

func (c *reliabilityEventCapture) EmitOps(ev *model.OpsEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ops = append(c.ops, ev)
}

func (c *reliabilityEventCapture) EmitRequest(ev *model.RequestEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, ev)
}

func (c *reliabilityEventCapture) EmitRawBody(ev *model.RawBodyEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.raw = append(c.raw, ev)
}

func (c *reliabilityEventCapture) requestEvents() []*model.RequestEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*model.RequestEvent, len(c.requests))
	copy(out, c.requests)
	return out
}

var _ observe.EventEmitter = (*reliabilityEventCapture)(nil)
var _ observe.RequestEventEmitter = (*reliabilityEventCapture)(nil)
var _ observe.RawBodyEventEmitter = (*reliabilityEventCapture)(nil)

func openAISuccessResponse(content string) map[string]any {
	return map[string]any{
		"id":      "chatcmpl-p0",
		"object":  "chat.completion",
		"model":   "gpt-4o",
		"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}},
		"usage":   map[string]int{"prompt_tokens": 2, "completion_tokens": 3, "total_tokens": 5},
	}
}

func postOpenAIChat(t *testing.T, gatewayURL string, stream bool) *http.Response {
	t.Helper()
	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	if stream {
		body = `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	}
	req, err := http.NewRequest(http.MethodPost, gatewayURL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("gateway request failed: %v", err)
	}
	return resp
}

func newP0TwoProviderGateway(primaryURL, backupURL string, emitter observe.EventEmitter, scoped *runtime.ScopedCB, modelSelector routing.ModelSelector, keySelector routing.KeySelector, keyPoolStrategy map[string]string, cc engine.ConcurrencyLimiter) http.Handler {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: primaryURL, Priority: 1, Weight: 1},
		{ProviderID: "backup", UpstreamName: "gpt-4o", BaseURL: backupURL, Priority: 2, Weight: 3},
	})
	if modelSelector == nil {
		modelSelector = &routing.PriorityModelSelector{}
	}
	if keySelector == nil {
		keySelector = &routing.PriorityKeySelector{}
	}
	pool := model.NewKeyPool()
	byProvider := map[string][]model.PoolKey{
		"openai": {
			{ID: "k-primary", ProviderID: "openai", Plaintext: "secret-primary", Status: "enabled", Priority: 1, Weight: 1},
		},
		"backup": {
			{ID: "k-backup", ProviderID: "backup", Plaintext: "secret-backup", Status: "enabled", Priority: 1, Weight: 1},
		},
	}
	pool.SwapAllWithStrategy(byProvider, keyPoolStrategy)

	planner := routing.NewDefaultPlanner(modelSelector, keySelector)
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	planner.RegisterStrategy(&routing.WeightModelSelector{})
	planner.RegisterKeyStrategy(&routing.WeightKeySelector{})
	if scoped != nil {
		planner.RegisterFilter(routing.NewScopedHealthFilter(scoped))
		planner.SetScopedHealthChecker(scoped)
	}

	adapters := testAdapterRegistry()
	adapters.RegisterRequest("backup", chat.NewOpenAI())
	adapters.RegisterResponse("backup", chat.NewOpenAI())
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, emitter, cc, adapters, nil)
	dispatcher.SetDisclosurePolicy(configsync.DisclosurePolicy{Mode: "debug"})
	if scoped != nil {
		dispatcher.SetScopedCB(scoped)
	}
	if cc != nil {
		dispatcher.SetProviderCCLimits(map[string]int{"openai": 2, "backup": 2})
	}

	opts := ingress.ServerOptions{}
	if emitter != nil {
		opts.Emitter = emitter
	}
	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil, opts)
	return srv.Handler()
}

func TestE2E_CircuitBreaker_PublicHTTP_OpenSkipFallbackRecover(t *testing.T) {
	var primaryCalls int32
	var backupCalls int32
	var primaryHealthy atomic.Bool

	primary := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&primaryCalls, 1)
		if !primaryHealthy.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"primary down"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAISuccessResponse("primary recovered"))
	}))
	defer primary.Close()

	backup := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&backupCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAISuccessResponse("backup ok"))
	}))
	defer backup.Close()

	scoped := runtime.NewScopedCB(runtime.ScopedCBConfig{
		KeyRoute: runtime.CBConfig{
			Window: 4, FailThreshold: 2, MinRequests: 2,
			RecoveryCount: 1, OpenDuration: 3 * time.Second, ProbeLimit: 1,
		},
		PromoteToProviderModel: 10,
		PromoteToProviderEndpt: 10,
	})
	events := &reliabilityEventCapture{}
	gateway := newIPv4TestServer(t, newP0TwoProviderGateway(primary.URL, backup.URL, events, scoped, nil, nil, nil, nil))
	defer gateway.Close()

	for i := 1; i <= 2; i++ {
		resp := postOpenAIChat(t, gateway.URL, false)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d: expected backup 200 while primary fails, got %d", i, resp.StatusCode)
		}
	}
	if got := atomic.LoadInt32(&primaryCalls); got != 2 {
		t.Fatalf("primary should have been attempted twice before opening CB, got %d", got)
	}
	if got := atomic.LoadInt32(&backupCalls); got != 2 {
		t.Fatalf("backup should have served both failed-primary requests, got %d", got)
	}

	resp := postOpenAIChat(t, gateway.URL, false)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("request 3: expected backup 200 after CB skip, got %d", resp.StatusCode)
	}
	if got := atomic.LoadInt32(&primaryCalls); got != 2 {
		t.Fatalf("open key-route must skip primary before transport, primary calls=%d", got)
	}
	if got := atomic.LoadInt32(&backupCalls); got != 3 {
		t.Fatalf("backup should have served request 3 directly, got %d calls", got)
	}

	primaryHealthy.Store(true)
	time.Sleep(3200 * time.Millisecond)
	resp = postOpenAIChat(t, gateway.URL, false)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("recovery request: expected 200 from half-open primary probe, got %d body=%s", resp.StatusCode, body)
	}
	if got := atomic.LoadInt32(&primaryCalls); got != 3 {
		t.Fatalf("half-open recovery should probe primary exactly once, primary calls=%d", got)
	}
	if got := atomic.LoadInt32(&backupCalls); got != 3 {
		t.Fatalf("healthy half-open primary should not fallback to backup, backup calls=%d", got)
	}

	requestEvents := events.requestEvents()
	if len(requestEvents) != 4 {
		t.Fatalf("expected 4 RequestEvents for 4 public HTTP requests, got %d", len(requestEvents))
	}
	if attempts := requestEvents[1].Decision.Attempts; len(attempts) < 2 || attempts[0].ProviderID != "openai" || attempts[0].Status != "failure" || attempts[1].ProviderID != "backup" || attempts[1].Status != "success" {
		t.Fatalf("request 2 must record failed primary + successful fallback attempts, got %+v", attempts)
	}
	if attempts := requestEvents[2].Decision.Attempts; len(attempts) != 1 || attempts[0].ProviderID != "backup" {
		t.Fatalf("request 3 must record only backup attempt after planner skips open primary, got %+v", attempts)
	}
	if attempts := requestEvents[3].Decision.Attempts; len(attempts) != 1 || attempts[0].ProviderID != "openai" || attempts[0].Status != "success" {
		t.Fatalf("recovery request must record successful primary attempt, got %+v", attempts)
	}
}

func TestE2E_StreamMidFailure_DoesNotFallbackAfterBytesWritten(t *testing.T) {
	var primaryCalls int32
	var backupCalls int32

	primary := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&primaryCalls, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		_, _ = io.WriteString(w, openAIChatCompletionChunkData("chatcmpl-midfail", "gpt-4o", []any{
			map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": "partial"}},
		}, nil))
		flusher.Flush()
		// Close without [DONE]. The gateway has already written bytes to the
		// client and must not retry/fallback to another provider.
	}))
	defer primary.Close()

	backup := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&backupCalls, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer backup.Close()

	events := &reliabilityEventCapture{}
	gateway := newIPv4TestServer(t, newP0TwoProviderGateway(primary.URL, backup.URL, events, nil, nil, nil, nil, nil))
	defer gateway.Close()

	resp := postOpenAIChat(t, gateway.URL, true)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected stream response status 200, got %d body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "partial") {
		t.Fatalf("expected first streamed chunk to reach client, got %q", string(body))
	}
	if strings.Contains(string(body), "[DONE]") {
		t.Fatalf("test setup expected truncated stream without [DONE], got %q", string(body))
	}
	if got := atomic.LoadInt32(&primaryCalls); got != 1 {
		t.Fatalf("expected exactly one primary stream attempt, got %d", got)
	}
	if got := atomic.LoadInt32(&backupCalls); got != 0 {
		t.Fatalf("stream mid-failure must not fallback after bytes were written, backup calls=%d", got)
	}
	requestEvents := events.requestEvents()
	if len(requestEvents) != 1 {
		t.Fatalf("expected exactly 1 RequestEvent, got %d", len(requestEvents))
	}
	if attempts := requestEvents[0].Decision.Attempts; len(attempts) != 1 || !attempts[0].Streamed || attempts[0].ProviderID != "openai" {
		t.Fatalf("stream truncation must be represented as one streamed primary attempt, got %+v", attempts)
	}
}

type p0LeaseLimiter struct {
	mu       sync.Mutex
	counts   map[string]int64
	acquires []string
	releases []string
}

func newP0LeaseLimiter() *p0LeaseLimiter {
	return &p0LeaseLimiter{counts: make(map[string]int64)}
}

func (l *p0LeaseLimiter) Acquire(ctx context.Context, key string, limit int) (int64, error) {
	return l.AcquireWithLease(ctx, key, "", limit)
}

func (l *p0LeaseLimiter) Release(ctx context.Context, key string) error {
	return l.ReleaseWithLease(ctx, key, "")
}

func (l *p0LeaseLimiter) AcquireWithLease(_ context.Context, key string, _ string, limit int) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	next := l.counts[key] + 1
	if limit > 0 && next > int64(limit) {
		return l.counts[key], engine.ErrConcurrencyExceeded
	}
	l.counts[key] = next
	l.acquires = append(l.acquires, key)
	return next, nil
}

func (l *p0LeaseLimiter) ReleaseWithLease(_ context.Context, key string, _ string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.counts[key] > 0 {
		l.counts[key]--
	}
	l.releases = append(l.releases, key)
	return nil
}

func (l *p0LeaseLimiter) RenewWithLease(context.Context, string, string) error { return nil }
func (l *p0LeaseLimiter) LeaseTTL() int                                        { return 120 }

func (l *p0LeaseLimiter) snapshotCounts() map[string]int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]int64, len(l.counts))
	for k, v := range l.counts {
		out[k] = v
	}
	return out
}

var _ engine.ConcurrencyLimiter = (*p0LeaseLimiter)(nil)
var _ engine.LeaseConcurrency = (*p0LeaseLimiter)(nil)

func TestE2E_RetrySameProviderMultiKey_AttemptsAndLeasesReleased(t *testing.T) {
	var calls int32
	var authSeen []string
	var authMu sync.Mutex

	up := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authMu.Lock()
		authSeen = append(authSeen, r.Header.Get("Authorization"))
		authMu.Unlock()
		call := atomic.AddInt32(&calls, 1)
		if call == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"first key failed"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAISuccessResponse("second key ok"))
	}))
	defer up.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: up.URL, Priority: 1}})
	pool := model.NewKeyPool()
	pool.SwapAllWithStrategy(map[string][]model.PoolKey{
		"openai": {
			{ID: "k1", ProviderID: "openai", Plaintext: "secret-1", Status: "enabled", Priority: 1},
			{ID: "k2", ProviderID: "openai", Plaintext: "secret-2", Status: "enabled", Priority: 2},
		},
	}, nil)

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	events := &reliabilityEventCapture{}
	leases := newP0LeaseLimiter()
	adapters := testAdapterRegistry()
	adapters.RegisterRequest("backup", chat.NewOpenAI())
	adapters.RegisterResponse("backup", chat.NewOpenAI())
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, events, leases, adapters, nil)
	dispatcher.SetProviderCCLimits(map[string]int{"openai": 2})
	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil, ingress.ServerOptions{Emitter: events})
	gateway := newIPv4TestServer(t, srv.Handler())
	defer gateway.Close()

	resp := postOpenAIChat(t, gateway.URL, false)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected second key retry to succeed, got %d", resp.StatusCode)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("expected two upstream attempts, got %d", got)
	}
	authMu.Lock()
	defer authMu.Unlock()
	if len(authSeen) != 2 || authSeen[0] != "Bearer secret-1" || authSeen[1] != "Bearer secret-2" {
		t.Fatalf("expected retry to switch from k1 to k2, got auth headers %+v", authSeen)
	}
	for key, count := range leases.snapshotCounts() {
		if count != 0 {
			t.Fatalf("concurrency lease leaked for %s: count=%d", key, count)
		}
	}
	requestEvents := events.requestEvents()
	if len(requestEvents) != 1 {
		t.Fatalf("expected exactly 1 RequestEvent, got %d", len(requestEvents))
	}
	attempts := requestEvents[0].Decision.Attempts
	if len(attempts) != 2 {
		t.Fatalf("expected 2 attempts in RequestEvent, got %+v", attempts)
	}
	if attempts[0].UpstreamKeyID != "k1" || attempts[0].Status != "failure" || attempts[1].UpstreamKeyID != "k2" || attempts[1].Status != "success" {
		t.Fatalf("unexpected attempt sequence: %+v", attempts)
	}
}

func TestE2E_LoadBalancing_WeightedProviderDistribution(t *testing.T) {
	rand.Seed(1)
	var primaryCalls int32
	var backupCalls int32

	primary := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&primaryCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAISuccessResponse("primary weighted"))
	}))
	defer primary.Close()

	backup := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&backupCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAISuccessResponse("backup weighted"))
	}))
	defer backup.Close()

	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: primary.URL, Priority: 1, Weight: 1},
		{ProviderID: "backup", UpstreamName: "gpt-4o", BaseURL: backup.URL, Priority: 2, Weight: 5},
	})
	catalog.DefaultStrategies["gpt-4o"] = "weight"
	pool := model.NewKeyPool()
	pool.SwapAllWithStrategy(map[string][]model.PoolKey{
		"openai": {{ID: "k-primary", ProviderID: "openai", Plaintext: "secret-primary", Status: "enabled", Priority: 1}},
		"backup": {{ID: "k-backup", ProviderID: "backup", Plaintext: "secret-backup", Status: "enabled", Priority: 1}},
	}, nil)

	planner := routing.NewDefaultPlanner(&routing.WeightModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	planner.RegisterStrategy(&routing.WeightModelSelector{})
	adapters := testAdapterRegistry()
	adapters.RegisterRequest("backup", chat.NewOpenAI())
	adapters.RegisterResponse("backup", chat.NewOpenAI())
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, nil, adapters, nil)
	gateway := newIPv4TestServer(t, ingress.NewServer(testGatewayConfig(), dispatcher, nil).Handler())
	defer gateway.Close()

	const total = 180
	for i := 0; i < total; i++ {
		resp := postOpenAIChat(t, gateway.URL, false)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d: expected 200, got %d", i, resp.StatusCode)
		}
	}
	p := atomic.LoadInt32(&primaryCalls)
	b := atomic.LoadInt32(&backupCalls)
	if p == 0 || b == 0 {
		t.Fatalf("weighted distribution must hit both providers, primary=%d backup=%d", p, b)
	}
	if b <= p*2 {
		t.Fatalf("backup weight 5 should dominate primary weight 1, primary=%d backup=%d", p, b)
	}
	if int(p+b) != total {
		t.Fatalf("all requests should map to exactly one upstream, primary=%d backup=%d total=%d", p, b, total)
	}
}

func TestE2E_LoadBalancing_PriorityDeterministicThenFallback(t *testing.T) {
	var primaryCalls int32
	var backupCalls int32
	var primaryFail atomic.Bool

	primary := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&primaryCalls, 1)
		if primaryFail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"primary failed"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAISuccessResponse("primary priority"))
	}))
	defer primary.Close()
	backup := newIPv4TestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&backupCalls, 1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(openAISuccessResponse("backup priority"))
	}))
	defer backup.Close()

	events := &reliabilityEventCapture{}
	gateway := newIPv4TestServer(t, newP0TwoProviderGateway(primary.URL, backup.URL, events, nil, nil, nil, nil, nil))
	defer gateway.Close()

	resp := postOpenAIChat(t, gateway.URL, false)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthy primary request got %d", resp.StatusCode)
	}
	if atomic.LoadInt32(&primaryCalls) != 1 || atomic.LoadInt32(&backupCalls) != 0 {
		t.Fatalf("priority routing should use only primary when healthy, primary=%d backup=%d", primaryCalls, backupCalls)
	}

	primaryFail.Store(true)
	resp = postOpenAIChat(t, gateway.URL, false)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fallback request got %d", resp.StatusCode)
	}
	if atomic.LoadInt32(&primaryCalls) != 2 || atomic.LoadInt32(&backupCalls) != 1 {
		t.Fatalf("priority fallback should try primary then backup, primary=%d backup=%d", primaryCalls, backupCalls)
	}
	requestEvents := events.requestEvents()
	if len(requestEvents) != 2 {
		t.Fatalf("expected 2 RequestEvents, got %d", len(requestEvents))
	}
	attempts := requestEvents[1].Decision.Attempts
	if len(attempts) != 2 || attempts[0].ProviderID != "openai" || attempts[1].ProviderID != "backup" || attempts[1].Status != "success" {
		t.Fatalf("fallback RequestEvent must record primary failure then backup success, got %+v", attempts)
	}
}
