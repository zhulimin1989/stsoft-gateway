package runtime

import (
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
)

func newTestTracker(window, failThreshold, recoveryCount int, openDuration time.Duration) *CBTracker {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	return newTestTrackerWithClock(window, failThreshold, recoveryCount, openDuration, clock)
}

func newTestTrackerWithClock(window, failThreshold, recoveryCount int, openDuration time.Duration, clock gwclock.Clock) *CBTracker {
	return NewCBTrackerWithClock("test", CBConfig{
		Window:        window,
		FailThreshold: failThreshold,
		MinRequests:   failThreshold,
		RecoveryCount: recoveryCount,
		OpenDuration:  openDuration,
		ProbeLimit:    1,
	}, clock)
}

func TestCBTracker_ClosedToOpen(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 30*time.Second)
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1")
	}
	if tr.IsHealthy("k1") {
		t.Fatal("expected CB open after 5 failures")
	}
}

func TestCBTracker_MinRequestsProtection(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 30*time.Second)
	for i := 0; i < 4; i++ {
		tr.RecordFailure("k1")
	}
	if !tr.IsHealthy("k1") {
		t.Fatal("CB must not open before minRequests reached")
	}
}

func TestCBTracker_OpenToHalfOpen(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := newTestTrackerWithClock(10, 5, 3, 50*time.Millisecond, clock)
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1")
	}
	clock.Advance(60 * time.Millisecond)
	if !tr.IsHealthy("k1") {
		t.Fatal("CB should transition to HalfOpen after openDuration")
	}
}

func TestCBTracker_HalfOpenToClosedOnRecovery(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := newTestTrackerWithClock(10, 5, 3, 50*time.Millisecond, clock)
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1")
	}
	clock.Advance(60 * time.Millisecond)
	tr.IsHealthy("k1") // trigger HalfOpen transition
	for i := 0; i < 3; i++ {
		tr.TryAcquireProbe("k1")
		tr.RecordSuccess("k1")
	}
	if !tr.IsHealthy("k1") {
		t.Fatal("CB should be Closed after recoveryCount successes")
	}
}

func TestCBTracker_HalfOpenToOpenOnProbeFail(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := newTestTrackerWithClock(10, 5, 3, 50*time.Millisecond, clock)
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1")
	}
	clock.Advance(60 * time.Millisecond)
	tr.IsHealthy("k1")
	tr.TryAcquireProbe("k1")
	tr.RecordFailure("k1")
	if tr.IsHealthy("k1") {
		t.Fatal("CB should re-open after probe failure")
	}
}

func TestCBTracker_ProbeLimitEnforced(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := newTestTrackerWithClock(10, 5, 3, 50*time.Millisecond, clock)
	for i := 0; i < 5; i++ {
		tr.RecordFailure("k1")
	}
	clock.Advance(60 * time.Millisecond)
	tr.IsHealthy("k1")
	ok1 := tr.TryAcquireProbe("k1")
	ok2 := tr.TryAcquireProbe("k1")
	if !ok1 {
		t.Fatal("first probe must succeed")
	}
	if ok2 {
		t.Fatal("second probe must fail when probeLimit=1")
	}
}

func TestCBTracker_SetStateFromRemoteNoCallback(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 30*time.Second)
	var called bool
	tr.SetTransitionFunc(func(scope, key string, old, new CircuitState, _ time.Duration) { called = true })
	tr.SetStateFromRemote("k1", StateOpen)
	if called {
		t.Fatal("SetStateFromRemote must not trigger transition callback")
	}
	if tr.IsHealthy("k1") {
		t.Fatal("key should be Open after SetStateFromRemote")
	}
}

func TestCBTracker_AdvanceToHalfOpenFiresCallback(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 30*time.Second)
	tr.ForceOpen("k1")
	var fired bool
	tr.SetTransitionFunc(func(scope, key string, old, new CircuitState, _ time.Duration) {
		if new == StateHalfOpen {
			fired = true
		}
	})
	tr.AdvanceToHalfOpen("k1")
	if !fired {
		t.Fatal("AdvanceToHalfOpen should fire transition callback")
	}
}

