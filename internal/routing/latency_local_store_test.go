package routing

import (
	"sync"
	"testing"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
)

func mkScope(provider, baseURL, upstream string) Scope {
	return Scope{ProviderID: provider, BaseURL: baseURL, UpstreamModel: upstream}
}

// helper: returns the single LatencySummary for a scope in a snapshot, or
// fails the test loudly if the scope isn't dirty.
func dirtyFor(t *testing.T, snap map[Scope]LatencySummary, s Scope) LatencySummary {
	t.Helper()
	got, ok := snap[s]
	if !ok {
		t.Fatalf("expected scope %+v to be dirty, got %d dirty scopes", s, len(snap))
	}
	return got
}

func TestLocalStore_RecordOKSamplePlacesIntoTotalAndTTFBBuckets(t *testing.T) {
	clock := gwclock.NewFake(time.Unix(1_700_000_000, 0))
	st := NewLatencyLocalStoreWithClock(clock)
	s := mkScope("openai", "https://api.openai.com", "gpt-4o")

	st.Record(s, Sample{Class: SampleOK, LatencyMs: 150, TTFBMs: 80})

	snap := st.SnapshotDirty()
	sum := dirtyFor(t, snap, s)

	// 150ms -> bucket index 2 ([100,200)). 80ms -> bucket index 1 ([50,100)).
	if sum.TotalBucketCounts[2] != 1 {
		t.Fatalf("total bucket 2 want 1, got %d (full=%v)", sum.TotalBucketCounts[2], sum.TotalBucketCounts)
	}
	if sum.TTFBBucketCounts[1] != 1 {
		t.Fatalf("ttfb bucket 1 want 1, got %d (full=%v)", sum.TTFBBucketCounts[1], sum.TTFBBucketCounts)
	}
	if sum.OKCount != 1 {
		t.Fatalf("OKCount = %d, want 1", sum.OKCount)
	}
	if sum.OKLatencySumUs != 150_000 {
		t.Fatalf("OKLatencySumUs = %d, want 150_000", sum.OKLatencySumUs)
	}
	if sum.LastSeenUnixMs != clock.Now().UnixMilli() {
		t.Fatalf("LastSeenUnixMs = %d, want %d", sum.LastSeenUnixMs, clock.Now().UnixMilli())
	}
	if sum.BoundsVersion != BoundsVersionV1 {
		t.Fatalf("BoundsVersion = %d, want %d", sum.BoundsVersion, BoundsVersionV1)
	}
}

func TestLocalStore_OKWithoutTTFBSkipsTTFBBucket(t *testing.T) {
	st := NewLatencyLocalStore()
	s := mkScope("openai", "https://x", "gpt-4o")

	st.Record(s, Sample{Class: SampleOK, LatencyMs: 200})

	sum := dirtyFor(t, st.SnapshotDirty(), s)
	for i, c := range sum.TTFBBucketCounts {
		if c != 0 {
			t.Fatalf("TTFB bucket %d should be empty when ttfb_ms=0, got %d", i, c)
		}
	}
}

func TestLocalStore_TimeoutIncrementsCounterOnly(t *testing.T) {
	st := NewLatencyLocalStore()
	s := mkScope("openai", "https://x", "gpt-4o")

	st.Record(s, Sample{Class: SampleTimeout, LatencyMs: 9999, TTFBMs: 1000})

	sum := dirtyFor(t, st.SnapshotDirty(), s)
	if sum.TimeoutCount != 1 {
		t.Fatalf("TimeoutCount = %d, want 1", sum.TimeoutCount)
	}
	for _, c := range sum.TotalBucketCounts {
		if c != 0 {
			t.Fatalf("timeout must not enter total buckets, got %v", sum.TotalBucketCounts)
		}
	}
	// Timeout should not be counted as ok, even though LatencyMs was non-zero.
	if sum.OKCount != 0 || sum.OKLatencySumUs != 0 {
		t.Fatalf("timeout must not record OK or latency sum, got ok=%d sum=%d", sum.OKCount, sum.OKLatencySumUs)
	}
}

func TestLocalStore_ClientFailDoesNotPolluteProviderLatency(t *testing.T) {
	st := NewLatencyLocalStore()
	s := mkScope("openai", "https://x", "gpt-4o")

	st.Record(s, Sample{Class: SampleClientFail, LatencyMs: 50, TTFBMs: 30})

	sum := dirtyFor(t, st.SnapshotDirty(), s)
	if sum.ClientFailCount != 1 {
		t.Fatalf("ClientFailCount = %d, want 1", sum.ClientFailCount)
	}
	for _, c := range sum.TotalBucketCounts {
		if c != 0 {
			t.Fatalf("client_fail must not enter total buckets, got %v", sum.TotalBucketCounts)
		}
	}
	for _, c := range sum.TTFBBucketCounts {
		if c != 0 {
			t.Fatalf("client_fail must not enter ttfb buckets, got %v", sum.TTFBBucketCounts)
		}
	}
}

