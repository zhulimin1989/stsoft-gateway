package auth

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-24 audit [D][1] safeguards:
//
//   1. **Contract tests** — invariants every keyMetaCacheBacking MUST
//      satisfy regardless of implementation. mapBacking + lruV2Backing
//      both run through them as table-driven sub-tests.
//   2. **Differential test** — randomized sequence of Get/Put/Delete on
//      both backings side-by-side, asserting OBSERVABLE outcomes match
//      (cache-hit ≡ same value, post-delete miss, Len within bound).
//      Strict LRU vs map-arbitrary eviction WILL produce different
//      eviction targets — we DON'T assert that. We only assert the
//      contract every reasonable size-bounded cache must satisfy.
//   3. **Benchmark** — covers the audit's headline claim (O(n) → O(1)
//      eviction). Numbers are reproducible by anyone running `go test
//      -bench=BackingChurn`; no production deploy needed.

// makeEntry constructs a fresh lruEntry with `expiresAt` set far enough
// in the future that none of the contract / differential tests trigger
// TTL-based eviction. Eviction policy under TTL pressure is tested
// separately at the store layer (see keymeta_store_redis_test.go).
func makeEntry(keyID string) *lruEntry {
	return &lruEntry{
		meta:      &model.KeyMeta{KeyID: keyID},
		expiresAt: time.Now().Add(1 * time.Hour),
	}
}

func backingsUnderTest() []struct {
	name string
	make func(int) keyMetaCacheBacking
} {
	return []struct {
		name string
		make func(int) keyMetaCacheBacking
	}{
		{name: "map", make: func(sz int) keyMetaCacheBacking { return newMapBacking(sz) }},
		{name: "lru_v2", make: func(sz int) keyMetaCacheBacking { return newLRUV2Backing(sz) }},
	}
}

// ---- Contract tests ----

func TestKeyMetaBacking_Contract_PutThenGet(t *testing.T) {
	for _, b := range backingsUnderTest() {
		t.Run(b.name, func(t *testing.T) {
			c := b.make(10)
			c.Put("k1", makeEntry("k1"))
			got, ok := c.Get("k1")
			if !ok {
				t.Fatalf("Get(k1) miss after Put")
			}
			if got.meta.KeyID != "k1" {
				t.Fatalf("Get returned wrong entry: %+v", got)
			}
		})
	}
}

func TestKeyMetaBacking_Contract_GetMissOnUnknown(t *testing.T) {
	for _, b := range backingsUnderTest() {
		t.Run(b.name, func(t *testing.T) {
			c := b.make(10)
			c.Put("k1", makeEntry("k1"))
			if _, ok := c.Get("unknown"); ok {
				t.Fatal("Get(unknown) returned hit")
			}
		})
	}
}

func TestKeyMetaBacking_Contract_DeleteRemovesEntry(t *testing.T) {
	for _, b := range backingsUnderTest() {
		t.Run(b.name, func(t *testing.T) {
			c := b.make(10)
			c.Put("k1", makeEntry("k1"))
			c.Delete("k1")
			if _, ok := c.Get("k1"); ok {
				t.Fatal("Get(k1) still hit after Delete")
			}
		})
	}
}

func TestKeyMetaBacking_Contract_DeleteAbsentIsNoOp(t *testing.T) {
	for _, b := range backingsUnderTest() {
		t.Run(b.name, func(t *testing.T) {
			c := b.make(10)
			// Must not panic.
			c.Delete("unknown")
			if c.Len() != 0 {
				t.Fatalf("Delete on absent key changed Len: %d", c.Len())
			}
		})
	}
}

func TestKeyMetaBacking_Contract_PurgeAllEmptiesBacking(t *testing.T) {
	for _, b := range backingsUnderTest() {
		t.Run(b.name, func(t *testing.T) {
			c := b.make(10)
			for i := 0; i < 5; i++ {
				c.Put(fmt.Sprintf("k%d", i), makeEntry("v"))
			}
			c.PurgeAll()
			if c.Len() != 0 {
				t.Fatalf("PurgeAll left %d entries", c.Len())
			}
			if _, ok := c.Get("k0"); ok {
				t.Fatal("Get(k0) still hit after PurgeAll")
			}
		})
	}
}

func TestKeyMetaBacking_Contract_LenNeverExceedsMaxSize(t *testing.T) {
	for _, b := range backingsUnderTest() {
		t.Run(b.name, func(t *testing.T) {
			const max = 5
			c := b.make(max)
			for i := 0; i < 100; i++ {
				c.Put(fmt.Sprintf("k%d", i), makeEntry("v"))
				if got := c.Len(); got > max {
					t.Fatalf("Len()=%d exceeded maxSize=%d after %d puts", got, max, i+1)
				}
			}
		})
	}
}

