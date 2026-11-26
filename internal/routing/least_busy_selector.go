package routing

import (
	"context"
	"errors"
	"strconv"
	"sync"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// batchGetCounters fetches multiple Redis counters concurrently.
// Returns a slice of int64 counts, same length as keys.
// Missing keys or per-key errors return 0 (treated as no in-flight requests).
//
// 2026-05-27 #44 follow-up: previously this used a single EVAL across all
// keys, which fails with CROSSSLOT on Redis Cluster because the
// concurrency counter keys (gw2:cc:key:%s:cc:count,
// gw2:cc:provider:%s:cc:count) intentionally do NOT include a hash tag —
// see internal/engine/concurrency_keys.go for the writer-alignment
// rationale. Migrating to hash-tagged keys would be a breaking writer
// change; instead we issue N concurrent Get calls so the cluster client
// routes each one to the correct shard. N is bounded by the number of
// keys / routes presented to the selector (typically ≤10), so the extra
// round-trips are acceptable.
func batchGetCounters(ctx context.Context, rdb infra.RedisClient, keys []string) []int64 {
	counts := make([]int64, len(keys))
	if len(keys) == 0 {
		return counts
	}

	var wg sync.WaitGroup
	wg.Add(len(keys))
	for i, k := range keys {
		go func(idx int, key string) {
			defer wg.Done()
			val, err := rdb.Get(ctx, key)
			if err != nil {
				// Missing key (ErrRedisNil) or transient error — treat as 0.
				// errors.Is keeps the comparison robust if the impl ever
				// wraps the sentinel.
				_ = errors.Is(err, infra.ErrRedisNil)
				return
			}
			if val == "" {
				return
			}
			n, perr := strconv.ParseInt(val, 10, 64)
			if perr != nil {
				return
			}
			counts[idx] = n
		}(i, k)
	}
	wg.Wait()
	return counts
}

// LeastBusyKeySelector picks the key with the fewest current in-flight requests.
// Reads gw2:cc:key:{id}:cc:count from Redis via concurrent Get calls
// (one per candidate). Cluster-safe because keys may live on different
// slots. Falls back to first key on Redis errors.
type LeastBusyKeySelector struct {
	redis infra.RedisClient
}

func NewLeastBusyKeySelector(redis infra.RedisClient) *LeastBusyKeySelector {
	return &LeastBusyKeySelector{redis: redis}
}

func (s *LeastBusyKeySelector) Name() string { return "least_busy" }

func (s *LeastBusyKeySelector) Aliases() []string { return nil }

func (s *LeastBusyKeySelector) Select(ctx context.Context, keys []model.PoolKey) *model.PoolKey {
	if len(keys) == 0 {
		return nil
	}
	if len(keys) == 1 || s.redis == nil {
		return &keys[0]
	}

	redisKeys := make([]string, len(keys))
	for i, k := range keys {
		redisKeys[i] = engine.KeyConcurrencyCountKey(k.ID)
	}

	counts := batchGetCounters(ctx, s.redis, redisKeys)
	best := 0
	for i := 1; i < len(counts); i++ {
		if counts[i] < counts[best] {
			best = i
		}
	}
	return &keys[best]
}

// LeastBusyModelSelector picks the route whose provider has the fewest active requests.
// Reads gw2:cc:provider:%s:cc:count from Redis via concurrent Get calls.
// Cluster-safe because provider counter keys may live on different slots.
// Falls back to first route on Redis errors.
type LeastBusyModelSelector struct {
	redis infra.RedisClient
}

func NewLeastBusyModelSelector(redis infra.RedisClient) *LeastBusyModelSelector {
	return &LeastBusyModelSelector{redis: redis}
}

func (s *LeastBusyModelSelector) Name() string { return "least_busy" }

func (s *LeastBusyModelSelector) Aliases() []string { return nil }

func (s *LeastBusyModelSelector) Select(ctx context.Context, routes []model.ModelRoute) *model.ModelRoute {
	if len(routes) == 0 {
		return nil
	}
	if len(routes) == 1 || s.redis == nil {
		return &routes[0]
	}

	redisKeys := make([]string, len(routes))
	for i, r := range routes {
		redisKeys[i] = engine.ProviderConcurrencyCountKey(r.ProviderID)
	}

	counts := batchGetCounters(ctx, s.redis, redisKeys)
	best := 0
	for i := 1; i < len(counts); i++ {
		if counts[i] < counts[best] {
			best = i
		}
	}
	return &routes[best]
}
