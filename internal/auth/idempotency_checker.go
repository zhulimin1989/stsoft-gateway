package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// isValidIdempotencyKey enforces the M-10 format contract:
//   - length 1-128
//   - charset [0-9a-zA-Z_.~-] (token-safe ASCII per RFC 3986 §2.3 "unreserved")
//
// Stricter than RFC because Idempotency-Key is used as a Redis subkey and
// surfaced in logs. UUID v4 (`xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx`) and ULID
// (`[0-9A-HJKMNP-TV-Z]{26}`) both fit. Rejecting whitespace + control + non-
// ASCII removes the log-injection / Redis-keyspace-pollution risk.
func isValidIdempotencyKey(k string) bool {
	n := len(k)
	if n == 0 || n > 128 {
		return false
	}
	for i := range n {
		c := k[i]
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'z':
		case c >= 'A' && c <= 'Z':
		case c == '-' || c == '_' || c == '.' || c == '~':
		default:
			return false
		}
	}
	return true
}

// Lua script for atomic idempotency check-and-mark.
// Returns nil (false) if key was absent and we just set it (new request).
// Returns the existing value string if key was already present.
// This prevents the GET+SET race where two concurrent identical requests both pass.
const luaIdempotencyCheckAndSet = `
local existing = redis.call('GET', KEYS[1])
if existing ~= false then
    return existing
end
redis.call('SET', KEYS[1], ARGV[1], 'EX', ARGV[2])
return false
`

// IdempotencyChecker validates the Idempotency-Key header.
// If a cached response exists for the same key+body, returns it directly.
// If the same key is reused with a different body, returns 409
// (idempotency_conflict). If the key is currently being processed,
// also returns 409 (same error code is used).
//
// TTL is runtime-mutable via SetTTL — platform_update Pub/Sub can shift
// the retention window without restart.
// scopeAttr (the ScopeAttrs key whose value is included in the idempotency
// scope prefix) is runtime-mutable via SetScopeAttr. Defaults to "tenant_id".
// Design ref: 网关功能清单 #24 — 幂等校验
type IdempotencyChecker struct {
	redis     infra.RedisClient
	ttlSec    atomic.Int64
	scopeAttr atomic.Value // string

	// T74 (2026-05-21): short-TTL local cache for "done:" results so
	// duplicate-retry bursts within 1-2s skip the Redis EVAL. Only
	// terminal states are cached — "processing:" is transient and could
	// flip to "done" while cached, which would incorrectly stay-409.
	// Body-hash mismatch still 409: cached value is the raw Lua result
	// string, which is parsed by the same path on every call.
	localCache     sync.Map     // scopeKey → idempotencyCacheEntry
	localCacheTTL  atomic.Int64 // nanoseconds; 0 ⇒ disabled
	localCacheSize atomic.Int64 // soft cap; rejects new entries when at cap
}

// idempotencyCacheEntry is the value stored in IdempotencyChecker.localCache.
type idempotencyCacheEntry struct {
	value   string    // raw Lua result string (will be "done:<hash>:<body>")
	expires time.Time // absolute expiry per local TTL
}

// DefaultIdempotencyLocalCacheTTL is the in-process replay shortcut window.
// Tuned to 2s — the typical interval inside an SDK retry burst, much
// shorter than the 24h Redis TTL so cached entries can never out-live the
// authoritative record.
const DefaultIdempotencyLocalCacheTTL = 2 * time.Second

// maxIdempotencyLocalCache caps the soft size of the in-process cache so
// hostile traffic can't blow memory. At cap, new entries are simply not
// cached; the request still works (just pays the Redis EVAL).
const maxIdempotencyLocalCache = 10000

// DefaultIdempotencyTTLSec is the historical hard-coded retention window
// (24h, matching Stripe / OpenAI consensus). Kept here as the in-package
// fallback when callers pass ttlSec <= 0.
const DefaultIdempotencyTTLSec = 86400

// NewIdempotencyChecker constructs the checker with the in-package default
// retention. Prefer NewIdempotencyCheckerWithTTL when the platform config
// has an explicit ttl_sec value.
func NewIdempotencyChecker(redis infra.RedisClient) *IdempotencyChecker {
	return NewIdempotencyCheckerWithTTL(redis, DefaultIdempotencyTTLSec)
}

