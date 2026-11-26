package dispatch

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// P0-2 (2026-05-25): finalize budget settle must be idempotent under
// janitor replay. The original audit finding (`finalizer.go` runBudgetSettle
// doc comment) admitted: "DECRBY/INCRBY are NOT idempotent (will
// double-apply on retry). Accepted: rare, bounded, monitored."
//
// "Rare" is a function of pod crash rate × janitor sweep cadence and the
// drift is silent + on real money. The fix: per-reservation HSETNX-based
// claim that guards the IncrBy pair. Tests below pin the invariant.
//
// Failure modes covered:
//   1. Same ledger replayed via runSettle twice → IncrBy must apply exactly
//      once per reservation, not twice.
//   2. Rollback path (no settle, only pending-decrement) → also idempotent.
//   3. Two distinct reservations in one ledger → each claimed independently.

// idempotentFinalizeRedis is a finer-grained fake than asyncFinalizeRedis:
// it actually models HSETNX state (per request_id + reservation idx),
// counts IncrBy calls per (key, delta), and gates Lua scripts so the test
// can drive each phase deterministically.
type idempotentFinalizeRedis struct {
	mu sync.Mutex

	// hsetnxApplied tracks which (applied_hash_key, idx) tuples have been
	// claimed. Mirrors real HSETNX semantics: first SET returns 1; any
	// subsequent SET returns 0.
	hsetnxApplied map[string]map[string]bool

	// incrCalls counts each (key, delta) call so test assertions can prove
	// "exactly once" or "never on replay".
	incrCalls map[string][]int64

	// sets / index mimic the other fakes' surface so the runSettle path
	// (commit Lua, HDel index) doesn't error.
	sets  map[string]string
	index map[string]string

	// finalizedSet flips after the commit Lua runs so the second runSettle
	// observes the "duplicate" claim path (which is the wholesale-replay
	// guard distinct from per-reservation idempotency).
	finalizedSet map[string]bool

	evalCount atomic.Int32
}

func newIdempotentFinalizeRedis() *idempotentFinalizeRedis {
	return &idempotentFinalizeRedis{
		hsetnxApplied: map[string]map[string]bool{},
		incrCalls:     map[string][]int64{},
		sets:          map[string]string{},
		index:         map[string]string{},
		finalizedSet:  map[string]bool{},
	}
}

func (m *idempotentFinalizeRedis) Eval(_ context.Context, script string, keys []string, args ...any) (any, error) {
	m.evalCount.Add(1)
	m.mu.Lock()
	defer m.mu.Unlock()

	switch {
	case strings.Contains(script, "luaClaimReservationApply") || strings.Contains(script, "HSETNX"):
		// Per-reservation HSETNX claim. KEYS[0]=applied_hash, ARGV[0]=idx.
		if len(keys) < 1 || len(args) < 1 {
			return int64(0), nil
		}
		appliedKey := keys[0]
		idx := toString(args[0])
		if m.hsetnxApplied[appliedKey] == nil {
			m.hsetnxApplied[appliedKey] = map[string]bool{}
		}
		if m.hsetnxApplied[appliedKey][idx] {
			return int64(0), nil // already claimed
		}
		m.hsetnxApplied[appliedKey][idx] = true
		return int64(1), nil
	case strings.Contains(script, "GET') then") || strings.Contains(script, "luaFinalizeIdempotencyClaim"):
		// Idempotency claim. Returns "duplicate" only after commit.
		if len(keys) < 1 {
			return "fresh", nil
		}
		if m.finalizedSet[keys[0]] {
			return "duplicate", nil
		}
		return "fresh", nil
	case strings.Contains(script, "luaFinalizeCommit") || strings.Contains(script, "SET', finalized_key"):
		// Commit. Marks finalized + simulates ledger DEL.
		if len(keys) >= 1 {
			m.finalizedSet[keys[0]] = true
		}
		return "settle", nil
	case strings.Contains(script, "luaReleaseLease") || strings.Contains(script, "DEL', lease_key"):
		return int64(1), nil
	}
	// Unknown script — return a neutral value so the test surfaces drift.
	return nil, nil
}

func toString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case int:
		return intToStr(int64(x))
	case int64:
		return intToStr(x)
	}
	return ""
}

