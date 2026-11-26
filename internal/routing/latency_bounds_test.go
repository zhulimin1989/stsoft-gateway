package routing

import "testing"

func TestBucketBoundsV1_Shape(t *testing.T) {
	if BoundsVersionV1 != 1 {
		t.Fatalf("BoundsVersionV1 must be 1, got %d", BoundsVersionV1)
	}
	want := []int{50, 100, 200, 400, 800, 1500, 3000, 5000, 10000, 30000}
	got := BucketBoundsV1Ms()
	if len(got) != len(want) {
		t.Fatalf("BucketBoundsV1Ms len = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("bound[%d] = %d, want %d", i, got[i], want[i])
		}
	}
	// Bucket count = len(bounds) + 1 (overflow at the tail).
	if BucketCountForBoundsV1() != 11 {
		t.Fatalf("BucketCountForBoundsV1 = %d, want 11", BucketCountForBoundsV1())
	}
}

func TestBucketBoundsV1_IsReturnedAsCopy(t *testing.T) {
	a := BucketBoundsV1Ms()
	a[0] = 9999
	b := BucketBoundsV1Ms()
	if b[0] != 50 {
		t.Fatalf("BucketBoundsV1Ms must return a defensive copy; got b[0]=%d after mutating a", b[0])
	}
}

func TestBucketIndexForMs_BoundaryPlacement(t *testing.T) {
	// Each row: latency in ms -> bucket index for v1 bounds.
	// Bounds: [50,100,200,400,800,1500,3000,5000,10000,30000]
	// Buckets:
	//   0: [0,50)
	//   1: [50,100)
	//   2: [100,200)
	//   3: [200,400)
	//   4: [400,800)
	//   5: [800,1500)
	//   6: [1500,3000)
	//   7: [3000,5000)
	//   8: [5000,10000)
	//   9: [10000,30000)
	//   10: [30000, +inf)
	cases := []struct {
		ms   int64
		want int
	}{
		{0, 0},
		{1, 0},
		{49, 0},
		{50, 1},
		{99, 1},
		{100, 2},
		{199, 2},
		{200, 3},
		{800, 5},
		{1499, 5},
		{1500, 6},
		{2999, 6},
		{3000, 7},
		{4999, 7},
		{5000, 8},
		{9999, 8},
		{10000, 9},
		{29999, 9},
		{30000, 10},
		{31000, 10},
		{1_000_000, 10},
	}
	bounds := BucketBoundsV1Ms()
	for _, tc := range cases {
		got := BucketIndexForMs(bounds, tc.ms)
		if got != tc.want {
			t.Fatalf("BucketIndexForMs(%dms) = %d, want %d", tc.ms, got, tc.want)
		}
	}
}

func TestBucketIndexForMs_NegativeSnapsToZero(t *testing.T) {
	bounds := BucketBoundsV1Ms()
	if got := BucketIndexForMs(bounds, -1); got != 0 {
		t.Fatalf("negative latency must snap to bucket 0, got %d", got)
	}
}
