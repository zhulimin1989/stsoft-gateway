package routing

import (
	"testing"
)

// mkSummary is a test helper that builds a LatencySummary with explicit
// bucket counts, leaving everything else at zero. The bounds default to v1.
func mkSummary(boundsVersion int, totals, ttfbs []int64, ok, timeout, providerFail, clientFail, streamMid int64, sumUs int64, lastSeen int64) LatencySummary {
	return LatencySummary{
		Version:                  LatencySummaryVersion,
		BoundsVersion:            boundsVersion,
		BucketBoundsMs:           BucketBoundsV1Ms(),
		TotalBucketCounts:        totals,
		TTFBBucketCounts:         ttfbs,
		OKCount:                  ok,
		TimeoutCount:             timeout,
		ProviderFailCount:        providerFail,
		ClientFailCount:          clientFail,
		StreamMidDisconnectCount: streamMid,
		OKLatencySumUs:           sumUs,
		LastSeenUnixMs:           lastSeen,
	}
}

func TestMergeSummaries_ElementwiseSum(t *testing.T) {
	a := mkSummary(1,
		[]int64{1, 2, 3, 0, 0, 0, 0, 0, 0, 0, 0},
		[]int64{0, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0},
		6, 1, 0, 0, 0, 1500_000, 100)
	b := mkSummary(1,
		[]int64{0, 5, 0, 1, 0, 0, 0, 0, 0, 0, 1},
		[]int64{2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		6, 0, 1, 2, 1, 750_000, 200)

	got, err := MergeSummaries([]LatencySummary{a, b})
	if err != nil {
		t.Fatalf("MergeSummaries unexpected err: %v", err)
	}

	wantTotal := []int64{1, 7, 3, 1, 0, 0, 0, 0, 0, 0, 1}
	for i := range wantTotal {
		if got.TotalBucketCounts[i] != wantTotal[i] {
			t.Fatalf("TotalBucketCounts[%d] = %d, want %d (full=%v)", i, got.TotalBucketCounts[i], wantTotal[i], got.TotalBucketCounts)
		}
	}
	wantTTFB := []int64{2, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0}
	for i := range wantTTFB {
		if got.TTFBBucketCounts[i] != wantTTFB[i] {
			t.Fatalf("TTFBBucketCounts[%d] = %d, want %d", i, got.TTFBBucketCounts[i], wantTTFB[i])
		}
	}
	if got.OKCount != 12 {
		t.Fatalf("OKCount = %d, want 12", got.OKCount)
	}
	if got.TimeoutCount != 1 || got.ProviderFailCount != 1 || got.ClientFailCount != 2 || got.StreamMidDisconnectCount != 1 {
		t.Fatalf("counters wrong: timeout=%d provider_fail=%d client_fail=%d stream_mid=%d",
			got.TimeoutCount, got.ProviderFailCount, got.ClientFailCount, got.StreamMidDisconnectCount)
	}
	if got.OKLatencySumUs != 2_250_000 {
		t.Fatalf("OKLatencySumUs = %d, want 2_250_000", got.OKLatencySumUs)
	}
	if got.LastSeenUnixMs != 200 {
		t.Fatalf("LastSeenUnixMs = %d, want max=200", got.LastSeenUnixMs)
	}
}

func TestMergeSummaries_MixedBoundsVersionErrors(t *testing.T) {
	a := mkSummary(1, []int64{1}, []int64{0}, 1, 0, 0, 0, 0, 0, 100)
	b := mkSummary(2, []int64{1}, []int64{0}, 1, 0, 0, 0, 0, 0, 200)

	if _, err := MergeSummaries([]LatencySummary{a, b}); err == nil {
		t.Fatal("mixed bounds_version must error to prevent silent bucket-index mismatch")
	}
}

func TestMergeSummaries_EmptyInputReturnsZeroNoError(t *testing.T) {
	got, err := MergeSummaries(nil)
	if err != nil {
		t.Fatalf("empty input unexpected err: %v", err)
	}
	if got.OKCount != 0 {
		t.Fatalf("empty merge OKCount = %d, want 0", got.OKCount)
	}
}

func TestQuantile_EmptyHistogramReturnsNoData(t *testing.T) {
	counts := make([]int64, BucketCountForBoundsV1())
	_, ok := Quantile(counts, BucketBoundsV1Ms(), 0.5, 60000)
	if ok {
		t.Fatal("empty histogram must return ok=false")
	}
}

func TestQuantile_SingleSampleP50InMidBucket(t *testing.T) {
	// One sample in bucket 2 ([100,200)). Linear interp at q=0.5 returns the
	// midpoint of bucket 2 (= 150) because target = ceil(1*0.5)=1 lands at
	// in-bucket rank 1 of bucket size 1.
	counts := make([]int64, BucketCountForBoundsV1())
	counts[2] = 1
	got, ok := Quantile(counts, BucketBoundsV1Ms(), 0.5, 60000)
	if !ok {
		t.Fatal("ok = false unexpected")
	}
	if got < 100 || got > 200 {
		t.Fatalf("p50 of single-sample bucket [100,200) should be inside the range, got %d", got)
	}
}

func TestQuantile_P95LandsInTailBucket(t *testing.T) {
	// 100 samples uniformly in bucket 0 ([0,50)) + 5 samples in bucket 5
	// ([800,1500)) -> total 105; p95 target = ceil(105*0.95) = 100, which is
	// the last sample of bucket 0. p95 should land at 50 (upper of bucket 0)
	// via linear interpolation at the bucket's tail.
	counts := make([]int64, BucketCountForBoundsV1())
	counts[0] = 100
	counts[5] = 5
	got, ok := Quantile(counts, BucketBoundsV1Ms(), 0.95, 60000)
	if !ok {
		t.Fatal("ok = false unexpected")
	}
	// Must be strictly inside [0, 50] for these counts.
	if got < 0 || got > 50 {
		t.Fatalf("p95 = %d, want inside [0,50] given bulk in bucket 0", got)
	}
}

func TestQuantile_OverflowBucketUsesOverflowUpper(t *testing.T) {
	// Everything in overflow bucket -> p50 lands inside [30000, overflowUpper].
	counts := make([]int64, BucketCountForBoundsV1())
	counts[10] = 10 // overflow bucket
	got, ok := Quantile(counts, BucketBoundsV1Ms(), 0.5, 60000)
	if !ok {
		t.Fatal("ok = false unexpected")
	}
	if got < 30000 || got > 60000 {
		t.Fatalf("p50 in overflow bucket = %d, want inside [30000, 60000]", got)
	}
}

func TestBuildClusterShadow_GroupsByScopeAndComputesPercentiles(t *testing.T) {
	a := mkSummary(1, []int64{0, 3, 5, 2, 0, 0, 0, 0, 0, 0, 0},
		[]int64{0, 4, 4, 2, 0, 0, 0, 0, 0, 0, 0},
		10, 0, 0, 0, 0, 1_200_000, 5000)
	a.ProviderID = "openai"
	a.BaseURL = "https://x"
	a.UpstreamModel = "gpt-4o"
	a.BucketBoundsMs = BucketBoundsV1Ms()

	out := BuildClusterShadow([]LatencySummary{a}, []int{1}, 60000)
	scope := Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}
	entry, ok := out[scope]
	if !ok {
		t.Fatalf("expected scope %+v in shadow, got %d entries", scope, len(out))
	}
	if entry.P50Ms <= 0 || entry.P95Ms <= 0 {
		t.Fatalf("expected positive p50/p95, got p50=%d p95=%d", entry.P50Ms, entry.P95Ms)
	}
	if entry.MeanMs != 120 { // 1_200_000us / 10 ok = 120000us = 120ms
		t.Fatalf("MeanMs = %d, want 120", entry.MeanMs)
	}
	if entry.LastSeenUnixMs != 5000 {
		t.Fatalf("LastSeenUnixMs not propagated: got %d", entry.LastSeenUnixMs)
	}
	if entry.BoundsVersion != 1 {
		t.Fatalf("BoundsVersion = %d, want 1", entry.BoundsVersion)
	}
}

