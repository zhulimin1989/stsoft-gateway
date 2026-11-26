package engine

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
)

type leaseRedisMock struct {
	mu              sync.Mutex
	counts          map[string]int64
	leases          map[string]bool
	evalErr         error
	incrErr         error
	decrErr         error
	malformedResult bool
	// lastAcquireArgs / lastReleaseArgs capture the args slice from the
	// most recent Eval call. Used by TTL-refresh regression tests to
	// assert the count_ttl argument is forwarded (preventing future
	// callers from dropping it back to the pre-2026-05-26 2-arg form).
	lastAcquireArgs []any
	lastReleaseArgs []any
}

func newLeaseRedisMock() *leaseRedisMock {
	return &leaseRedisMock{
		counts: make(map[string]int64),
		leases: make(map[string]bool),
	}
}

func (m *leaseRedisMock) Eval(_ context.Context, script string, keys []string, args ...any) (any, error) {
	if m.evalErr != nil {
		return nil, m.evalErr
	}
	if m.malformedResult {
		return "bad-result", nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	switch script {
	case luaAcquireLease:
		m.lastAcquireArgs = append([]any(nil), args...)
		countKey := keys[0]
		leaseKey := keys[1]
		limit := ToInt64(args[0])

		if m.leases[leaseKey] {
			return []any{int64(0), "duplicate", m.counts[countKey]}, nil
		}
		if m.counts[countKey] >= limit {
			return []any{int64(0), "exceeded", m.counts[countKey]}, nil
		}

		m.leases[leaseKey] = true
		m.counts[countKey]++
		return []any{int64(1), "ok", m.counts[countKey]}, nil

	case luaReleaseLease:
		m.lastReleaseArgs = append([]any(nil), args...)
		countKey := keys[0]
		leaseKey := keys[1]

		if m.leases[leaseKey] {
			delete(m.leases, leaseKey)
			m.counts[countKey]--
			if m.counts[countKey] < 0 {
				m.counts[countKey] = 0
			}
			return int64(1), nil
		}
		return int64(0), nil

	case luaRenewLease:
		leaseKey := keys[0]
		if m.leases[leaseKey] {
			return int64(1), nil
		}
		return int64(0), nil
	}

	return nil, errors.New("unsupported script")
}

// expireLease simulates TTL expiry on the mock — removes the lease key
// but leaves the count_key alone (matching real Redis TTL behavior).
// Used by leak-regression tests.
func (m *leaseRedisMock) expireLease(leaseKey string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.leases, leaseKey)
}

// TestLeaseConcurrencyLimiter_CountTTL_PassedToLuaScripts pins the
// ARGV count_ttl forwarding added 2026-05-26. Both Acquire and Release
// Eval calls must pass ccCountTTLSeconds so the Lua EXPIRE refreshes
// gw2:cc:*:count after every INCR/DECR. Without this the counter key
// has no TTL and squats in Redis after the (provider, key, model) is
// removed from the catalog — zombie counter accumulation.
func TestLeaseConcurrencyLimiter_CountTTL_PassedToLuaScripts(t *testing.T) {
	mock := newLeaseRedisMock()
	limiter := NewLeaseConcurrencyLimiter(mock, 60)

	ctx := context.Background()
	if _, err := limiter.AcquireWithLease(ctx, "gw2:cc:key:k1:count", "req-1", 10); err != nil {
		t.Fatalf("acquire: %v", err)
	}

	if len(mock.lastAcquireArgs) < 3 {
		t.Fatalf("acquire must pass 3 args (limit, lease_ttl, count_ttl); got %d args: %+v",
			len(mock.lastAcquireArgs), mock.lastAcquireArgs)
	}
	if got := ToInt64(mock.lastAcquireArgs[2]); got != ccCountTTLSeconds {
		t.Errorf("acquire ARGV[3] count_ttl: got %d want %d", got, ccCountTTLSeconds)
	}

	if err := limiter.ReleaseWithLease(ctx, "gw2:cc:key:k1:count", "req-1"); err != nil {
		t.Fatalf("release: %v", err)
	}
	if len(mock.lastReleaseArgs) < 1 {
		t.Fatalf("release must pass 1 arg (count_ttl); got %d args: %+v",
			len(mock.lastReleaseArgs), mock.lastReleaseArgs)
	}
	if got := ToInt64(mock.lastReleaseArgs[0]); got != ccCountTTLSeconds {
		t.Errorf("release ARGV[1] count_ttl: got %d want %d", got, ccCountTTLSeconds)
	}
}