func TestLocalStore_ProviderFailWithTTFBRecordsTTFBOnly(t *testing.T) {
	st := NewLatencyLocalStore()
	s := mkScope("openai", "https://x", "gpt-4o")

	st.Record(s, Sample{Class: SampleProviderFail, LatencyMs: 500, TTFBMs: 90})

	sum := dirtyFor(t, st.SnapshotDirty(), s)
	if sum.ProviderFailCount != 1 {
		t.Fatalf("ProviderFailCount = %d, want 1", sum.ProviderFailCount)
	}
	// TTFB 90ms -> bucket 1.
	if sum.TTFBBucketCounts[1] != 1 {
		t.Fatalf("TTFB bucket 1 = %d, want 1", sum.TTFBBucketCounts[1])
	}
	for _, c := range sum.TotalBucketCounts {
		if c != 0 {
			t.Fatalf("provider_fail must not enter total buckets, got %v", sum.TotalBucketCounts)
		}
	}
}

func TestLocalStore_StreamMidDisconnectGoesToTTFBOnly(t *testing.T) {
	st := NewLatencyLocalStore()
	s := mkScope("openai", "https://x", "gpt-4o")

	st.Record(s, Sample{Class: SampleStreamMidDisconnect, LatencyMs: 2000, TTFBMs: 120})

	sum := dirtyFor(t, st.SnapshotDirty(), s)
	if sum.StreamMidDisconnectCount != 1 {
		t.Fatalf("StreamMidDisconnectCount = %d, want 1", sum.StreamMidDisconnectCount)
	}
	// TTFB 120ms -> bucket 2.
	if sum.TTFBBucketCounts[2] != 1 {
		t.Fatalf("TTFB bucket 2 = %d, want 1", sum.TTFBBucketCounts[2])
	}
	for _, c := range sum.TotalBucketCounts {
		if c != 0 {
			t.Fatalf("stream_mid must not enter total buckets, got %v", sum.TotalBucketCounts)
		}
	}
	// stream_mid is NOT a provider_fail (per §6.7 it has its own bucket).
	if sum.ProviderFailCount != 0 {
		t.Fatalf("stream_mid must not bump provider_fail_count, got %d", sum.ProviderFailCount)
	}
}

func TestLocalStore_StreamStartDisconnectFoldsIntoProviderFail(t *testing.T) {
	st := NewLatencyLocalStore()
	s := mkScope("openai", "https://x", "gpt-4o")

	// stream_start has no usable TTFB or total — both bucket arrays must
	// stay empty, but provider_fail_count must increment.
	st.Record(s, Sample{Class: SampleStreamStartDisconnect, LatencyMs: 0, TTFBMs: 0})

	sum := dirtyFor(t, st.SnapshotDirty(), s)
	if sum.ProviderFailCount != 1 {
		t.Fatalf("stream_start must fold into provider_fail; got ProviderFailCount=%d", sum.ProviderFailCount)
	}
	if sum.StreamMidDisconnectCount != 0 {
		t.Fatalf("stream_start must not bump stream_mid counter, got %d", sum.StreamMidDisconnectCount)
	}
	for _, c := range sum.TotalBucketCounts {
		if c != 0 {
			t.Fatalf("stream_start must not enter total buckets")
		}
	}
	for _, c := range sum.TTFBBucketCounts {
		if c != 0 {
			t.Fatalf("stream_start must not enter ttfb buckets")
		}
	}
}

func TestLocalStore_ScopeIsolation(t *testing.T) {
	st := NewLatencyLocalStore()
	a := mkScope("openai", "https://x", "gpt-4o")
	b := mkScope("openai", "https://x", "gpt-4o-mini")

	st.Record(a, Sample{Class: SampleOK, LatencyMs: 50, TTFBMs: 50})
	st.Record(b, Sample{Class: SampleOK, LatencyMs: 5000, TTFBMs: 1500})

	snap := st.SnapshotDirty()
	if len(snap) != 2 {
		t.Fatalf("want 2 dirty scopes, got %d", len(snap))
	}
	sa := dirtyFor(t, snap, a)
	sb := dirtyFor(t, snap, b)
	// 50ms -> bucket 1, 5000ms -> bucket 8.
	if sa.TotalBucketCounts[1] != 1 || sa.TotalBucketCounts[8] != 0 {
		t.Fatalf("scope a buckets wrong: %v", sa.TotalBucketCounts)
	}
	if sb.TotalBucketCounts[8] != 1 || sb.TotalBucketCounts[1] != 0 {
		t.Fatalf("scope b buckets wrong: %v", sb.TotalBucketCounts)
	}
}

