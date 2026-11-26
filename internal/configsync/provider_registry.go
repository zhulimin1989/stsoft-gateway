package configsync

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/tokenplatform/gateway/internal/cache"
)

// providerRegistryCacheCap is the LRU upper bound for the provider cache.
// Sized 10x above realistic provider counts (currently ~10 in production)
// so well-formed deployments never hit eviction.
const providerRegistryCacheCap = 200

// providerRegistryCacheTTL is the default per-entry TTL. 0 means "never
// expire": provider info is slow-changing hot-read config that the planner
// reads on every request, so we keep it resident and invalidate via the
// Pub/Sub `provider_delete` event and the periodic cache.GlobalAuditor
// (≈60 s + jitter) — NOT via time expiry. This mirrors model_catalog.go's
// modelCatalogCacheTTL = 0 and removes the p99 spike where a 1h-expired
// entry forced a hot-path Redis HGet miss-fallback. Operators can override
// via GATEWAY_PROVIDER_CACHE_TTL (see cmd/gateway wiring) to restore a
// positive TTL without a code change.
// Design ref: docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md §13 Phase 1.
const providerRegistryCacheTTL = 0

// ProviderRegistry is the in-memory view of provider info, backed by a
// bounded TTL cache. Mirrors model.ModelCatalog's design: Resolve consults
// the cache; on miss, an injected callback re-fetches from Redis; an
// auditor drops entries Redis no longer has.
//
// The "real miss only after Redis also confirms absent" rule applies:
// in-memory absence alone never declares a provider missing.
type ProviderRegistry struct {
	mu sync.RWMutex
	// providers is the cache replacement for the former plain
	// map[string]ProviderInfo. Direct access through Resolve /
	// InjectSingleProvider / Audit / Snapshot.
	providers *cache.TTLCache[string, ProviderInfo]

	missFallback func(providerID string) (ProviderInfo, bool)
	auditFetcher func(ctx context.Context) (map[string]struct{}, error)
}

// NewProviderRegistry constructs an empty registry with the default cache
// sizing (cap=200) and the default TTL (0 = never expire; entries are
// invalidated by Pub/Sub delete events and the periodic auditor).
func NewProviderRegistry() *ProviderRegistry {
	return NewProviderRegistryWithTTL(providerRegistryCacheTTL)
}

// NewProviderRegistryWithTTL is NewProviderRegistry with an explicit TTL.
// Used by the gateway wiring to honor the GATEWAY_PROVIDER_CACHE_TTL
// override. A ttl <= 0 means "never expire" (the recommended default);
// invalidation then relies entirely on Pub/Sub delete events and the
// periodic cache.GlobalAuditor.
func NewProviderRegistryWithTTL(ttl time.Duration) *ProviderRegistry {
	if ttl < 0 {
		ttl = 0
	}
	return &ProviderRegistry{
		providers: cache.NewTTLCache[string, ProviderInfo](providerRegistryCacheCap, ttl),
	}
}

// Resolve looks up provider info by ID. Returns (info, true) on hit;
// (zero, false) when neither the in-memory cache nor the registered
// miss-fallback can produce a value.
//
// When the in-memory cache has no entry and a miss-fallback is registered,
// Resolve invokes the fallback OUTSIDE the lock so the callback can
// safely InjectSingleProvider back. Implements the "real miss only after
// Redis also confirms absent" rule.
func (r *ProviderRegistry) Resolve(providerID string) (ProviderInfo, bool) {
	if info, ok := r.providers.Get(providerID); ok {
		return info, true
	}

	r.mu.RLock()
	fallback := r.missFallback
	r.mu.RUnlock()

	if fallback != nil {
		return fallback(providerID)
	}
	return ProviderInfo{}, false
}

// SetMissFallback installs the callback consulted by Resolve when the
// cache has no entry. nil clears (legacy in-memory-only behavior).
func (r *ProviderRegistry) SetMissFallback(fn func(providerID string) (ProviderInfo, bool)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.missFallback = fn
}

// InjectSingleProvider inserts or replaces one provider in the cache.
// Intended as the write-back hook from a miss-fallback callback: once
// Redis confirms the provider, store it so subsequent Resolve hits memory.
func (r *ProviderRegistry) InjectSingleProvider(providerID string, info ProviderInfo) {
	r.providers.Put(providerID, info)
}

// All returns a snapshot of every currently-resident, unexpired provider.
// Used by enumeration callers (admindebug, /v1/models cross-reference).
// Like ModelCatalog.AllModels, entries that have aged out are NOT present.
func (r *ProviderRegistry) All() map[string]ProviderInfo {
	return r.providers.Snapshot()
}

// Count returns the number of in-memory provider entries (unexpired).
func (r *ProviderRegistry) Count() int {
	return r.providers.Len()
}

// SwapAll replaces the registry's view in one shot: purge then write each
// entry. Same atomicity caveat as ModelCatalog.SwapModels — a small Get
// window between Purge and the final Put returns miss; the miss-fallback
// reads from the same Redis the swap was sourced from.
func (r *ProviderRegistry) SwapAll(providers map[string]ProviderInfo) {
	r.providers.Purge()
	for k, v := range providers {
		r.providers.Put(k, v)
	}
}

// --- Auditable ------------------------------------------------------------

// Name identifies this registry in audit logs and metrics.
// Implements cache.Auditable.
func (r *ProviderRegistry) Name() string { return "provider_registry" }

// Audit reconciles the cache against Redis. Any provider ID present
// in-memory but absent from the auditFetcher's set is dropped — converges
// on state when a Pub/Sub delete event was missed. Implementations
// register via SetAuditFetcher.
//
// Returns nil when no audit source is configured. Errors only when the
// fetcher fails; entries are NOT deleted on transport error so a Redis
// blip cannot poison the cache.
func (r *ProviderRegistry) Audit(ctx context.Context) error {
	r.mu.RLock()
	fetcher := r.auditFetcher
	r.mu.RUnlock()
	if fetcher == nil {
		return nil
	}

	redisIDs, err := fetcher(ctx)
	if err != nil {
		return err
	}

	snap := r.providers.Snapshot()
	var removed []string
	for providerID := range snap {
		if _, exists := redisIDs[providerID]; !exists {
			r.providers.Delete(providerID)
			removed = append(removed, providerID)
		}
	}
	if len(removed) > 0 {
		slog.Info("provider_registry audit: dropped stale entries Redis no longer has",
			"count", len(removed),
			"provider_ids", removed,
			"hint", "Pub/Sub delete event likely missed; cache converged via periodic audit")
	}
	return nil
}

// SetAuditFetcher installs the Redis-side enumeration callback used by
// Audit. Typically wired to HGETALL gw:providers via
// ConfigLoader.EnumerateProviderIDs.
func (r *ProviderRegistry) SetAuditFetcher(fn func(ctx context.Context) (map[string]struct{}, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.auditFetcher = fn
}
