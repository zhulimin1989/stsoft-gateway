package e2e

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/runtime"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// ----------------------------------------------------------------------------
// AuthHealth end-to-end — 2026-05-24 close the loop on PR-22BA.
//
// Existing unit/integration tests cover the pieces individually:
//   - Executor → AuthHealth hook (executor_auth_health_test.go: 401/403/200)
//   - Planner → AuthHealth.IsDegraded (planner_auth_health_test.go)
//   - AuthHealth internals (auth_health_test.go: A1-A14 + AUDIT-7)
//   - Multi-instance Redis sync (auth_health_multi_instance_test.go)
//
// What's NOT covered: the full HTTP path through a real Gateway handler
// with real Executor + real AuthHealth + real planner, exercising the
// degrade-then-skip-then-clear cycle. This file adds three e2e scenarios
// that drive that loop over the real ingress.NewServer Handler.
//
// Test plumbing: ONE upstream server distinguishes keys by Authorization
// header value (containing "bad" → 401, otherwise 200). This avoids the
// "made-up provider ID has no adapter bundle" problem — both keys live
// under the single registered "openai" provider.
// ----------------------------------------------------------------------------

// keyDifferentiatingUpstream returns 401 for Authorization headers that
// contain the substring "bad", otherwise returns a valid OpenAI chat
// completion 200 response. Counts requests by classification so tests can
// assert "bad-key received exactly N attempts".
type keyDifferentiatingUpstream struct {
	badCount  atomic.Int32
	goodCount atomic.Int32
}

func (u *keyDifferentiatingUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	io.Copy(io.Discard, r.Body)
	auth := r.Header.Get("Authorization")
	if strings.Contains(auth, "bad") {
		u.badCount.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"type":"invalid_api_key","message":"upstream revoked key"}}`))
		return
	}
	u.goodCount.Add(1)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
}

// buildAuthHealthGateway wires a real DefaultPlanner + Executor + the
// provided runtime.AuthHealth so we can exercise the cross-component
// flow end-to-end. Single provider "openai", two keys:
//   - bad-key (priority 1) → Authorization will contain "bad" → upstream 401
//   - good-key (priority 2) → Authorization "good" → upstream 200
func buildAuthHealthGateway(t *testing.T, ah *runtime.AuthHealth, upstreamURL string) http.Handler {
	t.Helper()
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{
		{ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: upstreamURL, Priority: 1},
	})

	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "bad-key", ProviderID: "openai", Plaintext: "bad-secret", Status: "enabled", Priority: 1},
		{ID: "good-key", ProviderID: "openai", Plaintext: "good-secret", Status: "enabled", Priority: 2},
	})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	e2eInstallProviderSnapshotFromCatalog(planner, catalog)
	planner.SetAuthHealthChecker(ah)
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	dispatcher := dispatch.NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)
	dispatcher.SetAuthHealth(ah)

	srv := ingress.NewServer(testGatewayConfig(), dispatcher, nil)
	return srv.Handler()
}

// Test scenario 1: degrade-then-skip end-to-end.
//
// Planner emits [bad-key, good-key]; Executor 401's on bad-key each time
// and falls back to good-key (200). After 3 consecutive bad-key 401s,
// AuthHealth marks bad-key degraded → 4th request planner emits only
// good-key → bad upstream receives ZERO additional calls.
func TestE2E_AuthHealth_DegradeThenSkip(t *testing.T) {
	up := &keyDifferentiatingUpstream{}
	upSrv := newIPv4TestServer(t, up)
	defer upSrv.Close()

	fakeRedis := newE2EAuthFakeRedis()
	// Q1 review (2026-05-24): wire a capture emitter so the e2e flow doesn't
	// just verify routing skip — it also pins that OpsEvent is actually
	// emitted to the observability layer with the correct shape. Without
	// this, a regression that drops the EmitOps call would silently break
	// the auth_health alerting / on-call dashboard pipeline.
	opsCap := &authHealthE2EOpsCapture{}
	ah := runtime.NewAuthHealth(fakeRedis, "node-e2e", opsCap, runtime.AuthHealthConfig{
		FailureThreshold: 3, FailureWindowSec: 60, CoolingSec: 900,
	})

	gw := newIPv4TestServer(t, buildAuthHealthGateway(t, ah, upSrv.URL))
	defer gw.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`

	// Requests 1-3: planner tries bad-key first (401), falls back to
	// good-key (200). Each 401 increments AuthHealth counter for bad-key.
	for i := 1; i <= 3; i++ {
		resp, err := http.Post(gw.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d: expected 200 (fallback to good-key), got %d", i, resp.StatusCode)
		}
	}

	if !ah.IsDegraded("bad-key") {
		t.Fatal("bad-key must be marked auth_degraded after 3 consecutive 401s")
	}
	badCallsAfterDegrade := up.badCount.Load()
	if badCallsAfterDegrade != 3 {
		t.Fatalf("bad-key must have received exactly 3 upstream calls before degrade, got %d", badCallsAfterDegrade)
	}

	// Q1 review: OpsEvent emit on degrade — verify the full event shape so
	// downstream alerting can key off Operation / ProviderID / Severity.
	events := opsCap.snapshot()
	if len(events) != 1 {
		t.Fatalf("expected exactly 1 OpsEvent on degrade (de-duped per key), got %d", len(events))
	}
	ev := events[0]
	if ev.Operation != model.OpsOperationUpstreamKeyAuthDegraded {
		t.Errorf("OpsEvent.Operation = %q, want %q", ev.Operation, model.OpsOperationUpstreamKeyAuthDegraded)
	}
	if ev.Severity != model.OpsSeverityWarn {
		t.Errorf("OpsEvent.Severity = %q, want %q", ev.Severity, model.OpsSeverityWarn)
	}
	if ev.Source != "runtime" {
		t.Errorf("OpsEvent.Source = %q, want runtime", ev.Source)
	}
	if ev.ProviderID == "" {
		t.Error("OpsEvent.ProviderID must be set for alert correlation")
	}
	if got, _ := ev.Attributes["pool_key_id"].(string); got != "bad-key" {
		t.Errorf("OpsEvent.Attributes[pool_key_id] = %v, want bad-key", ev.Attributes["pool_key_id"])
	}
	if got, _ := ev.Attributes["consecutive_count"].(int); got != 3 {
		t.Errorf("OpsEvent.Attributes[consecutive_count] = %v, want 3", ev.Attributes["consecutive_count"])
	}

	// Request 4: planner SKIPS bad-key. Only good-key gets tried.
	resp, err := http.Post(gw.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post-degrade request: %v", err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post-degrade: expected 200 (only good-key planned), got %d", resp.StatusCode)
	}
	if got := up.badCount.Load(); got != badCallsAfterDegrade {
		t.Fatalf("bad-key must receive ZERO additional calls after degrade, got %d → %d", badCallsAfterDegrade, got)
	}
}

