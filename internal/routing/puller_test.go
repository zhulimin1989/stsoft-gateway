package routing

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
)

// pullerRedis is the minimal Redis mock the puller uses: only HGetAll.
type pullerRedis struct {
	mu          sync.Mutex
	hashes      map[string]map[string]string
	hgetAllErr  error
	hgetAllCall int
}

func newPullerRedis() *pullerRedis {
	return &pullerRedis{hashes: map[string]map[string]string{}}
}

func (m *pullerRedis) HGetAll(_ context.Context, key string) (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hgetAllCall++
	if m.hgetAllErr != nil {
		return nil, m.hgetAllErr
	}
	out := map[string]string{}
	for k, v := range m.hashes[key] {
		out[k] = v
	}
	return out, nil
}

// Other RedisClient methods — panic if called.
func (m *pullerRedis) Eval(context.Context, string, []string, ...any) (any, error) {
	panic("Eval unused")
}
func (m *pullerRedis) Get(context.Context, string) (string, error)          { panic("Get unused") }
func (m *pullerRedis) Set(context.Context, string, string, int) error       { panic("Set unused") }
func (m *pullerRedis) Incr(context.Context, string) (int64, error)          { panic("Incr unused") }
func (m *pullerRedis) IncrBy(context.Context, string, int64) (int64, error) { panic("IncrBy unused") }
func (m *pullerRedis) Decr(context.Context, string) (int64, error)          { panic("Decr unused") }
func (m *pullerRedis) Ping(context.Context) error                           { return nil }
func (m *pullerRedis) HGet(context.Context, string, string) (string, error) { panic("HGet unused") }
func (m *pullerRedis) HSet(context.Context, string, string, string) error   { panic("HSet unused") }
func (m *pullerRedis) HDel(context.Context, string, string) error           { panic("HDel unused") }
func (m *pullerRedis) Del(context.Context, string) error                    { panic("Del unused") }
func (m *pullerRedis) Subscribe(context.Context, string) (<-chan string, error) {
	panic("Subscribe unused")
}
func (m *pullerRedis) PTTL(context.Context, string) (int64, error)   { panic("PTTL unused") }
func (m *pullerRedis) Publish(context.Context, string, string) error { panic("Publish unused") }
func (m *pullerRedis) XAdd(context.Context, string, int64, map[string]string) (string, error) {
	panic("XAdd unused")
}
func (m *pullerRedis) Close() error                              { return nil }
func (m *pullerRedis) Expire(context.Context, string, int) error { return nil }

// mustEncodeSummary builds a wire summary JSON for fixture setup.
func mustEncodeSummary(t *testing.T, s LatencySummary) string {
	t.Helper()
	body, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return string(body)
}

func TestPuller_EmptyRedisProducesEmptyShadow(t *testing.T) {
	r := newPullerRedis()
	shadow := NewInMemoryClusterShadow(300 * time.Second)
	p := NewLatencyPuller(r, "cn-hz-a", func() []string { return []string{"gpt-4o"} }, shadow, 300*time.Second, []int{1}, 60000)

	if err := p.Pull(context.Background()); err != nil {
		t.Fatalf("Pull err: %v", err)
	}
	if got := shadow.AllScopes(); len(got) != 0 {
		t.Fatalf("expected empty shadow, got %v", got)
	}
}

func TestPuller_AggregatesMultiplePodsForSameScope(t *testing.T) {
	r := newPullerRedis()
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))

	// Pod A and Pod B both wrote summaries for scope (openai|x|gpt-4o)
	// under alias gpt-4o.
	summA := LatencySummary{
		Version:           LatencySummaryVersion,
		BoundsVersion:     1,
		ProviderID:        "openai",
		BaseURL:           "https://x",
		UpstreamModel:     "gpt-4o",
		BucketBoundsMs:    BucketBoundsV1Ms(),
		TotalBucketCounts: []int64{0, 0, 10, 0, 0, 0, 0, 0, 0, 0, 0},
		TTFBBucketCounts:  []int64{0, 10, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		OKCount:           10,
		OKLatencySumUs:    1_500_000,
		LastSeenUnixMs:    clk.Now().UnixMilli(),
	}
	summB := summA
	summB.TotalBucketCounts = []int64{0, 0, 0, 0, 5, 0, 0, 0, 0, 0, 0}
	summB.TTFBBucketCounts = []int64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	summB.OKCount = 5
	summB.OKLatencySumUs = 2_500_000
	r.hashes["gw:latency:cn-hz-a:gpt-4o"] = map[string]string{
		"pod-A|openai|https://x|gpt-4o": mustEncodeSummary(t, summA),
		"pod-B|openai|https://x|gpt-4o": mustEncodeSummary(t, summB),
	}

	shadow := NewInMemoryClusterShadow(300 * time.Second).WithClock(clk)
	p := NewLatencyPuller(r, "cn-hz-a", func() []string { return []string{"gpt-4o"} }, shadow, 300*time.Second, []int{1}, 60000)
	p.SetClock(clk)

	if err := p.Pull(context.Background()); err != nil {
		t.Fatalf("Pull err: %v", err)
	}

	scope := Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}
	entry, ok := shadow.Get(scope)
	if !ok {
		t.Fatalf("scope not present after Pull")
	}
	// 15 ok at avg 266ms; p50 should sit in bucket 2 ([100,200)) since 10 of
	// 15 samples are there.
	if entry.P50Ms < 100 || entry.P50Ms > 200 {
		t.Fatalf("p50 = %d, want inside [100,200)", entry.P50Ms)
	}
	if entry.MeanMs != 266 {
		t.Fatalf("mean = %d, want 266", entry.MeanMs)
	}
	if !entry.Fresh {
		t.Fatal("entry should be fresh just after pull")
	}
}

