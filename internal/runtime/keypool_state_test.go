package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/infra"
)

func TestKeyPoolState_RecordRateLimited_LocalCooling(t *testing.T) {
	s := NewKeyPoolState(nil) // no Redis
	s.RecordRateLimited("key-1", 60*time.Second)
	if !s.IsKeyCooling("key-1") {
		t.Error("expected key-1 to be cooling after RecordRateLimited")
	}
}

func TestKeyPoolState_IsKeyCooling_ExpiredCooldown(t *testing.T) {
	clk := clock.NewFake(time.Unix(1700000000, 0))
	s := NewKeyPoolStateWithClock(nil, clk)
	s.RecordRateLimited("key-1", 1*time.Millisecond) // expires immediately
	clk.Advance(5 * time.Millisecond)
	if s.IsKeyCooling("key-1") {
		t.Error("expected key-1 not cooling after TTL expired")
	}
}

func TestKeyPoolState_UnknownKey_NotCooling(t *testing.T) {
	s := NewKeyPoolState(nil)
	if s.IsKeyCooling("unknown-key") {
		t.Error("expected unknown key to not be cooling")
	}
}

// mockRedisForCooling simulates Redis for cooling tests.
type mockRedisForCooling struct {
	data        map[string]string
	pttl        int64 // milliseconds to return from PTTL
	getCalls    int
	publishMsgs []string
}

func (m *mockRedisForCooling) Get(_ context.Context, key string) (string, error) {
	m.getCalls++
	v, ok := m.data[key]
	if !ok {
		return "", infra.ErrRedisNil
	}
	return v, nil
}

func (m *mockRedisForCooling) PTTL(_ context.Context, key string) (int64, error) {
	if _, ok := m.data[key]; !ok {
		return -2, nil
	}
	return m.pttl, nil
}

// Implement remaining RedisClient interface methods as no-ops
func (m *mockRedisForCooling) Set(_ context.Context, _ string, _ string, _ int) error { return nil }
func (m *mockRedisForCooling) Incr(_ context.Context, _ string) (int64, error)        { return 0, nil }
func (m *mockRedisForCooling) IncrBy(_ context.Context, _ string, _ int64) (int64, error) {
	return 0, nil
}
func (m *mockRedisForCooling) Decr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *mockRedisForCooling) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
	return nil, nil
}
func (m *mockRedisForCooling) Ping(_ context.Context) error { return nil }
func (m *mockRedisForCooling) Publish(_ context.Context, _ string, msg string) error {
	m.publishMsgs = append(m.publishMsgs, msg)
	return nil
}
func (m *mockRedisForCooling) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *mockRedisForCooling) HGet(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *mockRedisForCooling) HSet(_ context.Context, _, _, _ string) error        { return nil }
func (m *mockRedisForCooling) HDel(_ context.Context, _, _ string) error           { return nil }
func (m *mockRedisForCooling) Del(_ context.Context, _ string) error                { return nil }
func (m *mockRedisForCooling) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return make(chan string), nil
}
func (m *mockRedisForCooling) Close() error { return nil }

func TestKeyPoolState_RedisFallback_DetectsCrossNodeCooling(t *testing.T) {
	mock := &mockRedisForCooling{
		data: map[string]string{"gw:key_cooling:key-remote": "1"},
		pttl: 30000, // 30 seconds remaining
	}
	s := NewKeyPoolState(mock)

	if !s.IsKeyCooling("key-remote") {
		t.Error("expected key-remote to be cooling based on Redis signal")
	}
	// After Redis hit, local state should be updated
	if !s.IsKeyCooling("key-remote") {
		t.Error("expected key-remote to remain cooling after local state sync")
	}
}

func TestKeyPoolState_RedisFallback_DoesNotExtendTTL(t *testing.T) {
	setCalls := 0
	mock := &mockRedisForCooling{
		data: map[string]string{"gw:key_cooling:key-x": "1"},
		pttl: 10000, // 10 seconds remaining
	}
	// Track if Set is ever called
	originalSet := mock
	_ = originalSet
	// Use a wrapper to detect Set calls
	wrapper := &trackingMockRedis{mockRedisForCooling: mock, setCalls: &setCalls}
	s := NewKeyPoolState(wrapper)

	s.IsKeyCooling("key-x")

	if setCalls > 0 {
		t.Errorf("expected no Redis Set calls when syncing from Redis (would extend TTL), got %d", setCalls)
	}
}

func TestKeyPoolState_RemoteMissCachedLocally(t *testing.T) {
	mock := &mockRedisForCooling{data: map[string]string{}}
	clk := clock.NewFake(time.Unix(1700000000, 0))
	s := NewKeyPoolStateWithClock(mock, clk)

	if s.IsKeyCooling("key-miss") {
		t.Fatal("expected key-miss not cooling")
	}
	if s.IsKeyCooling("key-miss") {
		t.Fatal("expected cached key-miss not cooling")
	}
	if mock.getCalls != 1 {
		t.Fatalf("expected exactly one Redis Get within miss cache window, got %d", mock.getCalls)
	}

	clk.Advance(remoteCoolingMissTTL + time.Millisecond)
	if s.IsKeyCooling("key-miss") {
		t.Fatal("expected key-miss not cooling after miss cache TTL")
	}
	if mock.getCalls != 2 {
		t.Fatalf("expected Redis Get to retry after miss cache TTL, got %d", mock.getCalls)
	}
}

func TestKeyPoolState_RecordRateLimited_PublishesCoolingUpdate(t *testing.T) {
	mock := &mockRedisForCooling{data: map[string]string{}}
	s := NewKeyPoolState(mock)

	s.RecordRateLimited("key-42", 1500*time.Millisecond)

	if len(mock.publishMsgs) != 1 || mock.publishMsgs[0] != "key-42:1500" {
		t.Fatalf("expected cooling publish payload key-42:1500, got %#v", mock.publishMsgs)
	}
}

type trackingMockRedis struct {
	*mockRedisForCooling
	setCalls *int
}

func (t *trackingMockRedis) Set(_ context.Context, _ string, _ string, _ int) error {
	*t.setCalls++
	return nil
}

func (m *mockRedisForCooling) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "", nil
}

func (m *mockRedisForCooling) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *mockRedisForCooling) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
