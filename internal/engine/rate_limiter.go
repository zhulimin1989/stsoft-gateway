package engine

import (
	"context"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/observe"
)

// RateLimiter checks whether a request is within rate limits.
// Design ref: 编码实施计划.md 四-5.2 限流器接口
type RateLimiter interface {
	// Allow increments the counter by 1 and checks against limit.
	Allow(ctx context.Context, key string, limit int) (*RateLimitResult, error)
	// AllowN increments the counter by n and checks against limit. Used for token-based (TPM) limits.
	AllowN(ctx context.Context, key string, limit int, n int) (*RateLimitResult, error)
}

// RateLimitResult holds the result of a rate limit check.
type RateLimitResult struct {
	Allowed   bool
	Current   int64
	Limit     int
	Remaining int
	ResetAt   time.Time
	// FailOpen is true when this result was synthesized after a Redis
	// error (the limit could not be checked). Callers can choose to
	// emit a different log line / response header in this case but
	// MUST NOT treat the request as denied — fail-open policy applies
	// per docs §4.3.
	FailOpen bool
}

// FixedWindowLimiter implements rate limiting using Redis fixed-window counters.
// Design ref: 网关功能.md 二-9 用户维度 QPS
type FixedWindowLimiter struct {
	redis    infra.RedisClient
	windowMs int64
	clock    clock.Clock
}

// LocalTokenBucketLimiter implements an in-memory token bucket.
// It is node-local by design and trades global accuracy for hot-path performance.
type LocalTokenBucketLimiter struct {
	mu        sync.Mutex
	buckets   map[string]*tokenBucket
	window    time.Duration
	idleTTL   time.Duration
	sweepTick atomic.Uint64
	clock     clock.Clock
}

type tokenBucket struct {
	tokens     float64
	lastRefill time.Time
	lastSeen   time.Time
}

// NewFixedWindowLimiter creates a rate limiter with the given window size.
func NewFixedWindowLimiter(redis infra.RedisClient, windowMs int64) *FixedWindowLimiter {
	return NewFixedWindowLimiterWithClock(redis, windowMs, clock.System{})
}

func NewLocalTokenBucketLimiter(windowMs int64, idleTTL time.Duration) *LocalTokenBucketLimiter {
	return NewLocalTokenBucketLimiterWithClock(windowMs, idleTTL, clock.System{})
}

func NewFixedWindowLimiterWithClock(redis infra.RedisClient, windowMs int64, clk clock.Clock) *FixedWindowLimiter {
	if clk == nil {
		clk = clock.System{}
	}
	return &FixedWindowLimiter{redis: redis, windowMs: windowMs, clock: clk}
}

func NewLocalTokenBucketLimiterWithClock(windowMs int64, idleTTL time.Duration, clk clock.Clock) *LocalTokenBucketLimiter {
	if windowMs <= 0 {
		windowMs = 60000
	}
	window := time.Duration(windowMs) * time.Millisecond
	if idleTTL <= 0 {
		idleTTL = 5 * time.Minute
	}
	if clk == nil {
		clk = clock.System{}
	}
	return &LocalTokenBucketLimiter{
		buckets: make(map[string]*tokenBucket),
		window:  window,
		idleTTL: idleTTL,
		clock:   clk,
	}
}

// SetWindowMs atomically replaces the bucket refill window. New buckets
// created after this call will refill at the new rate; existing buckets
// continue using their current state but their next refill computation
// reads the new window. Safe under concurrent AllowN calls — both take
// the same mu.
//
// Used by platform_update Pub/Sub to hot-update PreAuth IP limiter
// without restart. Zero / negative values are clamped to a safe 60s
// default so an incomplete payload never silently breaks rate limiting.
func (l *LocalTokenBucketLimiter) SetWindowMs(windowMs int64) {
	if windowMs <= 0 {
		windowMs = 60000
	}
	l.mu.Lock()
	l.window = time.Duration(windowMs) * time.Millisecond
	l.mu.Unlock()
}