func TestPuller_SkipsStaleFields(t *testing.T) {
	r := newPullerRedis()
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))

	fresh := LatencySummary{
		Version: LatencySummaryVersion, BoundsVersion: 1,
		ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o",
		BucketBoundsMs:    BucketBoundsV1Ms(),
		TotalBucketCounts: []int64{0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0},
		TTFBBucketCounts:  []int64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		OKCount:           1, OKLatencySumUs: 150_000,
		LastSeenUnixMs: clk.Now().UnixMilli(), // fresh
	}
	stale := fresh
	stale.LastSeenUnixMs = clk.Now().Add(-31 * time.Minute).UnixMilli() // older than 5m freshness

	r.hashes["gw:latency:cn-hz-a:gpt-4o"] = map[string]string{
		"pod-A|openai|https://x|gpt-4o": mustEncodeSummary(t, fresh),
		"pod-Z|openai|https://x|gpt-4o": mustEncodeSummary(t, stale),
	}

	shadow := NewInMemoryClusterShadow(300 * time.Second).WithClock(clk)
	p := NewLatencyPuller(r, "cn-hz-a", func() []string { return []string{"gpt-4o"} }, shadow, 5*time.Minute, []int{1}, 60000)
	p.SetClock(clk)

	if err := p.Pull(context.Background()); err != nil {
		t.Fatalf("Pull err: %v", err)
	}

	entry, ok := shadow.Get(Scope{"openai", "https://x", "gpt-4o"})
	if !ok {
		t.Fatal("scope missing after pull")
	}
	// Only 1 ok sample should have been merged in (stale dropped).
	if entry.MeanMs != 150 {
		t.Fatalf("mean = %d, want 150 (stale should be excluded)", entry.MeanMs)
	}
}

func TestPuller_DropsUnsupportedBoundsVersion(t *testing.T) {
	r := newPullerRedis()
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))

	v2 := LatencySummary{
		Version: LatencySummaryVersion, BoundsVersion: 2,
		ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o",
		BucketBoundsMs:    []int{20, 50, 100}, // some made-up v2 bounds
		TotalBucketCounts: []int64{1, 0, 0, 0},
		TTFBBucketCounts:  []int64{0, 0, 0, 0},
		OKCount:           1, OKLatencySumUs: 10_000,
		LastSeenUnixMs: clk.Now().UnixMilli(),
	}
	r.hashes["gw:latency:cn-hz-a:gpt-4o"] = map[string]string{
		"pod-A|openai|https://x|gpt-4o": mustEncodeSummary(t, v2),
	}

	shadow := NewInMemoryClusterShadow(300 * time.Second).WithClock(clk)
	// Process only supports v1.
	p := NewLatencyPuller(r, "cn-hz-a", func() []string { return []string{"gpt-4o"} }, shadow, 300*time.Second, []int{1}, 60000)
	p.SetClock(clk)

	if err := p.Pull(context.Background()); err != nil {
		t.Fatalf("Pull err: %v", err)
	}
	if got := shadow.AllScopes(); len(got) != 0 {
		t.Fatalf("v2 should be dropped, got %v", got)
	}
}

func TestPuller_RedisErrorBubblesUp(t *testing.T) {
	r := newPullerRedis()
	r.hgetAllErr = errors.New("redis exploded")

	shadow := NewInMemoryClusterShadow(300 * time.Second)
	p := NewLatencyPuller(r, "cn-hz-a", func() []string { return []string{"gpt-4o"} }, shadow, 300*time.Second, []int{1}, 60000)

	if err := p.Pull(context.Background()); err == nil {
		t.Fatal("expected Pull error when Redis fails")
	}
}

func TestPuller_PullsMultipleAliasKeys(t *testing.T) {
	r := newPullerRedis()
	clk := gwclock.NewFake(time.Unix(1_700_000_000, 0))

	makeSum := func(provider, upstream string) LatencySummary {
		return LatencySummary{
			Version: LatencySummaryVersion, BoundsVersion: 1,
			ProviderID: provider, BaseURL: "https://x", UpstreamModel: upstream,
			BucketBoundsMs:    BucketBoundsV1Ms(),
			TotalBucketCounts: []int64{0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0},
			TTFBBucketCounts:  []int64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
			OKCount:           1, OKLatencySumUs: 150_000,
			LastSeenUnixMs: clk.Now().UnixMilli(),
		}
	}
	r.hashes["gw:latency:cn-hz-a:gpt-4o"] = map[string]string{
		"pod-A|openai|https://x|gpt-4o": mustEncodeSummary(t, makeSum("openai", "gpt-4o")),
	}
	r.hashes["gw:latency:cn-hz-a:claude-3"] = map[string]string{
		"pod-A|anthropic|https://x|claude-3-sonnet": mustEncodeSummary(t, makeSum("anthropic", "claude-3-sonnet")),
	}

	shadow := NewInMemoryClusterShadow(300 * time.Second).WithClock(clk)
	p := NewLatencyPuller(r, "cn-hz-a", func() []string { return []string{"gpt-4o", "claude-3"} }, shadow, 300*time.Second, []int{1}, 60000)
	p.SetClock(clk)

	if err := p.Pull(context.Background()); err != nil {
		t.Fatalf("Pull err: %v", err)
	}
	if got := shadow.AllScopes(); len(got) != 2 {
		t.Fatalf("want 2 scopes after multi-alias pull, got %d", len(got))
	}
	if r.hgetAllCall != 2 {
		t.Fatalf("expected HGetAll called once per alias (2), got %d", r.hgetAllCall)
	}
}

func (m *pullerRedis) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }
