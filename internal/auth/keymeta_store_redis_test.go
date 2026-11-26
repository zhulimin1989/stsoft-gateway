package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// mockHashRedis for keymeta store tests.
type mockHashRedis struct {
	mu     sync.Mutex
	hashes map[string]map[string]string
	err    error
}

func newMockHashRedis() *mockHashRedis {
	return &mockHashRedis{hashes: make(map[string]map[string]string)}
}

func (m *mockHashRedis) hset(key, field, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hashes[key] == nil {
		m.hashes[key] = make(map[string]string)
	}
	m.hashes[key][field] = value
}

func (m *mockHashRedis) HGet(_ context.Context, key, field string) (string, error) {
	if m.err != nil {
		return "", m.err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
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

func (m *mockHashRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *mockHashRedis) HSet(_ context.Context, key, field, value string) error {
	m.hset(key, field, value)
	return nil
}
func (m *mockHashRedis) HDel(_ context.Context, _, _ string) error       { return nil }
func (m *mockHashRedis) Del(_ context.Context, _ string) error           { return nil }
func (m *mockHashRedis) Get(_ context.Context, _ string) (string, error) { return "", nil }
func (m *mockHashRedis) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
	return nil, nil
}
func (m *mockHashRedis) Set(_ context.Context, _, _ string, _ int) error            { return nil }
func (m *mockHashRedis) Incr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *mockHashRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) { return 0, nil }
func (m *mockHashRedis) Decr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *mockHashRedis) Ping(_ context.Context) error                               { return nil }
func (m *mockHashRedis) Publish(_ context.Context, _ string, _ string) error        { return nil }
func (m *mockHashRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return make(chan string), nil
}
func (m *mockHashRedis) PTTL(_ context.Context, _ string) (int64, error) { return -2, nil }
func (m *mockHashRedis) Close() error                                    { return nil }

func seedKeyMeta(redis *mockHashRedis, hash string, meta *model.KeyMeta) {
	if meta.SchemaVersion == 0 {
		meta.SchemaVersion = model.PolicySchemaVersion
	}
	data, _ := json.Marshal(meta)
	redis.hset("gw:keymeta", hash, string(data))
}

// === 正常场景 ===

// Design ref: 测试用例 2.4.2 LRU miss, Redis hit
func TestRedisKeyMetaStore_RedisMiss_Then_Hit(t *testing.T) {
	redis := newMockHashRedis()
	store := NewRedisKeyMetaStore(redis, 100, 300000) // 5min TTL

	meta := &model.KeyMeta{
		KeyID:      "k1",
		ScopeAttrs: map[string]string{"tenant_id": "t1"},
		Status:     "active",
	}
	seedKeyMeta(redis, "hash123", meta)

	// First call: LRU miss → Redis hit
	result, err := store.GetByHash("hash123")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil || result.KeyID != "k1" {
		t.Error("expected k1 from Redis")
	}

	// Second call: should hit LRU (even if Redis is now broken)
	redis.err = fmt.Errorf("redis down")
	result2, err := store.GetByHash("hash123")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result2 == nil || result2.KeyID != "k1" {
		t.Error("expected k1 from LRU cache")
	}
}

// Design ref: 测试用例 2.4.1 LRU hit
func TestRedisKeyMetaStore_LRUHit(t *testing.T) {
	redis := newMockHashRedis()
	store := NewRedisKeyMetaStore(redis, 100, 300000)

	meta := &model.KeyMeta{KeyID: "k1", Status: "active"}
	seedKeyMeta(redis, "h1", meta)

	// Warm up LRU
	store.GetByHash("h1")

	// Now Redis is gone — LRU should serve
	redis.err = fmt.Errorf("redis gone")

	result, _ := store.GetByHash("h1")
	if result == nil || result.KeyID != "k1" {
		t.Error("expected LRU hit")
	}
}

// === 异常场景 ===

// Design ref: 测试用例 2.4.5 Redis nil / not found → nil
func TestRedisKeyMetaStore_BothMiss(t *testing.T) {
	redis := newMockHashRedis() // empty
	store := NewRedisKeyMetaStore(redis, 100, 300000)

	result, err := store.GetByHash("nonexist")
	if err != nil {
		t.Fatalf("expected nil error, got: %v", err)
	}
	if result != nil {
		t.Error("expected nil for non-existent key")
	}
}

