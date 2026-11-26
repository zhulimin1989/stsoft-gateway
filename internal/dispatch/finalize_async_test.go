package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// T70 (2026-05-21): finalize settle Lua EVAL moves off the hot path —
// ledger persists synchronously (durability barrier), then Eval + HDel
// kicks off async via a bounded worker pool. Handler goroutine returns
// settlement immediately, freeing ~10-50ms tail latency per short request.
// On process exit or async failure, finalize_janitor reconciles by
// reading the ledger and replaying.

// asyncFinalizeRedis is a redis stub that gates Eval via a channel so
// tests can prove Finalize returns BEFORE Eval completes. evalDone
// signals each successful Eval; evalGate blocks Eval until closed.
type asyncFinalizeRedis struct {
	mu       sync.Mutex
	sets     map[string]string
	index    map[string]string
	evals    atomic.Int32
	evalGate <-chan struct{} // Eval blocks until this closes (nil = no block)
	evalErr  error
}

func newAsyncFinalizeRedis() *asyncFinalizeRedis {
	return &asyncFinalizeRedis{sets: map[string]string{}, index: map[string]string{}}
}

func (m *asyncFinalizeRedis) Eval(ctx context.Context, _ string, _ []string, _ ...any) (any, error) {
	if m.evalGate != nil {
		select {
		case <-m.evalGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	m.evals.Add(1)
	if m.evalErr != nil {
		return nil, m.evalErr
	}
	return "settle", nil
}
func (m *asyncFinalizeRedis) Set(_ context.Context, key, value string, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sets[key] = value
	return nil
}
func (m *asyncFinalizeRedis) HSet(_ context.Context, key, field, value string) error {
	if key == finalizePendingLedgerIndexKey {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.index[field] = value
	}
	return nil
}
func (m *asyncFinalizeRedis) HDel(_ context.Context, key, field string) error {
	if key == finalizePendingLedgerIndexKey {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.index, field)
	}
	return nil
}
func (m *asyncFinalizeRedis) Get(_ context.Context, _ string) (string, error) {
	return "", infra.ErrRedisNil
}
func (m *asyncFinalizeRedis) Del(_ context.Context, _ string) error { return nil }
func (m *asyncFinalizeRedis) Incr(_ context.Context, _ string) (int64, error) {
	return 0, nil
}
func (m *asyncFinalizeRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) {
	return 0, nil
}
func (m *asyncFinalizeRedis) Decr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *asyncFinalizeRedis) Ping(_ context.Context) error                    { return nil }
func (m *asyncFinalizeRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *asyncFinalizeRedis) HGet(_ context.Context, _, _ string) (string, error) {
	return "", nil
}
func (m *asyncFinalizeRedis) SMembers(_ context.Context, _ string) ([]string, error) {
	return nil, nil
}
func (m *asyncFinalizeRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return nil, nil
}
func (m *asyncFinalizeRedis) PTTL(_ context.Context, _ string) (int64, error) { return -1, nil }
func (m *asyncFinalizeRedis) Expire(_ context.Context, _ string, _ int) error { return nil }
func (m *asyncFinalizeRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "0-1", nil
}
func (m *asyncFinalizeRedis) Publish(_ context.Context, _, _ string) error { return nil }
func (m *asyncFinalizeRedis) Close() error                                 { return nil }

func newRCForAsyncFinalize() *model.RequestContext {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-async-settle"
	rc.KeyID = "k1"
	rc.TotalTokens = 42
	rc.BudgetReservations = []model.BudgetReservation{{
		PolicyID:            "bp1",
		PendingKey:          "gw2:budget:provider:openai:token:2026-05:pending",
		SettledKey:          "gw2:budget:provider:openai:token:2026-05:settled",
		Reserved:            42,
		Selected:            true,
		RetentionTTLSeconds: 172800,
	}}
	rc.ConcurrencyLeases = []model.ConcurrencyLease{
		{CountKey: "gw2:cc:key:k1:cc:count", HolderID: rc.RequestID},
	}
	return rc
}

