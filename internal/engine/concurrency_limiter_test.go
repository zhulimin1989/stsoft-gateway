package engine

import (
	"context"
	"testing"
)

// Design ref: 测试用例 3.2.1 未达上限
func TestSimpleConcurrency_UnderLimit(t *testing.T) {
	redis := newMockRedis()
	limiter := NewSimpleConcurrencyLimiter(redis)
	ctx := context.Background()

	count, err := limiter.Acquire(ctx, "gw:cc:key:{key:k1}:count", 5)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if count != 1 {
		t.Errorf("expected count 1, got %d", count)
	}
}

// Design ref: 测试用例 3.2.2 不限制
func TestSimpleConcurrency_ZeroLimit(t *testing.T) {
	redis := newMockRedis()
	limiter := NewSimpleConcurrencyLimiter(redis)
	ctx := context.Background()

	_, err := limiter.Acquire(ctx, "gw:cc:key:{key:k1}:count", 0)
	if err != nil {
		t.Fatalf("expected no error for zero limit, got: %v", err)
	}
}

// Design ref: 测试用例 3.2.3 达到上限
func TestSimpleConcurrency_ExceedLimit(t *testing.T) {
	redis := newMockRedis()
	limiter := NewSimpleConcurrencyLimiter(redis)
	ctx := context.Background()
	key := "gw:cc:key:{key:k1}:count"

	// Acquire 2 slots
	limiter.Acquire(ctx, key, 2)
	limiter.Acquire(ctx, key, 2)

	// 3rd should fail
	_, err := limiter.Acquire(ctx, key, 2)
	if err != ErrConcurrencyExceeded {
		t.Errorf("expected ErrConcurrencyExceeded, got: %v", err)
	}
}

// Design ref: 测试用例 3.2.4 恰好到达上限
func TestSimpleConcurrency_ExactLimit(t *testing.T) {
	redis := newMockRedis()
	limiter := NewSimpleConcurrencyLimiter(redis)
	ctx := context.Background()
	key := "gw:cc:key:{key:k1}:count"

	// Acquire exactly 2 slots (limit=2)
	limiter.Acquire(ctx, key, 2)
	count, err := limiter.Acquire(ctx, key, 2)
	if err != nil {
		t.Fatalf("expected no error at exact limit, got: %v", err)
	}
	if count != 2 {
		t.Errorf("expected count 2, got %d", count)
	}
}

// Design ref: 测试用例 3.2.5 释放后恢复
func TestSimpleConcurrency_ReleaseRecovery(t *testing.T) {
	redis := newMockRedis()
	limiter := NewSimpleConcurrencyLimiter(redis)
	ctx := context.Background()
	key := "gw:cc:key:{key:k1}:count"

	// Fill up
	limiter.Acquire(ctx, key, 2)
	limiter.Acquire(ctx, key, 2)

	// Release one
	limiter.Release(ctx, key)

	// Should be able to acquire again
	_, err := limiter.Acquire(ctx, key, 2)
	if err != nil {
		t.Fatalf("expected success after release, got: %v", err)
	}
}

// Design ref: 测试用例 3.2.7 Redis down → fail-open
func TestSimpleConcurrency_RedisDown_FailOpen(t *testing.T) {
	redis := newFailingRedis()
	limiter := NewSimpleConcurrencyLimiter(redis)
	ctx := context.Background()

	_, err := limiter.Acquire(ctx, "gw:cc:key:{key:k1}:count", 5)
	if err != nil {
		t.Fatalf("expected fail-open, got: %v", err)
	}
}

func TestSimpleConcurrency_LuaPath_AcquireRelease(t *testing.T) {
	redis := newMockRedis()
	limiter := NewSimpleConcurrencyLimiter(redis)
	ctx := context.Background()
	key := "gw:cc:key:{key:lua-test}:count"

	// First acquire should succeed
	count, err := limiter.Acquire(ctx, key, 2)
	if err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}
	if count != 1 {
		t.Errorf("expected count 1, got %d", count)
	}

	// Second acquire should succeed
	count2, err := limiter.Acquire(ctx, key, 2)
	if err != nil {
		t.Fatalf("second acquire failed: %v", err)
	}
	if count2 != 2 {
		t.Errorf("expected count 2, got %d", count2)
	}

	// Third acquire should be rejected (over limit)
	_, err = limiter.Acquire(ctx, key, 2)
	if err != ErrConcurrencyExceeded {
		t.Errorf("expected ErrConcurrencyExceeded, got %v", err)
	}

	// Release one slot
	limiter.Release(ctx, key)

	// Should be able to acquire again
	_, err = limiter.Acquire(ctx, key, 2)
	if err != nil {
		t.Fatalf("acquire after release failed: %v", err)
	}
}
