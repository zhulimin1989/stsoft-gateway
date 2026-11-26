package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
)

// AliasResolver maps a Scope to its model_alias (logical model name). The
// flusher consults it to compute the Redis key partition; scopes whose alias
// is unknown are skipped this cycle and remain dirty for the next attempt.
//
// In production this is backed by a registry the recorder updates whenever a
// new (scope, alias) pair is observed.
type AliasResolver func(Scope) (alias string, ok bool)

// LatencyFlusher periodically snapshots dirty scopes from the local store
// and writes them to Redis. Per design doc §7.2.E it produces:
//
//   HSET gw:latency:<region>:<model_alias>  <pod_id>|<provider>|<base>|<upstream>  <json>
//   EXPIRE gw:latency:<region>:<model_alias>  600s
//
// On Redis failure the flusher returns the error WITHOUT resetting the dirty
// state, so the next tick can retry the same samples.
type LatencyFlusher struct {
	store   LatencyLocalStore
	redis   infra.RedisClient
	region  string
	podID   string
	aliasOf AliasResolver
	keyTTL  time.Duration
}

// NewLatencyFlusher constructs a flusher. keyTTL is the EXPIRE seconds value
// applied to every alias key after HSet — design recommends 600s.
func NewLatencyFlusher(store LatencyLocalStore, redis infra.RedisClient, region, podID string, aliasOf AliasResolver, keyTTL time.Duration) *LatencyFlusher {
	return &LatencyFlusher{
		store:   store,
		redis:   redis,
		region:  region,
		podID:   podID,
		aliasOf: aliasOf,
		keyTTL:  keyTTL,
	}
}

// Flush snapshots dirty scopes, writes them to Redis, and resets the dirty
// state on success. On any HSet error, it stops mid-flight and leaves the
// store untouched — next tick retries the still-dirty data.
func (f *LatencyFlusher) Flush(ctx context.Context) error {
	dirty := f.store.SnapshotDirty()
	if len(dirty) == 0 {
		return nil
	}

	type pendingWrite struct {
		key, field, value string
	}

	writes := make([]pendingWrite, 0, len(dirty))
	processed := make([]Scope, 0, len(dirty))
	keys := make(map[string]struct{}, len(dirty))

	for scope, sum := range dirty {
		alias, ok := f.aliasOf(scope)
		if !ok {
			// No alias registered yet; leave it dirty so the next tick can
			// pick it up after the recorder catches up.
			continue
		}
		sum.Region = f.region
		body, err := json.Marshal(sum)
		if err != nil {
			return fmt.Errorf("flusher: marshal scope %+v: %w", scope, err)
		}
		key := "gw:latency:" + f.region + ":" + alias
		field := f.podID + "|" + scope.ProviderID + "|" + scope.BaseURL + "|" + scope.UpstreamModel
		writes = append(writes, pendingWrite{key, field, string(body)})
		processed = append(processed, scope)
		keys[key] = struct{}{}
	}

	for _, w := range writes {
		if err := f.redis.HSet(ctx, w.key, w.field, w.value); err != nil {
			return fmt.Errorf("flusher: HSet %q field %q: %w", w.key, w.field, err)
		}
	}
	// EXPIRE is best-effort after the writes succeed. A failure here is
	// logged via the returned error but the writes themselves are intact.
	ttlSec := int(f.keyTTL.Seconds())
	if ttlSec <= 0 {
		ttlSec = 600
	}
	for key := range keys {
		if err := f.redis.Expire(ctx, key, ttlSec); err != nil {
			return fmt.Errorf("flusher: Expire %q: %w", key, err)
		}
	}

	f.store.ResetDirty(processed)
	return nil
}
