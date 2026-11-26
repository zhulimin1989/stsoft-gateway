package streaming

import "context"

// RequestFinalizer is the streaming-aware finalize hook. In PR-2 it's
// only declared (no wiring); PR-3 migrates the actual postProcess call
// site from dispatch.go's defer to a generation-goroutine-end trigger.
//
// Conceptual contract:
//   - Finalize is called EXACTLY ONCE per request — guarded by onceCAS
//     on the implementer side (see MemorySink.Finalize for the pattern).
//   - The reason carries WHY generation ended (normal_end vs provider_
//     error vs gateway_shutdown vs panic vs ...). Downstream observers
//     (UsageEvent emit / ScopedCB classification / quota release) read
//     this to decide success vs failure-class accounting.
//   - ctx MUST be independent of clientCtx (R3): client disconnect
//     cannot cancel finalize. PR-3 wires this with
//     context.WithTimeout(context.Background(), 3*time.Second).
//   - Implementations MUST be panic-safe — the finalize closure must
//     not propagate panics out of the goroutine (the onceCAS rollback
//     in MemorySink shows the canonical pattern). Panicking finalize
//     emits GenEndPanic and re-attempts via janitor.
//
// The interface intentionally takes only one method — composing multiple
// finalize concerns (quota / lease / event / sink) happens INSIDE the
// implementation, not via interface chaining. This mirrors the existing
// dispatch.postProcess shape.
type RequestFinalizer interface {
	// Finalize publishes the terminal state for the given request and
	// runs all end-of-request hooks (quota settle, lease release,
	// UsageEvent emit, RawBodyEvent emit, sink.Finalize). The caller
	// passes the GenerationEndReason; the implementer carries any
	// per-request state (rc, plan, accumulated frames, …) internally.
	//
	// Returns nil on successful finalize. Errors are advisory — the
	// caller should still consider the request "ended" because of the
	// exactly-once contract; the janitor handles retry.
	Finalize(ctx context.Context, reason GenerationEndReason) error
}

// NoOpFinalizer is the default — used when no streaming-aware
// finalize hook is wired (e.g. legacy off path where dispatch.go's
// existing defer still owns finalize).
type NoOpFinalizer struct{}

// Finalize returns nil. Zero-cost.
func (NoOpFinalizer) Finalize(_ context.Context, _ GenerationEndReason) error {
	return nil
}
