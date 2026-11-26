package auth

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// BalanceGate is the V2 admission gate aligned with publisher V2 spec
// unit #2 KeyBalance (docs/2026-05-13-publisher-interface-spec.md §2.2).
//
// Publisher writes two Hashes keyed by key_id (UUID v4):
//
//	gw:key_balance        Hash field=key_id, value="1" or "0"
//	gw:key_balance_reason Hash field=key_id, value="<reason str>"
//
// Lifecycle on the publisher side:
//   - ActivateKey writes active KeyMeta + explicit balance in one Redis script
//   - SetKeyBalance(true)  → HSET "1" + HDEL reason
//   - SetKeyBalance(false) → HSET reason + HSET "0"
//
// Gateway side (this gate) does no money math — single HGET against the
// main hash, one extra HGET for reason on deny. The actual cost/budget
// computation lives in control-server's billing consumer, which flips
// the bool when any business dimension (balance / per-key limit /
// workspace budget / etc.) crosses zero.
//
// Semantics:
//
//	"1"                       → admit
//	"0"                       → reject 402 with reason from reason hash
//	field absent (HGet=nil)   → reject 402 balance_state_missing in every real
//	                            deployment; local/dev/CI may explicitly retain
//	                            compatibility admission for fixtures.
//	Redis error                → reject 500 fail-closed
//
// Placement: per spec, BalanceGate runs after KeyValidator (it needs
// rc.KeyID populated from KeyMeta) and before any cost-incurring
// downstream check.
//
// # P0-1 (2026-05-25): in-process LRU cache
//
// The audit found this gate runs an uncached HGet per request — at 10k
// RPS that's 10k HGet/s against the same Redis hot key, completely
// separate from the KeyMeta LRU (different Redis hash, different
// gate). The cache (hashicorp/golang-lru/v2, same backing as
// keymeta_cache_backing.go) caches the resolved (value, reason) tuple
// per keyID for an explicitly configured `ttl`. Production defaults to ttl=0
// (disabled) until Publisher notification coverage is verified.
//
// Consistency trade-off: when publisher flips balance from "1" → "0",
// `gw:admission:update` invalidates the affected entry. The TTL remains a
// bounded fallback if an invalidation is missed; reconnect notifications purge
// the entire cache because Redis Pub/Sub has no replay. Set ttl=0 to disable
// the cache entirely (the production default and operator kill switch).
type BalanceGate struct {
	redis infra.RedisClient
	// missingBalanceFailClosed is false only for direct/local constructors.
	// cmd/gateway forces it true outside local/dev/CI after Billing backfill.
	missingBalanceFailClosed bool

	// cache may be nil when ttl=0 (caching disabled). When non-nil it
	// holds resolved (value, reason) tuples keyed by keyID with explicit
	// expiresAt per entry. Hashicorp LRU is internally thread-safe.
	cache *lru.Cache[string, *balanceCacheEntry]
	ttl   time.Duration

	// now is injectable so tests can drive cache expiration without
	// time.Sleep. Production callers leave it nil → defaults to time.Now.
	now func() time.Time
}

// balanceCacheEntry is what the gate keeps in its LRU per keyID.
// expiresAt is captured on Put; the gate compares against now() on Get
// rather than relying on a TTL-aware LRU, because hashicorp/golang-lru/v2
// does not natively expose TTL (we'd have to import the `expirable`
// subpackage). Compare-on-read is dead simple and avoids the extra dep.
type balanceCacheEntry struct {
	value     string // "1" / "0" / arbitrary garbage / "" (field-absent path)
	reason    string // only meaningful when value != "1"
	expiresAt time.Time
}

const (
	balanceHashKey       = "gw:key_balance"
	balanceReasonHashKey = "gw:key_balance_reason"
)

var activeKeymetaWithoutBalanceTotal = promauto.NewCounter(prometheus.CounterOpts{
	Name: "gw_active_keymeta_without_balance_total",
	Help: "Requests whose active KeyMeta had no corresponding gw:key_balance field.",
})

// NewBalanceGate builds a BalanceGate with caching DISABLED — every
// request HGets gw:key_balance fresh. Preserves the original "publisher
// writes → next request reads" contract that wire_auth_test pins.
//
// Production callers that want the hot-path Redis-RTT savings should switch
// to NewBalanceGateWithCache. cmd/gateway selects that variant only when a
// positive TTL is explicitly configured; tests and direct chain composition
// default to the uncached variant so semantics stay obvious.
func NewBalanceGate(redis infra.RedisClient) *BalanceGate {
	return &BalanceGate{redis: redis}
}