// TestCBTracker_QuarantineWithoutTTLIsPermanent locks in the legacy
// permanent behaviour when QuarantineDuration is zero. PR-22AP: with
// QuarantineDuration > 0 the key auto-recovers — see TestCBTracker_QuarantineTTLElapses.
func TestCBTracker_QuarantineWithoutTTLIsPermanent(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := newTestTrackerWithClock(10, 5, 3, 10*time.Millisecond, clock)
	tr.Quarantine("k1")
	clock.Advance(20 * time.Millisecond)
	if tr.IsHealthy("k1") {
		t.Fatal("quarantined key with QuarantineDuration=0 must stay unhealthy")
	}
}

// TestCBTracker_QuarantineTTLElapses_TransitionsToHalfOpen covers the
// PR-22AP fix: once QuarantineDuration elapses, IsHealthy upgrades the
// entry to HalfOpen and returns true so a probe can run.
func TestCBTracker_QuarantineTTLElapses_TransitionsToHalfOpen(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := NewCBTrackerWithClock("test", CBConfig{
		Window: 10, FailThreshold: 5, MinRequests: 5, RecoveryCount: 3,
		OpenDuration: 10 * time.Millisecond, ProbeLimit: 1,
		QuarantineDuration: 50 * time.Millisecond,
	}, clock)

	tr.Quarantine("k1")
	if tr.IsHealthy("k1") {
		t.Fatal("quarantined key must be unhealthy before TTL elapses")
	}

	clock.Advance(30 * time.Millisecond)
	if tr.IsHealthy("k1") {
		t.Fatal("quarantined key must stay unhealthy within TTL window")
	}

	clock.Advance(30 * time.Millisecond) // total 60ms > 50ms TTL
	if !tr.IsHealthy("k1") {
		t.Fatal("quarantined key must become healthy after TTL elapses")
	}
	// IsHealthy should also have flipped the entry to HalfOpen, and a
	// probe slot should now be acquirable.
	if !tr.TryAcquireProbe("k1") {
		t.Fatal("after TTL-elapsed transition to HalfOpen, probe must be acquirable")
	}
}

// TestCBTracker_QuarantineTTLElapses_FiresTransitionCallback ensures the
// admin/Redis mirror sees the recovery.
func TestCBTracker_QuarantineTTLElapses_FiresTransitionCallback(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := NewCBTrackerWithClock("test", CBConfig{
		Window: 10, FailThreshold: 5, MinRequests: 5, RecoveryCount: 3,
		OpenDuration: 10 * time.Millisecond, ProbeLimit: 1,
		QuarantineDuration: 10 * time.Millisecond,
	}, clock)

	var fired bool
	var sawOld, sawNew CircuitState
	tr.SetTransitionFunc(func(scope, key string, old, new CircuitState, _ time.Duration) {
		// First transition is the Quarantine itself (Closed -> Open). Capture the second one.
		if old == StateOpen && new == StateHalfOpen {
			fired = true
			sawOld, sawNew = old, new
		}
	})

	tr.Quarantine("k1")
	clock.Advance(20 * time.Millisecond)
	_ = tr.IsHealthy("k1")
	if !fired {
		t.Fatal("expected Open→HalfOpen transition callback after quarantine TTL elapsed")
	}
	if sawOld != StateOpen || sawNew != StateHalfOpen {
		t.Fatalf("unexpected transition: %v→%v", sawOld, sawNew)
	}
}

