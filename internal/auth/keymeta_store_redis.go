package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

const (
	redisKeyKeymeta = "gw:keymeta" // Redis Hash key
)

// RedisKeyMetaStore implements KeyMetaStore with LRU cache → Redis Hash fallback.
//
// Hot-path Redis access reduction (task #29):
//   - Positive cache: lruEntry.meta non-nil with the configured TTL
//   - Negative cache: lruEntry.meta nil with negTTL (default 5 s). Repeated
//     lookups for non-existent / suspended key hashes don't keep slamming
//     `HGET gw:keymeta` while attackers scan random key prefixes
//   - Inflight singleflight: concurrent first-time lookups for the same hash
//     coalesce into a single Redis call, preventing thundering-herd on cold
//     start and on cache eviction
//
// Design ref: 网关功能.md 二-4 获取 Key 相关信息（LRU → Redis）
type RedisKeyMetaStore struct {
	redis infra.RedisClient
	// cacheBacking abstracts the LRU storage so the eviction algorithm
	// can swap behind a feature flag (audit [D][1]). Default mapBacking
	// preserves the historical O(n) evictOne semantics; lruV2Backing
	// gives O(1) eviction via hashicorp/golang-lru/v2 when env
	// GATEWAY_KEYMETA_LRU_V2=true. Singleflight / inflight bookkeeping
	// + TTL expiry stays in this file and runs against whichever
	// backing is wired.
	cacheBacking keyMetaCacheBacking
	inflight     map[string]*keyMetaLoad
	mu           sync.RWMutex // RLock for the LRU hit path; Lock for startLoad/finishLoad/Invalidate
	maxSize      int
	ttl          time.Duration
	negTTL       time.Duration // negative-cache TTL; how long we remember "this hash does not exist"
	clock        gwclock.Clock
}

type lruEntry struct {
	meta      *model.KeyMeta // nil = negative-cache entry (hash known not to exist)
	expiresAt time.Time
}

// keyMetaLoad coordinates singleflight: the first goroutine to miss the LRU
// becomes the leader, performs the Redis call, then signals followers via
// close(done). Followers read meta/err out of the struct and return.
type keyMetaLoad struct {
	done chan struct{}
	meta *model.KeyMeta
	err  error
}

// defaultKeyMetaNegativeTTL is the negative-cache TTL applied when Redis returns
// ErrRedisNil for a hash. 5s is short enough that a newly-created key reaches
// the gateway within ~5 s of portal-side publish, but long enough to absorb
// brute-force key-scan attempts that re-probe the same non-existent hashes
// thousands of times per second.
const defaultKeyMetaNegativeTTL = 5 * time.Second

// NewRedisKeyMetaStore creates a KeyMeta store with LRU cache + Redis Hash.
func NewRedisKeyMetaStore(redis infra.RedisClient, maxSize int, ttlMs int) *RedisKeyMetaStore {
	return NewRedisKeyMetaStoreWithClock(redis, maxSize, ttlMs, gwclock.System{})
}

// NewRedisKeyMetaStoreWithClock creates a KeyMeta store with an injected
// clock. Nil falls back to the real wall clock.
func NewRedisKeyMetaStoreWithClock(redis infra.RedisClient, maxSize int, ttlMs int, clock gwclock.Clock) *RedisKeyMetaStore {
	if clock == nil {
		clock = gwclock.System{}
	}
	return &RedisKeyMetaStore{
		redis:        redis,
		cacheBacking: newKeyMetaBacking(maxSize),
		inflight:     make(map[string]*keyMetaLoad),
		maxSize:      maxSize,
		ttl:          time.Duration(ttlMs) * time.Millisecond,
		negTTL:       defaultKeyMetaNegativeTTL,
		clock:        clock,
	}
}

// newKeyMetaBacking picks the backing implementation per the
// GATEWAY_KEYMETA_LRU_V2 env flag. Default off keeps the historical
// mapBacking on the production path during the [D][1] rollout window;
// canary pods set the env to validate lruV2Backing against real traffic
// shape before the flag flips to default-on.
func newKeyMetaBacking(maxSize int) keyMetaCacheBacking {
	if useKeyMetaLRUV2() {
		slog.Info("keymeta LRU backing: hashicorp/golang-lru/v2 (audit [D][1])", "max_size", maxSize)
		return newLRUV2Backing(maxSize)
	}
	return newMapBacking(maxSize)
}

func useKeyMetaLRUV2() bool {
	v := os.Getenv("GATEWAY_KEYMETA_LRU_V2")
	return strings.EqualFold(v, "true") || v == "1" || strings.EqualFold(v, "yes")
}