// NewBalanceGateWithCache builds a BalanceGate with explicit cache sizing.
// ttl <= 0 disables caching entirely (every request goes to Redis — the
// pre-P0-1 behaviour, useful as an operator kill switch if a freshness
// bug is suspected). maxSize <= 0 also disables.
func NewBalanceGateWithCache(redis infra.RedisClient, maxSize int, ttl time.Duration) *BalanceGate {
	g := &BalanceGate{redis: redis, ttl: ttl}
	if ttl > 0 && maxSize > 0 {
		// lru.New only errors on maxSize <= 0, which we already guarded.
		c, _ := lru.New[string, *balanceCacheEntry](maxSize)
		g.cache = c
	}
	return g
}

func (c *BalanceGate) Name() string { return "balance_gate" }

// Invalidate evicts the cached entry for keyID, forcing the next Check
// to re-fetch from Redis. Intended for wiring publisher-side balance
// change events (publisher PUBLISH `gw:admission:update` → dedicated gateway
// AdmissionSubscriber calls this) so admin-driven flips take effect sub-TTL.
// No-op when caching is disabled (ttl<=0).
//
// Concurrent-safe; underlying LRU has its own mutex.
func (c *BalanceGate) Invalidate(keyID string) {
	if c == nil || c.cache == nil || keyID == "" {
		return
	}
	c.cache.Remove(keyID)
}

// InvalidateAll evicts every cached balance decision. It is used after a
// Publisher admission snapshot replacement and is a no-op when caching is
// disabled.
func (c *BalanceGate) InvalidateAll() {
	if c == nil || c.cache == nil {
		return
	}
	c.cache.Purge()
}

// SetMissingBalanceFailClosed configures how an absent gw:key_balance row is
// interpreted. cmd/gateway permits false only in local/dev/CI environments.
func (c *BalanceGate) SetMissingBalanceFailClosed(enabled bool) {
	if c == nil {
		return
	}
	c.missingBalanceFailClosed = enabled
}

func (c *BalanceGate) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *BalanceGate) Check(r *http.Request, rc *model.RequestContext) error {
	if rc == nil || rc.KeyID == "" {
		// KeyValidator would have short-circuited an unauthenticated request
		// long before this point; reaching here without a KeyID means the
		// chain is mis-ordered (BalanceGate registered before KeyValidator).
		// Fail-closed so the bug surfaces loudly.
		return model.ErrInternal
	}
	if c.redis == nil {
		return model.ErrInternal
	}

	// Cache fast path — lookup is O(1) and lock-free on hit (hashicorp
	// LRU uses its own internal mutex but Get holds it for nanoseconds).
	if c.cache != nil {
		if entry, ok := c.cache.Get(rc.KeyID); ok && c.clock().Before(entry.expiresAt) {
			return c.decideFromEntry(rc.KeyID, entry)
		}
	}

	val, err := c.redis.HGet(r.Context(), balanceHashKey, rc.KeyID)
	if err != nil && !errors.Is(err, infra.ErrRedisNil) {
		// Transient Redis failure — DO NOT cache. The next request gets a
		// fresh shot at Redis recovery.
		return model.ErrInternal
	}

	entry := &balanceCacheEntry{
		value:     val, // "" when ErrRedisNil (field absent)
		expiresAt: c.clock().Add(c.ttl),
	}
	// Resolve the reason now (when needed) so subsequent cache hits don't
	// need to re-fetch it. The reason hash is small and rarely contested.
	if val != "" && val != "1" {
		reason, _ := c.redis.HGet(r.Context(), balanceReasonHashKey, rc.KeyID)
		entry.reason = reason
	}
	if c.cache != nil {
		c.cache.Add(rc.KeyID, entry)
	}

	return c.decideFromEntry(rc.KeyID, entry)
}

// decideFromEntry is the single decision branch that translates a resolved
// (value, reason) into the admit/deny verdict. Used both on cache-hit and
// after a fresh Redis fetch so the policy lives in exactly one place.
func (c *BalanceGate) decideFromEntry(keyID string, entry *balanceCacheEntry) error {
	switch entry.value {
	case "1":
		return nil
	case "":
		activeKeymetaWithoutBalanceTotal.Inc()
		if !c.missingBalanceFailClosed {
			// Field-absent → admit during the V1 bootstrap transition.
			return nil
		}
		return balanceRejectionFor(keyID, "balance_state_missing")
	}
	// Any non-"1", non-empty value denies. Reason was resolved at cache-
	// fill time; "" falls back to a generic code.
	reason := entry.reason
	if reason == "" {
		reason = "balance_depleted"
	}
	return balanceRejectionFor(keyID, reason)
}

func balanceRejectionFor(keyID, reason string) *model.APIError {
	// Type 用 OpenAI canonical invalid_request_error(客户端账户问题).
	// HTTP 402 + Code(reason: balance_depleted / tenant_budget_exhausted
	// 等) 仍精确表达失败原因,前端按 Code 驱动 topup CTA.
	return &model.APIError{
		HTTPStatus: http.StatusPaymentRequired,
		Type:       "invalid_request_error",
		Code:       reason,
		Message:    fmt.Sprintf("API key %s denied: %s", keyID, reason),
		Metadata: map[string]any{
			"key_id": keyID,
		},
	}
}
