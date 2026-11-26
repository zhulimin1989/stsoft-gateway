package runtime

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

type janitorBenchRedis struct {
	mu      sync.Mutex
	leaders map[string]string

	scanCalls atomic.Int64
}

func (r *janitorBenchRedis) Eval(_ context.Context, script string, keys []string, args ...any) (any, error) {
	if script == luaLeaderAcquireOrRenew && len(keys) == 1 && len(args) >= 2 {
		holder, _ := args[0].(string)
		key := keys[0]
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.leaders == nil {
			r.leaders = make(map[string]string)
		}
		current := r.leaders[key]
		if current == "" || current == holder {
			r.leaders[key] = holder
			return int64(1), nil
		}
		return int64(0), nil
	}
	return nil, nil
}
func (r *janitorBenchRedis) Get(context.Context, string) (string, error) {
	return "", infra.ErrRedisNil
}
func (r *janitorBenchRedis) Set(context.Context, string, string, int) error       { return nil }
func (r *janitorBenchRedis) Incr(context.Context, string) (int64, error)          { return 0, nil }
func (r *janitorBenchRedis) IncrBy(context.Context, string, int64) (int64, error) { return 0, nil }
func (r *janitorBenchRedis) Decr(context.Context, string) (int64, error)          { return 0, nil }
func (r *janitorBenchRedis) Ping(context.Context) error                           { return nil }
func (r *janitorBenchRedis) HGetAll(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (r *janitorBenchRedis) HGet(context.Context, string, string) (string, error) {
	return "", infra.ErrRedisNil
}
func (r *janitorBenchRedis) HSet(context.Context, string, string, string) error { return nil }
func (r *janitorBenchRedis) HDel(context.Context, string, string) error         { return nil }
func (r *janitorBenchRedis) Del(context.Context, string) error                  { return nil }
func (r *janitorBenchRedis) SMembers(context.Context, string) ([]string, error) { return nil, nil }
func (r *janitorBenchRedis) Subscribe(context.Context, string) (<-chan string, error) {
	return make(chan string), nil
}
func (r *janitorBenchRedis) PTTL(context.Context, string) (int64, error)   { return -2, nil }
func (r *janitorBenchRedis) Expire(context.Context, string, int) error     { return nil }
func (r *janitorBenchRedis) Publish(context.Context, string, string) error { return nil }
func (r *janitorBenchRedis) XAdd(context.Context, string, int64, map[string]string) (string, error) {
	return "", nil
}
func (r *janitorBenchRedis) Close() error { return nil }
func (r *janitorBenchRedis) Scan(context.Context, uint64, string, int64) ([]string, uint64, error) {
	r.scanCalls.Add(1)
	return nil, 0, nil
}

type probeBenchTransport struct {
	calls atomic.Int64
}

func (t *probeBenchTransport) Do(context.Context, model.AttemptPlan, *model.RequestContext) *model.UpstreamResult {
	t.calls.Add(1)
	return &model.UpstreamResult{Success: true, StatusCode: 200}
}

// BenchmarkLeaseJanitor_FleetFanout reports the current SCAN fanout when a
// fleet of janitors ticks once. Before leader election this should stay close
// to fleet_size scans/tick; after the optimization the same benchmark should
// drop near 1 scan/tick.
func BenchmarkLeaseJanitor_FleetFanout(b *testing.B) {
	restore := muteRuntimeBenchSlog()
	defer restore()
	const fleet = 50
	var totalScans int64

	for i := 0; i < b.N; i++ {
		b.StopTimer()
		redis := &janitorBenchRedis{}
		ctx, cancel := context.WithCancel(context.Background())
		janitors := make([]*LeaseJanitor, 0, fleet)
		tickers := make([]*manualLeaseJanitorTicker, 0, fleet)

		for j := 0; j < fleet; j++ {
			ticker := newManualLeaseJanitorTicker()
			janitor := NewLeaseJanitorWithRedis(redis, time.Second)
			janitor.newTicker = func(time.Duration) leaseJanitorTicker { return ticker }
			janitor.leader = newRedisLeaderLease(redis, "lease_janitor", defaultLeaseJanitorLeaderKey, defaultLeaseJanitorLeaderTTL, fmt.Sprintf("pod-%02d", j))
			janitor.Start(ctx)
			janitors = append(janitors, janitor)
			tickers = append(tickers, ticker)
		}

		b.StartTimer()
		before := redis.scanCalls.Load()
		for _, ticker := range tickers {
			ticker.Tick()
		}
		waitForInt64(b, &redis.scanCalls, before+1)
		b.StopTimer()

		totalScans += redis.scanCalls.Load() - before
		cancel()
		for _, janitor := range janitors {
			janitor.Stop()
		}
	}

	b.ReportMetric(float64(totalScans)/float64(b.N), "scans/tick")
}

// BenchmarkModelProber_FleetFanout reports how many real probe attempts a
// fleet issues for one provider on one tick. Before per-provider leader
// election this should stay near fleet_size probes/tick; after the
// optimization it should collapse near 1 probe/tick.
func BenchmarkModelProber_FleetFanout(b *testing.B) {
	restore := muteRuntimeBenchSlog()
	defer restore()
	const fleet = 50
	var totalCalls int64

	for i := 0; i < b.N; i++ {
		b.StopTimer()
		plan := makePlan("openai", "k1", "https://api.openai.com", "gpt-4o")

		transport := &probeBenchTransport{}
		redis := &janitorBenchRedis{}
		probers := make([]*ModelProber, 0, fleet)
		keyPool := func(string, string) []model.PoolKey {
			return []model.PoolKey{{ID: plan.KeyID, Plaintext: "sk-test"}}
		}
		for j := 0; j < fleet; j++ {
			cb := NewScopedCB(ScopedCBConfig{})
			cb.keyRoute.ForceOpen(KeyRouteScope(plan))
			prober := NewModelProber(cb, transport, keyPool, testProbeOutboundSpecResolver("test-openai-chat", "openai"), redis)
			prober.holderID = fmt.Sprintf("pod-%02d", j)
			probers = append(probers, prober)
		}

		b.StartTimer()
		before := transport.calls.Load()
		for _, prober := range probers {
			prober.probeAll(context.Background())
		}
		for _, prober := range probers {
			prober.wg.Wait()
		}
		b.StopTimer()

		totalCalls += transport.calls.Load() - before
	}

	b.ReportMetric(float64(totalCalls)/float64(b.N), "probes/tick")
}

func waitForInt64(tb testing.TB, value *atomic.Int64, want int64) {
	tb.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if value.Load() >= want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	tb.Fatalf("timed out waiting for %d, got %d", want, value.Load())
}

func muteRuntimeBenchSlog() func() {
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	return func() { slog.SetDefault(prev) }
}