func intToStr(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := false
	if n < 0 {
		neg = true
		n = -n
	}
	var buf [20]byte
	pos := len(buf)
	for n > 0 {
		pos--
		buf[pos] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}

func (m *idempotentFinalizeRedis) IncrBy(_ context.Context, key string, delta int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.incrCalls[key] = append(m.incrCalls[key], delta)
	return 0, nil
}

func (m *idempotentFinalizeRedis) incrBySummary() map[string][]int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string][]int64, len(m.incrCalls))
	for k, v := range m.incrCalls {
		out[k] = append([]int64(nil), v...)
	}
	return out
}

// --- noop fillers required by infra.RedisClient ---

func (m *idempotentFinalizeRedis) Set(_ context.Context, key, value string, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sets[key] = value
	return nil
}
func (m *idempotentFinalizeRedis) HSet(_ context.Context, key, field, value string) error {
	if key == finalizePendingLedgerIndexKey {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.index[field] = value
	}
	return nil
}
func (m *idempotentFinalizeRedis) HDel(_ context.Context, key, field string) error {
	if key == finalizePendingLedgerIndexKey {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.index, field)
	}
	return nil
}
func (m *idempotentFinalizeRedis) Get(_ context.Context, _ string) (string, error) {
	return "", infra.ErrRedisNil
}
func (m *idempotentFinalizeRedis) Del(_ context.Context, _ string) error      { return nil }
func (m *idempotentFinalizeRedis) Incr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *idempotentFinalizeRedis) Decr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *idempotentFinalizeRedis) Ping(_ context.Context) error                     { return nil }
func (m *idempotentFinalizeRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *idempotentFinalizeRedis) HGet(_ context.Context, _, _ string) (string, error) {
	return "", nil
}
func (m *idempotentFinalizeRedis) SMembers(_ context.Context, _ string) ([]string, error) {
	return nil, nil
}
func (m *idempotentFinalizeRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return nil, nil
}
func (m *idempotentFinalizeRedis) PTTL(_ context.Context, _ string) (int64, error) { return -1, nil }
func (m *idempotentFinalizeRedis) Expire(_ context.Context, _ string, _ int) error { return nil }
func (m *idempotentFinalizeRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "0-1", nil
}
func (m *idempotentFinalizeRedis) Publish(_ context.Context, _, _ string) error { return nil }
func (m *idempotentFinalizeRedis) Close() error                                  { return nil }

func makeIdempotentSettleLedger(requestID string) *finalizePendingLedger {
	return &finalizePendingLedger{
		RequestID:          requestID,
		QuotaAction:        "settle",
		QuotaSettlement:    "settled",
		TotalTokens:        100,
		FinalizeTTLSeconds: 600,
		BudgetReservations: []model.BudgetReservation{
			{
				PolicyID:            "bp1",
				PendingKey:          "gw2:budget:bp1:2026-05:pending",
				SettledKey:          "gw2:budget:bp1:2026-05:settled",
				Reserved:            42,
				Selected:            true,
				RetentionTTLSeconds: 86400,
			},
		},
	}
}

func TestRunBudgetSettle_IdempotentOnReplay(t *testing.T) {
	// Janitor scenario: gateway pod crashed AFTER Phase 3 IncrBys partially
	// completed but BEFORE Phase 4 set the finalized_key. Janitor reads the
	// ledger, calls runSettle again. With the fix, the per-reservation
	// claim returns 0 (already applied) and IncrBy MUST NOT run a second
	// time.
	redis := newIdempotentFinalizeRedis()
	f := &redisRequestFinalizer{redis: redis}
	f.setAsyncCap(1)
	ledger := makeIdempotentSettleLedger("req-replay-1")

	// First run — Phase 3 applies once.
	f.runSettle(context.Background(), ledger, "settled")

	// Simulate crash by clearing finalizedSet (Phase 4 didn't commit).
	redis.mu.Lock()
	redis.finalizedSet = map[string]bool{}
	redis.mu.Unlock()

	// Janitor replay.
	f.runSettle(context.Background(), ledger, "settled")

	// After both runs combined, each IncrBy key should have been called
	// EXACTLY ONCE. Without the fix, this would be 2.
	summary := redis.incrBySummary()
	pendingCalls := summary["gw2:budget:bp1:2026-05:pending"]
	settledCalls := summary["gw2:budget:bp1:2026-05:settled"]
	if len(pendingCalls) != 1 {
		t.Errorf("pending IncrBy called %d times across replay; want 1 (idempotency violated): %v",
			len(pendingCalls), pendingCalls)
	}
	if len(settledCalls) != 1 {
		t.Errorf("settled IncrBy called %d times across replay; want 1: %v",
			len(settledCalls), settledCalls)
	}
	if len(pendingCalls) == 1 && pendingCalls[0] != -42 {
		t.Errorf("pending delta got %d, want -42", pendingCalls[0])
	}
	if len(settledCalls) == 1 && settledCalls[0] != 100 {
		t.Errorf("settled delta got %d, want 100", settledCalls[0])
	}
}

