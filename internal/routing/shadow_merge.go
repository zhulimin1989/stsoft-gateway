package routing

import (
	"fmt"
	"math"
	"sort"
)

// MergeSummaries combines several per-pod LatencySummary into one. All inputs
// MUST share the same bounds_version; mismatched versions return an error
// (silent merging across versions would corrupt bucket indices — see design
// doc §6.3.4 and §5.3.1).
//
// Empty input is valid and returns a zero LatencySummary with no error,
// matching the "no data this cycle" case.
func MergeSummaries(in []LatencySummary) (LatencySummary, error) {
	if len(in) == 0 {
		return LatencySummary{}, nil
	}
	first := in[0]
	bv := first.BoundsVersion
	bounds := first.BucketBoundsMs
	bucketCount := len(bounds) + 1

	out := LatencySummary{
		Version:           LatencySummaryVersion,
		BoundsVersion:     bv,
		BucketBoundsMs:    append([]int(nil), bounds...),
		TotalBucketCounts: make([]int64, bucketCount),
		TTFBBucketCounts:  make([]int64, bucketCount),
		ProviderID:        first.ProviderID,
		BaseURL:           first.BaseURL,
		UpstreamModel:     first.UpstreamModel,
		Region:            first.Region,
	}
	for _, s := range in {
		if s.BoundsVersion != bv {
			return LatencySummary{}, fmt.Errorf("MergeSummaries: mixed bounds_version (%d vs %d); group inputs before calling", bv, s.BoundsVersion)
		}
		for i := 0; i < bucketCount && i < len(s.TotalBucketCounts); i++ {
			out.TotalBucketCounts[i] += s.TotalBucketCounts[i]
		}
		for i := 0; i < bucketCount && i < len(s.TTFBBucketCounts); i++ {
			out.TTFBBucketCounts[i] += s.TTFBBucketCounts[i]
		}
		out.OKCount += s.OKCount
		out.TimeoutCount += s.TimeoutCount
		out.ProviderFailCount += s.ProviderFailCount
		out.ClientFailCount += s.ClientFailCount
		out.StreamMidDisconnectCount += s.StreamMidDisconnectCount
		out.OKLatencySumUs += s.OKLatencySumUs
		if s.LastSeenUnixMs > out.LastSeenUnixMs {
			out.LastSeenUnixMs = s.LastSeenUnixMs
		}
	}
	return out, nil
}

// Quantile returns the q-th percentile (0 < q <= 1) of a bucket histogram
// using linear interpolation within the target bucket. overflowUpperMs is the
// upper edge used for the unbounded tail bucket — must be larger than the
// last entry in bounds.
//
// ok=false means total count is zero (no data).
//
// Bucket convention: counts[0] is [0, bounds[0]); counts[n] is the overflow
// bucket [bounds[n-1], overflowUpperMs).
func Quantile(counts []int64, bounds []int, q float64, overflowUpperMs int) (int, bool) {
	var total int64
	for _, c := range counts {
		total += c
	}
	if total == 0 {
		return 0, false
	}
	if q <= 0 {
		q = 0
	}
	if q > 1 {
		q = 1
	}
	target := int64(math.Ceil(float64(total) * q))
	if target == 0 {
		target = 1
	}
	var cumulative int64
	for i, c := range counts {
		nextCumulative := cumulative + c
		if nextCumulative < target {
			cumulative = nextCumulative
			continue
		}
		// target falls into bucket i.
		var lower int
		if i == 0 {
			lower = 0
		} else {
			lower = bounds[i-1]
		}
		var upper int
		if i < len(bounds) {
			upper = bounds[i]
		} else {
			upper = overflowUpperMs
		}
		if c == 0 {
			return lower, true
		}
		inBucketRank := target - cumulative
		frac := float64(inBucketRank) / float64(c)
		return lower + int(math.Round(float64(upper-lower)*frac)), true
	}
	// Should be unreachable when total > 0.
	return 0, false
}