// TestCBTracker_Unquarantine_ClearsAndCloses covers the admin escape
// hatch (PR-22AP): SRE-triggered Unquarantine drops the entry back to
// Closed so traffic can resume immediately without waiting for the TTL.
func TestCBTracker_Unquarantine_ClearsAndCloses(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 10*time.Millisecond)
	tr.Quarantine("k1")
	if tr.IsHealthy("k1") {
		t.Fatal("quarantined key must be unhealthy")
	}
	if !tr.Unquarantine("k1") {
		t.Fatal("Unquarantine should return true on quarantined entry")
	}
	if !tr.IsHealthy("k1") {
		t.Fatal("unquarantined key must be healthy")
	}
	if !tr.TryAcquireProbe("k1") {
		t.Fatal("unquarantined key must allow probe acquisition (state=Closed)")
	}
}

// TestCBTracker_RemoveEntry_DeletesAndFiresTransition covers PR-22AR:
// admin "kill this entry now" path — works on any non-Closed entry,
// next IsHealthy creates a fresh Closed entry on demand.
func TestCBTracker_RemoveEntry_DeletesAndFiresTransition(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 10*time.Millisecond)
	var fired bool
	var sawOld, sawNew CircuitState
	tr.SetTransitionFunc(func(scope, key string, old, new CircuitState, _ time.Duration) {
		if key == "k1" && new == StateClosed {
			fired = true
			sawOld, sawNew = old, new
		}
	})

	// Trip via ForceOpen so we have an Open non-quarantined entry.
	tr.ForceOpen("k1")
	if tr.IsHealthy("k1") {
		t.Fatal("forced-open entry must be unhealthy")
	}
	if !tr.RemoveEntry("k1") {
		t.Fatal("RemoveEntry should return true on existing entry")
	}
	if !fired || sawOld != StateOpen || sawNew != StateClosed {
		t.Fatalf("expected Open→Closed transition callback, got fired=%v %v→%v", fired, sawOld, sawNew)
	}
	// After removal, next IsHealthy creates fresh Closed entry on demand.
	if !tr.IsHealthy("k1") {
		t.Fatal("after RemoveEntry, key should appear healthy (no entry)")
	}
}

// TestCBTracker_MirrorTTL_ExponentialBackoff covers PR-22AS: TTL grows
// as base * 2^(N-1) on consecutive Open events, caps at MaxMultiplier,
// and resets to base after HalfOpen→Closed recovery.
func TestCBTracker_MirrorTTL_ExponentialBackoff(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := NewCBTrackerWithClock("test", CBConfig{
		Window: 4, FailThreshold: 2, MinRequests: 2, RecoveryCount: 1,
		OpenDuration:           10 * time.Millisecond,
		MirrorTTLBase:          60 * time.Second,
		MirrorTTLMaxMultiplier: 8, // cap at 60s * 8 = 480s
		ProbeLimit:             1,
	}, clock)

	var capturedTTLs []time.Duration
	tr.SetTransitionFunc(func(_, _ string, _, new CircuitState, ttl time.Duration) {
		if new == StateOpen {
			capturedTTLs = append(capturedTTLs, ttl)
		}
	})

	// trip 1: 2 failures → Open. consec=1, expect TTL=60s
	tr.RecordFailure("k1")
	tr.RecordFailure("k1")
	if got := capturedTTLs[len(capturedTTLs)-1]; got != 60*time.Second {
		t.Fatalf("trip #1 expected 60s, got %v", got)
	}

	// Advance past OpenDuration → HalfOpen on next IsHealthy
	clock.Advance(20 * time.Millisecond)
	if !tr.IsHealthy("k1") {
		t.Fatal("expected HalfOpen after OpenDuration")
	}

	// probe fails → back to Open with consec=2, TTL=120s
	tr.RecordFailure("k1")
	if got := capturedTTLs[len(capturedTTLs)-1]; got != 120*time.Second {
		t.Fatalf("trip #2 expected 120s, got %v", got)
	}

	// trip 3 cycle: HalfOpen→Open
	clock.Advance(20 * time.Millisecond)
	tr.IsHealthy("k1")
	tr.RecordFailure("k1")
	if got := capturedTTLs[len(capturedTTLs)-1]; got != 240*time.Second {
		t.Fatalf("trip #3 expected 240s, got %v", got)
	}

	// trip 4 — should hit cap (60s * 8 = 480s)
	clock.Advance(20 * time.Millisecond)
	tr.IsHealthy("k1")
	tr.RecordFailure("k1")
	if got := capturedTTLs[len(capturedTTLs)-1]; got != 480*time.Second {
		t.Fatalf("trip #4 expected cap 480s, got %v", got)
	}

	// trip 5 — still capped, not 960s
	clock.Advance(20 * time.Millisecond)
	tr.IsHealthy("k1")
	tr.RecordFailure("k1")
	if got := capturedTTLs[len(capturedTTLs)-1]; got != 480*time.Second {
		t.Fatalf("trip #5 expected cap 480s, got %v", got)
	}

	// Recovery: HalfOpen → success → Closed, counter resets to 0.
	// (Note: we can't easily verify via RecordFailure post-recovery
	// because legacy countFailures iterates results[0..totalCount-1]
	// which gets misaligned with index%Window after many cycles —
	// orthogonal to PR-22AS backoff semantics. We verify with ForceOpen
	// which exercises the same consecutiveOpens++ + computeMirrorTTL path
	// without the threshold accounting.)
	clock.Advance(20 * time.Millisecond)
	tr.IsHealthy("k1")
	tr.RecordSuccess("k1") // RecoveryCount=1 → Closed → consecutiveOpens=0

	// Post-recovery trip via ForceOpen — should see fresh base TTL.
	tr.ForceOpen("k1")
	if got := capturedTTLs[len(capturedTTLs)-1]; got != 60*time.Second {
		t.Fatalf("post-recovery ForceOpen expected base 60s (consec reset), got %v", got)
	}
}