func TestRunBudgetSettle_RollbackIdempotentOnReplay(t *testing.T) {
	// Rollback path also calls IncrBy pending (negative). Same idempotency
	// concern — replay must NOT double-rollback the pending counter.
	redis := newIdempotentFinalizeRedis()
	f := &redisRequestFinalizer{redis: redis}
	f.setAsyncCap(1)
	ledger := makeIdempotentSettleLedger("req-replay-rollback")
	ledger.QuotaAction = "rollback"
	ledger.QuotaSettlement = "rollback"

	f.runSettle(context.Background(), ledger, "rollback")

	// Simulate crash + janitor replay.
	redis.mu.Lock()
	redis.finalizedSet = map[string]bool{}
	redis.mu.Unlock()
	f.runSettle(context.Background(), ledger, "rollback")

	summary := redis.incrBySummary()
	pendingCalls := summary["gw2:budget:bp1:2026-05:pending"]
	if len(pendingCalls) != 1 {
		t.Errorf("rollback pending IncrBy called %d times across replay; want 1: %v",
			len(pendingCalls), pendingCalls)
	}
	// Rollback path must NOT touch settled.
	if calls := summary["gw2:budget:bp1:2026-05:settled"]; len(calls) != 0 {
		t.Errorf("rollback must not credit settled; got calls %v", calls)
	}
}

func TestRunBudgetSettle_MultipleReservationsClaimedIndependently(t *testing.T) {
	// Two reservations in the same ledger — each must claim its own
	// per-reservation marker. Janitor replay applies only one (whichever
	// claimed succeeds) then crashes; second replay applies the other.
	redis := newIdempotentFinalizeRedis()
	f := &redisRequestFinalizer{redis: redis}
	f.setAsyncCap(1)
	ledger := &finalizePendingLedger{
		RequestID:          "req-multi",
		QuotaAction:        "settle",
		QuotaSettlement:    "settled",
		TotalTokens:        100,
		FinalizeTTLSeconds: 600,
		BudgetReservations: []model.BudgetReservation{
			{
				PolicyID: "bp1", PendingKey: "gw2:budget:bp1:pending",
				SettledKey: "gw2:budget:bp1:settled",
				Reserved:   10, Selected: true,
			},
			{
				PolicyID: "bp2", PendingKey: "gw2:budget:bp2:pending",
				SettledKey: "gw2:budget:bp2:settled",
				Reserved:   25, Selected: true,
			},
		},
	}

	// Both reservations apply on first run.
	f.runSettle(context.Background(), ledger, "settled")
	// Janitor replays — both claims now return 0, neither reservation
	// IncrBys again.
	redis.mu.Lock()
	redis.finalizedSet = map[string]bool{}
	redis.mu.Unlock()
	f.runSettle(context.Background(), ledger, "settled")

	summary := redis.incrBySummary()
	for _, key := range []string{
		"gw2:budget:bp1:pending", "gw2:budget:bp1:settled",
		"gw2:budget:bp2:pending", "gw2:budget:bp2:settled",
	} {
		if calls := summary[key]; len(calls) != 1 {
			t.Errorf("%s called %d times; want exactly 1: %v", key, len(calls), calls)
		}
	}
}

// --- P1-1 (2026-05-25): pipelined ledger write ---
//
// persistFinalizeLedger does SET + HSET on the hot path. Pre-fix: two
// sequential client calls (~2 RTT). Fix: type-assert to
// pipelinedLedgerWriter; if implemented, use single-RTT pipelined
// path. Production *infra.GoRedisClient implements it; tests can opt
// into the fast path via a stub that also implements the interface
// (verified below) or stay on the sequential fallback (verified by
// every other existing test in this file).

type pipelinedLedgerRedis struct {
	*asyncFinalizeRedis
	pipelinedCalls atomic.Int32
	pipelineErr    error
}

func newPipelinedLedgerRedis() *pipelinedLedgerRedis {
	return &pipelinedLedgerRedis{asyncFinalizeRedis: newAsyncFinalizeRedis()}
}

