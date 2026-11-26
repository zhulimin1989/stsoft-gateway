package engine

import (
	"context"
	"fmt"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/observe"
)

// ConcurrencyLimiter controls concurrent request slots.
// Design ref: 编码实施计划.md 四-5.2 并发控制器接口
type ConcurrencyLimiter interface {
	// Acquire attempts to acquire a concurrency slot. Returns current count.
	Acquire(ctx context.Context, key string, limit int) (int64, error)
	// Release releases a previously acquired slot.
	Release(ctx context.Context, key string) error
}

// SimpleConcurrencyLimiter uses Redis INCR/DECR for v0.1.
// v0.2 will upgrade to LeaseBasedLimiter with per-request lease keys.
// Design ref: 编码实施计划.md 四-5.4 v0.1/v0.2 共存
type SimpleConcurrencyLimiter struct {
	redis infra.RedisClient
}

// NewSimpleConcurrencyLimiter creates a simple INCR/DECR based limiter.
func NewSimpleConcurrencyLimiter(redis infra.RedisClient) *SimpleConcurrencyLimiter {
	return &SimpleConcurrencyLimiter{redis: redis}
}

// luaConcurrencyAcquire atomically increments the count, enforces the limit,
// and sets a safety TTL on first acquisition to bound crash-induced inflation.
// ARGV[1] = limit, ARGV[2] = safety TTL in seconds
// Returns: {1, count} if allowed, {0, count} if rejected
const luaConcurrencyAcquire = `
local count = redis.call('INCR', KEYS[1])
if count == 1 then
    redis.call('EXPIRE', KEYS[1], tonumber(ARGV[2]))
end
if count > tonumber(ARGV[1]) then
    redis.call('DECR', KEYS[1])
    return {0, count-1}
end
return {1, count}
`

// crashRecoveryTTLSec is the safety TTL applied to concurrency count keys.
// After a process crash, the count resets when this TTL expires.
// Must be longer than the maximum request duration (StreamTimeoutMs = 300s).
const crashRecoveryTTLSec = 600

func (l *SimpleConcurrencyLimiter) Acquire(ctx context.Context, key string, limit int) (int64, error) {
	if limit <= 0 {
		return 0, nil // 0 = no limit
	}

	result, err := l.redis.Eval(ctx, luaConcurrencyAcquire, []string{key}, limit, crashRecoveryTTLSec)
	if err != nil {
		// Fail-open: short-lived breach of concurrency cap is acceptable
		// when Redis is degraded — letting legitimate users through is
		// the policy per docs §4.3. Metric surfaces the event for SRE.
		observe.RecordRedisFailOpen("concurrency", observe.ClassifyRedisError(err))
		return 0, nil
	}

	values, ok := result.([]any)
	if !ok || len(values) < 2 {
		return 0, nil // unexpected response: fail-open
	}

	allowed := ToInt64(values[0]) == 1
	count := ToInt64(values[1])

	if !allowed {
		return count, ErrConcurrencyExceeded
	}
	return count, nil
}

func (l *SimpleConcurrencyLimiter) Release(ctx context.Context, key string) error {
	_, err := l.redis.Decr(ctx, key)
	return err
}

// ErrConcurrencyExceeded is returned when concurrency limit is reached.
var ErrConcurrencyExceeded = fmt.Errorf("concurrency limit exceeded")