// NewIdempotencyCheckerWithTTL wires the checker with an operator-supplied
// TTL (from infra.AuthConfig). ttlSec <= 0 falls back to the historical
// 24h default — this keeps zero-value yaml backward-compatible.
func NewIdempotencyCheckerWithTTL(redis infra.RedisClient, ttlSec int) *IdempotencyChecker {
	c := &IdempotencyChecker{redis: redis}
	c.SetTTL(ttlSec)
	c.SetScopeAttr("")
	c.localCacheTTL.Store(int64(DefaultIdempotencyLocalCacheTTL))
	return c
}

// SetLocalCacheTTLForTest overrides the local replay-cache TTL — test-only
// hook so unit tests can age entries out without sleeping the default 2s.
// Production callers MUST NOT use this; the default is tuned for retry
// bursts and shorter values give up the perf win, longer values stretch
// the gap to the authoritative Redis state.
func (c *IdempotencyChecker) SetLocalCacheTTLForTest(d time.Duration) {
	if d <= 0 {
		c.localCacheTTL.Store(0)
		return
	}
	c.localCacheTTL.Store(int64(d))
}

func (c *IdempotencyChecker) localCacheLookup(scopeKey string) (string, bool) {
	if c.localCacheTTL.Load() == 0 {
		return "", false
	}
	v, ok := c.localCache.Load(scopeKey)
	if !ok {
		return "", false
	}
	entry := v.(idempotencyCacheEntry)
	if time.Now().After(entry.expires) {
		c.localCache.Delete(scopeKey)
		c.localCacheSize.Add(-1)
		return "", false
	}
	return entry.value, true
}

func (c *IdempotencyChecker) localCacheStore(scopeKey, value string) {
	ttlNs := c.localCacheTTL.Load()
	if ttlNs == 0 {
		return
	}
	if c.localCacheSize.Load() >= maxIdempotencyLocalCache {
		return // soft cap — caller still functional, just no shortcut on next call
	}
	if _, loaded := c.localCache.LoadOrStore(scopeKey, idempotencyCacheEntry{
		value:   value,
		expires: time.Now().Add(time.Duration(ttlNs)),
	}); !loaded {
		c.localCacheSize.Add(1)
	} else {
		// Overwrite existing entry with refreshed expiry (e.g. when Redis
		// state mutated). Same scope_key, same body_hash — safe replace.
		c.localCache.Store(scopeKey, idempotencyCacheEntry{
			value:   value,
			expires: time.Now().Add(time.Duration(ttlNs)),
		})
	}
}

// SetTTL atomically updates the cached-response retention window.
// Non-positive values fall back to DefaultIdempotencyTTLSec so an
// incomplete platform_update payload never silently disables retention.
func (c *IdempotencyChecker) SetTTL(ttlSec int) {
	if ttlSec <= 0 {
		ttlSec = DefaultIdempotencyTTLSec
	}
	c.ttlSec.Store(int64(ttlSec))
}

// SetScopeAttr selects which ScopeAttrs key supplies the isolation prefix
// of the idempotency scope. Empty falls back to "tenant_id".
func (c *IdempotencyChecker) SetScopeAttr(attr string) {
	if attr == "" {
		attr = "tenant_id"
	}
	c.scopeAttr.Store(attr)
}

func (c *IdempotencyChecker) Name() string { return "idempotency_checker" }

