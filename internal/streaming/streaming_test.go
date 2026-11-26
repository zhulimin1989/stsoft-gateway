package streaming

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// PR-1 (2026-05-24): enum values are part of the wire contract for
// Redis-stored meta + frame entries (PR-4 onwards) and for any future
// admindebug / SRE tooling that dispatches on these strings. Once a
// value lands, changing it = breaking change to all replayed sessions
// that pre-date the change. This test locks each constant to its
// string literal so a future "rename for clarity" PR fails CI loudly.
//
// If you intentionally change a value: update this test AND ship a
// migration path for existing Redis state.
func TestStreamingTypes_EnumValues_Stable(t *testing.T) {
	t.Run("persistence_level", func(t *testing.T) {
		cases := map[PersistenceLevel]string{
			PersistenceOff:        "off",
			PersistenceResultOnly: "result_only",
			PersistenceFull:       "full",
		}
		for got, want := range cases {
			if string(got) != want {
				t.Errorf("PersistenceLevel value drift: got %q want %q", got, want)
			}
		}
	})

	t.Run("frame_kind", func(t *testing.T) {
		cases := map[FrameKind]string{
			FrameKindData:                "data",
			FrameKindPartialError:        "partial_error",
			FrameKindDone:                "done",
			FrameKindReplayBoundaryError: "replay_boundary_error",
			FrameKindUsage:               "usage",
		}
		for got, want := range cases {
			if string(got) != want {
				t.Errorf("FrameKind value drift: got %q want %q", got, want)
			}
		}
	})

	t.Run("generation_end_reason", func(t *testing.T) {
		cases := map[GenerationEndReason]string{
			GenEndNormal:             "normal_end",
			GenEndProviderDisconnect: "provider_disconnect",
			GenEndProviderError:      "provider_error",
			GenEndGatewayTimeout:     "gateway_timeout",
			GenEndQuotaExceeded:      "quota_exceeded",
			GenEndSinkFailed:         "sink_failed",
			GenEndGatewayShutdown:    "gateway_shutdown",
			GenEndForceFinalized:     "force_finalized",
			GenEndPanic:              "panic",
		}
		for got, want := range cases {
			if string(got) != want {
				t.Errorf("GenerationEndReason value drift: got %q want %q", got, want)
			}
		}
	})

	t.Run("delivery_end_reason", func(t *testing.T) {
		cases := map[DeliveryEndReason]string{
			DelEndClientComplete:    "client_complete",
			DelEndClientDisconnect:  "client_disconnect",
			DelEndClientSlowTimeout: "client_slow_timeout",
			DelEndResumeExpired:     "resume_expired",
		}
		for got, want := range cases {
			if string(got) != want {
				t.Errorf("DeliveryEndReason value drift: got %q want %q", got, want)
			}
		}
	})

	t.Run("session_state", func(t *testing.T) {
		cases := map[SessionState]string{
			SessionStatePlanning:           "planning",
			SessionStateUpstreamConnected:  "upstream_connected",
			SessionStatePendingFirstFrame:  "pending_first_frame",
			SessionStateFirstFrameReceived: "first_frame_received",
			SessionStateSessionStarted:     "session_started",
			SessionStateGenerating:         "generating",
			SessionStateFinalized:          "finalized",
			SessionStateExpired:            "expired",
		}
		for got, want := range cases {
			if string(got) != want {
				t.Errorf("SessionState value drift: got %q want %q", got, want)
			}
		}
	})
}

// PR-1 contract: NoOpSink can be called from the hot path with NO side
// effects and no error. The zero value must work — no constructor /
// initialiser required, because the default TransportOptions.Sink ==
// NoOpSink{} literal will hit this path on every legacy request.
//
// Any future "default sink also collects metrics" creep MUST fail this
// test — the off path is supposed to be zero-overhead.
func TestNoOpSink_AllMethodsReturnNil(t *testing.T) {
	var s NoOpSink
	ctx := context.Background()

	entry, err := s.AppendFrame(ctx, FrameKindData, []byte("hello"))
	if err != nil {
		t.Errorf("NoOpSink.AppendFrame must return nil error, got %v", err)
	}
	// Zero FrameEntry — Seq=0, empty body, zero time. Callers using
	// NoOpSink MUST NOT rely on Seq being unique (the off-path doesn't
	// emit `id:` SSE preludes anyway).
	if entry.Seq != 0 {
		t.Errorf("NoOpSink.AppendFrame must return zero FrameEntry.Seq, got %d", entry.Seq)
	}
	if entry.Kind != "" {
		t.Errorf("NoOpSink.AppendFrame must return zero FrameEntry.Kind, got %q", entry.Kind)
	}
	if entry.Body != nil {
		t.Errorf("NoOpSink.AppendFrame must return nil FrameEntry.Body, got %d bytes", len(entry.Body))
	}

	if err := s.Finalize(ctx, TerminalState{FinishReason: "stop"}, GenEndNormal); err != nil {
		t.Errorf("NoOpSink.Finalize must return nil, got %v", err)
	}
}

