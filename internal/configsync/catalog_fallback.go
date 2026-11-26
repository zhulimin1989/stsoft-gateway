package configsync

import (
	"context"
	"log/slog"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// fallbackTimeout bounds a single Redis fallback lookup. Resolve callers
// don't supply a context (see planner.go / routing.explain), so the
// callback owns its own. 2 s balances normal HGet round-trips against
// not stranding a user request behind a transient Redis hiccup.
const fallbackTimeout = 2 * time.Second

// detachedRedisCtx drops caller cancellation so a singleflight leader
// hanging up cannot fail every waiter, and applies an independent timeout.
func detachedRedisCtx(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(parent), timeout)
}

// MakeModelCatalogFallback wires LoadSingleModel into the shape that
// model.ModelCatalog.SetMissFallback expects, removing all knowledge of
// Redis from the model package. The returned callback:
//
//  1. invokes LoadSingleModel under a bounded context,
//  2. writes the resolved routes back into the catalog so subsequent
//     in-memory Resolve hits avoid the round trip,
//  3. returns the routes (or nil) to the caller.
//
// Edge cases:
//
//   - Confirmed absence: LoadSingleModel returns (nil, nil) → callback
//     returns nil, no write-back. Planner will surface model_not_found.
//   - Transport error: LoadSingleModel returns (nil, err) → callback logs
//     slog.Warn, returns nil, NO write-back. Caching the failure would
//     freeze a transient infra blip into a hard 404 until the next reload
//     event arrives — treating it as a soft miss lets the next request
//     retry the lookup automatically.
//
// The contract "no write-back on absence / error" is what makes this safe
// to run on the hot path: a misbehaving Redis can never poison the
// catalog with empty entries.
func MakeModelCatalogFallback(loader *ConfigLoader, catalog *model.ModelCatalog) func(modelID string) []model.ModelRoute {
	return func(modelID string) []model.ModelRoute {
		// Every entry here is a hot-path Redis miss-fallback round-trip.
		// In steady state with an authoritative in-memory catalog this
		// counter must trend to ~0 — it is the proof metric for the
		// snapshot/TTL optimizations.
		observe.RecordRedisOp(observe.RedisOpConfigFallback)
		ctx, cancel := context.WithTimeout(context.Background(), fallbackTimeout)
		defer cancel()

		routes, err := loader.LoadSingleModel(ctx, modelID)
		if err != nil {
			slog.Warn("model_catalog miss-fallback: Redis lookup failed",
				"model_id", modelID,
				"error", err.Error(),
				"hint", "treating as soft miss; planner will report model_not_found",
			)
			return nil
		}
		if len(routes) == 0 {
			return nil
		}
		catalog.InjectSingleModel(modelID, routes)
		return routes
	}
}

// MakeAllModelsFallback is the enumeration-path counterpart to
// MakeModelCatalogFallback. ModelCatalog.AllModels() invokes this when
// its TTLCache snapshot is empty — typically because every entry
// expired after `modelCatalogCacheTTL` (1h) without a Pub/Sub
// model_catalog_update event refreshing it. Without this, `/v1/models`
// silently returns [] one hour into a stable-config gateway run.
//
// The fallback runs the full LoadAll + BuildModelCatalog path to mirror
// what cold-start / periodic refresh does, then returns the resulting
// {modelID → routes} map. The model package's AllModels() repopulates
// its cache from this result so subsequent calls hit memory.
//
// Soft failure: Redis errors return nil so AllModels degrades to "empty
// list" (matching legacy /v1/models behavior pre-bug) instead of
// surfacing a transient infra blip as a hard error. The next AllModels
// call retries automatically.
//
// fallbackTimeout (2s) bounds a single Redis multi-HGETALL round-trip
// budget. /v1/models is not on the request hot path, so this is generous
// enough for a healthy Redis and bounded enough to fail fast on outage.
//
// #70 2026-05-27.
func MakeAllModelsFallback(loader *ConfigLoader, catalog *model.ModelCatalog) func() map[string][]model.ModelRoute {
	return func() map[string][]model.ModelRoute {
		observe.RecordRedisOp(observe.RedisOpConfigFallback)
		ctx, cancel := context.WithTimeout(context.Background(), fallbackTimeout)
		defer cancel()

		cfg, err := loader.LoadAll(ctx)
		if err != nil {
			slog.Warn("model_catalog all-models-fallback: Redis LoadAll failed",
				"error", err.Error(),
				"hint", "treating as soft miss; AllModels returns empty until next attempt",
			)
			return nil
		}
		fresh := loader.BuildModelCatalog(cfg)
		return fresh.AllModels()
	}
}
