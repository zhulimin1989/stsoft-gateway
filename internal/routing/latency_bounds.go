package routing

// BoundsVersionV1 is the schema version for the v1 latency bucket bounds.
// Bumping this constant requires a coordinated GW rollout: see design doc
// §5.3.1 — different bounds_versions never merge in puller / live view, and
// scopes whose version is unsupported by the current process are treated as
// cold.
const BoundsVersionV1 = 1

// bucketBoundsV1Ms is the canonical v1 bucket upper bounds (ms). Buckets are
// [0, b[0]), [b[0], b[1]), ..., [b[n-1], +inf). So len(bounds)+1 buckets.
var bucketBoundsV1Ms = []int{50, 100, 200, 400, 800, 1500, 3000, 5000, 10000, 30000}

// BucketBoundsV1Ms returns a defensive copy of the v1 bounds. Returning a copy
// stops callers from accidentally mutating the package-level slice (Go slices
// share backing arrays).
func BucketBoundsV1Ms() []int {
	out := make([]int, len(bucketBoundsV1Ms))
	copy(out, bucketBoundsV1Ms)
	return out
}

// BucketCountForBoundsV1 = len(bounds) + 1, where the final bucket is the
// >max overflow bucket. Provided as a named helper so test/setup code reads
// clearly and avoids "magic 11".
func BucketCountForBoundsV1() int {
	return len(bucketBoundsV1Ms) + 1
}

// BucketIndexForMs places a latency sample (ms) into the right histogram
// bucket using the given upper bounds. Negative values snap to bucket 0;
// values >= bounds[n-1] land in the overflow bucket (index n).
//
// Convention: bucket i covers [bounds[i-1], bounds[i]); bucket 0 is [0,
// bounds[0]); bucket n is [bounds[n-1], +inf).
func BucketIndexForMs(bounds []int, ms int64) int {
	if ms <= 0 {
		return 0
	}
	for i, b := range bounds {
		if ms < int64(b) {
			return i
		}
	}
	return len(bounds)
}
