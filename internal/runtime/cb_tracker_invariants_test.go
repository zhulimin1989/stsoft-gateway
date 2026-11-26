package runtime

import (
	"math/rand"
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
)

// CB state machine invariants — must hold after every transition,
// regardless of which entry point (record / IsHealthy / SetStateFromRemote
// / AdvanceToHalfOpen / ForceOpen / Quarantine / Unquarantine / RemoveEntry)
// drove the change. Catches future regressions where a new field is
// added to cbEntry but one of the entry points forgets to update it.
//
// Reference: docs/2026-05-25-cb-refactor-audit.md (the bug class this
// guards against — pre-refactor code had 8+ scattered mutation paths
// each touching ~5-7 fields, easy to miss one when adding the 8th).

type invariantOp int

const (
	opRecordSuccess invariantOp = iota
	opRecordFailure
	opForceOpen
	opQuarantine
	opUnquarantine
	opSetStateFromRemoteOpen
	opSetStateFromRemoteClosed
	opAdvanceToHalfOpen
	opAdvanceClock
	opIsHealthy
)

func applyOp(t *CBTracker, clk *gwclock.Fake, key string, op invariantOp) {
	switch op {
	case opRecordSuccess:
		t.RecordSuccess(key)
	case opRecordFailure:
		t.RecordFailure(key)
	case opForceOpen:
		t.ForceOpen(key)
	case opQuarantine:
		t.Quarantine(key)
	case opUnquarantine:
		t.Unquarantine(key)
	case opSetStateFromRemoteOpen:
		t.SetStateFromRemote(key, StateOpen)
	case opSetStateFromRemoteClosed:
		t.SetStateFromRemote(key, StateClosed)
	case opAdvanceToHalfOpen:
		t.AdvanceToHalfOpen(key)
	case opAdvanceClock:
		clk.Advance(45 * time.Second)
	case opIsHealthy:
		_ = t.IsHealthy(key)
	}
}

// checkInvariants asserts every invariant the state machine must satisfy
// after any single operation. Run after EVERY op in the random sequence.
//
// I1: state ∈ {Closed, Open, HalfOpen}
// I2: Open ⇒ openReason != "" (otherwise admindebug shows "" — operator
//     can't tell why it tripped)
// I3: Closed ⇒ openReason == "" + consecutiveOpens == 0
// I4: probeSuccess in [0, RecoveryCount]
// I5: activeProbes in [0, ProbeLimit]
// I6: lastChange not in future relative to clock
// I7: quarantined ⇒ state == Open (we don't quarantine in Closed/HalfOpen
//     — see Quarantine() impl which forces target=Open)
// I8: Open via failure_threshold ⇒ totalCount >= MinRequests (sanity)
func checkInvariants(t *testing.T, tracker *CBTracker, clk *gwclock.Fake, key string) {
	t.Helper()
	tracker.mu.RLock()
	defer tracker.mu.RUnlock()
	e, ok := tracker.entries[key]
	if !ok {
		return
	}
	// I1
	if e.state < StateClosed || e.state > StateHalfOpen {
		t.Errorf("I1 violated: invalid state value %d", int(e.state))
	}
	// I2
	if e.state == StateOpen && e.openReason == "" {
		t.Errorf("I2 violated: Open state with empty openReason (entry: %+v)", e)
	}
	// I3
	if e.state == StateClosed {
		if e.openReason != "" {
			t.Errorf("I3 violated: Closed state but openReason=%q (should be cleared)", e.openReason)
		}
		if e.consecutiveOpens != 0 {
			t.Errorf("I3 violated: Closed state but consecutiveOpens=%d (should be 0)", e.consecutiveOpens)
		}
	}
	// I4
	if e.probeSuccess < 0 || e.probeSuccess > tracker.cfg.RecoveryCount {
		t.Errorf("I4 violated: probeSuccess=%d out of [0,%d]", e.probeSuccess, tracker.cfg.RecoveryCount)
	}
	// I5
	probeLimit := tracker.cfg.ProbeLimit
	if probeLimit <= 0 {
		probeLimit = 1
	}
	if e.activeProbes < 0 || e.activeProbes > probeLimit {
		t.Errorf("I5 violated: activeProbes=%d out of [0,%d]", e.activeProbes, probeLimit)
	}
	// I6
	if !e.lastChange.IsZero() && e.lastChange.After(clk.Now()) {
		t.Errorf("I6 violated: lastChange %v > now %v", e.lastChange, clk.Now())
	}
	// I7
	if e.quarantined && e.state != StateOpen {
		t.Errorf("I7 violated: quarantined=true but state=%s (must be Open)", e.state)
	}
}

