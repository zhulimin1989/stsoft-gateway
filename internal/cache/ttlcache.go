// Package cache provides a bounded, TTL-aware key/value cache plus a
// single-goroutine periodic auditor. It is the shared substrate for the
// gateway's in-memory views of Redis-resident data (model catalog, key
// pools, providers, …) so each subsystem gets size-bounded LRU eviction,
// per-cache TTL expiry, and centralised drift reconciliation without
// rebuilding those primitives on its own.
//
// The architectural rule this package serves is:
//
//	"In-memory absence alone never declares data missing — only after
//	 Redis also confirms absent does the gateway return not-found."
//
// Caches in this package are the in-memory half of that rule. Each owning
// subsystem wires a Redis-backed miss-fallback callback (see e.g.
// model.ModelCatalog.SetMissFallback) and registers itself with a
// GlobalAuditor that periodically reconciles its entries against Redis.
package cache

import (
	"time"

	"github.com/hashicorp/golang-lru/v2/expirable"
)

// TTLCache is a generic, typed wrapper around
// hashicorp/golang-lru/v2/expirable.LRU. Properties:
//
//   - Bounded capacity with O(1) LRU eviction.
//   - Per-cache TTL: every entry expires at Put-time + ttl. expirable.LRU
//     handles both lazy expiry on Get and an internal background sweep.
//   - Concurrent-safe by virtue of the underlying expirable.LRU.
//
// The "per-cache" (not "per-entry") TTL is a deliberate simplification:
// the use cases in this codebase do not need positive/negative-cache TTL
// splits the way RedisKeyMetaStore does — there, the negative-cache
// shortened TTL is a security mitigation against key-scanning. The
// catalog/keypool fallbacks instead return nil on a confirmed absence
// and let the in-memory miss path simply not write back, so a single TTL
// is sufficient.
type TTLCache[K comparable, V any] struct {
	inner *expirable.LRU[K, V]
}

// NewTTLCache constructs a cache with the given capacity and per-cache
// TTL. capacity must be > 0; expirable.NewLRU panics otherwise (a
// misconfiguration that should surface loudly at startup, not silently
// degrade).
func NewTTLCache[K comparable, V any](capacity int, ttl time.Duration) *TTLCache[K, V] {
	return &TTLCache[K, V]{
		inner: expirable.NewLRU[K, V](capacity, nil, ttl),
	}
}

// Get returns the value for k and whether it was present (and unexpired).
// A returned (_, false) covers both "never inserted" and "TTL elapsed";
// callers that need to distinguish should consult their fallback path.
func (c *TTLCache[K, V]) Get(k K) (V, bool) {
	return c.inner.Get(k)
}

// Put inserts or replaces an entry. The TTL clock for this key restarts
// from now; LRU recency is updated as well.
func (c *TTLCache[K, V]) Put(k K, v V) {
	c.inner.Add(k, v)
}

// Delete removes an entry. No-op if absent. Used to invalidate a single
// key in response to a Pub/Sub delete event or an Audit-detected drift.
func (c *TTLCache[K, V]) Delete(k K) {
	c.inner.Remove(k)
}

// Purge clears every entry. Used by Swap-style operations that replace
// the entire view in one shot; callers typically follow with a series
// of Put calls. Concurrent Get during this gap returns miss and triggers
// the owning subsystem's fallback path.
func (c *TTLCache[K, V]) Purge() {
	c.inner.Purge()
}

// Len returns the number of currently-resident, unexpired entries.
// Used by readiness checks and observability logs; not by the hot path.
func (c *TTLCache[K, V]) Len() int {
	return c.inner.Len()
}

// Snapshot returns a fresh map of every currently-resident, unexpired
// entry. Used by enumeration callers (AllModels, MarshalJSON) that need
// the in-memory view as a plain map without learning about the cache
// machinery. The returned map is "best-effort consistent": it reflects
// state at some point during Snapshot's execution; concurrent Put calls
// during the iteration may or may not appear. Callers that need a
// frozen view must coordinate externally.
func (c *TTLCache[K, V]) Snapshot() map[K]V {
	keys := c.inner.Keys()
	out := make(map[K]V, len(keys))
	for _, k := range keys {
		if v, ok := c.inner.Get(k); ok {
			out[k] = v
		}
	}
	return out
}