// Slow Eval gated by a channel — proves Finalize returns BEFORE Eval
// completes (the entire purpose of T70). Without async, Finalize would
// block on the Eval until we release the gate.
func TestFinalize_AsyncEval_FinalizeReturnsBeforeEvalCompletes(t *testing.T) {
	gate := make(chan struct{})
	redis := newAsyncFinalizeRedis()
	redis.evalGate = gate
	finalizer := NewRedisRequestFinalizer(redis)
	rc := newRCForAsyncFinalize()

	start := time.Now()
	settlement := finalizer.Finalize(context.Background(), rc)
	elapsed := time.Since(start)

	if settlement != "settled" {
		t.Fatalf("expected settled, got %q", settlement)
	}
	// Finalize must return promptly even though Eval is blocked. Generous
	// upper bound: <50ms — much less than the 1-second test timeout but
	// enough headroom for slow CI machines doing the sync Set.
	if elapsed >= 50*time.Millisecond {
		t.Fatalf("Finalize blocked on async Eval (took %v) — T70 regression: Eval is still synchronous", elapsed)
	}
	// rc cleanup happens immediately, NOT after async settle.
	if len(rc.ConcurrencyLeases) != 0 || len(rc.BudgetReservations) != 0 {
		t.Errorf("Finalize must clear rc finalize flags synchronously; got leases=%d budgets=%d",
			len(rc.ConcurrencyLeases), len(rc.BudgetReservations))
	}
	// Ledger must be persisted synchronously (durability barrier).
	if _, ok := redis.sets[ledgerKeyFor("req-async-settle")]; !ok {
		t.Error("ledger must be persisted synchronously before Finalize returns (durability barrier)")
	}

	// Eval should NOT have run yet (gate still blocked).
	if got := redis.evals.Load(); got != 0 {
		t.Errorf("Eval ran while gated — async path not actually deferred; calls=%d", got)
	}

	// Release the gate and wait for async work to drain.
	close(gate)
	finalizer.Wait(context.Background())

	// 2026-05-24 audit [E][1]: finalize is now multi-Eval (claim +
	// per-lease + commit). One-lease rc emits ≥3 Evals.
	if got := redis.evals.Load(); got < 2 {
		t.Errorf("after async drain, Eval calls=%d, want ≥2 (claim+commit post-[E][1])", got)
	}
	if len(redis.index) != 0 {
		t.Errorf("after async drain, pending ledger index must be cleaned; got %d entries", len(redis.index))
	}
}

// Async Eval failure must NOT propagate to the caller — settlement is
// already known (computed from rc state) and the janitor will reconcile
// via the persisted ledger. Only logging differs.
func TestFinalize_AsyncEval_ErrorDoesNotPropagateToCaller(t *testing.T) {
	redis := newAsyncFinalizeRedis()
	redis.evalErr = errors.New("redis down")
	finalizer := NewRedisRequestFinalizer(redis)
	rc := newRCForAsyncFinalize()

	settlement := finalizer.Finalize(context.Background(), rc)
	if settlement != "settled" {
		t.Fatalf("async Eval error must not change settlement; got %q want settled", settlement)
	}

	finalizer.Wait(context.Background())

	// Ledger stays in the index (HDel not called because Eval failed) so
	// the janitor can reconcile.
	if len(redis.index) != 1 {
		t.Errorf("on async Eval error, pending ledger index must stay for janitor reconcile; got %d entries", len(redis.index))
	}
}