// luaRateLimit is the atomic check+increment Lua script.
// Returns {allowed(0/1), current_count, ttl_ms}
const luaRateLimit = `
local key = KEYS[1]
local limit = tonumber(ARGV[1])
local window_ms = tonumber(ARGV[2])

local current = tonumber(redis.call('GET', key) or '0')
if current >= limit then
    local ttl = redis.call('PTTL', key)
    if ttl < 0 then ttl = window_ms end
    return {0, current, ttl}
end

current = redis.call('INCR', key)
-- Defensive: every successful INCR ensures the key has a TTL. The original
-- code only PEXPIRE'd on the current==1 branch — under Redis main failover
-- (or any case where the INCR-creating client crashed before the next op
-- replicated) the key could stay alive without a TTL and counter would
-- never reset, leaking the rate-limit闸门 until manual DEL. PTTL is O(1).
if redis.call('PTTL', key) < 0 then
    redis.call('PEXPIRE', key, window_ms)
end

local ttl = redis.call('PTTL', key)
return {1, current, ttl}
`

func (l *FixedWindowLimiter) Allow(ctx context.Context, key string, limit int) (*RateLimitResult, error) {
	if limit <= 0 {
		// 0 = no limit
		return &RateLimitResult{Allowed: true, Limit: 0, Remaining: 0}, nil
	}

	result, err := l.redis.Eval(ctx, luaRateLimit, []string{key}, limit, l.windowMs)
	if err != nil {
		// Fail-open: a slow / unavailable Redis must NOT lock legitimate
		// users out of the service. Short-term over-limit traffic is the
		// acceptable cost (consumer-side billing / audit still sees the
		// requests). The error is surfaced via metric so SRE can react
		// even though the caller treats this as "allowed".
		observe.RecordRedisFailOpen("rate_limit", observe.ClassifyRedisError(err))
		return &RateLimitResult{Allowed: true, Limit: limit, FailOpen: true}, nil
	}

	values, ok := result.([]any)
	if !ok || len(values) < 3 {
		return &RateLimitResult{Allowed: true, Limit: limit}, nil
	}

	allowed := ToInt64(values[0]) == 1
	current := ToInt64(values[1])
	ttlMs := ToInt64(values[2])

	remaining := int(int64(limit) - current)
	if remaining < 0 {
		remaining = 0
	}

	return &RateLimitResult{
		Allowed:   allowed,
		Current:   current,
		Limit:     limit,
		Remaining: remaining,
		ResetAt:   l.clock.Now().Add(time.Duration(ttlMs) * time.Millisecond),
	}, nil
}

func (l *LocalTokenBucketLimiter) Allow(ctx context.Context, key string, limit int) (*RateLimitResult, error) {
	return l.AllowN(ctx, key, limit, 1)
}

// luaRateLimitN is the atomic check+increment-by-N Lua script for token-based limits (TPM).
// ARGV[3] = increment amount (number of tokens)
const luaRateLimitN = `
local key = KEYS[1]
local limit = tonumber(ARGV[1])
local window_ms = tonumber(ARGV[2])
local n = tonumber(ARGV[3])

local current = tonumber(redis.call('GET', key) or '0')
if current + n > limit then
    local ttl = redis.call('PTTL', key)
    if ttl < 0 then ttl = window_ms end
    return {0, current, ttl}
end

current = redis.call('INCRBY', key, n)
-- Defensive PEXPIRE (mirrors luaRateLimit, see comment there). Without this
-- a no-TTL counter from a crashed creator survives forever and TPM never
-- resets; with this every successful INCRBY guarantees the window's TTL.
if redis.call('PTTL', key) < 0 then
    redis.call('PEXPIRE', key, window_ms)
end

local ttl = redis.call('PTTL', key)
return {1, current, ttl}
`