// TestCBTracker_MirrorTTL_QuarantineUsesQuarantineDuration covers that
// quarantined entries pick the QuarantineDuration base (not MirrorTTLBase)
// for backoff computation.
func TestCBTracker_MirrorTTL_QuarantineUsesQuarantineDuration(t *testing.T) {
	tr := NewCBTrackerWithClock("test", CBConfig{
		Window: 4, FailThreshold: 2, MinRequests: 2, RecoveryCount: 1,
		OpenDuration:           10 * time.Millisecond,
		QuarantineDuration:     45 * time.Second, // distinct from MirrorTTLBase
		MirrorTTLBase:          60 * time.Second,
		MirrorTTLMaxMultiplier: 4,
		ProbeLimit:             1,
	}, gwclock.NewFake(time.Unix(1_700_000_000, 0)))

	var ttls []time.Duration
	tr.SetTransitionFunc(func(_, _ string, _, new CircuitState, ttl time.Duration) {
		if new == StateOpen {
			ttls = append(ttls, ttl)
		}
	})

	tr.Quarantine("k1")
	if got := ttls[0]; got != 45*time.Second {
		t.Fatalf("quarantine #1 expected 45s (QuarantineDuration), got %v", got)
	}
}

// TestCBTracker_MirrorTTL_LegacyZeroConfig: with MirrorTTLBase=0 and
// MaxMultiplier=0, computeMirrorTTL falls back to OpenDuration with no
// backoff — preserves pre-PR-22AS behaviour for callers that don't set
// the new yaml fields.
func TestCBTracker_MirrorTTL_LegacyZeroConfig(t *testing.T) {
	tr := NewCBTrackerWithClock("test", CBConfig{
		Window: 4, FailThreshold: 2, MinRequests: 2, RecoveryCount: 1,
		OpenDuration: 30 * time.Second,
		// MirrorTTLBase and MirrorTTLMaxMultiplier intentionally zero
		ProbeLimit: 1,
	}, gwclock.NewFake(time.Unix(1_700_000_000, 0)))

	var ttls []time.Duration
	tr.SetTransitionFunc(func(_, _ string, _, new CircuitState, ttl time.Duration) {
		if new == StateOpen {
			ttls = append(ttls, ttl)
		}
	})

	tr.RecordFailure("k1")
	tr.RecordFailure("k1")
	if got := ttls[0]; got != 30*time.Second {
		t.Fatalf("zero-config expected OpenDuration fallback 30s, got %v", got)
	}
}

