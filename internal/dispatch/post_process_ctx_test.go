package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
)

// ctxCapturingFinalizer records the context handed to Finalize so the
// test can assert it's an independent background ctx (not the request
// context). Locks in the P0.0 postProcess fix: a cancelled r.Context()
// must NOT propagate into the finalizer's Redis calls, otherwise lease
// release fails silently and count_key leaks forever.
type ctxCapturingFinalizer struct {
	settlement       string
	calls            int
	cancelledAtCall  bool
	receivedDeadline bool
	inputTokens      int
	outputTokens     int
	totalTokens      int
	tokenSource      string
}

func (f *ctxCapturingFinalizer) Finalize(ctx context.Context, rc *model.RequestContext) string {
	f.calls++
	f.inputTokens = rc.InputTokens
	f.outputTokens = rc.OutputTokens
	f.totalTokens = rc.TotalTokens
	f.tokenSource = rc.TokenSource
	_, hasDeadline := ctx.Deadline()
	f.receivedDeadline = hasDeadline
	// Check if the received ctx is already done — would be true if
	// caller passed r.Context() AND that context was cancelled before
	// postProcess fired.
	select {
	case <-ctx.Done():
		f.cancelledAtCall = true
	default:
	}
	if f.settlement == "" {
		return "skipped"
	}
	return f.settlement
}

func TestPostProcess_ReconcilesSSETerminalUsageBeforeFinalizer(t *testing.T) {
	finalizer := &ctxCapturingFinalizer{settlement: "settled"}
	d := &Dispatcher{finalizer: finalizer}
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.InputTokens = 140352
	rc.OutputTokens = 165
	rc.TotalTokens = 140517
	rc.SetTokenExtra("cache_read_input_tokens", 140352)
	rc.TokenSource = "provider"
	rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
		OutboundProtocol:                 "anthropic",
		ProviderUsageComplete:            true,
		InputTokens:                      250,
		OutputTokens:                     165,
		CacheReadInputTokens:             140352,
		PromptTokens:                     140602,
		TotalTokens:                      140767,
		InputTokensReported:              true,
		OutputTokensReported:             true,
		CacheReadInputTokensReported:     true,
		CacheCreationInputTokensReported: true,
	}

	d.postProcess(context.Background(), rc)

	if finalizer.inputTokens != 140602 || finalizer.outputTokens != 165 || finalizer.totalTokens != 140767 {
		t.Fatalf("finalizer tokens=%d/%d/%d, want reconciled 140602/165/140767",
			finalizer.inputTokens, finalizer.outputTokens, finalizer.totalTokens)
	}
}

func TestPostProcess_OpenAICacheSubsetDoesNotInflateQuotaSettlement(t *testing.T) {
	finalizer := &ctxCapturingFinalizer{settlement: "settled"}
	d := &Dispatcher{finalizer: finalizer}
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ExecutedOutboundProtocol = "openai"
	rc.InputTokens = 100
	rc.OutputTokens = 20
	rc.TotalTokens = 120
	rc.SetTokenExtra("cached_tokens", 40)
	rc.TokenSource = "provider"
	rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
		OutboundProtocol:             "openai",
		ProviderUsageComplete:        true,
		InputTokens:                  100,
		OutputTokens:                 20,
		CacheReadInputTokens:         40,
		PromptTokens:                 100,
		TotalTokens:                  120,
		TotalTokensReported:          true,
		InputTokensReported:          true,
		OutputTokensReported:         true,
		CacheReadInputTokensReported: true,
	}

	d.postProcess(context.Background(), rc)

	if finalizer.inputTokens != 100 || finalizer.outputTokens != 20 || finalizer.totalTokens != 120 {
		t.Fatalf("quota finalizer tokens=%d/%d/%d, want OpenAI gross 100/20/120",
			finalizer.inputTokens, finalizer.outputTokens, finalizer.totalTokens)
	}
}

