package engine

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/observe"
)

// ccCountTTLSeconds is the per-key TTL applied to gw2:cc:*:count counters
// via every INCR/DECR. While traffic flows, each Acquire/Release re-EXPIREs
// the key so the TTL never matures. When all traffic to a (provider, key,
// model) stops — provider deleted, key rotated out, model retired — the
// counter naturally expires after 7 days instead of squatting in Redis
// forever. The lease_key TTL (120s) is unchanged; this is a separate
// fail-safe targeting the count_key tail.
const ccCountTTLSeconds = 604800

// Lua script for atomic lease-based concurrency acquire.
// KEYS[1] = count_key (e.g., gw:cc:key:{kid}:count)
// KEYS[2] = lease_key (e.g., gw:cc:key:{kid}:lease:{req_id})
// ARGV[1] = limit
// ARGV[2] = lease_ttl (seconds)
// ARGV[3] = count_ttl (seconds, optional; defaults to 7d via Lua coalesce
//           so older callers / test stubs that send only 2 args still work)
// Returns: {status, message, current_count}
//   status: 1=acquired, 0=rejected
const luaAcquireLease = `
local count_key = KEYS[1]
local lease_key = KEYS[2]
local limit = tonumber(ARGV[1])
local ttl = tonumber(ARGV[2])
local count_ttl = tonumber(ARGV[3]) or 604800

-- Duplicate check
if redis.call('EXISTS', lease_key) == 1 then
    return {0, 'duplicate', tonumber(redis.call('GET', count_key) or '0')}
end

-- Capacity check
local count = tonumber(redis.call('GET', count_key) or '0')
if count >= limit then
    return {0, 'exceeded', count}
end

-- Acquire: set lease + increment count + refresh count_key TTL so it
-- doesn't expire while traffic flows but does expire (7d) after traffic
-- stops, preventing zombie counters for removed providers/keys.
redis.call('SET', lease_key, '1', 'EX', ttl)
local new_count = redis.call('INCR', count_key)
redis.call('EXPIRE', count_key, count_ttl)
return {1, 'ok', new_count}
`

// Lua script for atomic lease release.
// KEYS[1] = count_key
// KEYS[2] = lease_key
// ARGV[1] = count_ttl (seconds, optional; defaults to 7d via Lua coalesce)
const luaReleaseLease = `
local count_key = KEYS[1]
local lease_key = KEYS[2]
local count_ttl = tonumber(ARGV[1]) or 604800

-- Only release if lease exists (idempotent)
if redis.call('DEL', lease_key) == 1 then
    local count = redis.call('DECR', count_key)
    -- Ensure count doesn't go negative
    if count < 0 then
        redis.call('SET', count_key, '0')
    end
    -- Refresh TTL even on release: keeps the counter alive while bursts
    -- continue but lets idle keys expire 7d after the last touch.
    redis.call('EXPIRE', count_key, count_ttl)
    return 1
end
return 0
`

// Lua script for lease renewal — refreshes lease TTL while stream is
// still active. Required for long-running SSE streams that may exceed
// the initial lease TTL: without renewal the lease key expires, the
// later DEL-then-DECR Release fails silently, and count_key is leaked
// upward forever.
//
// KEYS[1] = lease_key
// ARGV[1] = new_ttl (seconds)
// Returns: 1 if renewed, 0 if lease no longer exists
const luaRenewLease = `
local lease_key = KEYS[1]
local ttl = tonumber(ARGV[1])

if redis.call('EXISTS', lease_key) == 1 then
    redis.call('EXPIRE', lease_key, ttl)
    return 1
end
return 0
`

// LeaseConcurrencyLimiter uses per-request lease keys for crash-safe concurrency control.
// Each Acquire creates a lease key with TTL; Release atomically removes lease + decrements count.
// If process crashes, lease TTL expires and Janitor corrects the count.
// Design ref: 网关功能清单 #21 — per-request lease 模式
type LeaseConcurrencyLimiter struct {
	redis    infra.RedisClient
	leaseTTL int // seconds, default 120
}

type LeaseConcurrency interface {
	AcquireWithLease(ctx context.Context, countKey string, requestID string, limit int) (int64, error)
	ReleaseWithLease(ctx context.Context, countKey string, requestID string) error
	// RenewWithLease refreshes an existing lease's TTL. Returns
	// ErrLeaseNotFound if the lease has already expired (Janitor / next
	// Acquire must clean up count_key in that case). Used by long-running
	// streams that outlive the initial lease TTL.
	RenewWithLease(ctx context.Context, countKey string, requestID string) error
	// LeaseTTL returns the configured lease TTL in seconds — callers use
	// this to derive a safe heartbeat interval (typically TTL/3).
	LeaseTTL() int
}

// ErrLeaseNotFound signals a renew or release operation hit a key that
// no longer exists in Redis (TTL expired, manual deletion, or process
// restart faster than first heartbeat). Caller's correct response:
//   - On Renew: stop heartbeat, request gracefully terminates; Janitor
//     will reconcile count_key. The slot is effectively leaked until
//     Janitor sweeps — fail-open but bounded.
//   - On Release: idempotent no-op; treat as if release already happened.
var ErrLeaseNotFound = errors.New("lease not found")

func NewLeaseConcurrencyLimiter(redis infra.RedisClient, leaseTTLSeconds int) *LeaseConcurrencyLimiter {
	if leaseTTLSeconds <= 0 {
		leaseTTLSeconds = 120
	}
	return &LeaseConcurrencyLimiter{redis: redis, leaseTTL: leaseTTLSeconds}
}