func (m *leaseRedisMock) Get(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.counts[key]
	if !ok {
		return "", errors.New("redis: nil")
	}
	return strconv.FormatInt(v, 10), nil
}

func (m *leaseRedisMock) Set(_ context.Context, key string, value string, _ int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, _ := strconv.ParseInt(value, 10, 64)
	m.counts[key] = v
	return nil
}

func (m *leaseRedisMock) Incr(_ context.Context, key string) (int64, error) {
	if m.incrErr != nil {
		return 0, m.incrErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counts[key]++
	return m.counts[key], nil
}

func (m *leaseRedisMock) IncrBy(_ context.Context, key string, value int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counts[key] += value
	return m.counts[key], nil
}

func (m *leaseRedisMock) Decr(_ context.Context, key string) (int64, error) {
	if m.decrErr != nil {
		return 0, m.decrErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.counts[key]--
	return m.counts[key], nil
}

func (m *leaseRedisMock) Ping(_ context.Context) error                        { return nil }
func (m *leaseRedisMock) Publish(_ context.Context, _ string, _ string) error { return nil }
func (m *leaseRedisMock) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *leaseRedisMock) HGet(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *leaseRedisMock) HSet(_ context.Context, _, _, _ string) error        { return nil }
func (m *leaseRedisMock) HDel(_ context.Context, _, _ string) error           { return nil }
func (m *leaseRedisMock) Del(_ context.Context, _ string) error                { return nil }
func (m *leaseRedisMock) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return nil, nil
}
func (m *leaseRedisMock) PTTL(_ context.Context, _ string) (int64, error) { return -1, nil }
func (m *leaseRedisMock) Close() error                                    { return nil }

func TestLeaseConcurrencyLimiter_AcquireWithLeaseAndRelease(t *testing.T) {
	redis := newLeaseRedisMock()
	limiter := NewLeaseConcurrencyLimiter(redis, 30)

	count, err := limiter.AcquireWithLease(context.Background(), "gw:cc:key:k1:count", "req-1", 2)
	if err != nil {
		t.Fatalf("expected acquire success, got %v", err)
	}
	if count != 1 {
		t.Fatalf("expected count 1, got %d", count)
	}

	if err := limiter.ReleaseWithLease(context.Background(), "gw:cc:key:k1:count", "req-1"); err != nil {
		t.Fatalf("expected release success, got %v", err)
	}
	if redis.counts["gw:cc:key:k1:count"] != 0 {
		t.Fatalf("expected count reset to 0 after release, got %d", redis.counts["gw:cc:key:k1:count"])
	}
}

func TestLeaseConcurrencyLimiter_DuplicateLeaseRejected(t *testing.T) {
	redis := newLeaseRedisMock()
	limiter := NewLeaseConcurrencyLimiter(redis, 30)

	if _, err := limiter.AcquireWithLease(context.Background(), "gw:cc:key:k1:count", "req-1", 2); err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}
	count, err := limiter.AcquireWithLease(context.Background(), "gw:cc:key:k1:count", "req-1", 2)
	if !errors.Is(err, ErrConcurrencyExceeded) {
		t.Fatalf("expected ErrConcurrencyExceeded, got %v", err)
	}
	if count != 1 {
		t.Fatalf("expected current count 1 on duplicate rejection, got %d", count)
	}
}