func TestLocalStore_SnapshotIsDefensiveCopy(t *testing.T) {
	st := NewLatencyLocalStore()
	s := mkScope("openai", "https://x", "gpt-4o")
	st.Record(s, Sample{Class: SampleOK, LatencyMs: 100, TTFBMs: 50})

	snap1 := st.SnapshotDirty()
	sum1 := snap1[s]

	// Mutating the snapshot must not affect a subsequent snapshot. This stops
	// callers from accidentally corrupting store state through shared slices.
	sum1.TotalBucketCounts[0] = 9999
	snap1[s] = sum1 // shouldn't matter, snap is detached

	// Record again, snapshot again — the store should still report the
	// accurate bucket count, not the mutated value.
	st.Record(s, Sample{Class: SampleOK, LatencyMs: 100, TTFBMs: 50})
	snap2 := st.SnapshotDirty()
	sum2 := snap2[s]
	// Two OK samples at 100ms -> bucket 2 should have count 2.
	if sum2.TotalBucketCounts[2] != 2 {
		t.Fatalf("second snapshot bucket[2] = %d, want 2 (store may be sharing slice)", sum2.TotalBucketCounts[2])
	}
	if sum2.TotalBucketCounts[0] != 0 {
		t.Fatalf("bucket[0] should be 0 in the store; snapshot mutation leaked back: got %d", sum2.TotalBucketCounts[0])
	}
}

func TestLocalStore_ResetDirtyZeroesScope(t *testing.T) {
	st := NewLatencyLocalStore()
	s := mkScope("openai", "https://x", "gpt-4o")
	st.Record(s, Sample{Class: SampleOK, LatencyMs: 100, TTFBMs: 50})

	snap := st.SnapshotDirty()
	if len(snap) != 1 {
		t.Fatalf("want 1 dirty scope before reset, got %d", len(snap))
	}
	st.ResetDirty([]Scope{s})

	// After reset, the scope should be clean.
	if len(st.SnapshotDirty()) != 0 {
		t.Fatalf("want 0 dirty scopes after reset, got %d", len(st.SnapshotDirty()))
	}

	// And accumulators should be wiped — a new sample lands on a fresh canvas.
	st.Record(s, Sample{Class: SampleOK, LatencyMs: 300, TTFBMs: 0})
	sum := dirtyFor(t, st.SnapshotDirty(), s)
	if sum.OKCount != 1 {
		t.Fatalf("after reset, OKCount should restart at 1, got %d", sum.OKCount)
	}
	// 300ms -> bucket 3. Bucket 2 (where the pre-reset 100ms sample landed)
	// must now be empty.
	if sum.TotalBucketCounts[2] != 0 || sum.TotalBucketCounts[3] != 1 {
		t.Fatalf("after reset, expect only bucket 3 = 1, got %v", sum.TotalBucketCounts)
	}
}

func TestLocalStore_SnapshotEmptyWhenNoSamples(t *testing.T) {
	st := NewLatencyLocalStore()
	snap := st.SnapshotDirty()
	if len(snap) != 0 {
		t.Fatalf("fresh store must return empty snapshot, got %d entries", len(snap))
	}
}

func TestLocalStore_SnapshotDirtyDoesNotResetByItself(t *testing.T) {
	st := NewLatencyLocalStore()
	s := mkScope("openai", "https://x", "gpt-4o")
	st.Record(s, Sample{Class: SampleOK, LatencyMs: 100, TTFBMs: 50})

	// Snapshot twice without reset — both should return the scope as dirty.
	// This separation (SnapshotDirty != reset) lets the flusher decide when
	// the Redis write succeeded before clearing local state.
	if len(st.SnapshotDirty()) != 1 {
		t.Fatalf("first SnapshotDirty want 1 scope")
	}
	if len(st.SnapshotDirty()) != 1 {
		t.Fatalf("second SnapshotDirty (no reset) want 1 scope")
	}
}

func TestLocalStore_ConcurrentRecordIsRaceSafe(t *testing.T) {
	st := NewLatencyLocalStore()
	s := mkScope("openai", "https://x", "gpt-4o")

	const goroutines = 16
	const perG = 200
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < perG; j++ {
				st.Record(s, Sample{Class: SampleOK, LatencyMs: 100, TTFBMs: 50})
			}
		}()
	}
	// Concurrent snapshot reader — must not panic or deadlock.
	go func() {
		for i := 0; i < 50; i++ {
			_ = st.SnapshotDirty()
		}
	}()
	wg.Wait()

	sum := dirtyFor(t, st.SnapshotDirty(), s)
	if sum.OKCount != int64(goroutines*perG) {
		t.Fatalf("OKCount = %d, want %d (lost updates suggest missing lock)", sum.OKCount, goroutines*perG)
	}
}
