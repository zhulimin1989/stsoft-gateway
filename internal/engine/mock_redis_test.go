package engine

import (
	"context"
	"fmt"
	"strconv"
	"sync"
)

// mockRedis implements infra.RedisClient for testing.
type mockRedis struct {
	mu   sync.Mutex
	data map[string]string
	err  error // if set, all operations return this error
}

func newMockRedis() *mockRedis {
	return &mockRedis{data: make(map[string]string)}
}

func newFailingRedis() *mockRedis {
	return &mockRedis{err: fmt.Errorf("redis connection refused")}
}

func (m *mockRedis) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	if m.err != nil {
		return nil, m.err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	// Simplified Lua emulation for rate_limit_check
	if len(keys) == 1 && len(args) >= 2 {
		key := keys[0]
		limit, _ := toArgInt(args[0])
		// windowMs ignored in mock

		currentStr, _ := m.data[key]
		current, _ := strconv.ParseInt(currentStr, 10, 64)

		if current >= int64(limit) {
			return []any{int64(0), current, int64(60000)}, nil
		}

		current++
		m.data[key] = strconv.FormatInt(current, 10)
		return []any{int64(1), current, int64(60000)}, nil
	}

	return nil, fmt.Errorf("unsupported eval")
}

func (m *mockRedis) Get(ctx context.Context, key string) (string, error) {
	if m.err != nil {
		return "", m.err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[key]
	if !ok {
		return "", fmt.Errorf("redis: nil")
	}
	return v, nil
}

func (m *mockRedis) Set(ctx context.Context, key string, value string, ttl int) error {
	if m.err != nil {
		return m.err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = value
	return nil
}

func (m *mockRedis) Incr(ctx context.Context, key string) (int64, error) {
	if m.err != nil {
		return 0, m.err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	v, _ := strconv.ParseInt(m.data[key], 10, 64)
	v++
	m.data[key] = strconv.FormatInt(v, 10)
	return v, nil
}

func (m *mockRedis) IncrBy(ctx context.Context, key string, value int64) (int64, error) {
	if m.err != nil {
		return 0, m.err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	v, _ := strconv.ParseInt(m.data[key], 10, 64)
	v += value
	m.data[key] = strconv.FormatInt(v, 10)
	return v, nil
}

func (m *mockRedis) Decr(ctx context.Context, key string) (int64, error) {
	if m.err != nil {
		return 0, m.err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	v, _ := strconv.ParseInt(m.data[key], 10, 64)
	v--
	m.data[key] = strconv.FormatInt(v, 10)
	return v, nil
}

func (m *mockRedis) Ping(ctx context.Context) error {
	return m.err
}

func (m *mockRedis) Publish(_ context.Context, _ string, _ string) error { return nil }

func (m *mockRedis) Subscribe(ctx context.Context, channel string) (<-chan string, error) {
	ch := make(chan string)
	return ch, nil
}

func (m *mockRedis) Close() error { return nil }

func toArgInt(v any) (int, bool) {
	switch val := v.(type) {
	case int:
		return val, true
	case int64:
		return int(val), true
	case float64:
		return int(val), true
	default:
		return 0, false
	}
}


func (m *mockRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) { return nil, nil }
func (m *mockRedis) HGet(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *mockRedis) HSet(_ context.Context, _, _, _ string) error { return nil }
func (m *mockRedis) HDel(_ context.Context, _, _ string) error { return nil }
func (m *mockRedis) Del(_ context.Context, _ string) error     { return nil }
func (m *mockRedis) PTTL(_ context.Context, _ string) (int64, error) { return -2, nil }

func (m *mockRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) { return "", nil }

func (m *mockRedis) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *mockRedis) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