func (p *pipelinedLedgerRedis) SetAndHSetPipelined(ctx context.Context,
	setKey, setVal string, setTTLSec int,
	hashKey, hashField, hashVal string,
) error {
	p.pipelinedCalls.Add(1)
	if p.pipelineErr != nil {
		return p.pipelineErr
	}
	// Mirror what the production impl does at the post-pipeline level —
	// both ops appear to have succeeded, so update both mock maps.
	_ = p.asyncFinalizeRedis.Set(ctx, setKey, setVal, setTTLSec)
	return p.asyncFinalizeRedis.HSet(ctx, hashKey, hashField, hashVal)
}

func TestPersistFinalizeLedger_UsesPipelinedPath_WhenSupported(t *testing.T) {
	r := newPipelinedLedgerRedis()
	ledger := &finalizePendingLedger{
		RequestID:          "req-pipeline-1",
		QuotaAction:        "settle",
		QuotaSettlement:    "settled",
		TotalTokens:        42,
		FinalizeTTLSeconds: 600,
	}
	if err := persistFinalizeLedger(context.Background(), r, ledgerKeyFor(ledger.RequestID), ledger); err != nil {
		t.Fatalf("persistFinalizeLedger: %v", err)
	}
	if got := r.pipelinedCalls.Load(); got != 1 {
		t.Errorf("pipelined path: expected 1 call, got %d (type assertion missed?)", got)
	}
	// Ledger body persisted under the hash-tagged key.
	if _, ok := r.sets[ledgerKeyFor(ledger.RequestID)]; !ok {
		t.Error("pipelined path must still persist the ledger body")
	}
	// Index hash populated.
	if got := r.index[ledger.RequestID]; got != ledgerKeyFor(ledger.RequestID) {
		t.Errorf("pipelined path must still index: index[%q]=%q", ledger.RequestID, got)
	}
}

func TestPersistFinalizeLedger_FallbackPath_WhenUnsupported(t *testing.T) {
	// Plain asyncFinalizeRedis does NOT implement pipelinedLedgerWriter
	// (no SetAndHSetPipelined method). persistFinalizeLedger must fall
	// back to the sequential Set + HSet path so legacy stubs still work.
	r := newAsyncFinalizeRedis()
	ledger := &finalizePendingLedger{
		RequestID:          "req-fallback-1",
		QuotaAction:        "settle",
		QuotaSettlement:    "settled",
		TotalTokens:        42,
		FinalizeTTLSeconds: 600,
	}
	if err := persistFinalizeLedger(context.Background(), r, ledgerKeyFor(ledger.RequestID), ledger); err != nil {
		t.Fatalf("persistFinalizeLedger: %v", err)
	}
	// Sequential Set + HSet path — both maps populated, no pipeline counter.
	if _, ok := r.sets[ledgerKeyFor(ledger.RequestID)]; !ok {
		t.Error("fallback path must call Set")
	}
	if got := r.index[ledger.RequestID]; got != ledgerKeyFor(ledger.RequestID) {
		t.Errorf("fallback path must call HSet on index; got %q", got)
	}
}

func TestPersistFinalizeLedger_PipelineError_Propagated(t *testing.T) {
	// If the pipelined call returns an error, persistFinalizeLedger
	// must propagate it to the caller so the finalize chain logs +
	// defers reconcile rather than silently swallowing.
	r := newPipelinedLedgerRedis()
	r.pipelineErr = errors.New("pipeline-blew-up")
	ledger := &finalizePendingLedger{
		RequestID:          "req-pipeline-err",
		QuotaAction:        "settle",
		QuotaSettlement:    "settled",
		TotalTokens:        42,
		FinalizeTTLSeconds: 600,
	}
	err := persistFinalizeLedger(context.Background(), r, ledgerKeyFor(ledger.RequestID), ledger)
	if err == nil {
		t.Fatal("expected pipeline error to propagate")
	}
	if !strings.Contains(err.Error(), "pipeline-blew-up") {
		t.Errorf("error message: got %q want substring 'pipeline-blew-up'", err.Error())
	}
}

func TestAppliedKeyFor_HashTagShared(t *testing.T) {
	// Hash tag must be identical to ledger / finalized keys so all three
	// land on the same Redis Cluster slot. If a future refactor breaks
	// this, EVAL would CROSSSLOT-fail at runtime — this test catches the
	// drift at build time.
	reqID := "abc-123"
	applied := appliedKeyFor(reqID)
	ledger := ledgerKeyFor(reqID)
	finalized := finalizedKeyFor(reqID)

	tag := "{" + reqID + "}"
	for name, k := range map[string]string{
		"applied":   applied,
		"ledger":    ledger,
		"finalized": finalized,
	} {
		if !strings.Contains(k, tag) {
			t.Errorf("%s key %q missing hash tag %s", name, k, tag)
		}
	}
}
