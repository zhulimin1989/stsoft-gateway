package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/infra"
)

// stubRedis is a tiny in-memory replacement for infra.RedisClient
// — sufficient for kill switch SyncFromRedis / Set persistence tests.
type stubRedis struct {
	hash    map[string]map[string]string
	failHGetAll bool
}

func newStubRedis() *stubRedis {
	return &stubRedis{hash: map[string]map[string]string{}}
}

func (s *stubRedis) HGetAll(ctx context.Context, key string) (map[string]string, error) {
	if s.failHGetAll {
		return nil, errors.New("redis down")
	}
	if v, ok := s.hash[key]; ok {
		// copy to avoid races
		out := make(map[string]string, len(v))
		for k, val := range v {
			out[k] = val
		}
		return out, nil
	}
	return nil, infra.ErrRedisNil
}

func (s *stubRedis) HSet(ctx context.Context, key, field, value string) error {
	if s.hash[key] == nil {
		s.hash[key] = map[string]string{}
	}
	s.hash[key][field] = value
	return nil
}

// All other RedisClient methods unused by KillSwitchRegistry; provide
// no-op implementations so we satisfy the interface.
func (s *stubRedis) Get(_ context.Context, _ string) (string, error) { return "", infra.ErrRedisNil }
func (s *stubRedis) Set(_ context.Context, _, _ string, _ int) error  { return nil }
func (s *stubRedis) Incr(_ context.Context, _ string) (int64, error)  { return 0, nil }
func (s *stubRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) {
	return 0, nil
}
func (s *stubRedis) Decr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (s *stubRedis) Ping(_ context.Context) error                    { return nil }
func (s *stubRedis) HGet(_ context.Context, _ string, _ string) (string, error) {
	return "", infra.ErrRedisNil
}
func (s *stubRedis) HDel(_ context.Context, _ string, _ string) error { return nil }
func (s *stubRedis) Del(_ context.Context, _ string) error            { return nil }
func (s *stubRedis) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
	return nil, nil
}
func (s *stubRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return nil, nil
}
func (s *stubRedis) Publish(_ context.Context, _, _ string) error { return nil }
func (s *stubRedis) Close() error                                  { return nil }
func (s *stubRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "", nil
}
func (s *stubRedis) PTTL(_ context.Context, _ string) (int64, error)   { return 0, nil }
func (s *stubRedis) Expire(_ context.Context, _ string, _ int) error    { return nil }

func TestKillSwitchRegistry_DefaultsAllDisabled(t *testing.T) {
	r := NewKillSwitchRegistry(nil)
	snap := r.Snapshot()
	// T61: registry trimmed to 3 infrastructure-only switches
	// (kafka/bypass, outbox/pause, redis/fail_open).
	if len(snap) != 3 {
		t.Fatalf("expected 3 retained switches, got %d", len(snap))
	}
	for _, sw := range snap {
		if sw.Enabled {
			t.Errorf("switch %q should default to disabled", sw.Name)
		}
	}
}

func TestKillSwitchRegistry_SetTogglesAndPersists(t *testing.T) {
	red := newStubRedis()
	r := NewKillSwitchRegistry(red)
	ctx := context.Background()

	if err := r.Set(ctx, "kafka/bypass", true, "alice", "incident #1234"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if !r.IsEnabled("kafka/bypass") {
		t.Errorf("switch not flipped after Set")
	}
	// Persisted to Redis?
	if v, ok := red.hash["gw:kill_switches"]["kafka/bypass"]; !ok || v != "1" {
		t.Errorf("Redis hash missing kafka/bypass=1 (got %v)", red.hash)
	}

	// Toggle off
	if err := r.Set(ctx, "kafka/bypass", false, "alice", "incident resolved"); err != nil {
		t.Fatalf("Set off: %v", err)
	}
	if r.IsEnabled("kafka/bypass") {
		t.Errorf("switch should be disabled after second Set")
	}
}

func TestKillSwitchRegistry_UnknownReturnsErr(t *testing.T) {
	r := NewKillSwitchRegistry(nil)
	err := r.Set(context.Background(), "no/such", true, "alice", "test")
	if !errors.Is(err, ErrUnknownKillSwitch) {
		t.Errorf("expected ErrUnknownKillSwitch, got %v", err)
	}
}

func TestKillSwitchRegistry_SyncFromRedis(t *testing.T) {
	red := newStubRedis()
	// Pre-populate as if a previous pod toggled some switches.
	// T61: orphan entries (retired switches still in Redis from old deploys)
	// are silently ignored — SyncFromRedis only writes back to switches that
	// are currently registered.
	red.hash["gw:kill_switches"] = map[string]string{
		"kafka/bypass":        "1",
		"redis/fail_open":     "0",
		"limits/disable":      "1", // retired in T61 — should be ignored
		"orphan/switch":       "1", // never registered — should be ignored
	}
	r := NewKillSwitchRegistry(red)
	r.SyncFromRedis(context.Background())

	if !r.IsEnabled("kafka/bypass") {
		t.Errorf("expected kafka/bypass to be loaded from Redis as enabled")
	}
	if r.IsEnabled("redis/fail_open") {
		t.Errorf("expected redis/fail_open to be disabled (was '0' in Redis)")
	}
	if r.IsEnabled("limits/disable") {
		t.Errorf("retired switch limits/disable should be ignored after T61")
	}
	if r.IsEnabled("orphan/switch") {
		t.Errorf("orphan/switch from old deploy should be ignored")
	}
}

func TestKillSwitchRegistry_NilRedisOK(t *testing.T) {
	// Dev mode without Redis: registry should work in-memory only.
	r := NewKillSwitchRegistry(nil)
	if err := r.Set(context.Background(), "kafka/bypass", true, "op", "test"); err != nil {
		t.Fatalf("Set with nil Redis: %v", err)
	}
	if !r.IsEnabled("kafka/bypass") {
		t.Errorf("in-memory state should still flip")
	}
	// SyncFromRedis must not panic
	r.SyncFromRedis(context.Background())
}

func (s *stubRedis) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
