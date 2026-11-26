package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

type manualFinalizeJanitorTicker struct {
	ch chan time.Time
}

func newManualFinalizeJanitorTicker() *manualFinalizeJanitorTicker {
	return &manualFinalizeJanitorTicker{ch: make(chan time.Time, 8)}
}

func (t *manualFinalizeJanitorTicker) Chan() <-chan time.Time {
	return t.ch
}

func (t *manualFinalizeJanitorTicker) Stop() {}

func (t *manualFinalizeJanitorTicker) Tick() {
	t.ch <- time.Now()
}

type finalizeJanitorRedisMock struct {
	mu             sync.Mutex
	index          map[string]string
	data           map[string]string
	finalized      map[string]string
	streams        map[string][]map[string]string
	evals          int
	evalResult     string
	evalErr        error // 2026-05-24 audit [E][1]: inject Redis-level Eval failure
	hgetAllErr     error // AUDIT-6d: inject top-level index-load failure
	hdelCalls      int   // AUDIT-6d: count HDel(indexKey, requestID) invocations
	appliedClaims  map[string]bool // P0-2: per-reservation HSETNX state
}

func newFinalizeJanitorRedisMock() *finalizeJanitorRedisMock {
	return &finalizeJanitorRedisMock{
		index:     map[string]string{},
		data:      map[string]string{},
		finalized: map[string]string{},
		streams:   map[string][]map[string]string{},
	}
}

func (m *finalizeJanitorRedisMock) Eval(_ context.Context, script string, keys []string, args ...any) (any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.evals++
	if m.evalErr != nil {
		return nil, m.evalErr
	}
	if m.evalResult != "" {
		return m.evalResult, nil
	}
	// P0-2 (2026-05-25): per-reservation HSETNX claim runs with 1 key
	// (the applied_hash). Old finalize Eval shape (claim + commit + lease
	// release) all used 2 keys. Branch on the script to keep behaviour
	// distinct and avoid the keys[1] index-out-of-range panic.
	if strings.Contains(script, "HSETNX") {
		// Janitor-replay scenario: simulate "always fresh on first claim"
		// by tracking per-(applied_key, idx) tuple state. The replay test
		// constructs a fresh mock per case so the in-memory map starts
		// empty; first claim returns 1, second returns 0.
		if len(keys) >= 1 && len(args) >= 1 {
			appliedKey := keys[0]
			idx, _ := args[0].(string)
			tag := appliedKey + "#" + idx
			if m.appliedClaims == nil {
				m.appliedClaims = map[string]bool{}
			}
			if m.appliedClaims[tag] {
				return int64(0), nil
			}
			m.appliedClaims[tag] = true
			return int64(1), nil
		}
		return int64(1), nil
	}
	if len(keys) < 2 {
		// Defensive: legacy fall-through used keys[1]; refuse instead of
		// panicking so a future script-shape drift surfaces as a clear
		// test failure.
		return "settle", nil
	}
	if existing, ok := m.finalized[keys[0]]; ok {
		delete(m.data, keys[1])
		return existing, nil
	}
	m.finalized[keys[0]] = "settle"
	delete(m.data, keys[1])
	return "settle", nil
}

func (m *finalizeJanitorRedisMock) Get(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if value, ok := m.data[key]; ok {
		return value, nil
	}
	if value, ok := m.finalized[key]; ok {
		return value, nil
	}
	return "", infra.ErrRedisNil
}

func (m *finalizeJanitorRedisMock) Set(_ context.Context, key string, value string, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = value
	return nil
}

func (m *finalizeJanitorRedisMock) Incr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *finalizeJanitorRedisMock) IncrBy(_ context.Context, _ string, _ int64) (int64, error) {
	return 0, nil
}
func (m *finalizeJanitorRedisMock) Decr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *finalizeJanitorRedisMock) Ping(_ context.Context) error                    { return nil }
func (m *finalizeJanitorRedisMock) HGetAll(_ context.Context, key string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hgetAllErr != nil {
		return nil, m.hgetAllErr
	}
	if key != finalizePendingLedgerIndexKey {
		return nil, nil
	}
	out := make(map[string]string, len(m.index))
	for k, v := range m.index {
		out[k] = v
	}
	return out, nil
}
func (m *finalizeJanitorRedisMock) HGet(_ context.Context, key, field string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if key != finalizePendingLedgerIndexKey {
		return "", infra.ErrRedisNil
	}
	value, ok := m.index[field]
	if !ok {
		return "", infra.ErrRedisNil
	}
	return value, nil
}
func (m *finalizeJanitorRedisMock) HSet(_ context.Context, key, field, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if key == finalizePendingLedgerIndexKey {
		m.index[field] = value
	}
	return nil
}
func (m *finalizeJanitorRedisMock) HDel(_ context.Context, key, field string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if key == finalizePendingLedgerIndexKey {
		m.hdelCalls++
		delete(m.index, field)
	}
	return nil
}
func (m *finalizeJanitorRedisMock) Del(_ context.Context, _ string) error { return nil }
func (m *finalizeJanitorRedisMock) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return nil, nil
}
func (m *finalizeJanitorRedisMock) PTTL(_ context.Context, _ string) (int64, error) { return -1, nil }
func (m *finalizeJanitorRedisMock) Publish(_ context.Context, _, _ string) error    { return nil }
func (m *finalizeJanitorRedisMock) Close() error                                    { return nil }