func TestLeaseConcurrencyLimiter_ExceedsLimit(t *testing.T) {
	redis := newLeaseRedisMock()
	limiter := NewLeaseConcurrencyLimiter(redis, 30)

	if _, err := limiter.AcquireWithLease(context.Background(), "gw:cc:key:k1:count", "req-1", 1); err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}
	count, err := limiter.AcquireWithLease(context.Background(), "gw:cc:key:k1:count", "req-2", 1)
	if !errors.Is(err, ErrConcurrencyExceeded) {
		t.Fatalf("expected ErrConcurrencyExceeded, got %v", err)
	}
	if count != 1 {
		t.Fatalf("expected current count 1 when limit exceeded, got %d", count)
	}
}

func TestLeaseConcurrencyLimiter_EvalErrorFailsOpen(t *testing.T) {
	redis := newLeaseRedisMock()
	redis.evalErr = errors.New("redis down")
	limiter := NewLeaseConcurrencyLimiter(redis, 30)

	count, err := limiter.AcquireWithLease(context.Background(), "gw:cc:key:k1:count", "req-1", 1)
	if err != nil {
		t.Fatalf("expected fail-open nil error, got %v", err)
	}
	if count != 0 {
		t.Fatalf("expected count 0 on fail-open, got %d", count)
	}
}

func TestLeaseConcurrencyLimiter_MalformedEvalResultFailsOpen(t *testing.T) {
	redis := newLeaseRedisMock()
	redis.malformedResult = true
	limiter := NewLeaseConcurrencyLimiter(redis, 30)

	count, err := limiter.AcquireWithLease(context.Background(), "gw:cc:key:k1:count", "req-1", 1)
	if err != nil {
		t.Fatalf("expected fail-open nil error, got %v", err)
	}
	if count != 0 {
		t.Fatalf("expected count 0 on malformed result, got %d", count)
	}
}

func TestLeaseConcurrencyLimiter_InterfaceAcquireRelease(t *testing.T) {
	redis := newLeaseRedisMock()
	limiter := NewLeaseConcurrencyLimiter(redis, 30)

	count, err := limiter.Acquire(context.Background(), "gw:cc:key:k1:count", 1)
	if err != nil {
		t.Fatalf("first acquire failed: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected count 1, got %d", count)
	}

	count, err = limiter.Acquire(context.Background(), "gw:cc:key:k1:count", 1)
	if !errors.Is(err, ErrConcurrencyExceeded) {
		t.Fatalf("expected ErrConcurrencyExceeded, got %v", err)
	}
	if count != 1 {
		t.Fatalf("expected rolled-back count 1, got %d", count)
	}

	if err := limiter.Release(context.Background(), "gw:cc:key:k1:count"); err != nil {
		t.Fatalf("expected release success, got %v", err)
	}
	if redis.counts["gw:cc:key:k1:count"] != 0 {
		t.Fatalf("expected count reset to 0, got %d", redis.counts["gw:cc:key:k1:count"])
	}
}

func TestLeaseConcurrencyLimiter_DefaultTTLAndFailOpenInterface(t *testing.T) {
	redis := newLeaseRedisMock()
	redis.incrErr = errors.New("redis down")
	limiter := NewLeaseConcurrencyLimiter(redis, 0)

	if limiter.leaseTTL != 120 {
		t.Fatalf("expected default lease TTL 120, got %d", limiter.leaseTTL)
	}

	count, err := limiter.Acquire(context.Background(), "gw:cc:key:k1:count", 1)
	if err != nil {
		t.Fatalf("expected fail-open nil error, got %v", err)
	}
	if count != 0 {
		t.Fatalf("expected count 0 on fail-open interface acquire, got %d", count)
	}
}

func (m *leaseRedisMock) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) { return "", nil }

func (m *leaseRedisMock) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *leaseRedisMock) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
