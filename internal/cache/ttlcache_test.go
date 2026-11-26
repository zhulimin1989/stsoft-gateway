package cache

import (
	"testing"
	"time"
)

// Iteration 1 — TTLCache stores typed entries with a per-cache TTL plus a
// size-bounded LRU eviction policy. Backed by
// hashicorp/golang-lru/v2/expirable so we get O(1) eviction + lazy expiry
// + an internal sweeper without writing our own.
//
// First behavior: an entry put within the TTL window can be retrieved.
// This is the trivial happy path; subsequent iterations add expiry,
// eviction, and behavior under contention.
func TestTTLCache_Get_AfterPut_ReturnsValue(t *testing.T) {
	c := NewTTLCache[string, int](16, 5*time.Minute)

	c.Put("k1", 42)

	got, ok := c.Get("k1")
	if !ok {
		t.Fatal("expected hit after Put, got miss")
	}
	if got != 42 {
		t.Errorf("expected 42, got %d", got)
	}
}

// Iteration 2 — TTL expiry. Entries put more than `ttl` ago must be
// reported as miss on subsequent Get, so the owning subsystem's fallback
// path re-fetches from Redis. Without this, the in-memory view drifts
// arbitrarily far from Redis between Pub/Sub events.
//
// Uses a short real-time TTL (100 ms) + sleep so we exercise the actual
// expirable.LRU clock rather than mocking — the library's own scheduler
// is part of the contract under test.
func TestTTLCache_Get_AfterExpiry_ReturnsMiss(t *testing.T) {
	c := NewTTLCache[string, int](16, 100*time.Millisecond)

	c.Put("k1", 42)

	if _, ok := c.Get("k1"); !ok {
		t.Fatal("sanity: expected hit before TTL elapsed")
	}

	time.Sleep(200 * time.Millisecond)

	if v, ok := c.Get("k1"); ok {
		t.Fatalf("expected miss after TTL elapsed, got hit value=%v", v)
	}
}

// Iteration 4 — Snapshot returns a fresh map of every currently-resident
// unexpired entry. Used by enumeration callers (ModelCatalog.AllModels,
// MarshalJSON) that need to expose the in-memory view without forcing
// each consumer to know about the cache machinery.
//
// Contract is "best-effort consistent": the returned map reflects state
// at some point during Snapshot's execution; concurrent Put calls may or
// may not show up. Callers that need a frozen view across multiple
// operations must coordinate externally.
func TestTTLCache_Snapshot_ReturnsCurrentEntries(t *testing.T) {
	c := NewTTLCache[string, int](16, 5*time.Minute)
	c.Put("a", 1)
	c.Put("b", 2)
	c.Put("c", 3)

	snap := c.Snapshot()

	if len(snap) != 3 {
		t.Fatalf("expected 3 entries, got %d (%+v)", len(snap), snap)
	}
	if snap["a"] != 1 || snap["b"] != 2 || snap["c"] != 3 {
		t.Errorf("snapshot values mismatch: %+v", snap)
	}
}
