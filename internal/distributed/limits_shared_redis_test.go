package distributed

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/engine"
)

type sharedRedisMock struct {
	mu      sync.Mutex
	data    map[string]string
	expires map[string]time.Time
}

func newSharedRedisMock() *sharedRedisMock {
	return &sharedRedisMock{
		data:    make(map[string]string),
		expires: make(map[string]time.Time),
	}
}

func (m *sharedRedisMock) Eval(_ context.Context, _ string, keys []string, args ...any) (any, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	key := keys[0]
	m.expireIfNeeded(key)

	limit := toInt(args[0])
	windowMs := toInt64(args[1])
	current, _ := strconv.ParseInt(m.data[key], 10, 64)

	if len(args) >= 3 {
		n := toInt64(args[2])
		if current+n > int64(limit) {
			return []any{int64(0), current, windowMs}, nil
		}
		current += n
		m.data[key] = strconv.FormatInt(current, 10)
		if _, ok := m.expires[key]; !ok {
			m.expires[key] = time.Now().Add(time.Duration(windowMs) * time.Millisecond)
		}
		return []any{int64(1), current, windowMs}, nil
	}

	if current >= int64(limit) {
		return []any{int64(0), current, windowMs}, nil
	}
	current++
	m.data[key] = strconv.FormatInt(current, 10)
	if _, ok := m.expires[key]; !ok {
		m.expires[key] = time.Now().Add(time.Duration(windowMs) * time.Millisecond)
	}
	return []any{int64(1), current, windowMs}, nil
}

func (m *sharedRedisMock) Get(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireIfNeeded(key)
	v, ok := m.data[key]
	if !ok {
		return "", fmt.Errorf("redis: nil")
	}
	return v, nil
}

func (m *sharedRedisMock) Set(_ context.Context, key string, value string, ttlSeconds int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = value
	if ttlSeconds > 0 {
		m.expires[key] = time.Now().Add(time.Duration(ttlSeconds) * time.Second)
	}
	return nil
}

func (m *sharedRedisMock) Incr(_ context.Context, key string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireIfNeeded(key)
	v, _ := strconv.ParseInt(m.data[key], 10, 64)
	v++
	m.data[key] = strconv.FormatInt(v, 10)
	return v, nil
}

func (m *sharedRedisMock) IncrBy(_ context.Context, key string, value int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireIfNeeded(key)
	v, _ := strconv.ParseInt(m.data[key], 10, 64)
	v += value
	m.data[key] = strconv.FormatInt(v, 10)
	return v, nil
}

func (m *sharedRedisMock) Decr(_ context.Context, key string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireIfNeeded(key)
	v, _ := strconv.ParseInt(m.data[key], 10, 64)
	v--
	m.data[key] = strconv.FormatInt(v, 10)
	return v, nil
}

func (m *sharedRedisMock) Ping(_ context.Context) error { return nil }
func (m *sharedRedisMock) Publish(_ context.Context, _ string, _ string) error { return nil }
func (m *sharedRedisMock) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *sharedRedisMock) HGet(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *sharedRedisMock) HSet(_ context.Context, _, _, _ string) error         { return nil }
func (m *sharedRedisMock) HDel(_ context.Context, _, _ string) error            { return nil }
func (m *sharedRedisMock) Del(_ context.Context, _ string) error                 { return nil }
func (m *sharedRedisMock) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return make(chan string), nil
}
func (m *sharedRedisMock) PTTL(_ context.Context, key string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expireIfNeeded(key)
	exp, ok := m.expires[key]
	if !ok {
		return -2, nil
	}
	return time.Until(exp).Milliseconds(), nil
}
func (m *sharedRedisMock) Close() error { return nil }

func (m *sharedRedisMock) expireIfNeeded(key string) {
	exp, ok := m.expires[key]
	if ok && time.Now().After(exp) {
		delete(m.expires, key)
		delete(m.data, key)
	}
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	default:
		return 0
	}
}

func toInt64(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int64:
		return x
	default:
		return 0
	}
}

// Shared-Redis limit coordination coverage.
func TestDistributed_RPMSharedAcrossInstances(t *testing.T) {
	redis := newSharedRedisMock()
	limiterA := engine.NewFixedWindowLimiter(redis, 60000)
	limiterB := engine.NewFixedWindowLimiter(redis, 60000)

	key := engine.WindowKey("gw:rpm:key", "tenant-1", 60000)

	r1, err := limiterA.Allow(context.Background(), key, 2)
	if err != nil || !r1.Allowed {
		t.Fatalf("expected first request allowed, got %+v err=%v", r1, err)
	}
	r2, err := limiterB.Allow(context.Background(), key, 2)
	if err != nil || !r2.Allowed {
		t.Fatalf("expected second request allowed, got %+v err=%v", r2, err)
	}
	r3, err := limiterA.Allow(context.Background(), key, 2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r3.Allowed {
		t.Fatalf("expected third request rejected across instances, got %+v", r3)
	}
}

func TestDistributed_TPMSharedAcrossInstances(t *testing.T) {
	redis := newSharedRedisMock()
	limiterA := engine.NewFixedWindowLimiter(redis, 60000)
	limiterB := engine.NewFixedWindowLimiter(redis, 60000)

	key := engine.WindowKey("gw:tpm:key", "tenant-1", 60000)

	r1, err := limiterA.AllowN(context.Background(), key, 100, 60)
	if err != nil || !r1.Allowed {
		t.Fatalf("expected first token reservation allowed, got %+v err=%v", r1, err)
	}
	r2, err := limiterB.AllowN(context.Background(), key, 100, 50)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if r2.Allowed {
		t.Fatalf("expected second token reservation rejected across instances, got %+v", r2)
	}
}

func TestDistributed_CCSharedAcrossInstances(t *testing.T) {
	redis := newSharedRedisMock()
	limiterA := engine.NewSimpleConcurrencyLimiter(redis)
	limiterB := engine.NewSimpleConcurrencyLimiter(redis)

	key := "gw:cc:key:{key:tenant-1}:count"

	if _, err := limiterA.Acquire(context.Background(), key, 1); err != nil {
		t.Fatalf("expected first acquire to succeed, got %v", err)
	}
	if _, err := limiterB.Acquire(context.Background(), key, 1); err != engine.ErrConcurrencyExceeded {
		t.Fatalf("expected second acquire to fail across instances, got %v", err)
	}
	if err := limiterA.Release(context.Background(), key); err != nil {
		t.Fatalf("release failed: %v", err)
	}
	if _, err := limiterB.Acquire(context.Background(), key, 1); err != nil {
		t.Fatalf("expected acquire after release to succeed, got %v", err)
	}
}

func (m *sharedRedisMock) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) { return "", nil }

func (m *sharedRedisMock) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *sharedRedisMock) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
