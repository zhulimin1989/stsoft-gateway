package auth

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-27 cluster-compat reproducer & fix:
//
// Pre-fix bug: rate_limit_policy_evaluator.go batched all matched
// policies into a single EVAL with 2N keys spanning N policies. Each
// policy's pair (curr, prev) had no Redis Cluster hashtag binding them
// to a slot — and worse, different policies' scope_ids hashed to
// independent slots. On a real Cluster, the EVAL tripped CROSSSLOT.
//
// Post-fix contract:
//   1. EVAL is called once per policy (call count == policy count).
//   2. For each EVAL, KEYS[0] and KEYS[1] (curr & prev) share an
//      identical `{<tag>}` hashtag substring so they hash to the same
//      Cluster slot. The tag is sourced from `scope_id` so different
//      policies (different scope_ids) get different hashtags — that's
//      fine because each EVAL only handles one policy's pair.

// rateLimitEvalRecordingRedis captures each Eval call (the keys slice
// and a copy of the args) so tests can assert per-policy round-trip
// count + verify slot hashtags appear in the key strings. Compatible
// with the prior `rateLimitSlidingWindowFakeRedis` semantics on the
// 2-key-per-EVAL shape, so existing sliding-window logic still works
// when these tests drive it.
type rateLimitEvalRecordingRedis struct {
	mu       sync.Mutex
	counters map[string]int64
	clock    gwclock.Clock
	// recorded list of EVAL invocations.
	calls []rateLimitEvalCall
	// allowAll, if true, makes every EVAL pass regardless of counters.
	// Used by tests that only care about call shape (keys, count) and
	// don't want to model the full sliding-window math.
	allowAll bool
}

type rateLimitEvalCall struct {
	keys []string
	args []any
}

func newRateLimitEvalRecordingRedis(clock gwclock.Clock) *rateLimitEvalRecordingRedis {
	return &rateLimitEvalRecordingRedis{
		counters: make(map[string]int64),
		clock:    clock,
	}
}

func (r *rateLimitEvalRecordingRedis) Eval(_ context.Context, _ string, keys []string, args ...any) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	// Record (copy slices to be safe if caller reuses them).
	keysCopy := make([]string, len(keys))
	copy(keysCopy, keys)
	argsCopy := make([]any, len(args))
	copy(argsCopy, args)
	r.calls = append(r.calls, rateLimitEvalCall{keys: keysCopy, args: argsCopy})

	if r.allowAll {
		return []any{int64(1), "", int64(0), ""}, nil
	}

	// Match the post-fix per-policy EVAL shape: 2 keys, 5 args.
	if len(keys) != 2 || len(args) != 5 {
		return nil, fmt.Errorf("rateLimitEvalRecordingRedis: expected 2 keys / 5 args per EVAL; got %d keys / %d args", len(keys), len(args))
	}
	limit, _ := svToInt64(args[0])
	incr, _ := svToInt64(args[1])
	windowMs, _ := svToInt64(args[2])
	name, _ := args[3].(string)
	pid, _ := args[4].(string)
	if limit <= 0 {
		return []any{int64(1), "", int64(0), ""}, nil
	}
	currKey := keys[0]
	prevKey := keys[1]
	cur := r.counters[currKey]
	var prev int64
	if prevKey != "" {
		prev = r.counters[prevKey]
	}
	nowMs := r.clock.Now().UnixMilli()
	effective := cur
	if windowMs > 0 {
		elapsed := nowMs % windowMs
		weight := float64(windowMs-elapsed) / float64(windowMs)
		effective = int64(float64(prev)*weight+0.5) + cur
	}
	if effective+incr > limit {
		return []any{int64(0), name, effective + incr, pid}, nil
	}
	r.counters[currKey] = cur + incr
	return []any{int64(1), "", int64(0), ""}, nil
}

