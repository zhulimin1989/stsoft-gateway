package configsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tokenplatform/gateway/internal/observe"
)

// isRedisNilErr lives in load_single_model.go (catalog-redis-fallback);
// shared by both fallbacks within the configsync package.

// providerFallbackTimeout bounds a single Redis fallback lookup for a
// provider. Same rationale as fallbackTimeout (model) — Resolve callers
// don't pass a context, so the callback owns its own.
const providerFallbackTimeout = 2 * time.Second

// LoadSingleProvider HGETs gw:providers/<providerID> and returns the
// parsed ProviderInfo. Designed to feed ProviderRegistry.SetMissFallback.
//
// Returns:
//   - (info, true, nil)  — found in Redis.
//   - (zero, false, nil) — Redis confirms the provider doesn't exist.
//   - (zero, false, err) — transport error; caller must NOT treat as miss.
func (l *ConfigLoader) LoadSingleProvider(ctx context.Context, providerID string) (ProviderInfo, bool, error) {
	raw, err := l.redis.HGet(ctx, KeyProviders, providerID)
	if err != nil {
		if isRedisNilErr(err) {
			return ProviderInfo{}, false, nil
		}
		return ProviderInfo{}, false, fmt.Errorf("HGet %s/%s: %w", KeyProviders, providerID, err)
	}
	var info ProviderInfo
	if err := json.Unmarshal([]byte(raw), &info); err != nil {
		return ProviderInfo{}, false, fmt.Errorf("unmarshal provider %q: %w", providerID, err)
	}
	if err := GuardProviderInfoSchemaVersion(info.SchemaVersion, ProviderInfoSchemaVersion); err != nil {
		return ProviderInfo{}, false, fmt.Errorf("provider %q schema_version: %w", providerID, err)
	}
	info, _, err = ValidateProviderProtocolBindingsRegistryForLoad(info)
	if err != nil {
		var allPruned *allProtocolBindingsPrunedError
		if errors.As(err, &allPruned) {
			slog.Warn("provider unavailable: all protocol bindings pruned",
				"provider_id", providerID,
				"error", err.Error())
			return ProviderInfo{}, false, nil
		}
		return ProviderInfo{}, false, fmt.Errorf("validate provider %q protocol_bindings: %w", providerID, err)
	}
	return info, true, nil
}

// EnumerateProviderIDs returns the set of provider IDs currently in
// gw:providers. Used by ProviderRegistry.Audit to detect cache entries
// Redis no longer has.
func (l *ConfigLoader) EnumerateProviderIDs(ctx context.Context) (map[string]struct{}, error) {
	raw, err := l.redis.HGetAll(ctx, KeyProviders)
	if err != nil {
		return nil, fmt.Errorf("HGETALL %s: %w", KeyProviders, err)
	}
	out := make(map[string]struct{}, len(raw))
	for k := range raw {
		out[k] = struct{}{}
	}
	return out, nil
}

// MakeProviderRegistryFallback wires LoadSingleProvider into the shape
// expected by ProviderRegistry.SetMissFallback. The returned callback:
//  1. invokes LoadSingleProvider under a bounded context,
//  2. writes the result back into the registry on success,
//  3. returns (info, ok) to the caller.
//
// Edge cases:
//   - Confirmed absence: returns (zero, false), no write-back.
//   - Transport error: logs slog.Warn, returns (zero, false), no write-back.
//     The miss is transient; caching it would freeze a Redis blip into a
//     hard 503/404 until the next reload event.
func MakeProviderRegistryFallback(loader *ConfigLoader, registry *ProviderRegistry) func(providerID string) (ProviderInfo, bool) {
	return func(providerID string) (ProviderInfo, bool) {
		// Hot-path provider miss-fallback Redis round-trip. With TTL=0
		// (Phase 1) a resident provider never expires, so in steady state
		// this counter must trend to ~0 — the proof metric for A1.1.
		observe.RecordRedisOp(observe.RedisOpConfigFallback)
		ctx, cancel := context.WithTimeout(context.Background(), providerFallbackTimeout)
		defer cancel()

		info, ok, err := loader.LoadSingleProvider(ctx, providerID)
		if err != nil {
			slog.Warn("provider_registry miss-fallback: Redis lookup failed",
				"provider_id", providerID,
				"error", err.Error(),
				"hint", "treating as soft miss; caller will see provider absent")
			return ProviderInfo{}, false
		}
		if !ok {
			return ProviderInfo{}, false
		}
		registry.InjectSingleProvider(providerID, info)
		return info, true
	}
}

// AllProviderIDsSnapshot is an InspectionSeam (deliberately exposed for
// admin/debug surfaces) that returns the set of provider IDs the auditor
// will see on its next sweep. Kept here so callers don't dig into
// EnumerateProviderIDs directly.
func (l *ConfigLoader) AllProviderIDsSnapshot(ctx context.Context) (map[string]struct{}, error) {
	return l.EnumerateProviderIDs(ctx)
}