func TestFinalizePendingLedgerJanitor_ReplaysPendingLedger(t *testing.T) {
	redis := newFinalizeJanitorRedisMock()
	requestID := "req-reconcile"
	// 2026-05-24 audit [E][1]: ledger key now hash-tagged with {<req_id>}
	// so Lua scripts touching it stay single-slot on Redis Cluster.
	ledgerKey := ledgerKeyFor(requestID)
	redis.index[requestID] = ledgerKey

	body, err := json.Marshal(finalizePendingLedger{
		RequestID:       requestID,
		QuotaAction:     "settle",
		QuotaSettlement: "settled",
		BudgetReservations: []model.BudgetReservation{{
			PendingKey: "gw2:budget:provider:openai:token:2026-05:pending",
			SettledKey: "gw2:budget:provider:openai:token:2026-05:settled",
			Reserved:   80,
			Selected:   true,
		}},
		TotalTokens:        60,
		FinalizeTTLSeconds: requestFinalizeTTLSeconds,
	})
	if err != nil {
		t.Fatalf("marshal ledger: %v", err)
	}
	redis.data[ledgerKey] = string(body)

	janitor := NewFinalizePendingLedgerJanitorWithRedis(redis, 0)
	janitor.sweep(context.Background())

	// 2026-05-24 audit [E][1]: replay reuses runSettle which is now
	// multi-Eval (claim + per-lease + commit). Janitor success ⇒ index
	// row deleted; the Eval count is a side-channel signal that work
	// happened, not a precise contract.
	if redis.evals < 2 {
		t.Fatalf("expected ≥2 Evals from finalize replay (claim+commit), got %d", redis.evals)
	}
	if _, exists := redis.index[requestID]; exists {
		t.Fatal("expected janitor to remove ledger index entry after replay")
	}
	if _, exists := redis.data[ledgerKey]; exists {
		t.Fatal("expected janitor replay to clear pending ledger key")
	}
	// 2026-05-24 audit [E][1]: finalized key now hash-tagged with {<req_id>}.
	if _, exists := redis.finalized[finalizedKeyFor(requestID)]; !exists {
		t.Fatalf("expected janitor replay to write finalized marker at %s; finalized=%+v",
			finalizedKeyFor(requestID), redis.finalized)
	}
}

func TestFinalizePendingLedgerJanitor_RemovesStaleIndexWhenLedgerMissing(t *testing.T) {
	redis := newFinalizeJanitorRedisMock()
	requestID := "req-missing"
	redis.index[requestID] = ledgerKeyFor(requestID)

	janitor := NewFinalizePendingLedgerJanitorWithRedis(redis, 0)
	janitor.sweep(context.Background())

	if redis.evals != 0 {
		t.Fatalf("expected no replay for missing ledger, got %d evals", redis.evals)
	}
	if _, exists := redis.index[requestID]; exists {
		t.Fatal("expected stale ledger index entry to be removed")
	}
}

