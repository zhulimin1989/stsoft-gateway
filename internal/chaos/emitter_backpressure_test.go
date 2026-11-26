package chaos

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tokenplatform/gateway/internal/dispatch"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/testutil"
	"github.com/tokenplatform/gateway/internal/upstream"
)

type chaosCaptureEmitter struct {
	mu          sync.Mutex
	usageEvents []*model.UsageEvent
}

func (e *chaosCaptureEmitter) EmitUsage(event *model.UsageEvent) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.usageEvents = append(e.usageEvents, event)
}

func (e *chaosCaptureEmitter) EmitOps(_ *model.OpsEvent) {}

func (e *chaosCaptureEmitter) usageCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.usageEvents)
}

type chaosSwitchableEmitter struct {
	mu        sync.Mutex
	usageSeen []string
	blocked   chan struct{}
	unblock   chan struct{}
	once      sync.Once
}

func newChaosSwitchableEmitter() *chaosSwitchableEmitter {
	return &chaosSwitchableEmitter{
		blocked: make(chan struct{}),
		unblock: make(chan struct{}),
	}
}

func (s *chaosSwitchableEmitter) EmitUsage(event *model.UsageEvent) {
	s.mu.Lock()
	s.usageSeen = append(s.usageSeen, event.RequestID)
	s.mu.Unlock()

	firstCall := false
	s.once.Do(func() {
		firstCall = true
		close(s.blocked)
	})
	if firstCall {
		<-s.unblock
	}
}

func (s *chaosSwitchableEmitter) EmitOps(_ *model.OpsEvent) {}

func (s *chaosSwitchableEmitter) waitUntilBlocked() { <-s.blocked }

func (s *chaosSwitchableEmitter) release() {
	select {
	case <-s.unblock:
	default:
		close(s.unblock)
	}
}

func (s *chaosSwitchableEmitter) usageCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.usageSeen)
}

type chaosRecoveringEmitter struct {
	usageAttempts atomic.Int32
	recovered     atomic.Int32
}

func (e *chaosRecoveringEmitter) recoverPanic() {
	defer func() {
		if recover() != nil {
			e.recovered.Add(1)
		}
	}()
	e.usageAttempts.Add(1)
	panic("simulated sink failure")
}

func (e *chaosRecoveringEmitter) EmitUsage(_ *model.UsageEvent) {
	e.recoverPanic()
}

func (e *chaosRecoveringEmitter) EmitRequest(_ *model.RequestEvent) {
	e.recoverPanic()
}

func (e *chaosRecoveringEmitter) EmitOps(_ *model.OpsEvent) {}

func newEmitterChaosDispatcher(upstreamURL string, emitter observe.EventEmitter) *dispatch.Dispatcher {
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
	return dispatch.NewDispatcher(planner, gates, transport, catalog, pool, emitter, nil, adapters, nil)
}

// Chaos coverage for observe/emitter backpressure.
func TestChaos_EmitterSlowConsumerFallsBackSync(t *testing.T) {
	inner := newChaosSwitchableEmitter()
	emitter := observe.NewBufferedEmitter(inner, 1)

	emitter.EmitUsage(&model.UsageEvent{RequestID: "prime"})
	inner.waitUntilBlocked()

	for i := 0; i < 5; i++ {
		emitter.EmitUsage(&model.UsageEvent{RequestID: fmt.Sprintf("req-%d", i)})
	}

	if got := emitter.DroppedCount(); got != 4 {
		t.Fatalf("expected 4 synchronous overflow fallbacks, got %d", got)
	}

	inner.release()
	emitter.Close()

	if got := inner.usageCount(); got != 6 {
		t.Fatalf("expected all 6 events delivered despite slow consumer, got %d", got)
	}
}

func TestChaos_EmitterFullBufferNoDataLoss(t *testing.T) {
	inner := &chaosCaptureEmitter{}
	emitter := observe.NewBufferedEmitter(inner, 2)

	for i := 0; i < 10; i++ {
		emitter.EmitUsage(&model.UsageEvent{RequestID: fmt.Sprintf("req-%d", i)})
	}
	emitter.Close()

	if got := inner.usageCount(); got != 10 {
		t.Fatalf("expected all 10 usage events delivered, got %d", got)
	}
}

func TestChaos_EmitterFailureDoesNotFailRequest(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": "ok"}}},
			"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 8, "total_tokens": 18},
		})
	}))
	defer up.Close()

	failingEmitter := &chaosRecoveringEmitter{}
	d := newEmitterChaosDispatcher(up.URL, failingEmitter)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	rc := chaosRC()

	d.Dispatch(w, r, rc)

	if w.Code != http.StatusOK {
		t.Fatalf("expected request path to stay successful, got %d", w.Code)
	}
	// Terminal emit now fires both RequestEvent and UsageEvent (see
	// observe.EmitTerminalFacts), so a panicking emitter exercises the
	// recover path twice — once per fact. Either way, the request must
	// not fail.
	if got := failingEmitter.usageAttempts.Load(); got != 2 {
		t.Fatalf("expected two emission attempts (Request + Usage), got %d", got)
	}
	if got := failingEmitter.recovered.Load(); got != 2 {
		t.Fatalf("expected emitter to recover both simulated failures, got %d", got)
	}
	if rc.TotalTokens != 18 {
		t.Fatalf("expected successful response accounting to remain intact, got total_tokens=%d", rc.TotalTokens)
	}
}
