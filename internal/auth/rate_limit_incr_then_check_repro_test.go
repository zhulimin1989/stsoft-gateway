package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-26 #55 reproducer: luaRateLimitWindow does INCRBY first then
// checks `cur > limit`. Rejected requests still leave the increment on
// the counter, so a malicious / mis-configured client banging the limit
// pushes the count past the limit and starves out other consumers in
// the same window.
//
// Post-fix contract: check first, only INCR on pass.

// rateLimitFakeRedis simulates the rate-limit Lua against an in-memory
// counter map. It pattern-matches the script source to decide which
// algorithm to run, so the SAME test fixture exercises the production
// Lua: pre-fix it runs the INCR-then-check semantics (reproducer fails);
// post-fix it runs the check-then-INCR semantics (test passes).
type rateLimitFakeRedis struct {
	mu       sync.Mutex
	counters map[string]int64
	// algorithm captured at first Eval, sourced from the script content.
	// "incr_then_check" or "check_then_incr".
	algorithm string
}

func newRateLimitFakeRedis() *rateLimitFakeRedis {
	return &rateLimitFakeRedis{counters: make(map[string]int64)}
}

// Eval interprets the luaRateLimitWindow script:
//   KEYS[i] = counter key
//   ARGV[5*(i-1)+1..5] = limit, incr, ttl_ms, name, pid
//
// Both algorithms (old/new) end up the same on the FIRST request to a
// fresh counter; they differ on what happens to the counter when a
// request is REJECTED.
func (r *rateLimitFakeRedis) Eval(_ context.Context, script string, keys []string, args ...any) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.algorithm == "" {
		switch {
		case strings.Contains(script, "effective + incr > limit"):
			// #51-1 / #59: sliding window — 2 keys per policy. The bug
			// shape this fake exercises (#55: rejected requests inflating
			// counter) is now subsumed by the sliding-window algorithm
			// which is also check-before-write. Treat as check_then_incr
			// for these tests: the first key per pair is the current
			// window's counter — ignore the prev key, ignore TIME.
			r.algorithm = "check_then_incr_sliding"
		case strings.Contains(script, "if cur + incr > limit") ||
			strings.Contains(script, "cur + incr > limit"):
			r.algorithm = "check_then_incr"
		case strings.Contains(script, "INCRBY") && strings.Contains(script, "if cur > limit"):
			r.algorithm = "incr_then_check"
		default:
			return nil, fmt.Errorf("rateLimitFakeRedis: unrecognized script pattern")
		}
	}

	keysPerPolicy := 1
	if r.algorithm == "check_then_incr_sliding" {
		keysPerPolicy = 2
	}
	policies := len(keys) / keysPerPolicy
	for i := 0; i < policies; i++ {
		base := i * 5
		if base+4 >= len(args) {
			return nil, fmt.Errorf("rateLimitFakeRedis: missing args for policy %d", i)
		}
		limit, _ := toInt64(args[base+0])
		incr, _ := toInt64(args[base+1])
		name, _ := args[base+3].(string)
		pid, _ := args[base+4].(string)
		if limit <= 0 {
			continue
		}
		key := keys[i*keysPerPolicy] // current-window key in both layouts
		cur := r.counters[key]

		switch r.algorithm {
		case "incr_then_check":
			// OLD: unconditionally INCR, then test. Rejected requests
			// leave the increment on the counter — the bug.
			cur += incr
			r.counters[key] = cur
			if cur > limit {
				return []any{int64(0), name, cur, pid}, nil
			}
		case "check_then_incr", "check_then_incr_sliding":
			// NEW: test attempted value first; only commit on pass.
			// Sliding-window's prev contribution is exercised in the
			// dedicated rate_limit_sliding_window_repro_test.go fake
			// (which advances clock); these #55 tests stay clock-frozen
			// and don't need the prev term.
			if cur+incr > limit {
				return []any{int64(0), name, cur + incr, pid}, nil
			}
			r.counters[key] = cur + incr
		}
	}
	return []any{int64(1), "", int64(0), ""}, nil
}

func (r *rateLimitFakeRedis) get(key string) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counters[key]
}