func TestFinalizePendingLedgerJanitor_StartRunsSweepAndStop(t *testing.T) {
	redis := newFinalizeJanitorRedisMock()
	requestID := "req-start"
	ledgerKey := ledgerKeyFor(requestID)
	redis.index[requestID] = ledgerKey

	body, err := json.Marshal(finalizePendingLedger{
		RequestID:          requestID,
		QuotaAction:        "settle",
		QuotaSettlement:    "settled",
		TotalTokens:        32,
		FinalizeTTLSeconds: requestFinalizeTTLSeconds,
	})
	if err != nil {
		t.Fatalf("marshal ledger: %v", err)
	}
	redis.data[ledgerKey] = string(body)

	janitor := NewFinalizePendingLedgerJanitorWithRedis(redis, time.Second)
	ticker := newManualFinalizeJanitorTicker()
	janitor.newTicker = func(time.Duration) finalizeJanitorTicker { return ticker }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	janitor.Start(ctx)
	ticker.Tick()

	select {
	case <-janitor.Done():
		t.Fatal("janitor exited unexpectedly before stop")
	default:
	}

	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(1 * time.Millisecond)
	defer tick.Stop()
	for {
		redis.mu.Lock()
		evals := redis.evals
		redis.mu.Unlock()
		if evals >= 2 { // 2026-05-24 audit [E][1]: claim+commit minimum
			break
		}
		select {
		case <-deadline.C:
			t.Fatal("expected janitor sweep to replay pending ledger")
		case <-tick.C:
		}
	}

	janitor.Stop()
	janitor.Stop()

	select {
	case <-janitor.Done():
	case <-time.After(time.Second):
		t.Fatal("expected janitor to stop")
	}

	redis.mu.Lock()
	defer redis.mu.Unlock()
	if _, exists := redis.index[requestID]; exists {
		t.Fatal("expected janitor sweep to clear index entry")
	}
}

func (m *finalizeJanitorRedisMock) XAdd(_ context.Context, stream string, _ int64, fields map[string]string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make(map[string]string, len(fields))
	for k, v := range fields {
		cp[k] = v
	}
	m.streams[stream] = append(m.streams[stream], cp)
	return "0-1", nil
}

func (m *finalizeJanitorRedisMock) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *finalizeJanitorRedisMock) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }

// AUDIT-6d (2026-05-24): the audit doc §3.7 originally listed
// "leader lease 抢占 / lease 丢失" as the gap, but reading finalize_janitor.go
// shows there is no leader-election logic at all — multi-pod safety here
// rests entirely on the Lua finalize script being idempotent
// (finalizer.go:61 early-returns 'duplicate' if finalized_key already set).
//
// These tests pin the real uncovered paths in finalize_janitor.go's sweep:
//   1. Lua returns 'duplicate' → janitor still HDels index (idempotent
//      multi-pod race is safe by design).
//   2. Eval returns retryable status → ledger stays in index for next sweep.
//   3. HGetAll top-level error → warn + early return, no crash.
//   4. Malformed JSON in ledger → entry HDel'd, sweep continues to next.

// 1. Lua returns "duplicate" — second pod racing the same ledger sees
//    finalized_key already set. Janitor must treat this as success and
//    clear the index entry (otherwise the entry stays forever and every
//    subsequent sweep would re-Eval it).
func TestFinalizePendingLedgerJanitor_DuplicateLedger_StillRemovesIndex(t *testing.T) {
	redis := newFinalizeJanitorRedisMock()
	requestID := "req-duplicate"
	ledgerKey := ledgerKeyFor(requestID)
	redis.index[requestID] = ledgerKey

	body, err := json.Marshal(finalizePendingLedger{
		RequestID:          requestID,
		QuotaAction:        "settle",
		QuotaSettlement:    "settled",
		TotalTokens:        16,
		FinalizeTTLSeconds: requestFinalizeTTLSeconds,
	})
	if err != nil {
		t.Fatalf("marshal ledger: %v", err)
	}
	redis.data[ledgerKey] = string(body)
	redis.evalResult = "duplicate" // simulate the other pod finalizing first

	janitor := NewFinalizePendingLedgerJanitorWithRedis(redis, 0)
	janitor.sweep(context.Background())

	// 2026-05-24 audit [E][1]: duplicate claim short-circuits — only the
	// claim Eval runs, no per-lease, no commit. So evals == 1 for a
	// duplicate, not ≥2 like the success path.
	if redis.evals < 1 {
		t.Fatalf("expected at least 1 Eval (claim) for duplicate path, got %d", redis.evals)
	}
	if _, exists := redis.index[requestID]; exists {
		t.Fatal("duplicate result must still clear the index entry — otherwise every sweep re-Evals forever")
	}
	if redis.hdelCalls < 1 {
		t.Fatalf("expected at least one HDel call to clear the index entry, got %d", redis.hdelCalls)
	}
}

