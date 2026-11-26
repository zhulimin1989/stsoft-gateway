package runtime

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
)

// LeaseJanitor periodically scans for stale concurrency leases and
// corrects drift in the count_key. Drift sources:
//
//   - Process crash before heartbeat could renew → lease key TTL
//     expires (Redis auto-deletes), count_key remains incremented
//   - Network partition kept heartbeat from running long enough → same
//   - Bug / regression in heartbeat code that fails silently
//
// Heartbeat is the primary defense (every TTL/3); Janitor is the
// safety net for cases heartbeat couldn't cover. Sweep is conservative:
// only fixes when count_key hasn't moved between observation and
// correction (race-safe Lua CAS), so a concurrent acquire / release
// never gets clobbered.
//
// Design ref: 网关功能清单 #66 — 并发 lease Janitor
type LeaseJanitor struct {
	redis     infra.RedisClient
	interval  time.Duration
	stop      chan struct{}
	done      chan struct{}
	started   sync.Once
	running   atomic.Bool
	stopOnce  sync.Once
	onSweep   func(context.Context) // test hook
	newTicker func(time.Duration) leaseJanitorTicker
	leader    *redisLeaderLease
	// Renew leader lease more frequently than the sweep cadence so the
	// global janitor owner survives long idle gaps between SCAN passes.
	leaderRenewInterval time.Duration
	newRenewTicker      func(time.Duration) leaseJanitorTicker
	isLeader            atomic.Bool
	// countKeyPattern is the SCAN MATCH glob for count keys. Default
	// matches the gateway's lease-mode naming "gw:cc:*:count". Tests
	// override to a smaller namespace.
	countKeyPattern string
	// scanBatchSize tunes the per-Scan COUNT hint. Default 100.
	scanBatchSize int64
}

type leaseJanitorTicker interface {
	Chan() <-chan time.Time
	Stop()
}

type systemLeaseJanitorTicker struct {
	ticker *time.Ticker
}

func newSystemLeaseJanitorTicker(interval time.Duration) leaseJanitorTicker {
	return &systemLeaseJanitorTicker{ticker: time.NewTicker(interval)}
}

func (t *systemLeaseJanitorTicker) Chan() <-chan time.Time {
	return t.ticker.C
}

func (t *systemLeaseJanitorTicker) Stop() {
	t.ticker.Stop()
}

const (
	defaultLeaseJanitorInterval        = 30 * time.Second
	defaultLeaseJanitorScanBatchSize   = 100
	defaultLeaseJanitorCountKeyPattern = "gw2:cc:*:count"
	defaultLeaseJanitorLeaderKey       = "gw:janitor:leader"
	defaultLeaseJanitorLeaderTTL       = 30 * time.Second
	defaultLeaseJanitorRenewInterval   = 10 * time.Second
)

// luaLeaseDriftCorrect verifies count_key hasn't moved since observation
// and only then sets it to the observed live-lease count. Returns the
// amount corrected (0 if race-aborted or no drift). Safe under concurrent
// acquire / release: if either fired between observe and correct, the
// CAS-style check fails and we leave the key alone.
//
// KEYS[1] = count_key
// ARGV[1] = observed_count (what GET returned when we scanned)
// ARGV[2] = observed_leases (live lease keys we counted)
const luaLeaseDriftCorrect = `
local count = tonumber(redis.call('GET', KEYS[1]) or '0')
local observed_count = tonumber(ARGV[1])
local observed_leases = tonumber(ARGV[2])
if count == observed_count and count > observed_leases then
    redis.call('SET', KEYS[1], observed_leases)
    return count - observed_leases
end
return 0
`

// NewLeaseJanitor creates a janitor that runs every interval but does
// no actual work (test/dev shim — use NewLeaseJanitorWithRedis for
// production).
func NewLeaseJanitor(interval time.Duration) *LeaseJanitor {
	return NewLeaseJanitorWithRedis(nil, interval)
}

// NewLeaseJanitorWithRedis wires the janitor with a Redis client. When
// the client supports infra.KeyScanner (production GoRedisClient does),
// sweeps run a real SCAN-based drift correction; otherwise sweeps
// degrade to a debug-log no-op (acceptable for unit-test paths where
// the lease counters live in a mock that can't be enumerated).
func NewLeaseJanitorWithRedis(redis infra.RedisClient, interval time.Duration) *LeaseJanitor {
	if interval <= 0 {
		interval = defaultLeaseJanitorInterval
	}
	return &LeaseJanitor{
		redis:               redis,
		interval:            interval,
		stop:                make(chan struct{}),
		done:                make(chan struct{}),
		newTicker:           newSystemLeaseJanitorTicker,
		leader:              newRedisLeaderLease(redis, "lease_janitor", defaultLeaseJanitorLeaderKey, defaultLeaseJanitorLeaderTTL, ""),
		leaderRenewInterval: defaultLeaseJanitorRenewInterval,
		newRenewTicker:      newSystemLeaseJanitorTicker,
		countKeyPattern:     defaultLeaseJanitorCountKeyPattern,
		scanBatchSize:       defaultLeaseJanitorScanBatchSize,
	}
}