// GetByHash looks up KeyMeta by key hash. LRU first (positive or negative
// cache hit), then Redis Hash via singleflight.
func (s *RedisKeyMetaStore) GetByHash(hash string) (*model.KeyMeta, error) {
	if hash == "" {
		return nil, nil
	}

	// 1. LRU cache hit (positive or negative)
	if meta, hit := s.getFromLRU(hash); hit {
		return meta, nil
	}

	if s.redis == nil {
		return nil, fmt.Errorf("keymeta store unavailable: redis client is nil")
	}

	// 2. Singleflight: first miss becomes leader, others wait on done channel
	call, leader := s.startLoad(hash)
	if !leader {
		<-call.done
		return call.meta, call.err
	}

	meta, err := s.loadFromRedis(hash)
	s.finishLoad(hash, call, meta, err)
	return meta, err
}

// loadFromRedis performs the actual HGET. Separated so startLoad / finishLoad
// can wrap it in singleflight without holding s.mu during the network call.
func (s *RedisKeyMetaStore) loadFromRedis(hash string) (*model.KeyMeta, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	data, err := s.redis.HGet(ctx, redisKeyKeymeta, hash)
	if err != nil {
		if errors.Is(err, infra.ErrRedisNil) {
			// Negative result is cached by finishLoad (meta=nil, err=nil).
			return nil, nil
		}
		return nil, fmt.Errorf("keymeta redis lookup failed: %w", err)
	}

	var meta model.KeyMeta
	if err := json.Unmarshal([]byte(data), &meta); err != nil {
		slog.Warn("keymeta json parse error", "error", err)
		return nil, fmt.Errorf("keymeta json parse error: %w", err)
	}
	if err := validateKeyMetaContract(&meta); err != nil {
		slog.Warn("keymeta contract validation failed", "error", err)
		// Forward the wrapped model.ErrInvalidKeyPolicy unchanged so
		// upstream callers (KeyValidator) can errors.Is it and return
		// the 422 envelope to the client. Wrapping with a second
		// fmt.Errorf would still satisfy errors.Is, but adds noise to
		// downstream slog without informational value.
		return nil, err
	}
	return &meta, nil
}

// Invalidate removes a key from LRU cache (called on key revoke/suspend via Pub/Sub).
func (s *RedisKeyMetaStore) Invalidate(hash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cacheBacking.Delete(hash)
}

// InvalidateAll clears the entire LRU cache.
func (s *RedisKeyMetaStore) InvalidateAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cacheBacking.PurgeAll()
}

// FlushLRU clears the entire LRU cache. Alias for InvalidateAll, used by periodicRefresh
// to ensure revoked keys are not served stale from cache if a Pub/Sub message was missed.
func (s *RedisKeyMetaStore) FlushLRU() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cacheBacking.PurgeAll()
}

// --- Auditable -----------------------------------------------------------

// Name identifies the keymeta store in audit logs and metrics.
// Implements cache.Auditable structurally (the auditor type-asserts).
func (s *RedisKeyMetaStore) Name() string { return "key_meta" }

// Audit reconciles the local LRU against the gw:keymeta hash in Redis.
// Hashes present locally but absent from Redis are dropped — converging
// when a Pub/Sub revoke / delete event was missed.
//
// Uses HSCAN (cursor-based) rather than HGETALL because gw:keymeta is
// the largest cluster-wide hash (one field per issued API key,
// potentially 100k+). HSCAN operates inside a single Redis hash key so
// it's safe under Redis Cluster.
//
// Degrades to a no-op (returns nil) when the underlying client does not
// implement infra.HScanner — typically test stubs. Production
// *GoRedisClient implements HScanner.
func (s *RedisKeyMetaStore) Audit(ctx context.Context) error {
	if s == nil || s.redis == nil {
		return nil
	}
	scanner, ok := s.redis.(infra.HScanner)
	if !ok {
		slog.Debug("keymeta audit: underlying redis client does not support HSCAN; audit skipped")
		return nil
	}

	redisHashes := make(map[string]struct{}, 1024)
	var cursor uint64
	for {
		fields, next, err := scanner.HScan(ctx, redisKeyKeymeta, cursor, 500)
		if err != nil {
			return fmt.Errorf("HSCAN %s: %w", redisKeyKeymeta, err)
		}
		for _, f := range fields {
			redisHashes[f] = struct{}{}
		}
		cursor = next
		if cursor == 0 {
			break
		}
	}

	s.mu.RLock()
	localHashes := s.cacheBacking.Keys()
	s.mu.RUnlock()

	var dropped int
	for _, h := range localHashes {
		if _, exists := redisHashes[h]; !exists {
			s.Invalidate(h)
			dropped++
		}
	}
	if dropped > 0 {
		slog.Info("keymeta audit: dropped stale LRU entries Redis no longer has",
			"dropped", dropped,
			"redis_total", len(redisHashes),
			"local_total_before", len(localHashes),
			"hint", "Pub/Sub revoke event likely missed; cache converged via periodic audit")
	}
	return nil
}