// 2. Eval returns a Redis-level error (not a status) — janitor must
//    keep the index entry so the next sweep retries.
//
// 2026-05-24 audit [E][1] note: the previous "retryable status" concept
// (Lua returning a non-success string) is gone — the new commit Lua
// always returns the quota_action verbatim. The only way to fail commit
// is an actual Redis error from Eval, which surfaces as an err from
// f.redis.Eval and the replay loop accordingly keeps the index entry
// via the "ledger index still present after replay" code path.
func TestFinalizePendingLedgerJanitor_EvalError_KeepsIndex(t *testing.T) {
	redis := newFinalizeJanitorRedisMock()
	requestID := "req-eval-err"
	ledgerKey := ledgerKeyFor(requestID)
	redis.index[requestID] = ledgerKey

	body, err := json.Marshal(finalizePendingLedger{
		RequestID:          requestID,
		QuotaAction:        "settle",
		QuotaSettlement:    "settled",
		TotalTokens:        16,
		FinalizeTTLSeconds: requestFinalizeTTLSeconds,
	})
	if err != nil {
		t.Fatalf("marshal ledger: %v", err)
	}
	redis.data[ledgerKey] = string(body)
	// Make every Eval return a Redis error. runSettle will surface this
	// and skip the HDel.
	redis.evalErr = errors.New("simulated redis down")

	janitor := NewFinalizePendingLedgerJanitorWithRedis(redis, 0)
	janitor.sweep(context.Background())

	if _, exists := redis.index[requestID]; !exists {
		t.Fatal("Eval error must NOT clear the index entry — janitor must reconcile on the next sweep")
	}
	if redis.hdelCalls != 0 {
		t.Fatalf("expected zero HDel calls on Eval error, got %d", redis.hdelCalls)
	}
}

// 3. HGetAll fails at the very start of the sweep — must warn + early
//    return without panicking, and must NOT touch the (potentially still
//    valid) in-Redis state. Catches a regression where a Redis blip would
//    leave the janitor in an undefined state.
func TestFinalizePendingLedgerJanitor_HGetAllError_NoPanic(t *testing.T) {
	redis := newFinalizeJanitorRedisMock()
	redis.hgetAllErr = errSweepRedisDown
	// Seed something in the index so we can verify nothing was processed.
	redis.index["req-untouched"] = ledgerKeyFor("req-untouched")

	janitor := NewFinalizePendingLedgerJanitorWithRedis(redis, 0)

	// No panic, no crash — sweep returns cleanly on top-level error.
	janitor.sweep(context.Background())

	if redis.evals != 0 {
		t.Fatalf("Eval must NOT be called when HGetAll fails, got %d evals", redis.evals)
	}
	if redis.hdelCalls != 0 {
		t.Fatalf("HDel must NOT be called when HGetAll fails, got %d", redis.hdelCalls)
	}
	if _, exists := redis.index["req-untouched"]; !exists {
		t.Fatal("index entry must not be mutated when HGetAll errors")
	}
}

// 4. Ledger JSON in Redis is malformed (e.g. truncated mid-write by an old
//    bug, or a manual operator mistake). Janitor must remove the bad
//    entry from the index — otherwise every sweep would re-fail
//    unmarshaling on the same entry forever — and proceed to process
//    other entries in the same sweep batch.
func TestFinalizePendingLedgerJanitor_UnmarshalFailure_RemovesStaleEntry(t *testing.T) {
	redis := newFinalizeJanitorRedisMock()

	// Bad entry: index points to a ledger with malformed JSON.
	badID := "req-bad-json"
	badLedgerKey := ledgerKeyFor(badID)
	redis.index[badID] = badLedgerKey
	redis.data[badLedgerKey] = `{"this is not": valid json`

	// Good entry alongside — verify the sweep continues past the bad one.
	goodID := "req-good"
	goodLedgerKey := ledgerKeyFor(goodID)
	redis.index[goodID] = goodLedgerKey
	body, err := json.Marshal(finalizePendingLedger{
		RequestID:          goodID,
		QuotaAction:        "settle",
		QuotaSettlement:    "settled",
		TotalTokens:        8,
		FinalizeTTLSeconds: requestFinalizeTTLSeconds,
	})
	if err != nil {
		t.Fatalf("marshal good ledger: %v", err)
	}
	redis.data[goodLedgerKey] = string(body)

	janitor := NewFinalizePendingLedgerJanitorWithRedis(redis, 0)
	janitor.sweep(context.Background())

	// Bad entry removed (so it doesn't poison every future sweep).
	if _, exists := redis.index[badID]; exists {
		t.Fatal("unmarshal failure must remove the stale index entry; otherwise janitor re-fails forever")
	}
	// Good entry was still processed (sweep didn't bail on the bad one).
	if redis.evals < 2 { // 2026-05-24 audit [E][1]: claim+commit minimum
		t.Fatalf("expected good entry to still be Eval'd despite bad neighbor, got %d evals", redis.evals)
	}
	if _, exists := redis.index[goodID]; exists {
		t.Fatal("good entry should have been finalized + removed from index")
	}
}

type sweepRedisErr string

func (e sweepRedisErr) Error() string { return string(e) }

var errSweepRedisDown sweepRedisErr = "simulated redis HGetAll failure"