// AllowN checks if incrementing by n would exceed the limit. Used for TPM (token-based).
func (l *FixedWindowLimiter) AllowN(ctx context.Context, key string, limit int, n int) (*RateLimitResult, error) {
	if limit <= 0 {
		return &RateLimitResult{Allowed: true, Limit: 0, Remaining: 0}, nil
	}

	result, err := l.redis.Eval(ctx, luaRateLimitN, []string{key}, limit, l.windowMs, n)
	if err != nil {
		// Fail-open — see Allow() rationale.
		observe.RecordRedisFailOpen("tpm", observe.ClassifyRedisError(err))
		return &RateLimitResult{Allowed: true, Limit: limit, FailOpen: true}, nil
	}

	values, ok := result.([]any)
	if !ok || len(values) < 3 {
		return &RateLimitResult{Allowed: true, Limit: limit}, nil
	}

	allowed := ToInt64(values[0]) == 1
	current := ToInt64(values[1])
	ttlMs := ToInt64(values[2])

	remaining := int(int64(limit) - current)
	if remaining < 0 {
		remaining = 0
	}

	return &RateLimitResult{
		Allowed:   allowed,
		Current:   current,
		Limit:     limit,
		Remaining: remaining,
		ResetAt:   l.clock.Now().Add(time.Duration(ttlMs) * time.Millisecond),
	}, nil
}

func (l *LocalTokenBucketLimiter) AllowN(_ context.Context, key string, limit int, n int) (*RateLimitResult, error) {
	if limit <= 0 {
		return &RateLimitResult{Allowed: true, Limit: 0, Remaining: 0}, nil
	}
	if n <= 0 {
		n = 1
	}

	now := l.clock.Now()
	capacity := float64(limit)
	refillPerSec := capacity / l.window.Seconds()

	l.mu.Lock()
	defer l.mu.Unlock()

	l.maybeSweep(now)

	bucket, ok := l.buckets[key]
	if !ok {
		bucket = &tokenBucket{
			tokens:     capacity,
			lastRefill: now,
			lastSeen:   now,
		}
		l.buckets[key] = bucket
	} else {
		elapsed := now.Sub(bucket.lastRefill).Seconds()
		if elapsed > 0 {
			bucket.tokens += elapsed * refillPerSec
			if bucket.tokens > capacity {
				bucket.tokens = capacity
			}
			bucket.lastRefill = now
		}
		bucket.lastSeen = now
	}

	needed := float64(n)
	if bucket.tokens < needed {
		missing := needed - bucket.tokens
		waitSeconds := missing / refillPerSec
		resetAt := now.Add(time.Duration(waitSeconds * float64(time.Second)))
		remaining := int(math.Floor(bucket.tokens))
		if remaining < 0 {
			remaining = 0
		}
		return &RateLimitResult{
			Allowed:   false,
			Current:   int64(math.Ceil(capacity - bucket.tokens)),
			Limit:     limit,
			Remaining: remaining,
			ResetAt:   resetAt,
		}, nil
	}

	bucket.tokens -= needed
	remaining := int(math.Floor(bucket.tokens))
	if remaining < 0 {
		remaining = 0
	}
	return &RateLimitResult{
		Allowed:   true,
		Current:   int64(math.Ceil(capacity - bucket.tokens)),
		Limit:     limit,
		Remaining: remaining,
		ResetAt:   now,
	}, nil
}

// WindowKey generates a rate limit key with the current window timestamp.
// Uses a pre-allocated byte buffer with strconv.AppendInt to avoid fmt.Sprintf overhead.
func WindowKey(prefix string, id string, windowMs int64) string {
	return WindowKeyAt(prefix, id, windowMs, time.Now())
}

// WindowKeyAt is the test-friendly form of WindowKey.
func WindowKeyAt(prefix string, id string, windowMs int64, now time.Time) string {
	window := now.UnixMilli() / windowMs
	// Pre-allocate: prefix + ':' + id + ':' + int64 (max 20 digits)
	buf := make([]byte, 0, len(prefix)+1+len(id)+1+20)
	buf = append(buf, prefix...)
	buf = append(buf, ':')
	buf = append(buf, id...)
	buf = append(buf, ':')
	buf = strconv.AppendInt(buf, window, 10)
	return string(buf)
}

func (l *LocalTokenBucketLimiter) maybeSweep(now time.Time) {
	if l.sweepTick.Add(1)%1024 != 0 {
		return
	}
	for key, bucket := range l.buckets {
		if now.Sub(bucket.lastSeen) > l.idleTTL {
			delete(l.buckets, key)
		}
	}
}

func ToInt64(v any) int64 {
	switch val := v.(type) {
	case int64:
		return val
	case int:
		return int64(val)
	case float64:
		return int64(val)
	default:
		return 0
	}
}
