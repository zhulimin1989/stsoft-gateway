package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-26 #51-1 / #59 reproducer: rate-limit uses fixed-window
// counter (`window_id = now / window_seconds`). At the boundary
// (t=N*60s ± 1ms) a client can burn ALL of limit in window N then
// immediately burn another full limit in window N+1, getting 2×
// quota in <1ms.
//
// Post-fix contract: sliding-window-counter algorithm — read both
// current and previous window counters, weight prev by the
// remaining fraction of the elapsed window, reject when
// (prev_count * prev_weight + curr_count + incr) > limit.

// rateLimitSlidingWindowFakeRedis simulates the rate-limit Lua with
// support for both the legacy fixed-window algorithm (one key per
// policy) and the post-fix sliding-window algorithm (two keys per
// policy: curr + prev). Dispatch by KEYS count, mirroring the
// pattern used in rate_limit_incr_then_check_repro_test.go.
type rateLimitSlidingWindowFakeRedis struct {
	mu       sync.Mutex
	counters map[string]int64
	clock    gwclock.Clock
}

func newRateLimitSlidingWindowFakeRedis(clock gwclock.Clock) *rateLimitSlidingWindowFakeRedis {
	return &rateLimitSlidingWindowFakeRedis{
		counters: make(map[string]int64),
		clock:    clock,
	}
}

func (r *rateLimitSlidingWindowFakeRedis) Eval(_ context.Context, _ string, keys []string, args ...any) (any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(keys) == 0 {
		return []any{int64(1), "", int64(0), ""}, nil
	}
	// Determine algorithm by KEYS:ARGV ratio. Each policy emits 5 ARGV
	// entries. Pre-fix: 1 key per policy. Post-fix: 2 keys per policy
	// (curr + prev).
	keysPerPolicy := 1
	if len(keys)%2 == 0 && len(keys)*5/2 == len(args) {
		keysPerPolicy = 2
	}
	nowMs := r.clock.Now().UnixMilli()
	policies := len(keys) / keysPerPolicy
	for i := 0; i < policies; i++ {
		base := i * 5
		if base+4 >= len(args) {
			return nil, fmt.Errorf("missing args for policy %d", i)
		}
		limit, _ := svToInt64(args[base+0])
		incr, _ := svToInt64(args[base+1])
		windowMs, _ := svToInt64(args[base+2])
		name, _ := args[base+3].(string)
		pid, _ := args[base+4].(string)
		if limit <= 0 {
			continue
		}
		var currKey, prevKey string
		if keysPerPolicy == 2 {
			currKey = keys[i*2]
			prevKey = keys[i*2+1]
		} else {
			currKey = keys[i]
		}
		curCount := r.counters[currKey]
		var prevCount int64
		if prevKey != "" {
			prevCount = r.counters[prevKey]
		}
		var effective int64
		if keysPerPolicy == 2 && windowMs > 0 {
			elapsed := nowMs % windowMs
			// Round to nearest int.
			prevWeight := float64(windowMs-elapsed) / float64(windowMs)
			effective = int64(float64(prevCount)*prevWeight+0.5) + curCount
		} else {
			effective = curCount
		}
		if effective+incr > limit {
			return []any{int64(0), name, effective + incr, pid}, nil
		}
		r.counters[currKey] = curCount + incr
	}
	return []any{int64(1), "", int64(0), ""}, nil
}

func svToInt64(v any) (int64, error) {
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

// Unused stubs.
func (r *rateLimitSlidingWindowFakeRedis) Get(context.Context, string) (string, error) {
	return "", nil
}
func (r *rateLimitSlidingWindowFakeRedis) Set(context.Context, string, string, int) error {
	return nil
}
func (r *rateLimitSlidingWindowFakeRedis) Incr(context.Context, string) (int64, error) {
	return 0, nil
}
func (r *rateLimitSlidingWindowFakeRedis) IncrBy(context.Context, string, int64) (int64, error) {
	return 0, nil
}
func (r *rateLimitSlidingWindowFakeRedis) Decr(context.Context, string) (int64, error) {
	return 0, nil
}
func (r *rateLimitSlidingWindowFakeRedis) Del(context.Context, string) error { return nil }
func (r *rateLimitSlidingWindowFakeRedis) HGet(context.Context, string, string) (string, error) {
	return "", nil
}
func (r *rateLimitSlidingWindowFakeRedis) HSet(context.Context, string, string, string) error {
	return nil
}
func (r *rateLimitSlidingWindowFakeRedis) HDel(context.Context, string, string) error { return nil }
func (r *rateLimitSlidingWindowFakeRedis) HGetAll(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (r *rateLimitSlidingWindowFakeRedis) Subscribe(context.Context, string) (<-chan string, error) {
	return nil, nil
}
func (r *rateLimitSlidingWindowFakeRedis) Publish(context.Context, string, string) error { return nil }
func (r *rateLimitSlidingWindowFakeRedis) Ping(context.Context) error                    { return nil }
func (r *rateLimitSlidingWindowFakeRedis) PTTL(context.Context, string) (int64, error)   { return -1, nil }
func (r *rateLimitSlidingWindowFakeRedis) Close() error                                  { return nil }
func (r *rateLimitSlidingWindowFakeRedis) Expire(context.Context, string, int) error     { return nil }
func (r *rateLimitSlidingWindowFakeRedis) SMembers(context.Context, string) ([]string, error) {
	return nil, nil
}
func (r *rateLimitSlidingWindowFakeRedis) XAdd(context.Context, string, int64, map[string]string) (string, error) {
	return "", nil
}

var _ infra.RedisClient = (*rateLimitSlidingWindowFakeRedis)(nil)

// rpmPolicyWithTemplate returns an EffectivePolicy whose CountSuffix
// uses the canonical "{window_id}" placeholder, so subsequent
// materializeEffectivePolicy calls at different times produce
// different CountKeys.
func rpmPolicyWithTemplate(scope, scopeID string, limit int64) model.EffectivePolicy {
	return model.EffectivePolicy{
		Version:         model.PolicySchemaVersion,
		PolicyID:        "p-" + scope + "-" + scopeID,
		PolicyType:      "rate_limit",
		ControlSemantic: "hard_cutoff",
		Metric:          "rpm",
		Scope:           scope,
		ScopeID:         scopeID,
		Window:          "1m",
		LimitValue:      limit,
		RuntimeKeys: model.PolicyRuntimeKeys{
			Family:      "rl",
			CountSuffix: fmt.Sprintf("%s:%s:rpm:1m:{window_id}", scope, scopeID),
		},
	}
}

// TestRateLimit_BoundaryBurst_FixedWindowAllows2x demonstrates the
// CURRENT-CODE bug: limit=5 per 1m window. At t=59s (window N near
// boundary) issue 5 reqs → all pass. Advance 2s to t=61s (window
// N+1, 1s elapsed). Issue another request that, under sliding window,
// would see prev_count=5, weight≈0.983, effective≈5 → should reject.
// Under fixed-window: new key, counter=0, allows another 5 → 2× burst.
//
// Pre-fix code (single-key, fixed window): the post-boundary request
// passes (test asserts it MUST reject → FAIL).
// Post-fix code (two-key sliding window): the post-boundary request
// rejects (test PASSES).
func TestRateLimit_BoundaryBurst_PostBoundaryRequestRejected(t *testing.T) {
	clock := gwclock.NewFake(time.Date(2026, 5, 26, 14, 0, 59, 0, time.UTC))
	red := newRateLimitSlidingWindowFakeRedis(clock)
	ev := newRedisRateLimitPolicyEvaluator(red)
	ev.nowFn = clock.Now
	policyTemplate := rpmPolicyWithTemplate("tenant", "t1", 5)

	// Phase 1: at t=14:00:59, issue 5 requests filling the current
	// window's quota.
	materialized := materializeEffectivePolicy(policyTemplate, clock.Now(), "")
	req := RateLimitAdmissionRequest{
		Policies:     []model.EffectivePolicy{materialized},
		WindowMillis: 60000,
		RequestContext: &model.RequestContext{RequestID: "req-1"},
	}
	for i := 0; i < 5; i++ {
		if _, err := ev.EvaluateRateLimit(context.Background(), req); err != nil {
			t.Fatalf("phase 1 req %d should pass: %v", i+1, err)
		}
	}

	// Phase 2: advance 2 seconds → t=14:01:01 (next window, 1s elapsed).
	clock.Advance(2 * time.Second)
	materialized2 := materializeEffectivePolicy(policyTemplate, clock.Now(), "")
	if materialized.RuntimeKeys.CountKey == materialized2.RuntimeKeys.CountKey {
		t.Fatalf("test setup bug: post-boundary materialization should produce a different CountKey; got same key %q for both",
			materialized.RuntimeKeys.CountKey)
	}
	req2 := RateLimitAdmissionRequest{
		Policies:     []model.EffectivePolicy{materialized2},
		WindowMillis: 60000,
		RequestContext: &model.RequestContext{RequestID: "req-2"},
	}
	// Under sliding-window: prev=5, weight≈59/60≈0.983, effective≈5,
	// effective+1=6 > limit(5) → reject.
	// Under fixed-window: new key, count=0, 0+1<=5 → pass (the BUG).
	_, err := ev.EvaluateRateLimit(context.Background(), req2)
	if err == nil {
		t.Fatalf("post-boundary request must reject under sliding-window — 2× burst is the bug. "+
			"Issued 5 reqs in window N at t=14:00:59, then advanced 2s into window N+1 at t=14:01:01. " +
			"Sliding window must see prev=5 weighted by ~0.983 → effective≈5 → request rejected. " +
			"Fixed window (current bug) sees a fresh counter at the new window's key and lets it through.")
	}
}

// TestRateLimit_SteadyState_WithinSingleWindow_StillWorks pins the
// non-boundary happy path: 5 requests within the same window of a
// limit=5 policy all pass, the 6th rejects. Regression guard for
// the fix not accidentally over-rejecting inside a window.
func TestRateLimit_SteadyState_WithinSingleWindow(t *testing.T) {
	clock := gwclock.NewFake(time.Date(2026, 5, 26, 14, 0, 30, 0, time.UTC))
	red := newRateLimitSlidingWindowFakeRedis(clock)
	ev := newRedisRateLimitPolicyEvaluator(red)
	ev.nowFn = clock.Now
	policy := materializeEffectivePolicy(rpmPolicyWithTemplate("tenant", "t2", 5), clock.Now(), "")
	req := RateLimitAdmissionRequest{
		Policies:       []model.EffectivePolicy{policy},
		WindowMillis:   60000,
		RequestContext: &model.RequestContext{RequestID: "req-steady"},
	}
	for i := 0; i < 5; i++ {
		clock.Advance(time.Second)
		if _, err := ev.EvaluateRateLimit(context.Background(), req); err != nil {
			t.Fatalf("steady-state req %d/5 should pass: %v", i+1, err)
		}
	}
	clock.Advance(time.Second)
	if _, err := ev.EvaluateRateLimit(context.Background(), req); err == nil {
		t.Fatal("6th request in same window must reject")
	}
}

// TestRateLimit_PrevWindowFades verifies the WEIGHTED part of the
// sliding window: as elapsed time in the current window grows,
// prev_count's contribution shrinks. By mid-window (30s in), prev
// counts at 50% weight → 5 prev * 0.5 = 2.5 → effective+1=3.5 < 5 → allow.
func TestRateLimit_PrevWindowFades_MidWindowAllowsMore(t *testing.T) {
	clock := gwclock.NewFake(time.Date(2026, 5, 26, 14, 0, 59, 0, time.UTC))
	red := newRateLimitSlidingWindowFakeRedis(clock)
	ev := newRedisRateLimitPolicyEvaluator(red)
	ev.nowFn = clock.Now
	tmpl := rpmPolicyWithTemplate("tenant", "t3", 5)

	// Fill window N.
	pol1 := materializeEffectivePolicy(tmpl, clock.Now(), "")
	req1 := RateLimitAdmissionRequest{
		Policies:     []model.EffectivePolicy{pol1},
		WindowMillis: 60000,
		RequestContext: &model.RequestContext{RequestID: "r"},
	}
	for i := 0; i < 5; i++ {
		if _, err := ev.EvaluateRateLimit(context.Background(), req1); err != nil {
			t.Fatalf("fill phase req %d: %v", i+1, err)
		}
	}

	// Jump to mid window N+1 (~30s elapsed). prev_weight = 30/60 = 0.5.
	// effective = 5 * 0.5 = 2.5 ≈ round to 3.
	clock.Advance(31 * time.Second) // 14:00:59 + 31s = 14:01:30, that's 30s into window N+1
	pol2 := materializeEffectivePolicy(tmpl, clock.Now(), "")
	req2 := RateLimitAdmissionRequest{
		Policies:     []model.EffectivePolicy{pol2},
		WindowMillis: 60000,
		RequestContext: &model.RequestContext{RequestID: "r2"},
	}
	// Should allow up to (limit - effective) = (5 - 3) = 2 more in this window.
	pass := 0
	for i := 0; i < 3; i++ {
		if _, err := ev.EvaluateRateLimit(context.Background(), req2); err == nil {
			pass++
		}
	}
	if pass < 2 {
		t.Errorf("mid-window with faded prev should allow at least 2 more (effective=3 of limit=5); got pass=%d", pass)
	}
	if pass > 2 {
		t.Errorf("mid-window with faded prev should NOT allow 3 (effective+3=6>5); got pass=%d", pass)
	}
}

// Lua source canary: the production luaRateLimitWindow MUST include
// the sliding-window markers. Tightens the contract between the Go
// evaluator that builds KEYS list and the Lua that interprets them.
func TestLuaRateLimitWindow_ContainsSlidingWindowMarkers(t *testing.T) {
	// Each one must appear; if a future "optimization" removes any,
	// the algorithm degrades back to fixed-window and the boundary bug
	// returns.
	markers := []string{
		"TIME",          // server clock for elapsed calculation
		"prev",          // prev key handled
		"effective",     // effective count computed
		"window_ms",     // explicit window duration in args
	}
	for _, m := range markers {
		if !strings.Contains(luaRateLimitWindow, m) {
			t.Errorf("luaRateLimitWindow missing sliding-window marker %q — algorithm may have regressed to fixed-window", m)
		}
	}
}
