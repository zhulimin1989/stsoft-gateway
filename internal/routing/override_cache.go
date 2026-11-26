package routing

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"

	gwclock "github.com/tokenplatform/gateway/internal/clock"
	"github.com/tokenplatform/gateway/internal/model"
)

// OverrideRedisKey is the Redis HASH key control-server writes overrides
// into. Gateway only reads. Pub/Sub channel `gw:config:update` carries
// invalidation messages of the form {"kind":"override","scope":"<key>"}.
//
// FIELD format: "<provider_id>|<base_url>|<upstream_model>" — i.e. ScopeKey
// of the route the override applies to. v1 does not support wildcard
// fields (a pin "all gpt-4o → anthropic" requires N entries, one per
// non-target candidate; CP operator UI should expand the operator's intent
// to N entries on write).
const OverrideRedisKey = "gw:routing:overrides"

// OverrideEntry is the JSON payload stored at gw:routing:overrides[<scope>].
// Schema mirrors control-server spec
// docs/superpowers/specs/2026-05-11-provider-data-platform-design.md §9.4
// so the wire format is owned in one place across both repos.
//
// `Reason` / `CreatedBy` / `CreatedAt` are audit fields — gateway parses
// and stores them but does not use them in match decisions. They surface
// via /control/provider-status for cross-checking with control-server's
// provider_override_audit table.
type OverrideEntry struct {
	Action         string         `json:"action"`           // "disable" | "pin" (v1) ; unknown actions are skipped + warned
	Param          map[string]any `json:"param,omitempty"`  // pin → {"target_scope":"<scope_key>"}
	EffectiveFrom  int64          `json:"effective_from"`   // unix seconds; 0 = immediate
	EffectiveUntil *int64         `json:"effective_until,omitempty"` // unix seconds; nil = no expiry
	Reason         string         `json:"reason,omitempty"`
	CreatedBy      string         `json:"created_by,omitempty"`
	CreatedAt      int64          `json:"created_at,omitempty"`
}

// activeAt reports whether the entry's effective window currently includes
// the given unix-seconds timestamp. Used by both match methods so the
// half-open `[from, until)` boundary stays consistent.
func (e OverrideEntry) activeAt(nowUnix int64) bool {
	if e.EffectiveFrom > 0 && nowUnix < e.EffectiveFrom {
		return false
	}
	if e.EffectiveUntil != nil && nowUnix >= *e.EffectiveUntil {
		return false
	}
	return true
}

// OverrideRedisLoader is the narrow Redis surface OverrideCache needs.
// Satisfied by infra.RedisClient; tests inject a fake.
type OverrideRedisLoader interface {
	HGetAll(ctx context.Context, key string) (map[string]string, error)
}

// OverrideCache is the gateway-side read cache of gw:routing:overrides. It
// implements OverrideLookup so it can drop into ShadowSelector in place of
// NoopOverrideLookup once wired (T31b → spec 2026-05-12 §3).
//
// Reload is the only mutating operation. Callers wire it to fire on:
//   1. startup bootstrap
//   2. Pub/Sub `gw:config:update` messages with kind=override
//   3. 30s refresh ticker (Pub/Sub miss safety net)
//
// Reload swaps the internal map atomically so readers never see a partial
// state. Concurrent matches during Reload see either the previous or the
// new snapshot, never a mix.
type OverrideCache struct {
	redis OverrideRedisLoader
	clock gwclock.Clock

	mu      sync.RWMutex
	byScope map[string]OverrideEntry
}

// NewOverrideCache constructs an empty cache. Callers should invoke
// Reload once before installing it into the selector to avoid serving
// requests with the empty-cache no-op behavior on startup (though that
// is safe — it merely means no override is in effect until the first
// successful Reload).
func NewOverrideCache(redis OverrideRedisLoader, clock gwclock.Clock) *OverrideCache {
	if clock == nil {
		clock = gwclock.System{}
	}
	return &OverrideCache{
		redis:   redis,
		clock:   clock,
		byScope: map[string]OverrideEntry{},
	}
}

// Reload pulls all override entries from Redis and atomically swaps the
// internal map. Entries with unknown actions or undecodable JSON are
// logged and skipped — one bad entry must not poison the whole cache.
//
// Errors from Redis bubble up so wire-time bootstrap can surface failures
// (the periodic refresh ticker should just log and retry).
func (c *OverrideCache) Reload(ctx context.Context) error {
	raw, err := c.redis.HGetAll(ctx, OverrideRedisKey)
	if err != nil {
		return err
	}
	next := make(map[string]OverrideEntry, len(raw))
	for field, value := range raw {
		var entry OverrideEntry
		if err := json.Unmarshal([]byte(value), &entry); err != nil {
			slog.Warn("override decode failed; skipping",
				"field", field, "error", err.Error())
			continue
		}
		switch entry.Action {
		case "disable", "pin":
			next[field] = entry
		default:
			slog.Warn("override unknown action; skipping",
				"field", field, "action", entry.Action,
				"hint", "weight_boost/weight_reduce land in CP P3")
		}
	}
	c.mu.Lock()
	c.byScope = next
	c.mu.Unlock()
	return nil
}

// MatchHardOverride scans candidates for any whose scope has an active
// `pin` entry. The first match's target_scope is looked up among the
// candidates and returned. If the target_scope is not in the candidates
// (e.g. the route was removed from the model catalog after the operator
// pinned it), the override is ignored — gateway never materializes a
// route the planner did not surface.
func (c *OverrideCache) MatchHardOverride(_ string, candidates []model.ModelRoute) (model.ModelRoute, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.byScope) == 0 {
		return model.ModelRoute{}, false
	}
	now := c.clock.Now().Unix()
	for _, r := range candidates {
		sk := scopeKeyOf(r)
		entry, ok := c.byScope[sk]
		if !ok || !entry.activeAt(now) {
			continue
		}
		if entry.Action != "pin" {
			continue
		}
		targetKey, _ := entry.Param["target_scope"].(string)
		if targetKey == "" {
			continue
		}
		for _, target := range candidates {
			if scopeKeyOf(target) == targetKey {
				return target, true
			}
		}
	}
	return model.ModelRoute{}, false
}

// MatchSoftOverrideFilter removes candidates whose scope has an active
// `disable` entry. CB / shadow filtering still applies to the survivors —
// this is the gentle filter, not the bypass.
func (c *OverrideCache) MatchSoftOverrideFilter(_ string, candidates []model.ModelRoute) []model.ModelRoute {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.byScope) == 0 {
		out := make([]model.ModelRoute, len(candidates))
		copy(out, candidates)
		return out
	}
	now := c.clock.Now().Unix()
	out := make([]model.ModelRoute, 0, len(candidates))
	for _, r := range candidates {
		entry, ok := c.byScope[scopeKeyOf(r)]
		if ok && entry.activeAt(now) && entry.Action == "disable" {
			continue
		}
		out = append(out, r)
	}
	return out
}

// scopeKeyOf canonicalizes a model.ModelRoute into the scope_key format
// used as the Redis HASH field name.
func scopeKeyOf(r model.ModelRoute) string {
	return ScopeKey(Scope{
		ProviderID:    r.ProviderID,
		BaseURL:       r.BaseURL,
		UpstreamModel: r.UpstreamName,
	})
}
