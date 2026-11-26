package auth

import (
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
)

// keyMetaCacheBacking abstracts the underlying LRU storage so the
// singleflight + inflight bookkeeping in RedisKeyMetaStore stays one
// implementation while the eviction algorithm can swap behind a feature
// flag. 2026-05-24 audit [D][1].
//
// Concurrency contract: the backing IS NOT REQUIRED to be safe for
// concurrent use — RedisKeyMetaStore holds its own sync.RWMutex around
// every backing call to keep singleflight semantics consistent with
// startLoad/finishLoad. Backings that ARE internally locked (e.g. the
// hashicorp LRU) still work; the extra mutex is a no-op for correctness,
// only costs a few ns per call.
//
// Expiry: backings do NOT prune by TTL themselves. Each lruEntry carries
// its own expiresAt and the caller (startLoad / getFromLRU) checks the
// timestamp. Mixing eviction algorithms with TTL pruning gets messy fast
// (the previous mapBacking did "evict first expired or arbitrary" — see
// the original evictOne); keeping TTL outside the backing means each
// backing only does its one job (size-bounded eviction).
type keyMetaCacheBacking interface {
	// Get returns (entry, hit). hit=false ⇒ caller treats it as cache miss
	// and proceeds to startLoad. Expiry is checked by the caller, not here.
	Get(hash string) (*lruEntry, bool)

	// Put inserts or replaces the entry. The backing is responsible for
	// eviction when its own size cap is exceeded — callers MUST NOT
	// pre-check Len() / call EvictOne() before Put. The mapBacking
	// preserves the historical "evict before insert" semantics internally
	// to stay byte-compatible with pre-refactor tests; lruV2Backing relies
	// on the hashicorp library's automatic eviction.
	Put(hash string, entry *lruEntry)

	// Delete removes by hash. No-op if absent.
	Delete(hash string)

	// PurgeAll wipes the entire backing. Used by InvalidateAll / FlushLRU.
	PurgeAll()

	// Len returns current entry count. Used by stats / debug / tests
	// only; the production hot path does NOT consult Len.
	Len() int

	// Keys returns a snapshot of every key currently stored in the
	// backing (including negative-cache entries, since the caller
	// already needs `Get` to distinguish hit-with-meta-nil from miss).
	// Used by the audit reconciliation path: compare against the set
	// of hashes Redis still has, drop locally-cached hashes Redis no
	// longer recognises so a missed Pub/Sub Invalidate event eventually
	// self-heals. Snapshot is best-effort consistent — concurrent Put /
	// Delete during iteration may or may not appear.
	Keys() []string
}

// --- mapBacking: the historical implementation, kept as the default ---
// During the [D][1] rollout this is the path taken when the feature flag
// is unset. Eviction is O(n) over the map but the prior code shipped
// this way for years without observed production complaints — we keep
// it as the conservative default and the differential test target.

type mapBacking struct {
	cache   map[string]*lruEntry
	maxSize int
}

func newMapBacking(maxSize int) *mapBacking {
	return &mapBacking{
		cache:   make(map[string]*lruEntry),
		maxSize: maxSize,
	}
}

func (m *mapBacking) Get(hash string) (*lruEntry, bool) {
	e, ok := m.cache[hash]
	return e, ok
}

func (m *mapBacking) Put(hash string, entry *lruEntry) {
	if len(m.cache) >= m.maxSize {
		m.evictOne()
	}
	m.cache[hash] = entry
}

func (m *mapBacking) Delete(hash string) {
	delete(m.cache, hash)
}

func (m *mapBacking) PurgeAll() {
	m.cache = make(map[string]*lruEntry)
}

func (m *mapBacking) Len() int {
	return len(m.cache)
}

func (m *mapBacking) Keys() []string {
	out := make([]string, 0, len(m.cache))
	for k := range m.cache {
		out = append(out, k)
	}
	return out
}

// evictOne preserves the pre-refactor eviction semantics: walk the map
// once; remove the FIRST entry whose expiresAt is in the past; if none
// has expired, remove an arbitrary entry. This is O(n) on the map size
// and is what audit [D][1] flagged. Kept here verbatim so the map
// backing stays bug-compatible with the version that shipped to
// production for over a year — gives the lruV2Backing a fair, identical
// "outer behaviour" target to differ from in measurable ways only.
func (m *mapBacking) evictOne() {
	now := nowNS()
	var fallbackKey string
	for k, v := range m.cache {
		if v.expiresAt.UnixNano() <= now {
			delete(m.cache, k)
			return
		}
		fallbackKey = k
	}
	if fallbackKey != "" {
		delete(m.cache, fallbackKey)
	}
}

// --- lruV2Backing: hashicorp/golang-lru/v2 adapter ---
// O(1) eviction (doubly-linked-list + map under the hood). Selected when
// GATEWAY_KEYMETA_LRU_V2=true. The hashicorp library is internally
// thread-safe, but RedisKeyMetaStore still holds its own mutex around
// every call to preserve the singleflight invariants — that double-lock
// costs a few ns and isn't worth removing.

type lruV2Backing struct {
	cache *lru.Cache[string, *lruEntry]
}

func newLRUV2Backing(maxSize int) *lruV2Backing {
	c, err := lru.New[string, *lruEntry](maxSize)
	if err != nil {
		// lru.New only errors on maxSize <= 0. RedisKeyMetaStore's caller
		// chain (cmd/gateway/wire_auth.go) hard-codes maxSize=10000 so
		// this branch is unreachable in production. Panic on this path
		// so a future "set maxSize=0" misconfiguration is loud, not
		// silently fall back to a broken backing.
		panic("lru.New: invalid maxSize: " + err.Error())
	}
	return &lruV2Backing{cache: c}
}

func (l *lruV2Backing) Get(hash string) (*lruEntry, bool) {
	return l.cache.Get(hash)
}

func (l *lruV2Backing) Put(hash string, entry *lruEntry) {
	// hashicorp Add returns true when an existing entry was evicted to
	// make room. We don't need the signal — the library's bookkeeping
	// keeps Len() under maxSize automatically.
	l.cache.Add(hash, entry)
}

func (l *lruV2Backing) Delete(hash string) {
	l.cache.Remove(hash)
}

func (l *lruV2Backing) PurgeAll() {
	l.cache.Purge()
}

func (l *lruV2Backing) Len() int {
	return l.cache.Len()
}

func (l *lruV2Backing) Keys() []string {
	return l.cache.Keys()
}

// nowNS returns current wall-clock Unix nanoseconds. Defined as a var so
// tests can override deterministically without dragging the project's
// clock package into the backing layer.
var nowNS = func() int64 { return time.Now().UnixNano() }
