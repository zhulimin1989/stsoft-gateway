package runtime

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// --------------------------------------------------------------------------
// AuthHealth multi-instance integration — 2026-05-22 PR-22BA.
//
// The auth_degraded marker is stored in a SHARED Redis Hash so a key
// flagged by one gateway instance is skipped by all instances. These
// integration tests pin the multi-instance contract: write on A, refresh
// on B, both see degraded; admin clears, both recover.
//
// Implementation note: the project intentionally doesn't depend on
// miniredis. The fakeAuthHealthRedis (in auth_health_test.go) is shared
// between two AuthHealth pointers here to simulate two gateway processes
// pointing at the same Redis. That's a cleaner equivalence than spinning
// up a real miniredis server for one feature.
// --------------------------------------------------------------------------

func TestAuthHealth_MultiInstance_PeerSeesDegradeAfterRefresh(t *testing.T) {
	shared := newFakeRedis()
	em1, em2 := &fakeErrorEmitter{}, &fakeErrorEmitter{}
	ahA := NewAuthHealth(shared, "node-A", em1, testCfg())
	ahB := NewAuthHealth(shared, "node-B", em2, testCfg())
	ctx := context.Background()

	// A trips the threshold.
	ahA.RecordFailure(ctx, "key-shared", "prov", "rA-1")
	ahA.RecordFailure(ctx, "key-shared", "prov", "rA-2")
	ahA.RecordFailure(ctx, "key-shared", "prov", "rA-3")
	if !ahA.IsDegraded("key-shared") {
		t.Fatal("A should be degraded after 3 failures")
	}
	// B hasn't refreshed yet — must not see A's mark.
	if ahB.IsDegraded("key-shared") {
		t.Error("B sees A's mark before RefreshSnapshot — test setup error")
	}

	if err := ahB.RefreshSnapshot(ctx); err != nil {
		t.Fatalf("B refresh: %v", err)
	}
	if !ahB.IsDegraded("key-shared") {
		t.Fatal("B must see degraded after RefreshSnapshot")
	}
}

func TestAuthHealth_MultiInstance_TTLExpiry_BothRecover(t *testing.T) {
	shared := newFakeRedis()
	ahA := NewAuthHealth(shared, "node-A", &fakeErrorEmitter{}, testCfg())
	ahB := NewAuthHealth(shared, "node-B", &fakeErrorEmitter{}, testCfg())
	ctx := context.Background()

	// Manually inject an expired marker via the shared Redis (simulates
	// time having passed beyond CoolingSec since the original mark).
	expired := AuthDegradedMarker{
		PoolKeyID:   "key-ttl",
		MarkedAtNs:  time.Now().Add(-time.Hour).UnixNano(),
		ExpiresAtNs: time.Now().Add(-time.Minute).UnixNano(), // expired
	}
	bs, _ := json.Marshal(expired)
	shared.mu.Lock()
	shared.hash["key-ttl"] = string(bs)
	shared.mu.Unlock()

	// Both A and B refresh; both must filter out the expired entry.
	if err := ahA.RefreshSnapshot(ctx); err != nil {
		t.Fatalf("A refresh: %v", err)
	}
	if err := ahB.RefreshSnapshot(ctx); err != nil {
		t.Fatalf("B refresh: %v", err)
	}
	if ahA.IsDegraded("key-ttl") || ahB.IsDegraded("key-ttl") {
		t.Error("expired marker must be filtered out by both instances")
	}

	// Housekeeping: the entry should be HDel'd from Redis.
	shared.mu.Lock()
	_, stillThere := shared.hash["key-ttl"]
	shared.mu.Unlock()
	if stillThere {
		t.Error("expired entry must be HDel'd on refresh")
	}
}

func TestAuthHealth_MultiInstance_AdminClear_PropagatesViaRedis(t *testing.T) {
	shared := newFakeRedis()
	ahA := NewAuthHealth(shared, "node-A", &fakeErrorEmitter{}, testCfg())
	ahB := NewAuthHealth(shared, "node-B", &fakeErrorEmitter{}, testCfg())
	ctx := context.Background()

	// A trips degrade.
	ahA.RecordFailure(ctx, "key-clear", "prov", "r1")
	ahA.RecordFailure(ctx, "key-clear", "prov", "r2")
	ahA.RecordFailure(ctx, "key-clear", "prov", "r3")

	// B picks it up via refresh.
	if err := ahB.RefreshSnapshot(ctx); err != nil {
		t.Fatalf("B refresh: %v", err)
	}
	if !ahB.IsDegraded("key-clear") {
		t.Fatal("setup: B should see degraded")
	}

	// Simulate admin re-issuing: configsync calls Clear() on the local
	// instance, which removes the Redis marker. B's snapshot still has
	// the stale "true" until next refresh — that's expected (refresh
	// interval is the cross-instance freshness budget).
	ahA.Clear(ctx, "key-clear")
	if ahA.IsDegraded("key-clear") {
		t.Error("A: after Clear, must not be degraded locally")
	}

	if err := ahB.RefreshSnapshot(ctx); err != nil {
		t.Fatalf("B refresh after Clear: %v", err)
	}
	if ahB.IsDegraded("key-clear") {
		t.Error("B: after refresh post-Clear, must see recovered")
	}
}

// Adjacent regression: two instances trip the same key concurrently —
// the marker that lands in Redis is well-formed (winning the last-write
// race is fine; the data shape stays valid). De-dup within each
// instance is verified by A5; this test adds the cross-instance angle.
func TestAuthHealth_MultiInstance_ConcurrentTrip_WellFormedMarker(t *testing.T) {
	shared := newFakeRedis()
	ahA := NewAuthHealth(shared, "node-A", &fakeErrorEmitter{}, testCfg())
	ahB := NewAuthHealth(shared, "node-B", &fakeErrorEmitter{}, testCfg())
	ctx := context.Background()

	// Both trip threshold "simultaneously"
	for _, ah := range []*AuthHealth{ahA, ahB} {
		ah.RecordFailure(ctx, "key-race", "prov", "r1")
		ah.RecordFailure(ctx, "key-race", "prov", "r2")
		ah.RecordFailure(ctx, "key-race", "prov", "r3")
	}

	shared.mu.Lock()
	raw := shared.hash["key-race"]
	shared.mu.Unlock()
	if raw == "" {
		t.Fatal("expected at least one marker in shared Redis")
	}
	var marker AuthDegradedMarker
	if err := json.Unmarshal([]byte(raw), &marker); err != nil {
		t.Fatalf("marker not valid JSON after race: %v", err)
	}
	if marker.PoolKeyID != "key-race" {
		t.Errorf("marker.PoolKeyID corrupted: %q", marker.PoolKeyID)
	}
	if marker.MarkedByNode != "node-A" && marker.MarkedByNode != "node-B" {
		t.Errorf("unexpected MarkedByNode: %q", marker.MarkedByNode)
	}
}