func TestRedisKeyMetaStore_RedisDown_LRUMiss(t *testing.T) {
	redis := newMockHashRedis()
	redis.err = fmt.Errorf("connection refused")
	store := NewRedisKeyMetaStore(redis, 100, 300000)

	result, err := store.GetByHash("any")
	if err == nil {
		t.Fatal("expected redis transport error, got nil")
	}
	if result != nil {
		t.Errorf("expected nil result on redis failure, got %+v", result)
	}
}

func TestRedisKeyMetaStore_CorruptJSON_ReturnsError(t *testing.T) {
	redis := newMockHashRedis()
	store := NewRedisKeyMetaStore(redis, 100, 300000)
	redis.hset("gw:keymeta", "bad-json", "not-json")

	result, err := store.GetByHash("bad-json")
	if err == nil {
		t.Fatal("expected json parse error, got nil")
	}
	if result != nil {
		t.Errorf("expected nil result for corrupt payload, got %+v", result)
	}
}

func TestRedisKeyMetaStore_UnsupportedSchema_ReturnsError(t *testing.T) {
	redis := newMockHashRedis()
	store := NewRedisKeyMetaStore(redis, 100, 300000)
	seedKeyMeta(redis, "bad-schema", &model.KeyMeta{
		SchemaVersion: model.PolicySchemaVersion + 1,
		KeyID:         "k1",
		Status:        "active",
	})

	result, err := store.GetByHash("bad-schema")
	if err == nil {
		t.Fatal("expected contract validation error, got nil")
	}
	if result != nil {
		t.Errorf("expected nil result for unsupported schema, got %+v", result)
	}
}

// === 边界场景 ===

func TestRedisKeyMetaStore_LRUExpiry(t *testing.T) {
	redis := newMockHashRedis()
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	store := NewRedisKeyMetaStoreWithClock(redis, 100, 50, clock) // 50ms TTL

	meta := &model.KeyMeta{KeyID: "k1", Status: "active"}
	seedKeyMeta(redis, "h1", meta)

	// Warm LRU
	store.GetByHash("h1")

	clock.Advance(60 * time.Millisecond)

	// Now remove from Redis too
	redis.err = fmt.Errorf("redis gone")

	result, err := store.GetByHash("h1")
	if err == nil {
		t.Fatal("expected redis error after LRU expiry, got nil")
	}
	if result != nil {
		t.Errorf("expected nil after LRU expiry + Redis down, got %+v", result)
	}
}

func TestRedisKeyMetaStore_LRUEviction(t *testing.T) {
	redis := newMockHashRedis()
	store := NewRedisKeyMetaStore(redis, 2, 300000) // max 2 entries

	for i := 0; i < 3; i++ {
		hash := fmt.Sprintf("hash%d", i)
		meta := &model.KeyMeta{KeyID: fmt.Sprintf("k%d", i)}
		seedKeyMeta(redis, hash, meta)
		store.GetByHash(hash)
	}

	// Cache should have max 2 entries (one was evicted)
	cacheSize := store.cacheLenForTest()
	if cacheSize > 2 {
		t.Errorf("expected max 2 entries, got %d", cacheSize)
	}
}

func TestRedisKeyMetaStore_Invalidate(t *testing.T) {
	redis := newMockHashRedis()
	store := NewRedisKeyMetaStore(redis, 100, 300000)

	meta := &model.KeyMeta{KeyID: "k1"}
	seedKeyMeta(redis, "h1", meta)
	store.GetByHash("h1") // warm LRU

	// Invalidate (simulates key revoke via Pub/Sub)
	store.Invalidate("h1")

	// Remove from Redis too
	redis.err = fmt.Errorf("gone")

	result, err := store.GetByHash("h1")
	if err == nil {
		t.Fatal("expected redis error after invalidation, got nil")
	}
	if result != nil {
		t.Errorf("expected nil after invalidation + Redis down, got %+v", result)
	}
}

func TestRedisKeyMetaStore_InvalidateAll(t *testing.T) {
	redis := newMockHashRedis()
	store := NewRedisKeyMetaStore(redis, 100, 300000)

	for i := 0; i < 5; i++ {
		h := fmt.Sprintf("h%d", i)
		seedKeyMeta(redis, h, &model.KeyMeta{KeyID: h})
		store.GetByHash(h)
	}

	store.InvalidateAll()

	size := store.cacheLenForTest()
	if size != 0 {
		t.Errorf("expected empty cache after InvalidateAll, got %d", size)
	}
}

