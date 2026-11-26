package ingress

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// AUDIT-5 (2026-05-24): MaxConnectionsMiddleware had zero direct tests
// despite being the gateway's fd-exhaustion last-line defense. Coverage
// gap audit (docs/2026-05-24-test-coverage-gap-audit.md §3.5) flagged
// this as a missing critical test.

// fakeMetricsRecorder is a minimal MetricsRecorder spy implementing only
// the methods MaxConnectionsMiddleware actually exercises (IncInflight /
// DecInflight). All other interface methods are no-ops to satisfy the
// observe.MetricsRecorder contract.
type fakeMetricsRecorder struct {
	inflightInc atomic.Int64
	inflightDec atomic.Int64
}

func (f *fakeMetricsRecorder) RecordRequest(_, _ string, _ float64)        {}
func (f *fakeMetricsRecorder) IncInflight()                                { f.inflightInc.Add(1) }
func (f *fakeMetricsRecorder) DecInflight()                                { f.inflightDec.Add(1) }
func (f *fakeMetricsRecorder) IncSSEActive()                               {}
func (f *fakeMetricsRecorder) DecSSEActive()                               {}
func (f *fakeMetricsRecorder) RecordProviderRequest(_, _ string, _ float64) {}
func (f *fakeMetricsRecorder) RecordTokenUsage(_ string, _, _ int)         {}
func (f *fakeMetricsRecorder) SetCircuitBreakerState(_ string, _ int)      {}
func (f *fakeMetricsRecorder) RecordSSEDisconnect(_, _ string)             {}

// resetActiveRequests is a per-test helper because ConnectionMetrics is a
// package-level singleton. The middleware's contract assumes Add(1) /
// Add(-1) symmetry; tests must reset to zero between runs to avoid
// counter pollution from sibling tests.
func resetActiveRequests() { ConnectionMetrics.ActiveRequests.Store(0) }

func TestMaxConnectionsMiddleware_BelowLimit_PassesThrough(t *testing.T) {
	resetActiveRequests()
	defer resetActiveRequests()

	called := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(200)
	})
	metrics := &fakeMetricsRecorder{}
	h := MaxConnectionsMiddleware(10, metrics)(inner)

	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if !called {
		t.Fatalf("inner handler must be called when below limit")
	}
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if metrics.inflightInc.Load() != 1 || metrics.inflightDec.Load() != 1 {
		t.Errorf("inflight inc/dec asymmetry: inc=%d dec=%d", metrics.inflightInc.Load(), metrics.inflightDec.Load())
	}
}

// 路径 1: current > maxConns → 503 local_rate_limited
func TestMaxConnectionsMiddleware_OverLimit_Returns503(t *testing.T) {
	resetActiveRequests()
	defer resetActiveRequests()

	// Pre-fill the counter so the middleware sees current > maxConns even
	// before the next request hits.
	ConnectionMetrics.ActiveRequests.Store(10)

	innerCalled := false
	inner := http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { innerCalled = true })
	metrics := &fakeMetricsRecorder{}
	h := MaxConnectionsMiddleware(10, metrics)(inner)

	req := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if innerCalled {
		t.Fatalf("inner handler must NOT be called when over limit")
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d body=%s", w.Code, w.Body.String())
	}
	// Inc/dec are still symmetric (the defer runs even on rejection path).
	if metrics.inflightInc.Load() != 1 || metrics.inflightDec.Load() != 1 {
		t.Errorf("over-limit path must still inc+dec inflight (defer): inc=%d dec=%d",
			metrics.inflightInc.Load(), metrics.inflightDec.Load())
	}
}

// 路径 2: 拒绝后下次请求(counter 回到 limit-1)又能进
func TestMaxConnectionsMiddleware_AfterRelease_AcceptsAgain(t *testing.T) {
	resetActiveRequests()
	defer resetActiveRequests()

	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	metrics := &fakeMetricsRecorder{}
	h := MaxConnectionsMiddleware(2, metrics)(inner)

	// First two pass; third rejected; then we manually release one and
	// confirm the slot opens up.
	w1 := httptest.NewRecorder()
	w2 := httptest.NewRecorder()
	w3 := httptest.NewRecorder()
	w4 := httptest.NewRecorder()

	// Two sequential successes — counter goes 0→1→0→1→0.
	h.ServeHTTP(w1, httptest.NewRequest("GET", "/", nil))
	if w1.Code != 200 {
		t.Fatalf("req 1: want 200, got %d", w1.Code)
	}
	h.ServeHTTP(w2, httptest.NewRequest("GET", "/", nil))
	if w2.Code != 200 {
		t.Fatalf("req 2: want 200, got %d", w2.Code)
	}

	// Pre-load counter to simulate 2 concurrent in-flight + a third request
	// arriving makes current=3 > maxConns=2 → reject.
	ConnectionMetrics.ActiveRequests.Store(2)
	h.ServeHTTP(w3, httptest.NewRequest("GET", "/", nil))
	if w3.Code != http.StatusServiceUnavailable {
		t.Fatalf("req 3 (over limit): want 503, got %d", w3.Code)
	}

	// After defer in req 3 ran, counter is back to 2. Drop to 1 to simulate
	// a real request finishing, then req 4 should pass.
	ConnectionMetrics.ActiveRequests.Store(1)
	h.ServeHTTP(w4, httptest.NewRequest("GET", "/", nil))
	if w4.Code != 200 {
		t.Fatalf("req 4 (after release): want 200, got %d body=%s", w4.Code, w4.Body.String())
	}
}

// 路径 3: 并发 1000 个请求,counter inc/dec 严格守恒(防 race regression)。
// 必须依赖 -race detector + atomic 计数器证明无丢失。
func TestMaxConnectionsMiddleware_Concurrent_CounterSymmetric(t *testing.T) {
	resetActiveRequests()
	defer resetActiveRequests()

	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(200)
	})
	metrics := &fakeMetricsRecorder{}
	h := MaxConnectionsMiddleware(10000, metrics)(inner) // high limit — focus on counter symmetry, not rejection

	const N = 1000
	var wg sync.WaitGroup
	wg.Add(N)
	for i := 0; i < N; i++ {
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
		}()
	}
	wg.Wait()

	finalCounter := ConnectionMetrics.ActiveRequests.Load()
	if finalCounter != 0 {
		t.Errorf("ActiveRequests counter leaked: want 0 after all requests done, got %d", finalCounter)
	}
	if metrics.inflightInc.Load() != N || metrics.inflightDec.Load() != N {
		t.Errorf("inflight inc/dec asymmetry under concurrent load: inc=%d dec=%d (want %d each)",
			metrics.inflightInc.Load(), metrics.inflightDec.Load(), N)
	}
}

// 路径 4: 503 envelope body 含 overloaded 错误码(给客户端区分本地过载 vs 上游限流)
// 注:既有 TestMaxConnectionsMiddleware_OverloadProducesPerProtocolEnvelope 已覆盖
// 协议感知 envelope shape;本测试用通用 OpenAI shape 锁底层 code。
func TestMaxConnectionsMiddleware_OverLimit_503BodyContainsOverloadedCode(t *testing.T) {
	resetActiveRequests()
	defer resetActiveRequests()

	ConnectionMetrics.ActiveRequests.Store(10)
	inner := http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {})
	metrics := &fakeMetricsRecorder{}
	h := MaxConnectionsMiddleware(10, metrics)(inner)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", nil))

	if w.Code != 503 {
		t.Fatalf("expected 503, got %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `"code":"overloaded"`) {
		t.Errorf("expected overloaded code in 503 body, got: %s", body)
	}
}