// Start begins the janitor loop in a background goroutine.
func (j *LeaseJanitor) Start(ctx context.Context) {
	j.started.Do(func() {
		j.running.Store(true)
		go func() {
			defer close(j.done)
			defer j.running.Store(false)

			ticker := j.newTicker(j.interval)
			defer ticker.Stop()
			renewTicker := j.newRenewTicker(j.leaderRenewInterval)
			defer renewTicker.Stop()

			for {
				select {
				case <-ctx.Done():
					return
				case <-j.stop:
					return
				case <-renewTicker.Chan():
					j.renewLeadership(ctx)
				case <-ticker.Chan():
					select {
					case <-ctx.Done():
						return
					case <-j.stop:
						return
					default:
					}
					if !j.acquireLeadership(ctx) {
						continue
					}
					if j.onSweep != nil {
						j.onSweep(ctx)
					} else {
						j.sweep(ctx)
					}
				}
			}
		}()
	})
	slog.Info("lease janitor started", "interval", j.interval)
}

// Stop signals the janitor to stop.
func (j *LeaseJanitor) Stop() {
	j.stopOnce.Do(func() {
		close(j.stop)
	})
	if j.running.Load() {
		<-j.done
	}
}

func (j *LeaseJanitor) Done() <-chan struct{} {
	return j.done
}

func (j *LeaseJanitor) acquireLeadership(ctx context.Context) bool {
	if j.leader == nil {
		j.isLeader.Store(true)
		return true
	}
	ok := j.leader.TryAcquireOrRenew(ctx)
	j.isLeader.Store(ok)
	return ok
}

func (j *LeaseJanitor) renewLeadership(ctx context.Context) {
	if j.leader == nil {
		return
	}
	j.isLeader.Store(j.leader.TryAcquireOrRenew(ctx))
}

// sweep walks count_key namespace via SCAN, compares each count_key
// value against the number of live lease keys under its prefix, and
// atomically corrects drift via a CAS Lua. Errors at any step are
// logged but never crash the loop — the next sweep retries.
func (j *LeaseJanitor) sweep(ctx context.Context) {
	if j.redis == nil {
		slog.Debug("lease janitor sweep skipped (no redis client)")
		return
	}
	scanner, ok := j.redis.(infra.KeyScanner)
	if !ok {
		slog.Debug("lease janitor sweep skipped (redis client does not implement KeyScanner)")
		return
	}

	scanned := 0
	corrected := 0
	totalDrift := int64(0)

	var cursor uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-j.stop:
			return
		default:
		}

		keys, next, err := scanner.Scan(ctx, cursor, j.countKeyPattern, j.scanBatchSize)
		if err != nil {
			slog.Warn("lease janitor SCAN failed", "pattern", j.countKeyPattern, "error", err)
			return
		}

		for _, countKey := range keys {
			scanned++
			drift, err := j.correctOne(ctx, scanner, countKey)
			if err != nil {
				slog.Warn("lease janitor correct failed",
					"count_key", countKey, "error", err)
				continue
			}
			if drift > 0 {
				corrected++
				totalDrift += drift
				slog.Warn("lease janitor corrected drift",
					"count_key", countKey, "drift", drift)
			}
		}

		cursor = next
		if cursor == 0 {
			break
		}
	}

	if scanned > 0 || corrected > 0 {
		slog.Info("lease janitor sweep done",
			"scanned", scanned,
			"corrected", corrected,
			"total_drift", totalDrift)
	}
}

// correctOne checks drift on a single count_key. Observes count + live
// lease count, then attempts a CAS-style atomic correction.
func (j *LeaseJanitor) correctOne(ctx context.Context, scanner infra.KeyScanner, countKey string) (int64, error) {
	observedCount, err := j.readInt(ctx, countKey)
	if err != nil {
		return 0, fmt.Errorf("read count: %w", err)
	}
	if observedCount <= 0 {
		return 0, nil
	}

	leasePattern := strings.TrimSuffix(countKey, ":count") + ":lease:*"
	observedLeases, err := j.countMatches(ctx, scanner, leasePattern)
	if err != nil {
		return 0, fmt.Errorf("scan leases: %w", err)
	}
	if observedCount <= int64(observedLeases) {
		return 0, nil
	}

	result, err := j.redis.Eval(ctx, luaLeaseDriftCorrect,
		[]string{countKey},
		observedCount, observedLeases,
	)
	if err != nil {
		return 0, fmt.Errorf("eval correct: %w", err)
	}
	switch v := result.(type) {
	case int64:
		return v, nil
	case int:
		return int64(v), nil
	default:
		return 0, nil
	}
}

func (j *LeaseJanitor) readInt(ctx context.Context, key string) (int64, error) {
	val, err := j.redis.Get(ctx, key)
	if err != nil {
		// nil-like errors are normal for keys that vanished mid-scan
		if isRedisNilErr(err) {
			return 0, nil
		}
		return 0, err
	}
	var n int64
	if _, err := fmt.Sscanf(val, "%d", &n); err != nil {
		return 0, nil // non-numeric value, skip
	}
	return n, nil
}

func (j *LeaseJanitor) countMatches(ctx context.Context, scanner infra.KeyScanner, pattern string) (int, error) {
	count := 0
	var cursor uint64
	for {
		keys, next, err := scanner.Scan(ctx, cursor, pattern, j.scanBatchSize)
		if err != nil {
			return 0, err
		}
		count += len(keys)
		cursor = next
		if cursor == 0 {
			break
		}
	}
	return count, nil
}

func isRedisNilErr(err error) bool {
	if err == nil {
		return false
	}
	if err == infra.ErrRedisNil {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "nil")
}