func (c *IdempotencyChecker) Check(r *http.Request, rc *model.RequestContext) error {
	idemKey := r.Header.Get("Idempotency-Key")
	if idemKey == "" {
		return nil
	}

	if !isValidIdempotencyKey(idemKey) {
		return model.ErrInvalidIdempotencyKey
	}

	if c.redis == nil {
		return nil
	}

	// Scope key composition: <isolation dim> + key + method + path + idempotency_key.
	// The isolation dimension is configured via PlatformConfig.Operational.
	// IdempotencyAttr (default "tenant_id") and addressed at lookup time.
	attr, _ := c.scopeAttr.Load().(string)
	if attr == "" {
		attr = "tenant_id"
	}
	scopeKey := fmt.Sprintf("gw2:idempotent:%s:%s:%s:%s:%s",
		rc.ScopeAttrs[attr], rc.KeyID, r.Method, r.URL.Path, idemKey)

	// Body hash for mismatch detection — use raw request bytes for determinism.
	// rc.RawBody is set by the ingress decoder before auth runs.
	bodyHash := ""
	if len(rc.RawBody) > 0 {
		h := sha256.Sum256(rc.RawBody)
		bodyHash = hex.EncodeToString(h[:8]) // 16 hex chars
	}

	// T74 (2026-05-21): pre-Eval local cache lookup. If a prior call
	// already saw a terminal "done:" result on this scope_key, replay
	// the parsing path without burning a Redis EVAL. Body-hash mismatch
	// still 409 because the cached value still carries the original
	// hash in "done:<hash>:<body>" form.
	var (
		result    any
		err       error
		fromLocal bool
	)
	if cached, ok := c.localCacheLookup(scopeKey); ok {
		result = cached
		fromLocal = true
	} else {
		// Atomic check-and-set via Lua: prevents GET+SET race condition.
		// Returns nil (false) = new request; returns string = existing state.
		result, err = c.redis.Eval(r.Context(), luaIdempotencyCheckAndSet,
			[]string{scopeKey},
			"processing:"+bodyHash,
			int(c.ttlSec.Load()), // operator-tunable retention (default 24h)
		)
	}
	_ = fromLocal // reserved for future metrics; keep var to silence linter
	if err != nil {
		// Fail open per docs §4.3 — allow request; accept short-term
		// risk of duplicate processing rather than rejecting legitimate
		// retries when Redis is degraded.
		observe.RecordRedisFailOpen("idempotency", observe.ClassifyRedisError(err))
		rc.IdempotencyKey = scopeKey
		rc.IdempotencyBodyHash = bodyHash
		return nil
	}

	if result == nil || result == false {
		// New request — marker was just set atomically
		rc.IdempotencyKey = scopeKey
		rc.IdempotencyBodyHash = bodyHash
		return nil
	}

	// Key existed — parse existing value
	cached, ok := result.(string)
	if !ok {
		// Unexpected type — fail open
		rc.IdempotencyKey = scopeKey
		rc.IdempotencyBodyHash = bodyHash
		return nil
	}

	// Empty value = prior request failed and was cleared — allow retry
	if cached == "" {
		rc.IdempotencyKey = scopeKey
		rc.IdempotencyBodyHash = bodyHash
		return nil
	}

	if rest, ok := strings.CutPrefix(cached, "processing:"); ok {
		if rest != bodyHash {
			return model.ErrIdempotencyConflict // 409 Conflict: same key, different body
		}
		return &model.APIError{
			HTTPStatus: http.StatusConflict,
			Type:       "invalid_request_error",
			Code:       "idempotency_conflict",
			Message:    "Request is being processed",
			RequestID:  rc.RequestID,
		}
	}

	// Cached response — done:{hash}:{body} format.
	if rest, ok := strings.CutPrefix(cached, "done:"); ok {
		cachedHash, cachedBody, _ := strings.Cut(rest, ":")
		if cachedHash != bodyHash {
			// T74: still cache the "done:" entry locally even on hash
			// mismatch. The cached Redis value is stable (24h TTL); the
			// hash-mismatch decision is per-request (depends on inbound
			// body). Caching the value means subsequent same-scope calls
			// short-circuit Redis whether they match or not.
			c.localCacheStore(scopeKey, cached)
			return model.ErrIdempotencyConflict // 409 Conflict: same key, different body
		}
		c.localCacheStore(scopeKey, cached) // T74: terminal state, safe to cache
		rc.IdempotencyKey = scopeKey
		return &IdempotencyReplayError{CachedResponse: cachedBody}
	}
	// Fallback: legacy raw-JSON format (no hash check, pass through as-is).
	// T74: cache this too — legacy raw-JSON is also a terminal state.
	c.localCacheStore(scopeKey, cached)
	rc.IdempotencyKey = scopeKey
	return &IdempotencyReplayError{CachedResponse: cached}
}

// IdempotencyReplayError is returned by IdempotencyChecker when a valid cached response
// is found. It stops the auth chain short-circuit so UnifiedPolicyGate never runs
// for replay requests.
type IdempotencyReplayError struct {
	CachedResponse string
}

func (e *IdempotencyReplayError) Error() string { return "idempotency_replay" }