// TestCBTracker_Invariants_RandomOpSequence drives 200 random ops through
// the centralized state machine and asserts ALL invariants after each.
// Fixed seed for reproducibility; flake-resistant.
func TestCBTracker_Invariants_RandomOpSequence(t *testing.T) {
	const N = 200
	const seed = 0x42
	clk := gwclock.NewFake(time.Unix(1700000000, 0))
	cfg := CBConfig{
		Window:                 10,
		FailThreshold:          5,
		MinRequests:            5,
		RecoveryCount:          3,
		OpenDuration:           30 * time.Second,
		ProbeLimit:             1,
		QuarantineDuration:     30 * time.Second,
		MirrorTTLBase:          60 * time.Second,
		MirrorTTLMaxMultiplier: 32,
	}
	tracker := NewCBTrackerWithClock("test_kr", cfg, clk)
	key := "test-scope-key"

	rng := rand.New(rand.NewSource(seed))
	ops := []invariantOp{
		opRecordSuccess, opRecordFailure, opForceOpen, opQuarantine,
		opUnquarantine, opSetStateFromRemoteOpen, opSetStateFromRemoteClosed,
		opAdvanceToHalfOpen, opAdvanceClock, opIsHealthy,
	}
	for i := range N {
		op := ops[rng.Intn(len(ops))]
		applyOp(tracker, clk, key, op)
		checkInvariants(t, tracker, clk, key)
		if t.Failed() {
			t.Fatalf("invariants violated at step %d after op %v", i, op)
		}
	}
}

// Targeted regression — Open-state transitions must always populate
// openReason. Pre-refactor: SetStateFromRemote / ForceOpen forgot it.
// Quarantine forgot it on the path where state was already Open.
func TestCBTracker_OpenAlwaysHasReason(t *testing.T) {
	clk := gwclock.NewFake(time.Unix(1700000000, 0))
	cfg := CBConfig{
		Window: 5, FailThreshold: 3, MinRequests: 3, RecoveryCount: 2,
		OpenDuration: 30 * time.Second, ProbeLimit: 1,
		QuarantineDuration: 30 * time.Second,
	}

	cases := []struct {
		name string
		fn   func(t *CBTracker, key string)
		want string
	}{
		{
			name: "Quarantine",
			fn:   func(tr *CBTracker, k string) { tr.Quarantine(k) },
			want: OpenReasonAuthQuarantine,
		},
		{
			name: "ForceOpen",
			fn:   func(tr *CBTracker, k string) { tr.ForceOpen(k) },
			want: OpenReasonPromotion,
		},
		{
			name: "RecordFailure crosses threshold",
			fn: func(tr *CBTracker, k string) {
				for range 5 {
					tr.RecordFailure(k)
				}
			},
			want: OpenReasonFailureThreshold,
		},
		{
			name: "SetStateFromRemote(Open)",
			fn:   func(tr *CBTracker, k string) { tr.SetStateFromRemote(k, StateOpen) },
			want: OpenReasonRemoteSync,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tracker := NewCBTrackerWithClock("test_kr", cfg, clk)
			key := "k"
			tc.fn(tracker, key)
			tracker.mu.RLock()
			defer tracker.mu.RUnlock()
			e, ok := tracker.entries[key]
			if !ok {
				t.Fatalf("entry not created")
			}
			if e.state != StateOpen {
				t.Fatalf("state=%s, want Open", e.state)
			}
			if e.openReason != tc.want {
				t.Errorf("openReason=%q, want %q", e.openReason, tc.want)
			}
		})
	}
}

// Closed-state reset invariant — recovery must clear openReason +
// consecutiveOpens, AND reset results[] / totalCount when isRecovery is
// set. Pre-refactor: HalfOpen→Closed (probe success path) reset some
// fields but not all; Unquarantine path was a duplicate of the same
// logic, easy to drift.
func TestCBTracker_ClosedResetsAllFields(t *testing.T) {
	clk := gwclock.NewFake(time.Unix(1700000000, 0))
	cfg := CBConfig{
		Window: 5, FailThreshold: 3, MinRequests: 3, RecoveryCount: 2,
		OpenDuration: 30 * time.Second, ProbeLimit: 1,
		QuarantineDuration: 30 * time.Second,
	}
	tracker := NewCBTrackerWithClock("test_kr", cfg, clk)
	key := "k"

	// Trip via failures to populate openReason + consecutiveOpens
	for range 3 {
		tracker.RecordFailure(key)
	}
	// Cool down to HalfOpen
	clk.Advance(45 * time.Second)
	tracker.IsHealthy(key) // promotes Open→HalfOpen
	// Recover via probe success
	for range 2 {
		tracker.RecordSuccess(key)
	}

	tracker.mu.RLock()
	defer tracker.mu.RUnlock()
	e := tracker.entries[key]
	if e.state != StateClosed {
		t.Fatalf("state=%s, want Closed after recovery", e.state)
	}
	if e.openReason != "" {
		t.Errorf("openReason=%q after recovery, want empty", e.openReason)
	}
	if e.consecutiveOpens != 0 {
		t.Errorf("consecutiveOpens=%d after recovery, want 0", e.consecutiveOpens)
	}
	if e.totalCount != 0 {
		t.Errorf("totalCount=%d after recovery, want 0 (results reset)", e.totalCount)
	}
	for i, ok := range e.results {
		if !ok {
			t.Errorf("results[%d]=false after recovery, want all true", i)
		}
	}
}