// BuildClusterShadow groups per-pod summaries by
// (provider_id, base_url, upstream_model, bounds_version), retains only the
// highest bounds_version among versions this process supports, merges
// per-group, and computes p50 / p95 / ttfb_p50 / mean / failure_rate.
//
// supportedBoundsVersions is the set of bucket schemas this process can
// interpret. Scopes whose only available versions are outside the supported
// set are dropped (treated as cold) — see §5.3.1.
//
// overflowUpperMs feeds into Quantile for the unbounded tail. Recommended
// value is 2x the last bound (e.g. 60000 for v1 bounds).
//
// Failure rate is computed as
//
//	(timeout + provider_fail) / (ok + timeout + provider_fail)
//
// client_fail is deliberately excluded — client-side errors do not reflect
// provider health.
func BuildClusterShadow(in []LatencySummary, supportedBoundsVersions []int, overflowUpperMs int) map[Scope]ShadowEntry {
	if len(supportedBoundsVersions) == 0 || len(in) == 0 {
		return map[Scope]ShadowEntry{}
	}
	supported := make(map[int]struct{}, len(supportedBoundsVersions))
	for _, v := range supportedBoundsVersions {
		supported[v] = struct{}{}
	}
	type groupKey struct {
		Scope
		boundsVersion int
	}
	groups := make(map[groupKey][]LatencySummary)
	for _, s := range in {
		if _, ok := supported[s.BoundsVersion]; !ok {
			continue
		}
		key := groupKey{
			Scope:         Scope{ProviderID: s.ProviderID, BaseURL: s.BaseURL, UpstreamModel: s.UpstreamModel},
			boundsVersion: s.BoundsVersion,
		}
		groups[key] = append(groups[key], s)
	}

	// keepHighestSupportedVersion: per Scope, pick the highest boundsVersion.
	bestVersion := make(map[Scope]int)
	for k := range groups {
		if cur, ok := bestVersion[k.Scope]; !ok || k.boundsVersion > cur {
			bestVersion[k.Scope] = k.boundsVersion
		}
	}

	out := make(map[Scope]ShadowEntry, len(bestVersion))
	// Stable iteration order helps tests and golden diffs — sort scopes.
	scopes := make([]Scope, 0, len(bestVersion))
	for s := range bestVersion {
		scopes = append(scopes, s)
	}
	sort.Slice(scopes, func(i, j int) bool {
		a, b := scopes[i], scopes[j]
		if a.ProviderID != b.ProviderID {
			return a.ProviderID < b.ProviderID
		}
		if a.BaseURL != b.BaseURL {
			return a.BaseURL < b.BaseURL
		}
		return a.UpstreamModel < b.UpstreamModel
	})

	for _, scope := range scopes {
		key := groupKey{Scope: scope, boundsVersion: bestVersion[scope]}
		merged, err := MergeSummaries(groups[key])
		if err != nil {
			// All inputs in a group share the same boundsVersion by construction;
			// an error here would mean a bug in the grouping. Skip the scope
			// rather than panic so a single corrupt input cannot crash the puller.
			continue
		}
		p50, _ := Quantile(merged.TotalBucketCounts, merged.BucketBoundsMs, 0.50, overflowUpperMs)
		p95, _ := Quantile(merged.TotalBucketCounts, merged.BucketBoundsMs, 0.95, overflowUpperMs)
		ttfbP50, _ := Quantile(merged.TTFBBucketCounts, merged.BucketBoundsMs, 0.50, overflowUpperMs)

		var meanMs int
		if merged.OKCount > 0 {
			meanMs = int(merged.OKLatencySumUs / merged.OKCount / 1000)
		}

		var failureRate float64
		denom := merged.OKCount + merged.TimeoutCount + merged.ProviderFailCount
		if denom > 0 {
			failureRate = float64(merged.TimeoutCount+merged.ProviderFailCount) / float64(denom)
		}

		out[scope] = ShadowEntry{
			P50Ms:          p50,
			P95Ms:          p95,
			TTFBP50Ms:      ttfbP50,
			MeanMs:         meanMs,
			FailureRate:    failureRate,
			LastSeenUnixMs: merged.LastSeenUnixMs,
			BoundsVersion:  merged.BoundsVersion,
		}
	}
	return out
}