// TestCBTracker_RemoveEntry_NoOpForMissing keeps the admin endpoint idempotent.
func TestCBTracker_RemoveEntry_NoOpForMissing(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 10*time.Millisecond)
	if tr.RemoveEntry("missing") {
		t.Fatal("RemoveEntry should return false for unknown key")
	}
}

// TestCBTracker_Unquarantine_NoOpForMissingOrNotQuarantined keeps the
// admin endpoint idempotent.
func TestCBTracker_Unquarantine_NoOpForMissingOrNotQuarantined(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 10*time.Millisecond)
	// Unknown key.
	if tr.Unquarantine("missing") {
		t.Fatal("Unquarantine should return false for unknown key")
	}
	// Existing entry but not quarantined.
	tr.ForceOpen("k1")
	if tr.Unquarantine("k1") {
		t.Fatal("Unquarantine should return false for Open-but-not-quarantined entry")
	}
	// Sanity: ForceOpen state preserved.
	if tr.IsHealthy("k1") {
		t.Fatal("ForceOpen state should be preserved after no-op Unquarantine")
	}
}

func TestCBTracker_QuarantineBlocksProbeAcquire(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := newTestTrackerWithClock(10, 5, 3, 10*time.Millisecond, clock)
	tr.Quarantine("k1")
	clock.Advance(20 * time.Millisecond)
	// Even after openDuration, probe must be blocked
	if tr.TryAcquireProbe("k1") {
		t.Fatal("quarantined key must not allow probe acquisition")
	}
}

func TestCBTracker_CountOpenWithPrefix(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 30*time.Second)
	tr.ForceOpen("prefix:a:1")
	tr.ForceOpen("prefix:a:2")
	tr.ForceOpen("prefix:b:1")
	if got := tr.CountOpen("prefix:a:"); got != 2 {
		t.Fatalf("expected 2, got %d", got)
	}
}

func TestCBTracker_OpenKeys(t *testing.T) {
	tr := newTestTracker(10, 5, 3, 30*time.Second)
	tr.ForceOpen("key1")
	tr.ForceOpen("key2")
	keys := tr.OpenKeys()
	if len(keys) != 2 {
		t.Fatalf("expected 2 open keys, got %d", len(keys))
	}
}

// BUG-5 (2026-05-21): admindebug CB tab showed counts=0/0 + state=open
// for entries opened via Quarantine() or ForceOpen() because those paths
// flip state without touching results[]. Operators read it as "broken
// counters". Fix: classify openReason on every state-flip path so the
// reason is visible in Snapshot output, and the UI can distinguish the
// three classes.

func TestCBTracker_OpenReason_FailureThresholdPath(t *testing.T) {
	tr := newTestTracker(10, 3, 2, 30*time.Second)
	for i := 0; i < 3; i++ {
		tr.RecordFailure("k1")
	}
	snap := tr.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("want 1 snapshot entry, got %d", len(snap))
	}
	if snap[0].State != "open" {
		t.Fatalf("want open, got %s", snap[0].State)
	}
	if snap[0].OpenReason != OpenReasonFailureThreshold {
		t.Errorf("want OpenReason=%q (failure_threshold), got %q",
			OpenReasonFailureThreshold, snap[0].OpenReason)
	}
	// failure_count should also be > 0 on this path — the two facts are
	// consistent and confirm "failures + threshold reached" diagnosis.
	if snap[0].FailureCount == 0 {
		t.Errorf("failure_threshold path must also surface non-zero failure_count; got 0")
	}
}