// Unused infra.RedisClient stubs.
func (r *rateLimitEvalRecordingRedis) Get(context.Context, string) (string, error) {
	return "", nil
}
func (r *rateLimitEvalRecordingRedis) Set(context.Context, string, string, int) error {
	return nil
}
func (r *rateLimitEvalRecordingRedis) Incr(context.Context, string) (int64, error)        { return 0, nil }
func (r *rateLimitEvalRecordingRedis) IncrBy(context.Context, string, int64) (int64, error) { return 0, nil }
func (r *rateLimitEvalRecordingRedis) Decr(context.Context, string) (int64, error)        { return 0, nil }
func (r *rateLimitEvalRecordingRedis) Del(context.Context, string) error                  { return nil }
func (r *rateLimitEvalRecordingRedis) HGet(context.Context, string, string) (string, error) {
	return "", nil
}
func (r *rateLimitEvalRecordingRedis) HSet(context.Context, string, string, string) error {
	return nil
}
func (r *rateLimitEvalRecordingRedis) HDel(context.Context, string, string) error { return nil }
func (r *rateLimitEvalRecordingRedis) HGetAll(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (r *rateLimitEvalRecordingRedis) Subscribe(context.Context, string) (<-chan string, error) {
	return nil, nil
}
func (r *rateLimitEvalRecordingRedis) Publish(context.Context, string, string) error { return nil }
func (r *rateLimitEvalRecordingRedis) Ping(context.Context) error                    { return nil }
func (r *rateLimitEvalRecordingRedis) PTTL(context.Context, string) (int64, error)   { return -1, nil }
func (r *rateLimitEvalRecordingRedis) Close() error                                  { return nil }
func (r *rateLimitEvalRecordingRedis) Expire(context.Context, string, int) error     { return nil }
func (r *rateLimitEvalRecordingRedis) SMembers(context.Context, string) ([]string, error) {
	return nil, nil
}
func (r *rateLimitEvalRecordingRedis) XAdd(context.Context, string, int64, map[string]string) (string, error) {
	return "", nil
}

var _ infra.RedisClient = (*rateLimitEvalRecordingRedis)(nil)

// TestRateLimit_ClusterCompat_CurrAndPrevShareHashtag pins the cluster
// invariant: for ONE policy, both keys in the EVAL must share a Redis
// hashtag substring `{...}` so they hash to the same slot. Failure mode
// would be CROSSSLOT in a real cluster, manifesting here as keys
// without a shared `{tag}` segment.
func TestRateLimit_ClusterCompat_CurrAndPrevShareHashtag(t *testing.T) {
	clock := gwclock.NewFake(time.Date(2026, 5, 27, 10, 0, 30, 0, time.UTC))
	red := newRateLimitEvalRecordingRedis(clock)
	red.allowAll = true
	ev := newRedisRateLimitPolicyEvaluator(red)
	ev.nowFn = clock.Now

	policy := materializeEffectivePolicy(rpmPolicyWithTemplate("tenant", "t-cc-1", 60), clock.Now(), "")
	req := RateLimitAdmissionRequest{
		Policies:       []model.EffectivePolicy{policy},
		WindowMillis:   60000,
		RequestContext: &model.RequestContext{RequestID: "req-cc-1"},
	}
	if _, err := ev.EvaluateRateLimit(context.Background(), req); err != nil {
		t.Fatalf("evaluation should pass: %v", err)
	}
	if len(red.calls) != 1 {
		t.Fatalf("expected exactly 1 EVAL for 1 policy; got %d", len(red.calls))
	}
	call := red.calls[0]
	if len(call.keys) != 2 {
		t.Fatalf("expected 2 keys per EVAL (curr+prev); got %d", len(call.keys))
	}
	currTag := extractHashtag(call.keys[0])
	prevTag := extractHashtag(call.keys[1])
	if currTag == "" {
		t.Fatalf("curr key %q has no Redis hashtag — would CROSSSLOT in Cluster mode", call.keys[0])
	}
	if currTag != prevTag {
		t.Fatalf("curr/prev keys must share a hashtag for slot pinning; got curr=%q (tag=%q) prev=%q (tag=%q)",
			call.keys[0], currTag, call.keys[1], prevTag)
	}
	if !strings.Contains(currTag, "t-cc-1") {
		t.Errorf("expected hashtag to derive from scope_id %q, got tag=%q", "t-cc-1", currTag)
	}
}

// TestRateLimit_ClusterCompat_MultiPolicy_OneEvalPerPolicy pins the
// per-policy round-trip contract: N policies → N EVAL calls (not 1
// combined call with 2N keys, which is what tripped CROSSSLOT
// pre-fix). Also verifies each EVAL's two keys share a hashtag, AND
// that different policies (different scope_ids) get DIFFERENT
// hashtags — i.e. we aren't accidentally collapsing slots across
// policies (which would be safe but uninformative for the test).
func TestRateLimit_ClusterCompat_MultiPolicy_OneEvalPerPolicy(t *testing.T) {
	clock := gwclock.NewFake(time.Date(2026, 5, 27, 10, 1, 0, 0, time.UTC))
	red := newRateLimitEvalRecordingRedis(clock)
	red.allowAll = true
	ev := newRedisRateLimitPolicyEvaluator(red)
	ev.nowFn = clock.Now

	policies := []model.EffectivePolicy{
		materializeEffectivePolicy(rpmPolicyWithTemplate("tenant", "tA", 60), clock.Now(), ""),
		materializeEffectivePolicy(rpmPolicyWithTemplate("workspace", "wsB", 30), clock.Now(), ""),
		materializeEffectivePolicy(rpmPolicyWithTemplate("key", "kC", 10), clock.Now(), ""),
	}
	req := RateLimitAdmissionRequest{
		Policies:       policies,
		WindowMillis:   60000,
		RequestContext: &model.RequestContext{RequestID: "req-cc-multi"},
	}
	if _, err := ev.EvaluateRateLimit(context.Background(), req); err != nil {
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
		ct := extractHashtag(c.keys[0])
		pt := extractHashtag(c.keys[1])
		if ct == "" {
			t.Errorf("call %d: curr key missing hashtag: %q", i, c.keys[0])
		}
		if ct != pt {
			t.Errorf("call %d: curr/prev hashtag mismatch (curr=%q prev=%q)", i, ct, pt)
		}
		seenTags[ct]++
	}
	if len(seenTags) != len(policies) {
		t.Errorf("expected %d distinct hashtags (one per policy/scope_id), got %d (tags=%v)",
			len(policies), len(seenTags), seenTags)
	}
}

// TestRateLimit_ClusterCompat_RejectShortCircuits verifies that when a
// mid-list policy rejects, we stop dispatching further EVALs (avoid
// pointless round-trips after the request is already doomed). The
// rejected policy ends up in decisions with Result="reject"; earlier
// policies are recorded as "pass". The post-fix Lua and Go code do NOT
// roll back earlier increments — that's documented as the partial-
// failure trade-off for cluster compat.
func TestRateLimit_ClusterCompat_RejectShortCircuits(t *testing.T) {
	clock := gwclock.NewFake(time.Date(2026, 5, 27, 10, 2, 0, 0, time.UTC))
	red := newRateLimitEvalRecordingRedis(clock)
	// Don't allowAll — we want the recorder to enforce limits so policy
	// 2 actually rejects.
	ev := newRedisRateLimitPolicyEvaluator(red)
	ev.nowFn = clock.Now

	// Two policies: a permissive one (limit=100) and a strict one
	// (limit=1, which the first request hits).
	permissive := materializeEffectivePolicy(rpmPolicyWithTemplate("tenant", "tA", 100), clock.Now(), "")
	strict := materializeEffectivePolicy(rpmPolicyWithTemplate("key", "kB", 1), clock.Now(), "")
	// Pre-populate the strict policy's curr_key with 1 so the next
	// request will hit the limit.
	strictTag := strict.ScopeID
	strictCurr := pinSlotHashtag(strictTag, strict.RuntimeKeys.CountKey)
	red.counters[strictCurr] = 1

	req := RateLimitAdmissionRequest{
		Policies:       []model.EffectivePolicy{permissive, strict},
		WindowMillis:   60000,
		RequestContext: &model.RequestContext{RequestID: "req-cc-reject"},
	}
	res, err := ev.EvaluateRateLimit(context.Background(), req)
	if err == nil {
		t.Fatal("expected rejection from strict policy")
	}
	if len(red.calls) != 2 {
		t.Fatalf("expected exactly 2 EVAL calls (permissive then strict-reject); got %d", len(red.calls))
	}
	if res == nil {
		t.Fatal("expected non-nil result on reject (caller needs decisions for telemetry)")
	}
	// Decisions[] contains all policies we EVAL'd: pass for permissive
	// (already-incremented counter, no rollback as per cluster-compat
	// trade-off), reject for strict.
	if len(res.Decisions) != 2 {
		t.Fatalf("expected 2 decisions (1 pass + 1 reject); got %d (%+v)", len(res.Decisions), res.Decisions)
	}
	if res.Decisions[0].Result != "pass" || res.Decisions[0].PolicyID != permissive.PolicyID {
		t.Errorf("first decision must be pass for permissive policy; got %+v", res.Decisions[0])
	}
	if res.Decisions[1].Result != "reject" || res.Decisions[1].PolicyID != strict.PolicyID {
		t.Errorf("second decision must be reject for strict policy; got %+v", res.Decisions[1])
	}
}

// TestPinSlotHashtag_Properties pins the helper's contract directly.
// Three callers (rate-limit, budget, plus any future evaluator) all
// rely on these invariants, so unit-level coverage here is cheap
// insurance against breakage from a future refactor.
func TestPinSlotHashtag_Properties(t *testing.T) {
	t.Run("inserts after gw2:family: prefix", func(t *testing.T) {
		got := pinSlotHashtag("t1", "gw2:rl:key:t1:rpm:60s:42")
		want := "gw2:rl:{t1}:key:t1:rpm:60s:42"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("budget family is also recognized", func(t *testing.T) {
		got := pinSlotHashtag("p1", "gw2:budget:provider:openai:tokens:2026-05:pending")
		want := "gw2:budget:{p1}:provider:openai:tokens:2026-05:pending"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("preserves existing hashtag", func(t *testing.T) {
		got := pinSlotHashtag("ignored", "gw2:rl:{already}:key:k1:rpm:60s:42")
		want := "gw2:rl:{already}:key:k1:rpm:60s:42"
		if got != want {
			t.Errorf("got %q, want %q (should not double-wrap)", got, want)
		}
	})
	t.Run("empty tag is no-op", func(t *testing.T) {
		got := pinSlotHashtag("", "gw2:rl:key:k1:rpm:60s:42")
		want := "gw2:rl:key:k1:rpm:60s:42"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("empty key is no-op", func(t *testing.T) {
		if got := pinSlotHashtag("t1", ""); got != "" {
			t.Errorf("got %q, want empty", got)
		}
	})
	t.Run("non-gw2 prefix falls back to prepend", func(t *testing.T) {
		got := pinSlotHashtag("t1", "weird:key")
		want := "{t1}:weird:key"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("two keys with same tag share slot tag", func(t *testing.T) {
		k1 := pinSlotHashtag("t1", "gw2:rl:key:t1:rpm:60s:42")
		k2 := pinSlotHashtag("t1", "gw2:rl:key:t1:rpm:60s:43")
		if extractHashtag(k1) != extractHashtag(k2) {
			t.Errorf("two keys with same tag must share hashtag; got %q vs %q", k1, k2)
		}
	})
}

// extractHashtag returns the content between the FIRST `{` and the
// matching `}` in s, mirroring Redis Cluster's slot-hashing rule.
// Returns "" if no valid `{...}` is present.
func extractHashtag(s string) string {
	open := -1
	for i := 0; i < len(s); i++ {
		if s[i] == '{' {
			open = i
			continue
		}
		if s[i] == '}' && open >= 0 && i > open+1 {
			return s[open+1 : i]
		}
	}
	return ""
}