func (m *mockHashRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "", nil
}

func (m *mockHashRedis) Expire(_ context.Context, _ string, _ int) error { return nil }

// === task #29 P0: negative cache + singleflight ===

// hgetCounter is a thin Redis mock that just tallies HGet calls; the actual
// data doesn't matter because the negative-cache test only checks ErrRedisNil
// behavior.
type hgetCounter struct {
	mockHashRedis
	mu    sync.Mutex
	calls int
	delay time.Duration
}

func (m *hgetCounter) HGet(ctx context.Context, key, field string) (string, error) {
	m.mu.Lock()
	m.calls++
	m.mu.Unlock()
	if m.delay > 0 {
		time.Sleep(m.delay)
	}
	return m.mockHashRedis.HGet(ctx, key, field)
}

// TestRedisKeyMetaStore_NegativeCache: a brute-force scan probing 1000 times
// for a non-existent hash should only hit Redis ONCE during the negative-TTL
// window. Without negative cache the test would record 1000 HGet calls.
func TestRedisKeyMetaStore_NegativeCache(t *testing.T) {
	redis := &hgetCounter{mockHashRedis: *newMockHashRedis()}
	store := NewRedisKeyMetaStore(redis, 100, 300000)

	for i := 0; i < 1000; i++ {
		result, err := store.GetByHash("does-not-exist")
		if err != nil {
			t.Fatalf("unexpected error on iter %d: %v", i, err)
		}
		if result != nil {
			t.Fatalf("expected nil for missing key, got %+v", result)
		}
	}
	if redis.calls != 1 {
		t.Errorf("expected exactly 1 Redis HGet (negative cache absorbed 999), got %d", redis.calls)
	}
}

// TestRedisKeyMetaStore_NegativeCacheExpires: after negTTL passes, the next
// lookup re-checks Redis. This is what lets newly-published keys reach the
// gateway within ~negTTL of portal-side publish.
func TestRedisKeyMetaStore_NegativeCacheExpires(t *testing.T) {
	redis := &hgetCounter{mockHashRedis: *newMockHashRedis()}
	clk := gwclock.NewFake(time.Unix(0, 0))
	store := NewRedisKeyMetaStoreWithClock(redis, 100, 300000, clk)

	// First miss: caches negative.
	if _, err := store.GetByHash("ghost"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if redis.calls != 1 {
		t.Fatalf("expected 1 call, got %d", redis.calls)
	}

	// Still within negTTL — second lookup must NOT hit Redis.
	clk.Advance(defaultKeyMetaNegativeTTL - time.Millisecond)
	if _, err := store.GetByHash("ghost"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if redis.calls != 1 {
		t.Fatalf("expected 1 call (still in negative-TTL window), got %d", redis.calls)
	}

	// Past negTTL — negative entry expired, must re-check Redis.
	clk.Advance(2 * time.Millisecond)
	if _, err := store.GetByHash("ghost"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if redis.calls != 2 {
		t.Errorf("expected 2 Redis calls after negative TTL elapsed, got %d", redis.calls)
	}
}

// TestRedisKeyMetaStore_Singleflight: 50 concurrent goroutines that miss the
// LRU for the same hash should coalesce into a single Redis call. The delay
// in the mock guarantees the followers are blocked on call.done when the
// leader is still in-flight.
func TestRedisKeyMetaStore_Singleflight(t *testing.T) {
	redis := &hgetCounter{mockHashRedis: *newMockHashRedis(), delay: 50 * time.Millisecond}
	meta := &model.KeyMeta{
		KeyID:      "k1",
		ScopeAttrs: map[string]string{"tenant_id": "t1"},
		Status:     "active",
	}
	seedKeyMeta(&redis.mockHashRedis, "burst", meta)
	store := NewRedisKeyMetaStore(redis, 100, 300000)

	const concurrency = 50
	var wg sync.WaitGroup
	wg.Add(concurrency)
	for i := 0; i < concurrency; i++ {
		go func() {
			defer wg.Done()
			result, err := store.GetByHash("burst")
			if err != nil || result == nil || result.KeyID != "k1" {
				t.Errorf("goroutine: unexpected (%+v, %v)", result, err)
			}
		}()
	}
	wg.Wait()

	if redis.calls != 1 {
		t.Errorf("expected exactly 1 Redis HGet (singleflight coalesced %d goroutines), got %d", concurrency, redis.calls)
	}
}

func (m *mockHashRedis) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