func TestBuildClusterShadow_KeepsHighestSupportedVersion(t *testing.T) {
	// Same scope, different bounds_version. Both summaries should be present
	// pre-merge; output must keep only the highest version this process
	// supports.
	v1 := mkSummary(1, []int64{1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		[]int64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, 1, 0, 0, 0, 0, 10_000, 100)
	v1.ProviderID, v1.BaseURL, v1.UpstreamModel = "openai", "https://x", "gpt-4o"
	v1.BucketBoundsMs = BucketBoundsV1Ms()

	v2 := mkSummary(2, []int64{0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0},
		[]int64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, 1, 0, 0, 0, 0, 500_000, 200)
	v2.ProviderID, v2.BaseURL, v2.UpstreamModel = "openai", "https://x", "gpt-4o"
	v2.BucketBoundsMs = BucketBoundsV1Ms()

	// Process supports only v1 — drop v2 entirely (do NOT fall back to mixing).
	out := BuildClusterShadow([]LatencySummary{v1, v2}, []int{1}, 60000)
	scope := Scope{ProviderID: "openai", BaseURL: "https://x", UpstreamModel: "gpt-4o"}
	entry, ok := out[scope]
	if !ok {
		t.Fatal("expected v1 entry to survive when only v1 is supported")
	}
	if entry.BoundsVersion != 1 {
		t.Fatalf("BoundsVersion = %d, want 1 (v2 should be dropped)", entry.BoundsVersion)
	}
}

func TestBuildClusterShadow_DropsScopeWhenNoSupportedVersion(t *testing.T) {
	v2 := mkSummary(2, []int64{1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		[]int64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, 1, 0, 0, 0, 0, 1, 1)
	v2.ProviderID, v2.BaseURL, v2.UpstreamModel = "openai", "https://x", "gpt-4o"
	v2.BucketBoundsMs = BucketBoundsV1Ms()

	out := BuildClusterShadow([]LatencySummary{v2}, []int{1}, 60000)
	if len(out) != 0 {
		t.Fatalf("scope with no supported version must be dropped, got %d entries", len(out))
	}
}

func TestBuildClusterShadow_FailureRateExcludesClientFail(t *testing.T) {
	// 100 ok + 4 timeout + 1 provider_fail + 50 client_fail.
	// failure_rate = (4 + 1) / (100 + 4 + 1) = 5/105 ~= 0.0476.
	// client_fail must NOT pollute the denominator or the numerator.
	a := mkSummary(1,
		[]int64{100, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		[]int64{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		100, 4, 1, 50, 0, 100*100_000, 1000)
	a.ProviderID, a.BaseURL, a.UpstreamModel = "openai", "https://x", "gpt-4o"
	a.BucketBoundsMs = BucketBoundsV1Ms()

	out := BuildClusterShadow([]LatencySummary{a}, []int{1}, 60000)
	entry := out[Scope{"openai", "https://x", "gpt-4o"}]
	expected := 5.0 / 105.0
	if got := entry.FailureRate; got < expected-1e-6 || got > expected+1e-6 {
		t.Fatalf("FailureRate = %f, want ~%f", got, expected)
	}
}