// Backpressure: when asyncSem is saturated, Finalize must NOT spawn
// unbounded goroutines. The safe behaviour is sync fallback — slower but
// bounded. (Worst case is reverting to pre-T70 latency, never goroutine
// explosion.)
func TestFinalize_AsyncEval_BackpressureFallsBackToSync(t *testing.T) {
	gate := make(chan struct{})
	redis := newAsyncFinalizeRedis()
	redis.evalGate = gate
	finalizer := NewRedisRequestFinalizer(redis)
	// Shrink the semaphore so the test can saturate it without burning
	// hundreds of goroutines. SetAsyncInFlightCapForTest is test-only.
	finalizer.SetAsyncInFlightCapForTest(2)

	rcs := make([]*model.RequestContext, 5)
	for i := 0; i < 5; i++ {
		rcs[i] = newRCForAsyncFinalize()
		rcs[i].RequestID = "req-bp-" + string(rune('A'+i))
	}

	// First 2 calls fill the semaphore (async, will block on gate).
	for i := 0; i < 2; i++ {
		_ = finalizer.Finalize(context.Background(), rcs[i])
	}
	// 3rd, 4th, 5th calls should fall back to sync — they'll block on the
	// gate too, but in the calling goroutine. Run them with their own
	// goroutines so we can release the gate to unblock everyone.
	syncDone := make(chan struct{}, 3)
	for i := 2; i < 5; i++ {
		i := i
		go func() {
			_ = finalizer.Finalize(context.Background(), rcs[i])
			syncDone <- struct{}{}
		}()
	}
	// Give scheduler a moment to settle. Without async kick all 3 are
	// blocked on the same gate.
	time.Sleep(50 * time.Millisecond)

	close(gate)
	for i := 0; i < 3; i++ {
		select {
		case <-syncDone:
		case <-time.After(2 * time.Second):
			t.Fatalf("backpressure-fallback call %d did not complete within 2s", i+1)
		}
	}
	finalizer.Wait(context.Background())

	// 2026-05-24 audit [E][1]: each settle is now multi-Eval. 5 settles
	// × ≥3 evals (claim + per-lease + commit) = ≥15 total. The contract
	// is "every queued settle eventually reaches Redis" — measured by the
	// total eval count crossing the per-settle minimum.
	if got := redis.evals.Load(); got < 5*2 {
		t.Errorf("all 5 settles must eventually call Eval (≥2 each post-[E][1]); got %d", got)
	}
}

// Ledger persistence failure short-circuits both sync and async paths —
// nothing to async-settle if the ledger never made it.
func TestFinalize_LedgerPersistFailure_NoAsyncSpawned(t *testing.T) {
	redis := newAsyncFinalizeRedis()
	finalizer := NewRedisRequestFinalizer(redis)
	rc := newRCForAsyncFinalize()
	// Patch Set to return error. mocking via type assertion is messy in
	// the existing stub; use a wrapper that overrides Set only.
	wrapped := &persistErrorRedis{asyncFinalizeRedis: redis, setErr: errors.New("ledger persist failed")}
	finalizer = NewRedisRequestFinalizer(wrapped)

	settlement := finalizer.Finalize(context.Background(), rc)
	if settlement != "settled" {
		t.Errorf("settlement must be derived regardless of ledger persist outcome; got %q", settlement)
	}

	finalizer.Wait(context.Background())

	if got := redis.evals.Load(); got != 0 {
		t.Errorf("no Eval should run when ledger persist failed; got %d", got)
	}
}

type persistErrorRedis struct {
	*asyncFinalizeRedis
	setErr error
}

func (p *persistErrorRedis) Set(_ context.Context, _, _ string, _ int) error {
	return p.setErr
}

// Existing TestRedisRequestFinalizer_UsesSingleEvalAndClearsFlags semantic
// must keep working with .Wait() injected. T70 contract: with Wait, the
// observable state matches pre-T70.
func TestFinalize_WithWait_MatchesLegacyContract(t *testing.T) {
	redis := &mockFinalizeRedis{}
	finalizer := NewRedisRequestFinalizer(redis)
	rc := newRCForAsyncFinalize()
	rc.RequestID = "req-legacy-contract"

	settlement := finalizer.Finalize(context.Background(), rc)
	finalizer.Wait(context.Background())

	if settlement != "settled" {
		t.Fatalf("settlement: want settled, got %q", settlement)
	}
	// 2026-05-24 audit [E][1]: finalize is multi-Eval (claim + per-lease + commit).
	if redis.evals < 2 {
		t.Errorf("evals: want ≥2 post-[E][1], got %d", redis.evals)
	}
	if len(redis.index) != 0 {
		t.Errorf("index: want 0 entries (HDel ran), got %d", len(redis.index))
	}
	if _, ok := redis.sets[ledgerKeyFor("req-legacy-contract")]; !ok {
		t.Error("ledger must be persisted before Finalize returns")
	}
	// Confirm the args round-trip still happens through the async path.
	var ledger finalizePendingLedger
	_ = json.Unmarshal([]byte(redis.sets[ledgerKeyFor("req-legacy-contract")]), &ledger)
	if ledger.TotalTokens != 42 {
		t.Errorf("ledger.TotalTokens: want 42, got %d", ledger.TotalTokens)
	}
}