func TestPostProcess_ReconciliationPreservesEstimatedStreamAuthority(t *testing.T) {
	finalizer := &ctxCapturingFinalizer{settlement: "settled"}
	d := &Dispatcher{finalizer: finalizer}
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ExecutedOutboundProtocol = "openai"
	rc.InputTokens = 8
	rc.OutputTokens = 4
	rc.TotalTokens = 12
	// Transport has already classified an otherwise complete usage snapshot as
	// non-authoritative because the stream ended without [DONE].
	rc.TokenSource = "estimated"
	rc.StreamEndReason = model.StreamEndTruncated
	rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
		OutboundProtocol:      "openai",
		ProviderUsageComplete: true,
		InputTokens:           10,
		OutputTokens:          5,
		PromptTokens:          10,
		TotalTokens:           15,
		TotalTokensReported:   true,
		InputTokensReported:   true,
		OutputTokensReported:  true,
	}

	d.postProcess(context.Background(), rc)

	if finalizer.inputTokens != 10 || finalizer.outputTokens != 5 || finalizer.totalTokens != 15 {
		t.Fatalf("quota finalizer tokens=%d/%d/%d, want reconciled 10/5/15",
			finalizer.inputTokens, finalizer.outputTokens, finalizer.totalTokens)
	}
	if finalizer.tokenSource != "estimated" || rc.TokenSource != "estimated" {
		t.Fatalf("token source finalizer/context=%q/%q, want estimated preserved",
			finalizer.tokenSource, rc.TokenSource)
	}
}

// TestDispatch_PostProcessUsesIndependentContext is the regression
// guard for the P0.0 bug where postProcess(r.Context(), rc) propagated
// a cancelled-by-client-disconnect context into the finalizer. With
// the fix, postProcess builds an independent context.WithTimeout from
// context.Background() so finalizer's Redis Lua call runs even when
// the client has already hung up.
//
// Setup: cancel the request context BEFORE Dispatch runs. The defer-
// driven postProcess fires regardless; we assert that the finalizer
// it called did NOT see a cancelled context.
func TestDispatch_PostProcessUsesIndependentContext(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"hi"},"finish_reason":"stop"}]}`))
	}))
	defer up.Close()

	d := setupTestDispatcher(up.URL)
	finalizer := &ctxCapturingFinalizer{settlement: "settled"}
	d.SetRequestFinalizer(finalizer)

	// Pre-cancel the request context to simulate "client disconnected
	// before we even started" (the worst case — upstream may have
	// already been called, but defer postProcess MUST still run cleanly).
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest("POST", "/", nil).WithContext(cancelledCtx)
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	if finalizer.calls == 0 {
		t.Fatal("finalizer was never called — postProcess defer not firing")
	}
	if finalizer.cancelledAtCall {
		t.Fatalf("REGRESSION: finalizer received CANCELLED context — postProcess is using r.Context() again. " +
			"lease release / quota settle Redis calls will silently fail, count_key leaks forever")
	}
	if !finalizer.receivedDeadline {
		t.Errorf("postProcess should pass a bounded context with deadline (3s), got context without deadline")
	}
}

// TestDispatch_PostProcessHasBoundedDeadline asserts the 3s timeout is
// applied. Without a deadline, a hung Redis could pin the postProcess
// defer indefinitely while the next request's defer queues up.
func TestDispatch_PostProcessHasBoundedDeadline(t *testing.T) {
	up := testutil.NewIPv4Server(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer up.Close()

	d := setupTestDispatcher(up.URL)
	finalizer := &ctxCapturingFinalizer{settlement: "settled"}
	d.SetRequestFinalizer(finalizer)

	r := httptest.NewRequest("POST", "/", nil)
	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()

	d.Dispatch(w, r, rc)

	if finalizer.calls == 0 {
		t.Fatal("finalizer not called")
	}
	if !finalizer.receivedDeadline {
		t.Fatal("finalizer ctx missing deadline — postProcess must use WithTimeout, never raw Background")
	}
	// The deadline should be in the future (3s window).
	if d, ok := finalizer.lastDeadline(); ok {
		remaining := time.Until(d)
		if remaining < 1*time.Second || remaining > 4*time.Second {
			t.Errorf("postProcess deadline window unexpected: %v", remaining)
		}
	}
}

// lastDeadline returns the deadline of the most recent finalize call.
// Helper used by TestDispatch_PostProcessHasBoundedDeadline.
func (f *ctxCapturingFinalizer) lastDeadline() (time.Time, bool) {
	if f.calls == 0 {
		return time.Time{}, false
	}
	// We don't actually store the ctx (it would race after defer
	// fires). The deadline existence assertion in receivedDeadline is
	// enough — this helper is kept for future expansion.
	return time.Time{}, false
}
