package runtime

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type manualLeaseJanitorTicker struct {
	ch chan time.Time
}

func newManualLeaseJanitorTicker() *manualLeaseJanitorTicker {
	return &manualLeaseJanitorTicker{ch: make(chan time.Time, 8)}
}

func (t *manualLeaseJanitorTicker) Chan() <-chan time.Time {
	return t.ch
}

func (t *manualLeaseJanitorTicker) Stop() {}

func (t *manualLeaseJanitorTicker) Tick() {
	t.ch <- time.Now()
}

func TestNewLeaseJanitor_DefaultInterval(t *testing.T) {
	j := NewLeaseJanitor(0)
	if j.interval != defaultLeaseJanitorInterval {
		t.Fatalf("expected default interval %v, got %v", defaultLeaseJanitorInterval, j.interval)
	}
}

func TestLeaseJanitor_StartRunsSweepAndStopIsIdempotent(t *testing.T) {
	j := NewLeaseJanitor(10 * time.Millisecond)
	ticker := newManualLeaseJanitorTicker()
	j.newTicker = func(time.Duration) leaseJanitorTicker { return ticker }

	var sweeps atomic.Int32
	done := make(chan struct{}, 1)
	j.onSweep = func(_ context.Context) {
		if sweeps.Add(1) == 1 {
			done <- struct{}{}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	j.Start(ctx)
	ticker.Tick()

	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected janitor sweep to run at least once")
	}

	j.Stop()
	j.Stop() // idempotent

	countAtStop := sweeps.Load()
	select {
	case <-j.Done():
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected janitor to stop")
	}
	ticker.Tick()
	if sweeps.Load() != countAtStop {
		t.Fatalf("expected no further sweeps after stop, got %d -> %d", countAtStop, sweeps.Load())
	}
}

func TestLeaseJanitor_ContextCancelStopsLoop(t *testing.T) {
	j := NewLeaseJanitor(10 * time.Millisecond)
	ticker := newManualLeaseJanitorTicker()
	j.newTicker = func(time.Duration) leaseJanitorTicker { return ticker }

	var sweeps atomic.Int32
	done := make(chan struct{}, 1)
	j.onSweep = func(_ context.Context) {
		if sweeps.Add(1) == 1 {
			done <- struct{}{}
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	j.Start(ctx)
	ticker.Tick()

	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected janitor sweep before cancel")
	}

	cancel()

	select {
	case <-j.Done():
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected janitor to stop after context cancel")
	}
	countAtCancel := sweeps.Load()
	ticker.Tick()
	if sweeps.Load() != countAtCancel {
		t.Fatalf("expected no further sweeps after context cancel, got %d -> %d", countAtCancel, sweeps.Load())
	}
}

func TestLeaseJanitor_Sweep_NoPanic(t *testing.T) {
	j := NewLeaseJanitor(time.Second)
	j.sweep(context.Background())
}

func TestLeaseJanitor_LeaderElectionSkipsFollowerSweep(t *testing.T) {
	redis := newLeaderLeaseRedis()
	redis.set(defaultLeaseJanitorLeaderKey, "other-pod")

	j := NewLeaseJanitorWithRedis(redis, 10*time.Millisecond)
	j.leader = newRedisLeaderLease(redis, "lease_janitor", defaultLeaseJanitorLeaderKey, defaultLeaseJanitorLeaderTTL, "this-pod")
	ticker := newManualLeaseJanitorTicker()
	renewTicker := newManualLeaseJanitorTicker()
	j.newTicker = func(time.Duration) leaseJanitorTicker { return ticker }
	j.newRenewTicker = func(time.Duration) leaseJanitorTicker { return renewTicker }

	var sweeps atomic.Int32
	j.onSweep = func(_ context.Context) { sweeps.Add(1) }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	j.Start(ctx)
	ticker.Tick()
	time.Sleep(20 * time.Millisecond)
	j.Stop()

	if got := sweeps.Load(); got != 0 {
		t.Fatalf("expected follower pod to skip sweep, got %d sweeps", got)
	}
}

func TestLeaseJanitor_LeaderElectionAllowsLeaderSweep(t *testing.T) {
	redis := newLeaderLeaseRedis()

	j := NewLeaseJanitorWithRedis(redis, 10*time.Millisecond)
	j.leader = newRedisLeaderLease(redis, "lease_janitor", defaultLeaseJanitorLeaderKey, defaultLeaseJanitorLeaderTTL, "this-pod")
	ticker := newManualLeaseJanitorTicker()
	renewTicker := newManualLeaseJanitorTicker()
	j.newTicker = func(time.Duration) leaseJanitorTicker { return ticker }
	j.newRenewTicker = func(time.Duration) leaseJanitorTicker { return renewTicker }

	done := make(chan struct{}, 1)
	j.onSweep = func(_ context.Context) {
		select {
		case done <- struct{}{}:
		default:
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	j.Start(ctx)
	ticker.Tick()

	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected leader pod to run sweep")
	}
	j.Stop()
}

func TestLeaseJanitor_LeaderElectionFailoverToFollower(t *testing.T) {
	redis := newLeaderLeaseRedis()

	leaderTicker := newManualLeaseJanitorTicker()
	leaderRenewTicker := newManualLeaseJanitorTicker()
	leader := NewLeaseJanitorWithRedis(redis, 10*time.Millisecond)
	leader.leader = newRedisLeaderLease(redis, "lease_janitor", defaultLeaseJanitorLeaderKey, defaultLeaseJanitorLeaderTTL, "pod-a")
	leader.newTicker = func(time.Duration) leaseJanitorTicker { return leaderTicker }
	leader.newRenewTicker = func(time.Duration) leaseJanitorTicker { return leaderRenewTicker }
	var leaderSweeps atomic.Int32
	leader.onSweep = func(_ context.Context) { leaderSweeps.Add(1) }

	followerTicker := newManualLeaseJanitorTicker()
	followerRenewTicker := newManualLeaseJanitorTicker()
	follower := NewLeaseJanitorWithRedis(redis, 10*time.Millisecond)
	follower.leader = newRedisLeaderLease(redis, "lease_janitor", defaultLeaseJanitorLeaderKey, defaultLeaseJanitorLeaderTTL, "pod-b")
	follower.newTicker = func(time.Duration) leaseJanitorTicker { return followerTicker }
	follower.newRenewTicker = func(time.Duration) leaseJanitorTicker { return followerRenewTicker }
	done := make(chan struct{}, 1)
	follower.onSweep = func(_ context.Context) {
		select {
		case done <- struct{}{}:
		default:
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	leader.Start(ctx)
	follower.Start(ctx)

	leaderTicker.Tick()
	time.Sleep(20 * time.Millisecond)
	if got := leaderSweeps.Load(); got != 1 {
		t.Fatalf("expected leader to sweep once, got %d", got)
	}

	followerTicker.Tick()
	time.Sleep(20 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("follower should not sweep while leader lease is held")
	default:
	}

	redis.clear(defaultLeaseJanitorLeaderKey)
	followerTicker.Tick()

	select {
	case <-done:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected follower to take over after leader lease disappears")
	}

	leader.Stop()
	follower.Stop()
}

type leaderLeaseRedis struct {
	mu   sync.Mutex
	data map[string]string
}

func newLeaderLeaseRedis() *leaderLeaseRedis {
	return &leaderLeaseRedis{data: make(map[string]string)}
}

func (m *leaderLeaseRedis) set(key, value string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[key] = value
}

func (m *leaderLeaseRedis) clear(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, key)
}

func (m *leaderLeaseRedis) Eval(_ context.Context, script string, keys []string, args ...any) (any, error) {
	if script != luaLeaderAcquireOrRenew || len(keys) != 1 || len(args) < 2 {
		return int64(0), nil
	}
	holder, _ := args[0].(string)
	key := keys[0]
	m.mu.Lock()
	defer m.mu.Unlock()
	current := m.data[key]
	if current == "" || current == holder {
		m.data[key] = holder
		return int64(1), nil
	}
	return int64(0), nil
}

func (m *leaderLeaseRedis) Get(_ context.Context, key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if v, ok := m.data[key]; ok {
		return v, nil
	}
	return "", nil
}

func (m *leaderLeaseRedis) Set(_ context.Context, key string, value string, _ int) error {
	m.set(key, value)
	return nil
}

func (m *leaderLeaseRedis) Incr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *leaderLeaseRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) { return 0, nil }
func (m *leaderLeaseRedis) Decr(_ context.Context, _ string) (int64, error)            { return 0, nil }
func (m *leaderLeaseRedis) Ping(_ context.Context) error                               { return nil }
func (m *leaderLeaseRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *leaderLeaseRedis) HGet(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *leaderLeaseRedis) HSet(_ context.Context, _, _, _ string) error        { return nil }
func (m *leaderLeaseRedis) HDel(_ context.Context, _, _ string) error           { return nil }
func (m *leaderLeaseRedis) Del(_ context.Context, _ string) error               { return nil }
func (m *leaderLeaseRedis) SMembers(_ context.Context, _ string) ([]string, error) {
	return nil, nil
}
func (m *leaderLeaseRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return make(chan string), nil
}
func (m *leaderLeaseRedis) PTTL(_ context.Context, _ string) (int64, error) { return -2, nil }
func (m *leaderLeaseRedis) Expire(_ context.Context, _ string, _ int) error { return nil }
func (m *leaderLeaseRedis) Publish(_ context.Context, _, _ string) error    { return nil }
func (m *leaderLeaseRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "", nil
}
func (m *leaderLeaseRedis) Close() error { return nil }
