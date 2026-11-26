package configsync

import (
	"testing"
	"time"
)

// P0-9 (2026-05-22) — goRedisPublisherAdapter.Set was hardcoding the TTL
// argument to 0 (no expiry) regardless of the ttlSeconds parameter, while
// the interface signature promised the caller could request a TTL. That
// made the parameter a silent no-op:
//
//   func (a goRedisPublisherAdapter) Set(ctx context.Context, key, value string, ttlSeconds int) error {
//       return a.client.Set(ctx, key, value, 0).Err()  // ttlSeconds ignored
//   }
//
// The fix delegates the int→time.Duration mapping to a pure helper
// (publisherSetTTL) so the conversion is unit-testable without an
// in-process miniredis or fake redis client. Semantics deliberately
// mirror internal/infra/redis_impl.go:229-237 GoRedisClient.Set:
//
//   ttlSeconds <= 0  →  0  (no expiration)
//   ttlSeconds  > 0  →  ttlSeconds seconds
//
// This intentionally treats negative as "no TTL" (defensive — the
// interface should never receive negatives, but ignoring is safer than
// applying a bogus negative duration to the upstream client).

func TestPublisherSetTTL_ZeroMeansNoExpiry(t *testing.T) {
	got := publisherSetTTL(0)
	if got != 0 {
		t.Errorf("ttlSeconds=0: got %v, want 0 (no TTL, aligned with infra.GoRedisClient.Set)", got)
	}
}

func TestPublisherSetTTL_NegativeMeansNoExpiry(t *testing.T) {
	// Defensive: not a documented contract, but mirrors infra's
	// ttlSeconds<=0 path. Prevents accidental "huge past TTL" if the
	// caller passes a negative.
	for _, n := range []int{-1, -30, -3600} {
		if got := publisherSetTTL(n); got != 0 {
			t.Errorf("ttlSeconds=%d: got %v, want 0", n, got)
		}
	}
}

func TestPublisherSetTTL_PositiveBecomesSeconds(t *testing.T) {
	cases := []struct {
		ttl  int
		want time.Duration
	}{
		{1, 1 * time.Second},
		{30, 30 * time.Second},
		{900, 15 * time.Minute},
		{3600, time.Hour},
	}
	for _, tc := range cases {
		if got := publisherSetTTL(tc.ttl); got != tc.want {
			t.Errorf("ttlSeconds=%d: got %v, want %v", tc.ttl, got, tc.want)
		}
	}
}
