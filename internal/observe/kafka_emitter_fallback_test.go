package observe

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/outbox"
)

type capturingFallback struct {
	mu    sync.Mutex
	calls []fallbackCall
	err   error
}

type fallbackCall struct {
	kind      outbox.EventKind
	requestID string
	payload   []byte
}

func (c *capturingFallback) Insert(_ context.Context, kind outbox.EventKind, requestID string, payload []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, fallbackCall{kind: kind, requestID: requestID, payload: append([]byte(nil), payload...)})
	return c.err
}

func (c *capturingFallback) snapshot() []fallbackCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]fallbackCall, len(c.calls))
	copy(out, c.calls)
	return out
}

var errWriteFailed = errors.New("kafka unreachable")

func newFallingEmitter(fallback outbox.Writer) (*KafkaEmitter, *mockWriter) {
	usage := &mockWriter{writeErr: errWriteFailed}
	e := newKafkaEmitterWithWriters(usage, false)
	e.usageTopic = "gateway.usage_events"
	e.fallbackTimeout = 100 * time.Millisecond
	e.SetFallback(fallback)
	return e, usage
}

func TestKafkaEmitter_FallbackOnWriteErr_UsageEvent(t *testing.T) {
	fb := &capturingFallback{}
	e, usage := newFallingEmitter(fb)

	e.EmitUsage(&model.UsageEvent{RequestID: "req-1", Labels: map[string]string{"tenant_id": "t1"}})

	if usage.writeErr == nil {
		t.Fatal("test setup expected primary writer to error")
	}
	calls := fb.snapshot()
	if len(calls) != 1 {
		t.Fatalf("expected one fallback call, got %d", len(calls))
	}
	if calls[0].kind != outbox.KindUsage {
		t.Fatalf("kind = %q, want %q", calls[0].kind, outbox.KindUsage)
	}
	if calls[0].requestID != "req-1" {
		t.Fatalf("requestID = %q", calls[0].requestID)
	}
	if len(calls[0].payload) == 0 {
		t.Fatal("payload empty")
	}
}

// F3 (audit): contract is "drop silently when no fallback". Previous test
// only verified non-panic / non-block; never asserted the event was
// actually dropped (no fallback called, write attempted but errored, no
// persisted state).
func TestKafkaEmitter_NoFallback_DropsEvent(t *testing.T) {
	usage := &mockWriter{writeErr: errWriteFailed}
	e := newKafkaEmitterWithWriters(usage, false)
	e.usageTopic = "gateway.usage_events"
	// no SetFallback

	e.EmitUsage(&model.UsageEvent{RequestID: "req-drop", Labels: map[string]string{"tenant_id": "t"}})

	// L1 write was attempted (one attempt counted by the mockWriter even
	// though writeErr made it fail), but no persisted side-effect remains:
	// no fallback was registered, so the event is dropped per L1+nothing.
	if usage.attemptCount() != 1 {
		t.Fatalf("expected one L1 write attempt (failed), got attemptCount=%d", usage.attemptCount())
	}
}

func TestKafkaEmitter_NoEscalationOnSuccess(t *testing.T) {
	fb := &capturingFallback{}
	usage := &mockWriter{}
	e := newKafkaEmitterWithWriters(usage, false)
	e.usageTopic = "gateway.usage_events"
	e.SetFallback(fb)

	e.EmitUsage(&model.UsageEvent{RequestID: "req-ok", Labels: map[string]string{"tenant_id": "t"}})

	if got := len(fb.snapshot()); got != 0 {
		t.Fatalf("expected no fallback call, got %d", got)
	}
	if usage.count() != 1 {
		t.Fatalf("usage write count = %d", usage.count())
	}
}

func TestKafkaEmitter_DurabilityObserverOnlyTripsWhenKafkaAndOutboxBothFail(t *testing.T) {
	cases := []struct {
		name        string
		fallback    outbox.Writer
		wantHealthy bool
	}{
		{name: "outbox persists failed kafka write", fallback: &capturingFallback{}, wantHealthy: true},
		{name: "outbox also fails", fallback: &capturingFallback{err: errors.New("postgres unavailable")}, wantHealthy: false},
		{name: "outbox absent", fallback: nil, wantHealthy: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := newFallingEmitter(tc.fallback)
			var observations []bool
			e.SetUsageDurabilityObserver(func(healthy bool) {
				observations = append(observations, healthy)
			})
			e.EmitUsage(&model.UsageEvent{RequestID: "req-observe", Labels: map[string]string{"tenant_id": "t"}})
			if len(observations) != 1 || observations[0] != tc.wantHealthy {
				t.Fatalf("observations = %v, want [%v]", observations, tc.wantHealthy)
			}
		})
	}
}

func TestKafkaEmitter_DurabilityObserverReportsSuccessfulKafkaWrite(t *testing.T) {
	e := newKafkaEmitterWithWriters(&mockWriter{}, false)
	var observations []bool
	e.SetUsageDurabilityObserver(func(healthy bool) { observations = append(observations, healthy) })
	e.EmitUsage(&model.UsageEvent{RequestID: "req-ok", Labels: map[string]string{"tenant_id": "t"}})
	if len(observations) != 1 || !observations[0] {
		t.Fatalf("observations = %v, want [true]", observations)
	}
}
