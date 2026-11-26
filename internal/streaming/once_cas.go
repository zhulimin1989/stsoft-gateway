package streaming

import "sync/atomic"

// onceCAS is a panic-safe, retryable exactly-once latch.
//
// Why NOT sync.Once (R13 in design v3):
//   sync.Once marks itself "done" the moment the registered function
//   begins executing, even if that function panics. After a panic the
//   function never runs again on retry — sync.Once silently returns
//   without re-invoking. For a finalizer that's a disaster: a panic in
//   the first attempt (e.g. transient nil-deref in UsageEvent emit)
//   would leave quota un-settled, leases un-released, and no retry
//   possible.
//
// Semantics here:
//   1. The first caller to win the CAS (false → true) RUNS the function.
//   2. If the function panics, we ROLL BACK the latch (true → false)
//      via defer/recover and RE-PANIC so the caller sees the failure.
//      A retry will succeed in winning the CAS again.
//   3. If the function returns normally, the latch stays true forever —
//      subsequent callers no-op.
//
// Concurrent contention: only one caller wins the CAS at a time. Losers
// return immediately. This is the cheaper semantic than "wait for the
// winner to finish" (sync.Once's other property), which isn't needed
// for finalize — losers are duplicate calls, not pending callers.
//
// Zero-value usable: var c onceCAS; c.Do(...).
//
// Package-private — exposed via streaming primitives like
// MemorySink.Finalize. PR-3 may export this if dispatch needs it.
type onceCAS struct {
	done atomic.Bool
}

// Do attempts to run fn exactly once. Returns true if THIS caller
// actually ran it; false if another goroutine already did (or is
// already done). The boolean lets the caller distinguish "I am the
// finalizer" from "no-op, someone else already finalized".
//
// fn must NOT call Do recursively on the same onceCAS — that's a
// programmer error and will silently no-op.
func (c *onceCAS) Do(fn func()) bool {
	if !c.done.CompareAndSwap(false, true) {
		return false
	}
	// Roll back on panic so a retry can win again. The defer must run
	// BEFORE the panic propagates, hence the named-return-less pattern
	// with re-panic.
	panicked := true
	defer func() {
		if panicked {
			c.done.Store(false)
		}
	}()
	fn()
	panicked = false
	return true
}

// Done reports whether the latch is set (i.e. the function has
// completed or is currently running). Snapshot; not a synchronisation
// primitive. Use only for diagnostics (e.g. "did finalize already run?
// — should I bother taking the slow path?").
func (c *onceCAS) Done() bool {
	return c.done.Load()
}