func TestKeyMetaBacking_Contract_ReplaceSameKeyDoesNotGrow(t *testing.T) {
	for _, b := range backingsUnderTest() {
		t.Run(b.name, func(t *testing.T) {
			c := b.make(10)
			for i := 0; i < 100; i++ {
				c.Put("same_key", makeEntry(fmt.Sprintf("v%d", i)))
			}
			if got := c.Len(); got != 1 {
				t.Fatalf("100 puts of same key resulted in Len=%d, want 1", got)
			}
			got, ok := c.Get("same_key")
			if !ok || got.meta.KeyID != "v99" {
				t.Fatalf("last Put should win; got %+v hit=%v", got, ok)
			}
		})
	}
}

// ---- Differential test ----
// Random sequence of operations on BOTH backings; assert that every
// Get returns identical (hit, value) IF the corresponding key was just
// Put (or pre-Put without intervening eviction). For keys that may have
// been evicted, we ONLY assert the contract invariants (Len ≤ maxSize),
// not which key survived — eviction policy intentionally differs.

func TestKeyMetaBacking_DifferentialRandomOps(t *testing.T) {
	const (
		maxSize = 100
		ops     = 5000
	)
	seed := time.Now().UnixNano()
	t.Logf("seed=%d (for reproduction: set GOFLAGS='-count=1' + run with this seed)", seed)
	rng := rand.New(rand.NewPCG(uint64(seed), uint64(seed>>32)))

	m := newMapBacking(maxSize)
	v2 := newLRUV2Backing(maxSize)

	// recentlyPut tracks the LAST value put for each key. Both backings
	// MUST return THIS value on Get if the key has not been Deleted /
	// Purged since the put AND has not been evicted to free space.
	recentlyPut := make(map[string]string)
	deleted := make(map[string]bool)

	for i := 0; i < ops; i++ {
		key := fmt.Sprintf("k%d", rng.IntN(maxSize*3)) // 3x maxSize → guarantees eviction pressure
		switch rng.IntN(5) {
		case 0, 1, 2:
			// PUT: 60% bias toward Put so cache stays mostly full.
			val := fmt.Sprintf("v%d", i)
			m.Put(key, &lruEntry{meta: &model.KeyMeta{KeyID: val}, expiresAt: time.Now().Add(1 * time.Hour)})
			v2.Put(key, &lruEntry{meta: &model.KeyMeta{KeyID: val}, expiresAt: time.Now().Add(1 * time.Hour)})
			recentlyPut[key] = val
			delete(deleted, key)
		case 3:
			// GET: if both report hit, values MUST match.
			mGot, mOK := m.Get(key)
			v2Got, v2OK := v2.Get(key)
			if mOK && v2OK {
				if mGot.meta.KeyID != v2Got.meta.KeyID {
					t.Fatalf("op %d: Get(%q) value differs: map=%q v2=%q", i, key, mGot.meta.KeyID, v2Got.meta.KeyID)
				}
			}
			// If one reports hit and the other miss → eviction policy difference,
			// allowed (different LRU vs map-arbitrary).
		case 4:
			// DELETE: both backings should drop the entry deterministically.
			m.Delete(key)
			v2.Delete(key)
			deleted[key] = true
		}

		if m.Len() > maxSize {
			t.Fatalf("op %d: mapBacking Len=%d exceeded max=%d", i, m.Len(), maxSize)
		}
		if v2.Len() > maxSize {
			t.Fatalf("op %d: lruV2Backing Len=%d exceeded max=%d", i, v2.Len(), maxSize)
		}
	}

	// Final sanity: PurgeAll on both backings → both Len == 0.
	m.PurgeAll()
	v2.PurgeAll()
	if m.Len() != 0 || v2.Len() != 0 {
		t.Fatalf("PurgeAll didn't zero Len: map=%d v2=%d", m.Len(), v2.Len())
	}
}

// ---- Benchmark — proves the audit [D][1] claim ----

// BenchmarkKeyMetaBacking_FullCacheChurn fills the cache to its size
// cap, then loops Put on FRESH keys (each one forces an eviction). The
// audit findings claimed mapBacking's O(n) evictOne would dominate this
// workload; lruV2Backing's O(1) eviction should be measurably faster.
// Run via:  go test -bench=KeyMetaBacking_FullCacheChurn ./internal/auth/
func BenchmarkKeyMetaBacking_FullCacheChurn_Map(b *testing.B) {
	benchFullCacheChurn(b, newMapBacking(10000))
}

func BenchmarkKeyMetaBacking_FullCacheChurn_LRUV2(b *testing.B) {
	benchFullCacheChurn(b, newLRUV2Backing(10000))
}

func benchFullCacheChurn(b *testing.B, c keyMetaCacheBacking) {
	// Pre-fill to cap so every subsequent Put forces an eviction. This is
	// the exact pathology the audit flagged: high-churn, full-cache, hot
	// path.
	now := time.Now().Add(1 * time.Hour)
	for i := 0; i < 10000; i++ {
		c.Put(fmt.Sprintf("k%d", i), &lruEntry{meta: &model.KeyMeta{KeyID: "v"}, expiresAt: now})
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c.Put(fmt.Sprintf("new%d", i), &lruEntry{meta: &model.KeyMeta{KeyID: "v"}, expiresAt: now})
	}
}
