package runtime

import (
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
)

// 2026-05-26 #49 reproducer: "CB Open 状态不清 results[]"
//
// User claim: applyTransition entering HalfOpen does NOT clear e.results[],
// so the residual old failure samples from when the entry first tripped
// to Open get evaluated again — "HalfOpen 一次失败立刻再 Open" because the
// residual makes the entry look unhealthy as soon as a probe runs.
//
// Code reading (cb_tracker.go) says: HalfOpen → Open on failure is
// UNCONDITIONAL (line 352-356), it does NOT consult results[] or
// countFailures. So the residual shouldn't actually cause premature
// re-open. These tests verify whether the current behaviour matches the
// reported bug or not — per the project rule, we reproduce first, fix
// only if reproduced.

// TestCBTracker_QuarantineRecoveryPath_DoesNotRegressViaResidual is the
// "happy path" after Quarantine: TTL elapses, probes succeed, entry
// should reach Closed cleanly without the residual results[] biting.
// If current code passes this, the residual-bug claim's recovery half
// is NOT a real bug.
func TestCBTracker_QuarantineRecoveryPath_DoesNotRegressViaResidual(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := NewCBTrackerWithClock("test", CBConfig{
		Window:             10,
		FailThreshold:      5,
		MinRequests:        5,
		RecoveryCount:      3,
		OpenDuration:       100 * time.Millisecond,
		QuarantineDuration: 100 * time.Millisecond,
		ProbeLimit:         1,
	}, clock)

	// Step 1: 5 failures → Closed→Open via FailureThreshold (results[] now has
	// 5 false slots), then Quarantine layers on top.
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1")
	}
	if tr.State("k1") != StateOpen {
		t.Fatalf("after 5 failures must be Open; got %v", tr.State("k1"))
	}
	tr.Quarantine("k1")
	if !tr.IsHealthy("k1") == false {
		// Quarantine sets state=Open + quarantined=true → unhealthy.
		// (Above double-negative reads weird; ok as written below.)
	}
	if tr.IsHealthy("k1") {
		t.Fatal("quarantined entry must be unhealthy")
	}

	// Step 2: advance clock past QuarantineDuration → IsHealthy promotes
	// Open(quarantined) → HalfOpen, clearing quarantined flag. Confirm
	// the helper does NOT clear results[] (per the code reading).
	clock.Advance(150 * time.Millisecond)
	if !tr.IsHealthy("k1") {
		t.Fatal("after quarantine TTL elapse, HalfOpen should report healthy")
	}
	if tr.State("k1") != StateHalfOpen {
		t.Fatalf("expected HalfOpen after quarantine TTL elapse; got %v", tr.State("k1"))
	}

	// Step 3: 3 probe successes in a row → HalfOpen → Closed via RecoveryCount.
	// If residual results[] interfered, this would NOT cleanly transition.
	for i := 0; i < 3; i++ {
		tr.RecordSuccess("k1")
	}
	if tr.State("k1") != StateClosed {
		t.Fatalf("3 successive probe successes must close CB; got %v", tr.State("k1"))
	}
	// IsHealthy must report true.
	if !tr.IsHealthy("k1") {
		t.Fatal("post-recovery CB must be healthy")
	}
}

// TestCBTracker_QuarantineHalfOpenFailure_GoesOpenUnconditionally checks
// the OTHER half of the claim — when a probe FAILS in HalfOpen, does
// the residual results[] cause anything WORSE than the documented
// "unconditional re-Open"? If current code passes this, the failure
// path also has no observable bug attributable to residual data.
func TestCBTracker_QuarantineHalfOpenFailure_GoesOpenUnconditionally(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := NewCBTrackerWithClock("test", CBConfig{
		Window:             10,
		FailThreshold:      5,
		MinRequests:        5,
		RecoveryCount:      3,
		OpenDuration:       100 * time.Millisecond,
		QuarantineDuration: 100 * time.Millisecond,
		ProbeLimit:         1,
	}, clock)

	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1")
	}
	tr.Quarantine("k1")
	clock.Advance(150 * time.Millisecond)
	_ = tr.IsHealthy("k1") // promote to HalfOpen
	if tr.State("k1") != StateHalfOpen {
		t.Fatalf("setup: expected HalfOpen, got %v", tr.State("k1"))
	}

	// One probe failure → unconditional Open per record() line 352-356.
	tr.RecordFailure("k1")
	if tr.State("k1") != StateOpen {
		t.Fatalf("HalfOpen + 1 failure must go Open; got %v", tr.State("k1"))
	}

	// After this Open, the residual claim: do we EVENTUALLY recover, or
	// does the residual create a forever-bad state? Advance time, do 3
	// successes — must reach Closed.
	clock.Advance(150 * time.Millisecond)
	_ = tr.IsHealthy("k1") // promote Open→HalfOpen via OpenDuration elapsed
	if tr.State("k1") != StateHalfOpen {
		t.Fatalf("after OpenDuration elapse, must be HalfOpen; got %v", tr.State("k1"))
	}
	for i := 0; i < 3; i++ {
		tr.RecordSuccess("k1")
	}
	if tr.State("k1") != StateClosed {
		t.Fatalf("after 3 successive probe successes the second time, must Close; got %v", tr.State("k1"))
	}
}

// TestCBTracker_PostRecoveryClosedState_ResultsAreClean is a more
// surgical check: after Closed via isRecovery=true, the next failure
// stream must require a FULL MinRequests worth before tripping again
// (not be biased by leftover failure samples).
func TestCBTracker_PostRecoveryClosedState_ResultsAreClean(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := NewCBTrackerWithClock("test", CBConfig{
		Window:             10,
		FailThreshold:      5,
		MinRequests:        5,
		RecoveryCount:      3,
		OpenDuration:       100 * time.Millisecond,
		QuarantineDuration: 100 * time.Millisecond,
		ProbeLimit:         1,
	}, clock)

	// Trip once, recover.
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1")
	}
	clock.Advance(150 * time.Millisecond)
	_ = tr.IsHealthy("k1") // → HalfOpen
	for i := 0; i < 3; i++ {
		tr.RecordSuccess("k1")
	}
	if tr.State("k1") != StateClosed {
		t.Fatalf("setup: must be Closed after recovery; got %v", tr.State("k1"))
	}

	// 4 fresh failures must NOT trip (need 5 for MinRequests). If
	// residual results[] biased the count, this would prematurely re-Open.
	for i := 0; i < 4; i++ {
		tr.RecordFailure("k1")
	}
	if tr.State("k1") != StateClosed {
		t.Fatalf("4 failures after recovery must NOT re-trip (residual must not bias); got %v", tr.State("k1"))
	}
	// 5th failure trips.
	tr.RecordFailure("k1")
	if tr.State("k1") != StateOpen {
		t.Fatalf("5th failure after recovery must trip; got %v", tr.State("k1"))
	}
}
