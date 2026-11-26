package admindebug

import (
	"net/http"
	"sort"
)

// KeyMetaStoreSnapshot is the minimal interface admindebug needs to
// enumerate in-memory keymeta hashes for the diff view. Lives in the
// admindebug package (rather than importing the auth interface) so the
// admindebug → auth dependency edge stays absent — the rest of the
// admindebug module is wired without any auth import and keeping it
// that way prevents future cycle hazards.
//
// The concrete implementation provided by wire-up is *auth.RedisKeyMetaStore,
// which holds an internal mutex around its backing — the returned slice
// is a caller-owned snapshot. Tests use a small fake (see
// handlers_state_keymeta_diff_test.go).
type KeyMetaStoreSnapshot interface {
	Keys() []string
}

// handleStateKeyMetaDiff serves /admindebug/state/keymeta_diff. It cross-
// references the gateway's in-memory keymeta LRU cache (Deps.KeyMetaStore.Keys())
// against the authoritative Redis Hash (gw:keymeta) and partitions every
// hash into one of three buckets:
//
//   - memory_only: hash is in the local LRU but NOT in Redis. Should be
//     rare in steady state — usually means a missed Pub/Sub revoke event;
//     the periodic audit loop normally reconciles these within ~60s.
//   - redis_only: hash is in Redis but not in cache. Expected for any key
//     that hasn't been authenticated against this gateway pod recently
//     (cold cache, evicted, or freshly issued by publisher).
//   - both: hash is in cache AND in Redis. The happy path.
//
// Response shape:
//
//	{
//	  "memory_only":  [<hash>, ...],
//	  "redis_only":   [<hash>, ...],
//	  "both":         [<hash>, ...],
//	  "memory_count": N,
//	  "redis_count":  M,
//	  "both_count":   K,
//	}
//
// All slices are sorted lexicographically so the UI / curl operators see
// a stable ordering between calls (LRU iteration order isn't guaranteed
// otherwise — neither hashicorp/lru/v2 nor mapBacking).
//
// Graceful degradation: a nil Deps.KeyMetaStore is treated as "memory side
// reports zero keys", so every Redis-side hash falls into redis_only.
// That keeps the page useful in test harnesses + legacy wiring where the
// store isn't injected, instead of returning 500.
func (m *module) handleStateKeyMetaDiff(w http.ResponseWriter, r *http.Request) {
	// 1. Snapshot the in-memory cache. Empty when KeyMetaStore is nil.
	var memorySet map[string]struct{}
	if m.deps.KeyMetaStore != nil {
		keys := m.deps.KeyMetaStore.Keys()
		memorySet = make(map[string]struct{}, len(keys))
		for _, k := range keys {
			memorySet[k] = struct{}{}
		}
	} else {
		memorySet = map[string]struct{}{}
	}

	// 2. Pull the Redis-side set. We only need the FIELD NAMES, but
	// admindebug's RedisClient surface exposes HGetAll not HKeys —
	// stick with HGetAll for consistency with handleStateKeyMetaAll and
	// to avoid adding a new method to the infra.RedisClient interface
	// just for this debug-only endpoint.
	redisHashes, err := m.deps.Redis.HGetAll(r.Context(), "gw:keymeta")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "HGetAll gw:keymeta: "+err.Error())
		return
	}
	redisSet := make(map[string]struct{}, len(redisHashes))
	for hash := range redisHashes {
		redisSet[hash] = struct{}{}
	}

	// 3. Partition. Each hash falls into exactly one bucket.
	memoryOnly := make([]string, 0)
	redisOnly := make([]string, 0)
	both := make([]string, 0)
	for hash := range memorySet {
		if _, inRedis := redisSet[hash]; inRedis {
			both = append(both, hash)
		} else {
			memoryOnly = append(memoryOnly, hash)
		}
	}
	for hash := range redisSet {
		if _, inMem := memorySet[hash]; !inMem {
			redisOnly = append(redisOnly, hash)
		}
	}

	// Sort for stable output — operators compare diff snapshots across
	// time, and unstable ordering would make every call look "different".
	sort.Strings(memoryOnly)
	sort.Strings(redisOnly)
	sort.Strings(both)

	writeJSON(w, http.StatusOK, map[string]any{
		"memory_only":  memoryOnly,
		"redis_only":   redisOnly,
		"both":         both,
		"memory_count": len(memoryOnly),
		"redis_count":  len(redisOnly),
		"both_count":   len(both),
	})
}