// AcquireWithLease acquires a concurrency slot with a lease.
// countKey: the counter key (e.g., gw:cc:key:{kid}:count)
// requestID: unique request identifier for the lease
// limit: max concurrent requests allowed
func (l *LeaseConcurrencyLimiter) AcquireWithLease(ctx context.Context, countKey string, requestID string, limit int) (int64, error) {
	if limit <= 0 {
		return 0, nil
	}

	leaseKey := countKey + ":lease:" + requestID

	result, err := l.redis.Eval(ctx, luaAcquireLease,
		[]string{countKey, leaseKey},
		limit, l.leaseTTL, ccCountTTLSeconds,
	)
	if err != nil {
		// Fail-open per docs §4.3 — surface via metric for SRE.
		observe.RecordRedisFailOpen("lease", observe.ClassifyRedisError(err))
		return 0, nil
	}

	values, ok := result.([]any)
	if !ok || len(values) < 3 {
		return 0, nil
	}

	status := ToInt64(values[0])
	count := ToInt64(values[2])

	if status == 0 {
		return count, ErrConcurrencyExceeded
	}

	return count, nil
}

// ReleaseWithLease releases a concurrency slot by removing the lease.
func (l *LeaseConcurrencyLimiter) ReleaseWithLease(ctx context.Context, countKey string, requestID string) error {
	leaseKey := countKey + ":lease:" + requestID

	_, err := l.redis.Eval(ctx, luaReleaseLease,
		[]string{countKey, leaseKey},
		ccCountTTLSeconds,
	)
	return err
}

// RenewWithLease refreshes the lease TTL atomically. Called periodically
// from a heartbeat goroutine for long-running streams. Returns
// ErrLeaseNotFound when the lease key has already expired so the caller
// can stop the heartbeat instead of looping on a dead lease.
func (l *LeaseConcurrencyLimiter) RenewWithLease(ctx context.Context, countKey string, requestID string) error {
	leaseKey := countKey + ":lease:" + requestID

	result, err := l.redis.Eval(ctx, luaRenewLease,
		[]string{leaseKey},
		l.leaseTTL,
	)
	if err != nil {
		// Fail-open: a transient Redis error is recoverable on the
		// next heartbeat tick. Caller should NOT stop the heartbeat —
		// only ErrLeaseNotFound (a definitive answer) terminates.
		observe.RecordRedisFailOpen("lease", observe.ClassifyRedisError(err))
		return err
	}
	if ToInt64(result) == 1 {
		return nil
	}
	return ErrLeaseNotFound
}

// LeaseTTL returns the configured lease TTL in seconds.
func (l *LeaseConcurrencyLimiter) LeaseTTL() int {
	return l.leaseTTL
}

// StartLeaseHeartbeat spawns a goroutine that periodically refreshes the
// lease TTL until the caller's context ends or the lease no longer
// exists (ErrLeaseNotFound). Renew interval is TTL/3 so the lease
// survives up to 2 consecutive transient renew failures.
//
// Required after every AcquireWithLease call whose holder may live
// longer than LeaseTTL (notably SSE streams). The goroutine self-
// terminates on:
//   - ctx.Done() — request ended, no further heartbeat needed
//   - ErrLeaseNotFound — lease already gone (release / TTL expiry /
//     Janitor sweep); nothing to renew
//
// Non-blocking. The returned cleanup is a no-op kept for symmetry —
// callers don't need to track anything; ctx cancellation is the only
// stop signal needed.
func StartLeaseHeartbeat(ctx context.Context, l LeaseConcurrency, key, holder string) {
	if l == nil || key == "" || holder == "" {
		return
	}
	go runLeaseHeartbeat(ctx, l, key, holder)
}

func runLeaseHeartbeat(ctx context.Context, l LeaseConcurrency, key, holder string) {
	ttl := l.LeaseTTL()
	if ttl <= 0 {
		ttl = 120
	}
	interval := time.Duration(ttl) * time.Second / 3
	if interval < 5*time.Second {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			renewCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			err := l.RenewWithLease(renewCtx, key, holder)
			cancel()
			if errors.Is(err, ErrLeaseNotFound) {
				slog.Warn("lease heartbeat: lease vanished, stopping",
					"key", key, "holder", holder)
				return
			}
			if err != nil {
				slog.Warn("lease heartbeat: transient renew failure",
					"key", key, "holder", holder, "error", err)
				// fall through, retry on next tick
			}
		}
	}
}

// Acquire implements the ConcurrencyLimiter interface using lease mode.
// Uses a fixed lease key derived from countKey (simplified for interface compatibility).
func (l *LeaseConcurrencyLimiter) Acquire(ctx context.Context, key string, limit int) (int64, error) {
	// For interface compatibility, use simple INCR (lease mode needs requestID)
	if limit <= 0 {
		return 0, nil
	}

	count, err := l.redis.Incr(ctx, key)
	if err != nil {
		// Fail-open: see ReleaseWithLease rationale.
		observe.RecordRedisFailOpen("concurrency", observe.ClassifyRedisError(err))
		return 0, nil
	}
	if count > int64(limit) {
		l.redis.Decr(ctx, key)
		return count - 1, ErrConcurrencyExceeded
	}
	return count, nil
}

// Release implements the ConcurrencyLimiter interface.
func (l *LeaseConcurrencyLimiter) Release(ctx context.Context, key string) error {
	_, err := l.redis.Decr(ctx, key)
	return err
}

// ToInt64 is defined in rate_limiter.go
