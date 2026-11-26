package auth

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-27 cluster-compat reproducer & fix:
//
// Pre-fix bug: budget_policy_evaluator.go batched all matched policies
// into a single EVAL with 2N keys spanning N policies. Each policy's
// (pending, settled) pair shared neither a Redis hashtag nor a slot —
// and worse, different policies (different policy_id / scope_id)
// hashed to independent slots, so the combined EVAL tripped CROSSSLOT
// on a real Cluster.
//
// Post-fix contract:
//   1. EVAL is called once per policy (call count == policy count).
//   2. For each EVAL, KEYS[0] (pending) and KEYS[1] (settled) share an
//      identical `{<tag>}` hashtag substring so they hash to the same
//      Cluster slot. The tag is sourced from `policy_id` so different
//      policies get different hashtags — fine because each EVAL only
//      handles one policy's pair.
//   3. BudgetReservation.PendingKey / SettledKey emitted into
//      rc.BudgetReservations[] mirror the slot-pinned keys (so the
//      finalize path operates on the same keys the admission Lua
//      wrote).

// budgetEvalRecordingRedis records every Eval call and exposes a tiny
// in-memory counter map so tests can reason about pass/reject without
// running real Redis.
type budgetEvalRecordingRedis struct {
	mu       sync.Mutex
	counters map[string]int64
	calls    []budgetEvalCall
	// allowAll forces every EVAL to return pass regardless of counters
	// — handy for shape-only tests (call count, hashtag presence).
	allowAll bool
}

type budgetEvalCall struct {
	keys []string
	args []any
}

func newBudgetEvalRecordingRedis() *budgetEvalRecordingRedis {
	return &budgetEvalRecordingRedis{counters: make(map[string]int64)}
}

func (r *budgetEvalRecordingRedis) Eval(_ context.Context, _ string, keys []string, args ...any) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	keysCopy := make([]string, len(keys))
	copy(keysCopy, keys)
	argsCopy := make([]any, len(args))
	copy(argsCopy, args)
	r.calls = append(r.calls, budgetEvalCall{keys: keysCopy, args: argsCopy})

	if r.allowAll {
		return []any{int64(1), int64(0), int64(0), int64(0)}, nil
	}
	if len(keys) != 2 || len(args) != 3 {
		return nil, fmt.Errorf("budgetEvalRecordingRedis: expected 2 keys / 3 args; got %d / %d", len(keys), len(args))
	}
	limit, _ := svToInt64(args[0])
	incr, _ := svToInt64(args[1])
	pendingKey := keys[0]
	settledKey := keys[1]
	pending := r.counters[pendingKey]
	settled := r.counters[settledKey]
	if limit <= 0 {
		return []any{int64(1), int64(0), int64(0), int64(0)}, nil
	}
	if pending+settled+incr > limit {
		return []any{int64(0), int64(1), pending, settled}, nil
	}
	if incr > 0 {
		r.counters[pendingKey] = pending + incr
	}
	return []any{int64(1), int64(0), int64(0), int64(0)}, nil
}