func TestNoOpMetaStore_AllMethodsReturnNil(t *testing.T) {
	var s NoOpMetaStore
	ctx := context.Background()

	if err := s.Put(ctx, &SessionMeta{RequestID: "x"}); err != nil {
		t.Errorf("Put: %v", err)
	}
	got, err := s.Get(ctx, "x")
	if err != nil {
		t.Errorf("Get error: %v", err)
	}
	if got != nil {
		t.Errorf("Get must return nil for not-found, got %+v", got)
	}
	if err := s.UpdateState(ctx, "x", SessionStateFinalized); err != nil {
		t.Errorf("UpdateState: %v", err)
	}
	if err := s.Delete(ctx, "x"); err != nil {
		t.Errorf("Delete: %v", err)
	}
}

func TestNoOpResultStore_AllMethodsReturnNil(t *testing.T) {
	var s NoOpResultStore
	ctx := context.Background()

	if err := s.Put(ctx, "x", TerminalState{FinishReason: "stop"}); err != nil {
		t.Errorf("Put: %v", err)
	}
	got, err := s.Get(ctx, "x")
	if err != nil {
		t.Errorf("Get error: %v", err)
	}
	if got != nil {
		t.Errorf("Get must return nil for not-found, got %+v", got)
	}
}

// Smoke: interface assertions — PR-1 main job is to ensure the
// no-op types satisfy the interface contracts. Compile-time check via
// `var _ Iface = (*Type)(nil)` at runtime guards refactor regressions
// (someone changing an interface signature won't get a phantom pass
// because no consumer is wired yet).
func TestNoOpImpls_SatisfyInterfaces(t *testing.T) {
	var _ StreamSink = NoOpSink{}
	var _ MetaStore = NoOpMetaStore{}
	var _ ResultStore = NoOpResultStore{}
	var _ RequestFinalizer = NoOpFinalizer{}
}

func TestNoOpFinalizer_ReturnsNil(t *testing.T) {
	var f NoOpFinalizer
	if err := f.Finalize(context.Background(), GenEndNormal); err != nil {
		t.Errorf("NoOpFinalizer.Finalize must return nil, got %v", err)
	}
}

// PR-2 (R13): onceCAS MUST roll back on panic so the second attempt
// can re-run the function. This is the critical difference vs
// sync.Once — Once marks done unconditionally at first invocation,
// so a panicking finalizer would leave quota un-settled forever.
//
// Setup: first Do() panics → caller catches the panic → second Do()
// is allowed to actually run + succeed.
func TestOnceCAS_PanicThenRetry_NotSyncOnce(t *testing.T) {
	var c onceCAS
	calls := 0

	// First attempt: panics inside fn.
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected panic to propagate out of Do")
			}
		}()
		c.Do(func() {
			calls++
			panic("simulated finalizer panic")
		})
	}()

	if c.Done() {
		t.Fatal("Done() must report false after a panicking attempt; the latch must have rolled back")
	}
	if calls != 1 {
		t.Fatalf("expected 1 call attempt before retry, got %d", calls)
	}

	// Second attempt: succeeds normally.
	ran := c.Do(func() {
		calls++
	})
	if !ran {
		t.Fatal("second Do() must run the function (panic rolled back the latch)")
	}
	if calls != 2 {
		t.Fatalf("expected 2 total calls (1 panic + 1 success), got %d", calls)
	}
	if !c.Done() {
		t.Fatal("Done() must report true after successful run")
	}

	// Third attempt: no-op (done is true).
	ran3 := c.Do(func() {
		calls++
	})
	if ran3 {
		t.Fatal("third Do() must be a no-op once Done() is true")
	}
	if calls != 2 {
		t.Fatalf("third call must not run; got %d total calls", calls)
	}
}

// PR-2 (R13): under concurrent contention, exactly ONE caller wins the
// CAS and runs the function; all other callers return false
// immediately (NOT wait for the winner). This is intentional — losers
// are duplicate finalize calls, not pending callers needing the result.
func TestOnceCAS_ConcurrentInvocation_OneSucceeds(t *testing.T) {
	var c onceCAS
	const n = 100

	var ran atomic.Int32
	var wonCount atomic.Int32

	var wg sync.WaitGroup
	start := make(chan struct{})
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			<-start
			if c.Do(func() {
				// Slow function so other goroutines pile up at the CAS.
				time.Sleep(5 * time.Millisecond)
				ran.Add(1)
			}) {
				wonCount.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if ran.Load() != 1 {
		t.Fatalf("function must run exactly once, ran=%d", ran.Load())
	}
	if wonCount.Load() != 1 {
		t.Fatalf("exactly one caller must win Do(), got %d", wonCount.Load())
	}
}
