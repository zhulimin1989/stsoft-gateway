package dispatch

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// AUDIT [E][1] regression. luaRequestFinalize used to declare KEYS as
// just [finalized_key, ledger_key] (no hash tag) and then called
// redis.call('DECR', count_key) / DECRBY pending_key from ARGV — keys
// living on entirely different slots. On Redis Cluster this returns
// CROSSSLOT and the entire finalize fails every time, breaking concurrency
// release + quota settle on >=2-node clusters.
//
// The refactor splits finalize into multiple single-slot Eval calls plus
// client-side DECRBY/INCRBY for budgets. These tests verify the wire-
// level invariant: every EVAL's KEYS must all hash to the same Redis
// Cluster slot, and Lua scripts must NOT touch keys outside that slot.
//
// We can't run a real Redis Cluster in unit tests, so we use a slot-
// checking Redis stub that fails Eval if KEYS span multiple slots.

// hashTag extracts the {tag} substring per Redis Cluster spec — content
// between the FIRST `{` and the FIRST `}` after it. If no valid tag the
// full key is hashed.
//
// https://redis.io/docs/reference/cluster-spec/#hash-tags
var hashTagRe = regexp.MustCompile(`\{([^}]+)\}`)

func clusterSlot(key string) uint16 {
	if m := hashTagRe.FindStringSubmatch(key); len(m) == 2 && m[1] != "" {
		return uint16(crc32.ChecksumIEEE([]byte(m[1]))) % 16384
	}
	return uint16(crc32.ChecksumIEEE([]byte(key))) % 16384
}

// slotCheckRedis is a redis stub that fails Eval if KEYS span multiple
// slots — same way a real Redis Cluster rejects CROSSSLOT operations.
// Other operations (Set/Get/HSet/Decr/Incr/IncrBy/DecrBy/Del) succeed
// quietly so the finalize orchestration can complete and downstream
// asserts can inspect what was attempted.
type slotCheckRedis struct {
	mu          sync.Mutex
	evalCalls   []slotCheckEvalCall
	decrByCalls []slotCheckDecrCall
	incrByCalls []slotCheckDecrCall
	delCalls    []string
	setCalls    map[string]string
	indexHash   map[string]string
	crossSlots  []string // populated on CROSSSLOT failures so tests can diff
}

type slotCheckEvalCall struct {
	script string
	keys   []string
	args   []any
}

type slotCheckDecrCall struct {
	key string
	by  int64
}

func newSlotCheckRedis() *slotCheckRedis {
	return &slotCheckRedis{
		setCalls:  map[string]string{},
		indexHash: map[string]string{},
	}
}

func (m *slotCheckRedis) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(keys) > 1 {
		first := clusterSlot(keys[0])
		for _, k := range keys[1:] {
			if clusterSlot(k) != first {
				msg := fmt.Sprintf("CROSSSLOT Keys in request don't hash to the same slot: %v", keys)
				m.crossSlots = append(m.crossSlots, msg)
				return nil, errors.New(msg)
			}
		}
	}
	m.evalCalls = append(m.evalCalls, slotCheckEvalCall{script: script, keys: keys, args: args})

	// Default return: pretend the Lua returned "fresh" for claim, 1 for release, "settle" otherwise.
	switch {
	case strings.Contains(script, "FinalizeIdempotencyClaim") || strings.Contains(script, "luaFinalizeIdempotencyClaim"):
		return "fresh", nil
	case strings.Contains(script, "ReleaseLease") || strings.Contains(script, "luaReleaseLease"):
		return int64(1), nil
	case strings.Contains(script, "FinalizeCommit") || strings.Contains(script, "luaFinalizeCommit"):
		return "settle", nil
	case strings.Contains(script, "HSETNX"):
		// P0-2 (2026-05-25): luaClaimReservationApply. Return int64(1)
		// so the budget settle path proceeds with the IncrBy pair.
		// Cluster-safety test exercises a single run (no replay) so
		// every claim is fresh.
		return int64(1), nil
	}
	return "settle", nil
}

func (m *slotCheckRedis) Set(_ context.Context, key, value string, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.setCalls[key] = value
	return nil
}

func (m *slotCheckRedis) HSet(_ context.Context, key, field, value string) error {
	if key == finalizePendingLedgerIndexKey {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.indexHash[field] = value
	}
	return nil
}

func (m *slotCheckRedis) HDel(_ context.Context, key, field string) error {
	if key == finalizePendingLedgerIndexKey {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.indexHash, field)
	}
	return nil
}

func (m *slotCheckRedis) DecrBy(_ context.Context, key string, by int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.decrByCalls = append(m.decrByCalls, slotCheckDecrCall{key: key, by: by})
	return 0, nil
}

func (m *slotCheckRedis) IncrBy(_ context.Context, key string, by int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.incrByCalls = append(m.incrByCalls, slotCheckDecrCall{key: key, by: by})
	return 0, nil
}

func (m *slotCheckRedis) Del(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.delCalls = append(m.delCalls, key)
	return nil
}

func (m *slotCheckRedis) Decr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *slotCheckRedis) Incr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *slotCheckRedis) Get(_ context.Context, _ string) (string, error) {
	return "", infra.ErrRedisNil
}
func (m *slotCheckRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *slotCheckRedis) HGet(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *slotCheckRedis) SMembers(_ context.Context, _ string) ([]string, error) {
	return nil, nil
}
func (m *slotCheckRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return nil, nil
}
func (m *slotCheckRedis) PTTL(_ context.Context, _ string) (int64, error) { return -1, nil }
func (m *slotCheckRedis) Expire(_ context.Context, _ string, _ int) error { return nil }
func (m *slotCheckRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "0-1", nil
}
func (m *slotCheckRedis) Publish(_ context.Context, _, _ string) error { return nil }
func (m *slotCheckRedis) Ping(_ context.Context) error                 { return nil }
func (m *slotCheckRedis) Close() error                                 { return nil }