// Unused infra.RedisClient stubs.
func (r *budgetEvalRecordingRedis) Get(context.Context, string) (string, error) {
	return "", nil
}
func (r *budgetEvalRecordingRedis) Set(context.Context, string, string, int) error { return nil }
func (r *budgetEvalRecordingRedis) Incr(context.Context, string) (int64, error)    { return 0, nil }
func (r *budgetEvalRecordingRedis) IncrBy(context.Context, string, int64) (int64, error) {
	return 0, nil
}
func (r *budgetEvalRecordingRedis) Decr(context.Context, string) (int64, error)         { return 0, nil }
func (r *budgetEvalRecordingRedis) Del(context.Context, string) error                   { return nil }
func (r *budgetEvalRecordingRedis) HGet(context.Context, string, string) (string, error) {
	return "", nil
}
func (r *budgetEvalRecordingRedis) HSet(context.Context, string, string, string) error { return nil }
func (r *budgetEvalRecordingRedis) HDel(context.Context, string, string) error         { return nil }
func (r *budgetEvalRecordingRedis) HGetAll(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (r *budgetEvalRecordingRedis) Subscribe(context.Context, string) (<-chan string, error) {
	return nil, nil
}
func (r *budgetEvalRecordingRedis) Publish(context.Context, string, string) error { return nil }
func (r *budgetEvalRecordingRedis) Ping(context.Context) error                    { return nil }
func (r *budgetEvalRecordingRedis) PTTL(context.Context, string) (int64, error)   { return -1, nil }
func (r *budgetEvalRecordingRedis) Close() error                                  { return nil }
func (r *budgetEvalRecordingRedis) Expire(context.Context, string, int) error     { return nil }
func (r *budgetEvalRecordingRedis) SMembers(context.Context, string) ([]string, error) {
	return nil, nil
}
func (r *budgetEvalRecordingRedis) XAdd(context.Context, string, int64, map[string]string) (string, error) {
	return "", nil
}

var _ infra.RedisClient = (*budgetEvalRecordingRedis)(nil)

func budgetTokenPolicy(policyID, scopeID string, limit int64) model.EffectivePolicy {
	return model.EffectivePolicy{
		Version:         model.PolicySchemaVersion,
		PolicyID:        policyID,
		PolicyType:      "budget",
		ControlSemantic: "hard_cutoff",
		SubjectSide:     "procurement",
		Metric:          "tokens_total",
		Scope:           "provider",
		ScopeID:         scopeID,
		PeriodKind:      "monthly",
		LimitValue:      limit,
		RuntimeKeys: model.PolicyRuntimeKeys{
			Family:        "budget",
			PendingSuffix: fmt.Sprintf("provider:%s:tokens_total:{period_id}:pending", scopeID),
			SettledSuffix: fmt.Sprintf("provider:%s:tokens_total:{period_id}:settled", scopeID),
		},
	}
}

// TestBudget_ClusterCompat_PendingAndSettledShareHashtag pins the
// cluster invariant: for ONE policy, pending+settled keys in the EVAL
// must share a Redis hashtag substring `{...}` so they hash to the
// same slot.
func TestBudget_ClusterCompat_PendingAndSettledShareHashtag(t *testing.T) {
	red := newBudgetEvalRecordingRedis()
	red.allowAll = true
	ev := newRedisBudgetPolicyEvaluator(red)

	policy := materializeEffectivePolicy(budgetTokenPolicy("bp-cc-1", "openai", 100000), time.Now(), "")
	req := BudgetAdmissionRequest{
		Policies:       []model.EffectivePolicy{policy},
		Reserved:       42,
		RequestContext: &model.RequestContext{RequestID: "req-bg-cc-1"},
	}
	res, err := ev.EvaluateBudget(context.Background(), req)
	if err != nil {
		t.Fatalf("budget evaluation should pass: %v", err)
	}
	if len(red.calls) != 1 {
		t.Fatalf("expected exactly 1 EVAL for 1 policy; got %d", len(red.calls))
	}
	call := red.calls[0]
	if len(call.keys) != 2 {
		t.Fatalf("expected 2 keys per EVAL (pending+settled); got %d", len(call.keys))
	}
	pTag := extractHashtag(call.keys[0])
	sTag := extractHashtag(call.keys[1])
	if pTag == "" {
		t.Fatalf("pending key %q has no Redis hashtag — would CROSSSLOT in Cluster mode", call.keys[0])
	}
	if pTag != sTag {
		t.Fatalf("pending/settled must share a hashtag; got pending=%q (tag=%q) settled=%q (tag=%q)",
			call.keys[0], pTag, call.keys[1], sTag)
	}
	// BudgetReservation must carry the slot-pinned keys (finalize
	// reads them later).
	if len(res.Reservations) != 1 {
		t.Fatalf("expected 1 reservation; got %d", len(res.Reservations))
	}
	if res.Reservations[0].PendingKey != call.keys[0] {
		t.Errorf("reservation PendingKey must match the EVAL'd key; got %q vs %q",
			res.Reservations[0].PendingKey, call.keys[0])
	}
	if res.Reservations[0].SettledKey != call.keys[1] {
		t.Errorf("reservation SettledKey must match the EVAL'd key; got %q vs %q",
			res.Reservations[0].SettledKey, call.keys[1])
	}
}

// TestBudget_ClusterCompat_MultiPolicy_OneEvalPerPolicy pins the
// per-policy EVAL contract for budgets: N policies → N EVAL calls.
func TestBudget_ClusterCompat_MultiPolicy_OneEvalPerPolicy(t *testing.T) {
	red := newBudgetEvalRecordingRedis()
	red.allowAll = true
	ev := newRedisBudgetPolicyEvaluator(red)

	policies := []model.EffectivePolicy{
		materializeEffectivePolicy(budgetTokenPolicy("bp-A", "openai", 1000000), time.Now(), ""),
		materializeEffectivePolicy(budgetTokenPolicy("bp-B", "anthropic", 500000), time.Now(), ""),
		materializeEffectivePolicy(budgetTokenPolicy("bp-C", "gemini", 250000), time.Now(), ""),
	}
	req := BudgetAdmissionRequest{
		Policies:       policies,
		Reserved:       10,
		RequestContext: &model.RequestContext{RequestID: "req-bg-multi"},
	}
	if _, err := ev.EvaluateBudget(context.Background(), req); err != nil {
		t.Fatalf("evaluation should pass: %v", err)
	}
	if len(red.calls) != len(policies) {
		t.Fatalf("expected %d EVAL calls (one per policy), got %d", len(policies), len(red.calls))
	}
	seenTags := map[string]int{}
	for i, c := range red.calls {
		if len(c.keys) != 2 {
			t.Fatalf("call %d: expected 2 keys, got %d", i, len(c.keys))
		}
		pTag := extractHashtag(c.keys[0])
		sTag := extractHashtag(c.keys[1])
		if pTag == "" {
			t.Errorf("call %d: pending key missing hashtag: %q", i, c.keys[0])
		}
		if pTag != sTag {
			t.Errorf("call %d: pending/settled hashtag mismatch (pending=%q settled=%q)", i, pTag, sTag)
		}
		seenTags[pTag]++
	}
	if len(seenTags) != len(policies) {
		t.Errorf("expected %d distinct hashtags (one per policy), got %d (tags=%v)",
			len(policies), len(seenTags), seenTags)
	}
}

// TestBudget_ClusterCompat_RejectShortCircuits verifies that when a
// budget policy rejects, we stop calling EVAL on subsequent policies.
// Reservations from earlier-pass policies are still emitted so the
// finalize path (rollback) can roll them back.
func TestBudget_ClusterCompat_RejectShortCircuits(t *testing.T) {
	red := newBudgetEvalRecordingRedis()
	ev := newRedisBudgetPolicyEvaluator(red)

	permissive := materializeEffectivePolicy(budgetTokenPolicy("bp-perm", "openai", 1_000_000), time.Now(), "")
	strict := materializeEffectivePolicy(budgetTokenPolicy("bp-strict", "anthropic", 5), time.Now(), "")
	// Drive strict to its limit by pre-seeding pending+settled.
	strictPending := pinSlotHashtag(strict.PolicyID, strict.RuntimeKeys.PendingKey)
	red.counters[strictPending] = 5

	req := BudgetAdmissionRequest{
		Policies:       []model.EffectivePolicy{permissive, strict},
		Reserved:       1,
		RequestContext: &model.RequestContext{RequestID: "req-bg-reject"},
	}
	res, err := ev.EvaluateBudget(context.Background(), req)
	if err == nil {
		t.Fatal("expected rejection from strict budget policy")
	}
	if len(red.calls) != 2 {
		t.Fatalf("expected 2 EVAL calls (permissive pass, strict reject); got %d", len(red.calls))
	}
	if res == nil {
		t.Fatal("expected non-nil result on rejection (caller needs reservations for rollback)")
	}
	if len(res.Reservations) != 1 {
		t.Fatalf("expected 1 reservation (permissive that passed before strict rejected); got %d", len(res.Reservations))
	}
	if res.Reservations[0].PolicyID != permissive.PolicyID {
		t.Errorf("expected permissive policy to be the surviving reservation; got %q", res.Reservations[0].PolicyID)
	}
	// Decisions should include all policies up to and including the
	// failed one; the failed one is "reject".
	if len(res.Decisions) < 2 {
		t.Fatalf("expected at least 2 decisions, got %d", len(res.Decisions))
	}
	lastDecision := res.Decisions[len(res.Decisions)-1]
	if lastDecision.Result != "reject" {
		t.Errorf("last decision must be reject, got %q", lastDecision.Result)
	}
	if lastDecision.PolicyID != strict.PolicyID {
		t.Errorf("rejecting decision should point at strict policy %q, got %q", strict.PolicyID, lastDecision.PolicyID)
	}
}

// TestBudget_ClusterCompat_SinglePolicy_HappyPath_Atomic verifies the
// non-rejection happy path: one policy, one EVAL, pending gets
// incremented by Reserved.
func TestBudget_ClusterCompat_SinglePolicy_HappyPath_Atomic(t *testing.T) {
	red := newBudgetEvalRecordingRedis()
	ev := newRedisBudgetPolicyEvaluator(red)

	policy := materializeEffectivePolicy(budgetTokenPolicy("bp-happy", "openai", 100), time.Now(), "")
	req := BudgetAdmissionRequest{
		Policies:       []model.EffectivePolicy{policy},
		Reserved:       17,
		RequestContext: &model.RequestContext{RequestID: "req-bg-happy"},
	}
	if _, err := ev.EvaluateBudget(context.Background(), req); err != nil {
		t.Fatalf("budget eval should pass: %v", err)
	}
	pendingKey := red.calls[0].keys[0]
	if got := red.counters[pendingKey]; got != 17 {
		t.Errorf("pending counter expected 17 after Reserved=17 admission; got %d", got)
	}
}
