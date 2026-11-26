package routing

import (
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/model"
)

func mkRoute(provider, baseURL, upstream string) model.ModelRoute {
	return model.ModelRoute{ProviderID: provider, BaseURL: baseURL, UpstreamName: upstream}
}

func TestLatencyTracker_FirstSampleSetsBaseline(t *testing.T) {
	tr := NewLatencyTracker()
	r := mkRoute("openai", "http://o", "gpt-4o")

	tr.Record(r, 200*time.Millisecond)

	entry, ok := tr.Get(r)
	if !ok {
		t.Fatal("expected entry to be present after first sample")
	}
	if entry.EWMAMicros != 200_000 {
		t.Fatalf("first sample should set EWMA directly, got %d", entry.EWMAMicros)
	}
	if entry.Samples != 1 {
		t.Fatalf("expected Samples=1, got %d", entry.Samples)
	}
}

func TestLatencyTracker_EWMAConvergesTowardsRecent(t *testing.T) {
	tr := NewLatencyTracker()
	r := mkRoute("openai", "http://o", "gpt-4o")

	// Seed with a high baseline, then hammer with low samples — EWMA should
	// decay towards the lower value.
	tr.Record(r, 1000*time.Millisecond)
	for i := 0; i < 20; i++ {
		tr.Record(r, 100*time.Millisecond)
	}

	entry, ok := tr.Get(r)
	if !ok {
		t.Fatal("expected fresh entry")
	}
	// After 20 samples at 100ms with α=0.7, EWMA must drop well below the
	// initial 1000ms baseline (closer to the new 100ms).
	if entry.EWMAMicros >= 200_000 {
		t.Fatalf("EWMA should have decayed below 200ms, got %d µs", entry.EWMAMicros)
	}
	if entry.EWMAMicros < 100_000 {
		t.Fatalf("EWMA should not undershoot the sample floor, got %d µs", entry.EWMAMicros)
	}
}

func TestLatencyTracker_StaleEntryReportedNotFresh(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := NewLatencyTrackerWithClock(clock)
	tr.freshTTL = 10 * time.Millisecond
	r := mkRoute("openai", "http://o", "gpt-4o")

	tr.Record(r, 50*time.Millisecond)
	clock.Advance(20 * time.Millisecond)

	if _, ok := tr.Get(r); ok {
		t.Fatal("expected entry past TTL to report stale (ok=false)")
	}
}

func TestLatencyTracker_IgnoresZeroAndNegativeLatency(t *testing.T) {
	tr := NewLatencyTracker()
	r := mkRoute("openai", "http://o", "gpt-4o")

	tr.Record(r, 0)
	tr.Record(r, -1*time.Millisecond)

	if _, ok := tr.Get(r); ok {
		t.Fatal("expected no entry after only zero/negative samples")
	}
}

func TestLatencyTracker_IsolatesScopes(t *testing.T) {
	tr := NewLatencyTracker()
	a := mkRoute("openai", "http://o", "gpt-4o")
	b := mkRoute("openai", "http://o", "gpt-4o-mini")

	tr.Record(a, 100*time.Millisecond)
	tr.Record(b, 500*time.Millisecond)

	ea, _ := tr.Get(a)
	eb, _ := tr.Get(b)
	if ea.EWMAMicros == eb.EWMAMicros {
		t.Fatalf("expected scope isolation, got identical EWMAs %d", ea.EWMAMicros)
	}
}

func TestLatencyTracker_ResetClearsAll(t *testing.T) {
	tr := NewLatencyTracker()
	r := mkRoute("openai", "http://o", "gpt-4o")
	tr.Record(r, 50*time.Millisecond)

	tr.Reset()

	if _, ok := tr.Get(r); ok {
		t.Fatal("expected Reset to drop all entries")
	}
}

func TestLatencyTracker_OldestEvictedAtCapacity(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	tr := NewLatencyTrackerWithClock(clock)
	tr.maxSize = 3

	// Insert in chronological order with explicit gaps so evictOldestLocked
	// has unambiguous LastSeen values to compare.
	for i, host := range []string{"http://a", "http://b", "http://c"} {
		tr.Record(mkRoute("openai", host, "gpt-4o"), time.Duration(50+i)*time.Millisecond)
		clock.Advance(2 * time.Millisecond)
	}
	// 4th insert must evict "http://a" (oldest LastSeen).
	tr.Record(mkRoute("openai", "http://d", "gpt-4o"), 80*time.Millisecond)

	if _, ok := tr.Get(mkRoute("openai", "http://a", "gpt-4o")); ok {
		t.Fatal("expected oldest entry http://a to be evicted")
	}
	for _, host := range []string{"http://b", "http://c", "http://d"} {
		if _, ok := tr.Get(mkRoute("openai", host, "gpt-4o")); !ok {
			t.Fatalf("expected %s to remain after eviction", host)
		}
	}
}
