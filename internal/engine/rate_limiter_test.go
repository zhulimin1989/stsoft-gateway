package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/clock"
)

// Design ref: 测试用例 3.1.1 正常速率
func TestFixedWindow_NormalRate(t *testing.T) {
	redis := newMockRedis()
	limiter := NewFixedWindowLimiter(redis, 60000)
	ctx := context.Background()

	result, err := limiter.Allow(ctx, "gw:rpm:key:k1:100", 100)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Allowed {
		t.Error("expected allowed")
	}
	if result.Remaining != 99 {
		t.Errorf("expected remaining 99, got %d", result.Remaining)
	}
}

// Design ref: 测试用例 3.1.2 不限速
func TestFixedWindow_ZeroLimit(t *testing.T) {
	redis := newMockRedis()
	limiter := NewFixedWindowLimiter(redis, 60000)
	ctx := context.Background()

	result, err := limiter.Allow(ctx, "gw:rpm:key:k1:100", 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Allowed {
		t.Error("expected allowed for zero limit")
	}
}

// Design ref: 测试用例 3.1.3 超过限额
func TestFixedWindow_ExceedLimit(t *testing.T) {
	redis := newMockRedis()
	limiter := NewFixedWindowLimiter(redis, 60000)
	ctx := context.Background()
	key := "gw:rpm:key:k1:100"

	// Use up all 3 slots
	for i := 0; i < 3; i++ {
		result, _ := limiter.Allow(ctx, key, 3)
		if !result.Allowed {
			t.Fatalf("request %d should be allowed", i+1)
		}
	}

	// 4th should be rejected
	result, _ := limiter.Allow(ctx, key, 3)
	if result.Allowed {
		t.Error("4th request should be rejected")
	}
	if result.Remaining != 0 {
		t.Errorf("expected remaining 0, got %d", result.Remaining)
	}
}

// Design ref: 测试用例 3.1.4 恰好到达限额
func TestFixedWindow_ExactLimit(t *testing.T) {
	redis := newMockRedis()
	limiter := NewFixedWindowLimiter(redis, 60000)
	ctx := context.Background()
	key := "gw:rpm:key:k1:100"

	// Use up exactly 3 slots
	var lastResult *RateLimitResult
	for i := 0; i < 3; i++ {
		lastResult, _ = limiter.Allow(ctx, key, 3)
	}

	if !lastResult.Allowed {
		t.Error("3rd request (exact limit) should be allowed")
	}
	if lastResult.Remaining != 0 {
		t.Errorf("expected remaining 0, got %d", lastResult.Remaining)
	}
}

// Design ref: 测试用例 3.1.6 两个 Key 不互相影响
func TestFixedWindow_DifferentKeysIsolated(t *testing.T) {
	redis := newMockRedis()
	limiter := NewFixedWindowLimiter(redis, 60000)
	ctx := context.Background()

	// Key A uses up limit
	for i := 0; i < 3; i++ {
		limiter.Allow(ctx, "gw:rpm:key:a:100", 3)
	}
	resultA, _ := limiter.Allow(ctx, "gw:rpm:key:a:100", 3)
	if resultA.Allowed {
		t.Error("Key A should be rejected")
	}

	// Key B should still be allowed
	resultB, _ := limiter.Allow(ctx, "gw:rpm:key:b:100", 3)
	if !resultB.Allowed {
		t.Error("Key B should be allowed (isolated from A)")
	}
}

// A7 (fail-open policy): when Redis is down, the limiter must NOT
// reject legitimate users — short-term over-limit is preferable.
// Caller can detect the degraded state via RateLimitResult.FailOpen
// and the gw_redis_fail_open_total{purpose="rate_limit"} metric.
func TestFixedWindow_RedisDown_FailsOpen(t *testing.T) {
	redis := newFailingRedis()
	limiter := NewFixedWindowLimiter(redis, 60000)
	ctx := context.Background()

	result, err := limiter.Allow(ctx, "gw:rpm:key:k1:100", 10)
	if err != nil {
		t.Fatalf("expected nil error (fail-open) when Redis is down, got %v", err)
	}
	if !result.Allowed {
		t.Error("expected Allowed=true (fail-open) when Redis is down")
	}
	if !result.FailOpen {
		t.Error("expected FailOpen=true so caller knows the limit was not actually checked")
	}
}

func TestWindowKey_Format(t *testing.T) {
	key := WindowKey("gw:rpm:key", "k123", 60000)
	if key == "" {
		t.Error("expected non-empty key")
	}
	// Should contain prefix and key ID
	if !containsStr(key, "gw:rpm:key") || !containsStr(key, "k123") {
		t.Errorf("unexpected key format: %s", key)
	}
}

func TestWindowKey_SameWindow(t *testing.T) {
	k1 := WindowKey("gw:rpm:key", "k1", 60000)
	k2 := WindowKey("gw:rpm:key", "k1", 60000)
	if k1 != k2 {
		t.Error("same input within same minute should produce same key")
	}
}

func TestWindowKey_DifferentIDs(t *testing.T) {
	k1 := WindowKey("gw:rpm:key", "k1", 60000)
	k2 := WindowKey("gw:rpm:key", "k2", 60000)
	if k1 == k2 {
		t.Error("different key IDs should produce different keys")
	}
}

func TestWindowKeyAt_UsesProvidedTime(t *testing.T) {
	now := time.Unix(1700000000, 0)
	k1 := WindowKeyAt("gw:rpm:key", "k1", 60000, now)
	k2 := WindowKeyAt("gw:rpm:key", "k1", 60000, now.Add(30*time.Second))
	k3 := WindowKeyAt("gw:rpm:key", "k1", 60000, now.Add(61*time.Second))
	if k1 != k2 {
		t.Fatalf("same minute should keep same key: %q vs %q", k1, k2)
	}
	if k1 == k3 {
		t.Fatalf("different minute should produce different key: %q vs %q", k1, k3)
	}
}

func TestToInt64_Types(t *testing.T) {
	if ToInt64(int64(42)) != 42 {
		t.Error("int64 conversion failed")
	}
	if ToInt64(int(42)) != 42 {
		t.Error("int conversion failed")
	}
	if ToInt64(float64(42.0)) != 42 {
		t.Error("float64 conversion failed")
	}
	if ToInt64("not a number") != 0 {
		t.Error("expected 0 for unknown type")
	}
}

func containsStr(s, sub string) bool {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestFixedWindowLimiter_RedisError_FailsOpen(t *testing.T) {
	r := &mockRedis{err: errors.New("conn refused"), data: make(map[string]string)}
	l := NewFixedWindowLimiter(r, 60000)
	result, err := l.Allow(context.Background(), "key", 100)
	if err != nil {
		t.Fatalf("expected nil error (fail-open), got %v", err)
	}
	if !result.Allowed {
		t.Fatal("expected Allowed=true (fail-open) when Redis fails")
	}
	if !result.FailOpen {
		t.Fatal("expected FailOpen=true so caller can log / instrument the degraded state")
	}
}

func TestFixedWindowLimiterN_RedisError_FailsOpen(t *testing.T) {
	r := &mockRedis{err: errors.New("conn refused"), data: make(map[string]string)}
	l := NewFixedWindowLimiter(r, 60000)
	result, err := l.AllowN(context.Background(), "key", 100, 10)
	if err != nil {
		t.Fatalf("expected nil error (fail-open), got %v", err)
	}
	if !result.Allowed {
		t.Fatal("expected Allowed=true (fail-open) when Redis fails")
	}
	if !result.FailOpen {
		t.Fatal("expected FailOpen=true")
	}
}

func TestFixedWindowLimiter_ResetAtUsesInjectedClock(t *testing.T) {
	start := time.Unix(1700000000, 0)
	clk := clock.NewFake(start)
	redis := newMockRedis()
	limiter := NewFixedWindowLimiterWithClock(redis, 60000, clk)

	result, err := limiter.Allow(context.Background(), "gw:rpm:key:k1:100", 100)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := result.ResetAt, start.Add(time.Minute); !got.Equal(want) {
		t.Fatalf("reset_at = %s, want %s", got, want)
	}
}

func BenchmarkWindowKey(b *testing.B) {
	for i := 0; i < b.N; i++ {
		_ = WindowKey("gw:rpm:key", "key-id-123456", 60000)
	}
}

func TestLocalTokenBucketLimiter_AllowsWithinCapacity(t *testing.T) {
	limiter := NewLocalTokenBucketLimiter(60000, time.Minute)

	res, err := limiter.Allow(context.Background(), "local:key:1", 2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Allowed {
		t.Fatal("expected first token to be allowed")
	}

	res, err = limiter.Allow(context.Background(), "local:key:1", 2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Allowed {
		t.Fatal("expected second token to be allowed")
	}
}

func TestLocalTokenBucketLimiter_RejectsWhenEmpty(t *testing.T) {
	limiter := NewLocalTokenBucketLimiter(60000, time.Minute)

	for i := 0; i < 2; i++ {
		if _, err := limiter.Allow(context.Background(), "local:key:2", 2); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	res, err := limiter.Allow(context.Background(), "local:key:2", 2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Allowed {
		t.Fatal("expected third request to be rate limited")
	}
}

func TestLocalTokenBucketLimiter_RefillsOverTime(t *testing.T) {
	clk := clock.NewFake(time.Unix(1700000000, 0))
	limiter := NewLocalTokenBucketLimiterWithClock(100, time.Minute, clk)

	if _, err := limiter.Allow(context.Background(), "local:key:3", 1); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	res, err := limiter.Allow(context.Background(), "local:key:3", 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Allowed {
		t.Fatal("expected immediate second request to be blocked")
	}

	clk.Advance(120 * time.Millisecond)

	res, err = limiter.Allow(context.Background(), "local:key:3", 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Allowed {
		t.Fatal("expected token bucket to refill after wait")
	}
}

func TestLocalTokenBucketLimiter_AllowNConsumesMultipleTokens(t *testing.T) {
	limiter := NewLocalTokenBucketLimiter(60000, time.Minute)

	res, err := limiter.AllowN(context.Background(), "local:key:4", 5, 3)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Allowed {
		t.Fatal("expected AllowN to pass within capacity")
	}
	if res.Remaining != 2 {
		t.Fatalf("expected remaining 2, got %d", res.Remaining)
	}
}
