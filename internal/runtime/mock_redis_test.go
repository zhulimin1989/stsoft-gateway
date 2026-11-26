package runtime

import (
	"context"
	"sync"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
)

// mockTenantRedis is the shared RedisClient mock used by runtime package
// tests. Originally lived in tenant_store_test.go; extracted here when
// tenant_store was removed (publisher V2 spec §23.1). Name kept for diff
// minimization across the rest of the runtime test suite.
type mockTenantRedis struct {
	mu        sync.Mutex
	hashes    map[string]map[string]string
	data      map[string]string
	hgetCalls int
	getCalls  int
	hgetDelay time.Duration
	getDelay  time.Duration
	hgetErr   error
	getErr    error
}

func newMockTenantRedis() *mockTenantRedis {
	return &mockTenantRedis{
		hashes: map[string]map[string]string{},
		data:   map[string]string{},
	}
}

func (m *mockTenantRedis) hset(key, field, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hashes[key] == nil {
		m.hashes[key] = map[string]string{}
	}
	m.hashes[key][field] = value
}

func (m *mockTenantRedis) HGet(_ context.Context, key, field string) (string, error) {
	if m.hgetDelay > 0 {
		time.Sleep(m.hgetDelay)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hgetCalls++
	if m.hgetErr != nil {
		return "", m.hgetErr
	}
	h := m.hashes[key]
	if h == nil {
		return "", infra.ErrRedisNil
	}
	v, ok := h[field]
	if !ok {
		return "", infra.ErrRedisNil
	}
	return v, nil
}

func (m *mockTenantRedis) set(key, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = value
}

func (m *mockTenantRedis) Get(_ context.Context, key string) (string, error) {
	if m.getDelay > 0 {
		time.Sleep(m.getDelay)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.getCalls++
	if m.getErr != nil {
		return "", m.getErr
	}
	v, ok := m.data[key]
	if !ok {
		return "", infra.ErrRedisNil
	}
	return v, nil
}
func (m *mockTenantRedis) Set(_ context.Context, key, value string, _ int) error {
	m.set(key, value)
	return nil
}
func (m *mockTenantRedis) Incr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *mockTenantRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) { return 0, nil }
func (m *mockTenantRedis) Decr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *mockTenantRedis) PTTL(_ context.Context, _ string) (int64, error)            { return -2, nil }
func (m *mockTenantRedis) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
	return nil, nil
}
func (m *mockTenantRedis) Ping(_ context.Context) error                 { return nil }
func (m *mockTenantRedis) Publish(_ context.Context, _, _ string) error { return nil }
func (m *mockTenantRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *mockTenantRedis) HSet(_ context.Context, _, _, _ string) error { return nil }
func (m *mockTenantRedis) HDel(_ context.Context, _, _ string) error    { return nil }
func (m *mockTenantRedis) Del(_ context.Context, _ string) error        { return nil }
func (m *mockTenantRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return make(chan string), nil
}
func (m *mockTenantRedis) Close() error { return nil }
func (m *mockTenantRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "", nil
}
func (m *mockTenantRedis) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *mockTenantRedis) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