// Test scenario 2: recovery via Clear (admin re-issue path).
func TestE2E_AuthHealth_ClearAllowsRetryAfterReissue(t *testing.T) {
	up := &keyDifferentiatingUpstream{}
	upSrv := newIPv4TestServer(t, up)
	defer upSrv.Close()

	fakeRedis := newE2EAuthFakeRedis()
	ah := runtime.NewAuthHealth(fakeRedis, "node-e2e", nil, runtime.AuthHealthConfig{
		FailureThreshold: 3, FailureWindowSec: 60, CoolingSec: 900,
	})

	gw := newIPv4TestServer(t, buildAuthHealthGateway(t, ah, upSrv.URL))
	defer gw.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`

	for i := 0; i < 3; i++ {
		resp, err := http.Post(gw.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("trip request: %v", err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	if !ah.IsDegraded("bad-key") {
		t.Fatal("setup: bad-key must be degraded after 3 failures")
	}
	preClearBadCalls := up.badCount.Load()

	// Admin re-issues bad-key → configsync.AuthHealth.Clear flow.
	ah.Clear(context.Background(), "bad-key")
	if ah.IsDegraded("bad-key") {
		t.Fatal("Clear must un-degrade the key immediately")
	}

	// Next request: planner emits [bad-key, good-key] again. bad-key is
	// STILL returning 401 (upstream wasn't reset), so bad gets one more
	// attempt and then fallback to good-key succeeds.
	resp, err := http.Post(gw.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post-clear request: %v", err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("post-clear: expected 200 (fallback to good), got %d", resp.StatusCode)
	}
	if got := up.badCount.Load(); got != preClearBadCalls+1 {
		t.Fatalf("bad-key must receive exactly 1 attempt after Clear, got %d new (pre=%d total=%d)", got-preClearBadCalls, preClearBadCalls, got)
	}
}

// Test scenario 3: cross-instance — instance A degrades, instance B
// observes it via shared Redis (after RefreshSnapshot).
func TestE2E_AuthHealth_CrossInstance_PeerSkipsAfterRefresh(t *testing.T) {
	up := &keyDifferentiatingUpstream{}
	upSrv := newIPv4TestServer(t, up)
	defer upSrv.Close()

	sharedRedis := newE2EAuthFakeRedis()
	ahA := runtime.NewAuthHealth(sharedRedis, "node-A", nil, runtime.AuthHealthConfig{
		FailureThreshold: 3, FailureWindowSec: 60, CoolingSec: 900,
	})
	ahB := runtime.NewAuthHealth(sharedRedis, "node-B", nil, runtime.AuthHealthConfig{
		FailureThreshold: 3, FailureWindowSec: 60, CoolingSec: 900,
	})

	gwA := newIPv4TestServer(t, buildAuthHealthGateway(t, ahA, upSrv.URL))
	defer gwA.Close()
	gwB := newIPv4TestServer(t, buildAuthHealthGateway(t, ahB, upSrv.URL))
	defer gwB.Close()

	body := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`

	// Trip degrade on instance A.
	for i := 0; i < 3; i++ {
		resp, err := http.Post(gwA.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("A trip request: %v", err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	if !ahA.IsDegraded("bad-key") {
		t.Fatal("setup: A must see bad-key as degraded")
	}
	if ahB.IsDegraded("bad-key") {
		t.Fatal("B sees A's mark without RefreshSnapshot — test setup error")
	}
	preBCallCount := up.badCount.Load()

	if err := ahB.RefreshSnapshot(context.Background()); err != nil {
		t.Fatalf("B.RefreshSnapshot: %v", err)
	}
	if !ahB.IsDegraded("bad-key") {
		t.Fatal("B must see bad-key degraded after RefreshSnapshot")
	}

	// B now skips bad-key — same upstream, but only good-key gets attempted.
	resp, err := http.Post(gwB.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("B request: %v", err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("B request: expected 200, got %d", resp.StatusCode)
	}
	if got := up.badCount.Load(); got != preBCallCount {
		t.Fatalf("B must SKIP bad-key after refresh; bad-key received %d new calls", got-preBCallCount)
	}
}

// ---- fake Redis ----

type e2eAuthFakeRedis struct {
	mu   sync.Mutex
	hash map[string]string
}

func newE2EAuthFakeRedis() *e2eAuthFakeRedis {
	return &e2eAuthFakeRedis{hash: map[string]string{}}
}

func (f *e2eAuthFakeRedis) HSet(_ context.Context, _, field, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.hash[field] = value
	return nil
}

func (f *e2eAuthFakeRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]string, len(f.hash))
	for k, v := range f.hash {
		out[k] = v
	}
	return out, nil
}

func (f *e2eAuthFakeRedis) HDel(_ context.Context, _, field string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.hash, field)
	return nil
}

func (f *e2eAuthFakeRedis) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
	return nil, nil
}
func (f *e2eAuthFakeRedis) Get(_ context.Context, _ string) (string, error) { return "", nil }
func (f *e2eAuthFakeRedis) Set(_ context.Context, _, _ string, _ int) error { return nil }
func (f *e2eAuthFakeRedis) Incr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (f *e2eAuthFakeRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) {
	return 0, nil
}
func (f *e2eAuthFakeRedis) Decr(_ context.Context, _ string) (int64, error)        { return 0, nil }
func (f *e2eAuthFakeRedis) Ping(_ context.Context) error                           { return nil }
func (f *e2eAuthFakeRedis) HGet(_ context.Context, _, _ string) (string, error)    { return "", nil }
func (f *e2eAuthFakeRedis) Del(_ context.Context, _ string) error                  { return nil }
func (f *e2eAuthFakeRedis) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
func (f *e2eAuthFakeRedis) PTTL(_ context.Context, _ string) (int64, error)        { return -2, nil }
func (f *e2eAuthFakeRedis) Expire(_ context.Context, _ string, _ int) error        { return nil }
func (f *e2eAuthFakeRedis) Publish(_ context.Context, _, _ string) error           { return nil }
func (f *e2eAuthFakeRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return make(chan string), nil
}
func (f *e2eAuthFakeRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "", nil
}
func (f *e2eAuthFakeRedis) Close() error                   { return nil }
func (_ *e2eAuthFakeRedis) deadline_workaround() time.Time { return time.Time{} }

// authHealthE2EOpsCapture is the minimal runtime.OpsEmitter implementation
// the auth_health e2e tests use to pin OpsEvent shape end-to-end (Q1).
type authHealthE2EOpsCapture struct {
	mu     sync.Mutex
	events []*model.OpsEvent
}

func (c *authHealthE2EOpsCapture) EmitOps(ev *model.OpsEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
}

func (c *authHealthE2EOpsCapture) snapshot() []*model.OpsEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*model.OpsEvent, len(c.events))
	copy(out, c.events)
	return out
}