func clusterTestRC() *model.RequestContext {
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-cluster-test"
	rc.KeyID = "k1"
	rc.TotalTokens = 42
	rc.ConcurrencyLeases = []model.ConcurrencyLease{
		{CountKey: "gw2:cc:key:{key:k1}:count", HolderID: rc.RequestID},
		// Second lease on a DIFFERENT key — different hash tag.
		{CountKey: "gw2:cc:key:{key:k2}:count", HolderID: rc.RequestID},
	}
	rc.BudgetReservations = []model.BudgetReservation{
		{
			PolicyID:   "bp1",
			PendingKey: "gw2:budget:provider:openai:token:2026-05:pending",
			SettledKey: "gw2:budget:provider:openai:token:2026-05:settled",
			Reserved:   42,
			Selected:   true,
		},
	}
	return rc
}

func TestFinalize_ClusterSafe_NoEvalSpansMultipleSlots(t *testing.T) {
	redis := newSlotCheckRedis()
	f := NewRedisRequestFinalizer(redis)
	rc := clusterTestRC()

	settlement := f.Finalize(context.Background(), rc)
	f.Wait(context.Background())

	if got := len(redis.crossSlots); got != 0 {
		t.Fatalf("CROSSSLOT errors during finalize (refactor broken):\n  %s",
			strings.Join(redis.crossSlots, "\n  "))
	}
	if settlement != "settled" && settlement != "rollback" && settlement != "skipped" {
		t.Fatalf("unexpected settlement: %q", settlement)
	}
	if len(redis.evalCalls) == 0 {
		t.Fatal("expected at least one Eval call (claim + commit)")
	}
}

func TestFinalize_ClusterSafe_FinalizedKeyAndLedgerKeyShareSlot(t *testing.T) {
	redis := newSlotCheckRedis()
	f := NewRedisRequestFinalizer(redis)
	rc := clusterTestRC()

	_ = f.Finalize(context.Background(), rc)
	f.Wait(context.Background())

	// Find the claim Eval (the one with 2 keys: finalized + ledger).
	var claim *slotCheckEvalCall
	for i := range redis.evalCalls {
		c := &redis.evalCalls[i]
		if len(c.keys) == 2 {
			claim = c
			break
		}
	}
	if claim == nil {
		t.Fatal("did not find a 2-key Eval call (claim or commit)")
	}
	// Both keys must reference the request_id via a hash tag so they
	// share a slot.
	for _, k := range claim.keys {
		if !strings.Contains(k, "{req-cluster-test}") {
			t.Errorf("key %q does not carry hash tag {req-cluster-test} — would CROSSSLOT on Cluster", k)
		}
	}
}

func TestFinalize_ClusterSafe_BudgetUsesClientSideDecrIncr(t *testing.T) {
	redis := newSlotCheckRedis()
	f := NewRedisRequestFinalizer(redis)
	rc := clusterTestRC()

	_ = f.Finalize(context.Background(), rc)
	f.Wait(context.Background())

	// Budget operations must be client-side, not buried inside Lua
	// (pending_key and settled_key live on different slots in real
	// publisher topologies). The gateway RedisClient interface has no
	// DecrBy method, so DECRBY is achieved via IncrBy(key, -n) — both
	// settle and rollback hit the same incrByCalls bucket.
	if len(redis.incrByCalls) == 0 {
		t.Fatal("budget settle should use client-side IncrBy (-n for DECRBY)")
	}

	foundPendingDec := false
	for _, c := range redis.incrByCalls {
		if c.key == "gw2:budget:provider:openai:token:2026-05:pending" && c.by == -42 {
			foundPendingDec = true
		}
	}
	if !foundPendingDec {
		t.Fatalf("expected IncrBy(pending_key=...openai...pending, -42) for DECRBY; got %+v", redis.incrByCalls)
	}
	foundSettled := false
	for _, c := range redis.incrByCalls {
		if c.key == "gw2:budget:provider:openai:token:2026-05:settled" && c.by == 42 {
			foundSettled = true
		}
	}
	if !foundSettled {
		t.Fatalf("expected IncrBy(settled_key=...openai...settled, 42); got %+v", redis.incrByCalls)
	}
}

func TestFinalize_ClusterSafe_PerLeaseEvalsAreSingleSlot(t *testing.T) {
	redis := newSlotCheckRedis()
	f := NewRedisRequestFinalizer(redis)
	rc := clusterTestRC()

	_ = f.Finalize(context.Background(), rc)
	f.Wait(context.Background())

	// rc has 2 leases, each with a different hash tag. Each lease's
	// release Eval must touch ONLY that lease's slot (count_key +
	// lease_key sharing the same `{key:<id>}` tag).
	var leaseEvals []slotCheckEvalCall
	for _, c := range redis.evalCalls {
		// Per-lease Evals declare 2 keys whose hash tags are
		// `{key:k1}` or `{key:k2}` etc. — not `{req-cluster-test}`.
		if len(c.keys) == 2 && !strings.Contains(c.keys[0], "{req-cluster-test}") {
			leaseEvals = append(leaseEvals, c)
		}
	}
	if got := len(leaseEvals); got != 2 {
		t.Fatalf("expected 2 per-lease Eval calls (one per ConcurrencyLease), got %d", got)
	}
	for _, c := range leaseEvals {
		if clusterSlot(c.keys[0]) != clusterSlot(c.keys[1]) {
			t.Errorf("per-lease Eval keys on different slots: %v", c.keys)
		}
	}
}
