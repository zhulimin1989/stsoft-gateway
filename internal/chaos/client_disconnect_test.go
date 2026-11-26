package chaos

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream"
)

type trackingCCLimiter struct {
	mu       sync.Mutex
	acquired []string
	released []string
}

func (m *trackingCCLimiter) Acquire(_ context.Context, key string, _ int) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.acquired = append(m.acquired, key)
	return 1, nil
}

func (m *trackingCCLimiter) Release(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.released = append(m.released, key)
	return nil
}

func (m *trackingCCLimiter) sawRelease(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, released := range m.released {
		if released == key {
			return true
		}
	}
	return false
}

type cancelAwareTransport struct{}

func (t *cancelAwareTransport) Do(ctx context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	<-ctx.Done()
	return &model.UpstreamResult{StatusCode: 503, Error: ctx.Err()}
}

func (t *cancelAwareTransport) Stream(ctx context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	<-ctx.Done()
	return &model.UpstreamResult{StatusCode: 503, Error: ctx.Err()}
}

type failAfterNWriter struct {
	inner     http.ResponseWriter
	failAfter int
	count     int
}

func (w *failAfterNWriter) Header() http.Header  { return w.inner.Header() }
func (w *failAfterNWriter) WriteHeader(code int) { w.inner.WriteHeader(code) }
func (w *failAfterNWriter) Flush() {
	if f, ok := w.inner.(http.Flusher); ok {
		f.Flush()
	}
}
func (w *failAfterNWriter) Write(p []byte) (int, error) {
	w.count++
	if w.count > w.failAfter {
		return 0, fmt.Errorf("client disconnected")
	}
	return w.inner.Write(p)
}

func newDisconnectDispatcher(upstreamURL string, ccLimiter *trackingCCLimiter) *dispatch.Dispatcher {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: upstreamURL, Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "s1", Status: "enabled", Priority: 1},
	})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	installChaosProviderSnapshot(planner)
	gates := providerctl.NewGateChain()
	adapters := chaosAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	return dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, ccLimiter, adapters, nil)
}

// Chaos coverage for client disconnect and cancellation paths.
func TestChaos_ClientDisconnect_ReleasesUserCC(t *testing.T) {
	limiter := &trackingCCLimiter{}
	d := dispatch.NewDispatcher(nil, providerctl.NewGateChain(), nil, model.NewModelCatalog(), model.NewKeyPool(), nil, limiter, nil, nil)

	rc := model.NewRequestContext(60000)
	rc.KeyID = "tenant-key"
	rc.ConcurrencyLeases = []model.ConcurrencyLease{testutil.ConcurrencyLease("gw2:cc:key:tenant-key:cc:count", rc.RequestID)}

	d.ReleaseConcurrency(context.Background(), rc)

	if !limiter.sawRelease("gw2:cc:key:tenant-key:cc:count") {
		t.Fatal("expected user concurrency key to be released")
	}
	if len(rc.ConcurrencyLeases) != 0 {
		t.Fatal("expected user concurrency lease to be cleared after release")
	}
}

func TestChaos_ClientDisconnect_ReleasesProviderCC(t *testing.T) {
	limiter := &trackingCCLimiter{}
	executor := dispatch.NewExecutor(
		providerctl.NewGateChain(),
		&cancelAwareTransport{},
		nil,
		nil,
		limiter,
		map[string]int{"openai": 1},
	)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	rc := chaosRC()
	plan := model.AttemptPlan{
		ProviderID:    "openai",
		KeyID:         "k1",
		UpstreamModel: "gpt-4o",
		BaseURL:       "http://example.invalid",
		APIKey:        "secret",
	}

	executor.TryPlans(ctx, []model.AttemptPlan{plan}, rc, httptest.NewRecorder())

	if !limiter.sawRelease("gw2:cc:provider:openai:cc:count") {
		t.Fatal("expected provider concurrency key to be released after cancellation")
	}
}

func TestChaos_ClientDisconnect_ReleasesUnifiedConcurrencyLeases(t *testing.T) {
	limiter := &trackingCCLimiter{}
	d := dispatch.NewDispatcher(nil, providerctl.NewGateChain(), nil, model.NewModelCatalog(), model.NewKeyPool(), nil, limiter, nil, nil)

	rc := model.NewRequestContext(60000)
	rc.ConcurrencyLeases = []model.ConcurrencyLease{
		{CountKey: "gw2:cc:key:k1:cc:count", HolderID: rc.RequestID},
		{CountKey: "gw2:cc:workspace:w1:cc:count", HolderID: rc.RequestID},
	}

	d.ReleaseConcurrency(context.Background(), rc)

	if !limiter.sawRelease("gw2:cc:key:k1:cc:count") {
		t.Fatal("expected unified key concurrency lease to be released")
	}
	if !limiter.sawRelease("gw2:cc:workspace:w1:cc:count") {
		t.Fatal("expected unified workspace concurrency lease to be released")
	}
	if len(rc.ConcurrencyLeases) != 0 {
		t.Fatal("expected unified concurrency leases to be cleared after release")
	}
}

func TestChaos_ClientDisconnect_PartialUsageSettled(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		for i := 0; i < 4; i++ {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
			flusher.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer up.Close()

	d := newDisconnectDispatcher(up.URL, nil)
	w := &failAfterNWriter{inner: httptest.NewRecorder(), failAfter: 2}
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rc := chaosRC()
	rc.Stream = true
	rc.BodySize = 40
	rc.Std.Stream = true

	d.Dispatch(w, r, rc)

	if rc.TotalTokens == 0 {
		t.Fatal("expected partial usage to be estimated and recorded after disconnect")
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("expected estimated token source after disconnect, got %q", rc.TokenSource)
	}
	// Settlement is now driven by the unified finalizer (covered in
	// dispatch/finalizer_test.go); this chaos test only asserts the
	// disconnect path produces estimated partial usage on rc.
}