// getFromLRU returns (meta, hit). hit=true means we have a definitive answer
// from cache (meta may be nil for a negative-cache hit). hit=false means miss
// or expired entry — caller must load from Redis.
//
// Read-only path: uses RLock so concurrent hot-path lookups don't serialize.
// Expired entries are reported as misses here; cleanup happens lazily in
// startLoad / finishLoad under Lock.
func (s *RedisKeyMetaStore) getFromLRU(hash string) (*model.KeyMeta, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	entry, ok := s.cacheBacking.Get(hash)
	if !ok {
		return nil, false
	}
	if s.clock.Now().After(entry.expiresAt) {
		return nil, false
	}
	return entry.meta, true // entry.meta may be nil for negative hit
}

// startLoad implements singleflight: if a load is already in-flight for hash,
// return its handle with leader=false. Otherwise register a new load and
// return it with leader=true. The leader is responsible for calling
// finishLoad.
//
// Cache hit shortcut: if startLoad finds a fresh entry (e.g. another goroutine
// finished a load between our getFromLRU and reaching here) it short-circuits
// by returning a pre-closed call. Avoids the redundant Redis hit.
func (s *RedisKeyMetaStore) startLoad(hash string) (*keyMetaLoad, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if entry, ok := s.cacheBacking.Get(hash); ok {
		if !s.clock.Now().After(entry.expiresAt) {
			call := &keyMetaLoad{done: make(chan struct{}), meta: entry.meta}
			close(call.done)
			return call, false
		}
		s.cacheBacking.Delete(hash)
	}
	if call, ok := s.inflight[hash]; ok {
		return call, false
	}
	call := &keyMetaLoad{done: make(chan struct{})}
	s.inflight[hash] = call
	return call, true
}

// finishLoad caches the result (positive or negative) and wakes followers.
// Negative results use negTTL; positive results use ttl.
func (s *RedisKeyMetaStore) finishLoad(hash string, call *keyMetaLoad, meta *model.KeyMeta, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Cache iff the Redis call was clean (err == nil); transport errors
	// must NOT poison the cache — next request retries.
	if err == nil {
		ttl := s.ttl
		if meta == nil {
			ttl = s.negTTL
		}
		// Backings handle their own size cap inside Put — callers MUST NOT
		// pre-check Len() / call EvictOne() before Put (see backing contract
		// in keymeta_cache_backing.go).
		s.cacheBacking.Put(hash, &lruEntry{
			meta:      meta,
			expiresAt: s.clock.Now().Add(ttl),
		})
	}
	call.meta = meta
	call.err = err
	delete(s.inflight, hash)
	close(call.done)
}

// putToLRU is retained as a test seam — production hot path goes via
// startLoad/finishLoad. Tests that pre-seed cache content keep using this
// to avoid duplicating the inflight bookkeeping in test setup.
func (s *RedisKeyMetaStore) putToLRU(hash string, meta *model.KeyMeta) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cacheBacking.Put(hash, &lruEntry{
		meta:      meta,
		expiresAt: s.clock.Now().Add(s.ttl),
	})
}

func (s *RedisKeyMetaStore) evictOne() {
	// Retained for backward compatibility with tests that called evictOne
	// directly. Production hot path no longer invokes this — the backing
	// handles eviction inside Put. Tests that want to force an eviction
	// should rely on filling the cache to maxSize via putToLRU.
	if mb, ok := s.cacheBacking.(*mapBacking); ok {
		mb.evictOne()
		return
	}
	// lruV2Backing has no exposed evictOne — it evicts automatically on
	// over-capacity Put. Tests should not call this method against the
	// v2 backing.
}

func (s *RedisKeyMetaStore) cacheLenForTest() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cacheBacking.Len()
}

// Keys returns a snapshot of every hash currently held in the LRU cache
// (including negative-cache entries). Exposed for admindebug's
// memory↔Redis diff view so operators can see which key hashes have
// been read into the local cache vs which still only live in Redis.
//
// Returns a slice owned by the caller — mutating it does NOT affect the
// underlying backing. Acquires the read mutex; the underlying lruV2
// backing is already thread-safe, but RedisKeyMetaStore's own mutex
// guards the singleflight / inflight bookkeeping that the backing
// doesn't know about, so we follow the same Lock-around-backing pattern
// every other method here uses.
func (s *RedisKeyMetaStore) Keys() []string {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cacheBacking.Keys()
}