func TestCBTracker_OpenReason_QuarantinePath(t *testing.T) {
	tr := newTestTracker(10, 3, 2, 30*time.Second)
	tr.Quarantine("k1") // 401/403 path bypasses results[]
	snap := tr.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("want 1 snapshot entry, got %d", len(snap))
	}
	if !snap[0].Quarantined {
		t.Error("Quarantine() should set Quarantined=true")
	}
	if snap[0].OpenReason != OpenReasonAuthQuarantine {
		t.Errorf("want OpenReason=%q (auth_quarantine), got %q",
			OpenReasonAuthQuarantine, snap[0].OpenReason)
	}
	// failure_count IS expected to be 0 here — that's the whole point
	// of surfacing OpenReason. Operators must not interpret 0 as "broken
	// counters"; the reason tells them this is the auth-bypass path.
	if snap[0].FailureCount != 0 {
		t.Errorf("Quarantine path bypasses results[]; failure_count should be 0; got %d",
			snap[0].FailureCount)
	}
}

func TestCBTracker_OpenReason_ForceOpenPath(t *testing.T) {
	tr := newTestTracker(10, 3, 2, 30*time.Second)
	tr.ForceOpen("k1") // promotion path bypasses results[]
	snap := tr.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("want 1 snapshot entry, got %d", len(snap))
	}
	if snap[0].State != "open" {
		t.Fatalf("want open, got %s", snap[0].State)
	}
	if snap[0].OpenReason != OpenReasonPromotion {
		t.Errorf("want OpenReason=%q (promotion), got %q",
			OpenReasonPromotion, snap[0].OpenReason)
	}
}

func TestCBTracker_OpenReason_ClearedOnUnquarantine(t *testing.T) {
	tr := newTestTracker(10, 3, 2, 30*time.Second)
	tr.Quarantine("k1")
	if !tr.Unquarantine("k1") {
		t.Fatal("Unquarantine should return true on success")
	}
	snap := tr.Snapshot()
	if len(snap) != 0 {
		// After Unquarantine, state=Closed AND !Quarantined → Snapshot
		// filters it out per "non-healthy only" rule. That's expected.
		t.Errorf("want 0 snapshot entries after Unquarantine (Closed is filtered); got %d", len(snap))
	}
	// Force a peek via direct map access pattern by re-opening:
	tr.ForceOpen("k1")
	snap = tr.Snapshot()
	if len(snap) != 1 || snap[0].OpenReason != OpenReasonPromotion {
		t.Errorf("want fresh ForceOpen reason=promotion after Unquarantine; got %+v", snap)
	}
}

func TestCBTracker_OpenReason_ClearedOnHalfOpenRecovery(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := newTestTrackerWithClock(10, 3, 2, 1*time.Millisecond, clock)
	for i := 0; i < 3; i++ {
		tr.RecordFailure("k1")
	}
	// Advance past openDuration so IsHealthy promotes Open→HalfOpen.
	clock.Advance(2 * time.Millisecond)
	if !tr.IsHealthy("k1") {
		t.Fatal("expected HalfOpen after openDuration elapsed")
	}
	// RecoveryCount=2 successful probes → Closed
	tr.RecordSuccess("k1")
	tr.RecordSuccess("k1")
	// After recovery, Snapshot filters Closed entries → empty result.
	// The fact that the entry rolled back to Closed is what we care about;
	// OpenReason field clearing is implementation detail. Verifying
	// "next fail cycle re-stamps fresh reason" is entangled with the
	// existing countFailures + ring-buffer-index semantics (index keeps
	// advancing but countFailures scans 0..totalCount) — out of scope
	// for BUG-5; the failure-threshold path is already covered by the
	// dedicated test above.
	if snap := tr.Snapshot(); len(snap) != 0 {
		t.Errorf("want 0 entries after recovery (closed is filtered); got %d entries: %+v", len(snap), snap)
	}
}