// Unused infra.RedisClient stubs.
func (r *rateLimitFakeRedis) Get(context.Context, string) (string, error)              { return "", nil }
func (r *rateLimitFakeRedis) Set(context.Context, string, string, int) error           { return nil }
func (r *rateLimitFakeRedis) Incr(context.Context, string) (int64, error)              { return 0, nil }
func (r *rateLimitFakeRedis) IncrBy(context.Context, string, int64) (int64, error)     { return 0, nil }
func (r *rateLimitFakeRedis) Decr(context.Context, string) (int64, error)              { return 0, nil }
func (r *rateLimitFakeRedis) Del(context.Context, string) error                        { return nil }
func (r *rateLimitFakeRedis) HGet(context.Context, string, string) (string, error)     { return "", nil }
func (r *rateLimitFakeRedis) HSet(context.Context, string, string, string) error       { return nil }
func (r *rateLimitFakeRedis) HDel(context.Context, string, string) error               { return nil }
func (r *rateLimitFakeRedis) HGetAll(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (r *rateLimitFakeRedis) Subscribe(context.Context, string) (<-chan string, error) { return nil, nil }
func (r *rateLimitFakeRedis) Publish(context.Context, string, string) error            { return nil }
func (r *rateLimitFakeRedis) Ping(context.Context) error                               { return nil }
func (r *rateLimitFakeRedis) PTTL(context.Context, string) (int64, error)              { return -1, nil }
func (r *rateLimitFakeRedis) Expire(context.Context, string, int) error                { return nil }
func (r *rateLimitFakeRedis) SMembers(context.Context, string) ([]string, error)       { return nil, nil }
func (r *rateLimitFakeRedis) Close() error                                              { return nil }
func (r *rateLimitFakeRedis) XAdd(context.Context, string, int64, map[string]string) (string, error) {
	return "", nil
}

func toInt64(v any) (int64, error) {
	switch x := v.(type) {
	case int:
		return int64(x), nil
	case int64:
		return x, nil
	case int32:
		return int64(x), nil
	case uint:
		return int64(x), nil
	case uint64:
		return int64(x), nil
	}
	return 0, errors.New("not int")
}

var _ infra.RedisClient = (*rateLimitFakeRedis)(nil)

// helper to construct one policy quickly.
func rpmPolicy(key string, limit int64) model.EffectivePolicy {
	return model.EffectivePolicy{
		PolicyType:  "rate_limit",
		PolicyID:    "p-" + key,
		Metric:      "rpm",
		LimitValue:  limit,
		Window:      "60s",
		Scope:       "tenant",
		ScopeID:     "t-1",
		RuntimeKeys: model.PolicyRuntimeKeys{CountKey: key},
	}
}

// TestRateLimit_RejectedRequestsDoNotInflateCounter is the core bug
// repro. Limit=5. Send 5 requests (all pass), then 5 more (all reject).
// Under the new algorithm the counter must stop at 5. Under the old
// algorithm it climbs to 10 — pinning that the counter doesn't go past
// the limit is the fix invariant.
func TestRateLimit_RejectedRequestsDoNotInflateCounter(t *testing.T) {
	red := newRateLimitFakeRedis()
	ev := newRedisRateLimitPolicyEvaluator(red)
	const baseKey = "gw2:rl:tenant:t1:rpm:1m:0"
	// 2026-05-27 cluster-compat: keys are slot-pinned via pinSlotHashtag
	// (tag = policy.ScopeID = "t-1") before EVAL, so the actual Redis
	// key the Lua writes is the post-pin form. Compute it the same way
	// the evaluator does so we can read the counter back.
	key := pinSlotHashtag("t-1", baseKey)
	req := RateLimitAdmissionRequest{
		Policies:     []model.EffectivePolicy{rpmPolicy(baseKey, 5)},
		WindowMillis: 60000,
	}

	// 5 legitimate requests, all pass.
	for i := 0; i < 5; i++ {
		_, err := ev.EvaluateRateLimit(context.Background(), req)
		if err != nil {
			t.Fatalf("req %d: unexpected reject; err=%v", i+1, err)
		}
	}
	if got := red.get(key); got != 5 {
		t.Fatalf("after 5 pass: counter must be 5, got %d", got)
	}

	// 5 over-limit requests, all reject.
	for i := 0; i < 5; i++ {
		_, err := ev.EvaluateRateLimit(context.Background(), req)
		if err == nil {
			t.Fatalf("req %d: expected reject", i+6)
		}
	}

	// THE invariant: rejected requests must NOT have inflated the counter.
	// Pre-fix Lua: counter is now 10 (every reject still INCR'd by 1).
	// Post-fix Lua: counter stays at 5.
	if got := red.get(key); got > 5 {
		t.Fatalf("rejected requests inflated counter: got %d, must stay at limit 5 (incr-then-check bug)", got)
	}
}

// TestRateLimit_LegitimateUserNotStarvedByAttacker demonstrates the
// user-visible consequence: when an attacker burns the window, a
// legitimate user arriving later in the same window should still get
// served IF the window has been advanced (counter ticked over to next
// minute). In current code the counter inflates past limit so even
// after the window advances, the count is already at limit+N — the
// legitimate user is rejected.
//
// We can't advance the test clock without TTL handling in the fake,
// so this test pins a weaker invariant: counter never grows past limit
// across an attack burst.
func TestRateLimit_AttackBurst_CounterCappedAtLimit(t *testing.T) {
	red := newRateLimitFakeRedis()
	ev := newRedisRateLimitPolicyEvaluator(red)
	const baseKey = "gw2:rl:tenant:t1:rpm:1m:0"
	// 2026-05-27 cluster-compat: see TestRateLimit_RejectedRequestsDoNotInflateCounter.
	key := pinSlotHashtag("t-1", baseKey)
	req := RateLimitAdmissionRequest{
		Policies:     []model.EffectivePolicy{rpmPolicy(baseKey, 10)},
		WindowMillis: 60000,
	}

	// Pound the limit: 1000 requests, only first 10 should pass.
	rejects := 0
	for i := 0; i < 1000; i++ {
		_, err := ev.EvaluateRateLimit(context.Background(), req)
		if err != nil {
			rejects++
		}
	}
	if rejects != 990 {
		t.Errorf("expected exactly 990 rejects (10 pass + 990 reject), got %d", rejects)
	}
	if got := red.get(key); got > 10 {
		t.Fatalf("attack inflated counter past limit: got %d, must stay <=10. "+
			"This is the #55 bug — pre-fix Lua INCR-then-check leaves rejected requests on the counter, "+
			"so a 1000-rps attacker can drive the counter to 1000 within the window, "+
			"locking out every other tenant the next time their request arrives.", got)
	}
}
