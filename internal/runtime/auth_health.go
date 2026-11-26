// Package runtime auth_health.
//
// Tracks per-PoolKey upstream 401/403 burst patterns and signals which keys
// should be excluded from request planning. State is shared across gateway
// instances via a single Redis Hash with TTL embedded in each entry so the
// existing RedisClient interface (HSet/HGetAll/HDel) is enough — no SCAN
// or ZADD required, miniredis-friendly for integration tests.
//
// Production case 2026-05-22: gpt-5.5 upstream key was revoked by the
// sub2api proxy. Gateway did not know, kept hitting upstream, every
// request returned 401 → 502. After 3 consecutive 401s within the window,
// this module marks the PoolKey auth_degraded; planner skips it across
// all gateway instances (via the shared Redis hash).
package runtime

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// RedisKeyAuthDegraded is the single Hash used to mirror auth-degraded
// PoolKey state across gateway instances. Field=pool_key_id, value=JSON
// AuthDegradedMarker. Per-field expiry is enforced by the in-payload
// ExpiresAtNs field (Redis Hash doesn't support per-field TTL natively).
//
// Schema choice rationale: per-field TTL doesn't exist on Redis Hash, so
// we either (a) use one Redis key per PoolKey with native TTL but need
// SCAN to enumerate (RedisClient lacks SCAN), or (b) use one Hash with
// in-payload TTL. (b) is simpler, the entry set is small (<100 typical)
// and self-cleaning on refresh.
//
// 2026-05-26: Hash-level fallback TTL added. Every write refreshes EXPIRE
// authDegradedHashTTLSeconds; while degraded keys exist somewhere the
// Hash stays alive. After 24h with zero auth-degraded events across the
// whole fleet, the Hash itself self-destructs instead of squatting in
// Redis as a zombie. Cooling_sec default (15 min) is far shorter than
// this fallback, so the per-field expiry semantics are unchanged for
// normal operation.
const (
	RedisKeyAuthDegraded         = "gw2:key_health:auth_degraded"
	authDegradedHashTTLSeconds   = 86400
)

// Default fall-backs when configsync.AuthHealthConfig fields are zero.
// Kept in lock-step with configsync.DefaultAuthHealth* constants so
// gateway and any other reader see the same numbers without re-deriving.
const (
	defaultAuthFailureThreshold = 3
	defaultAuthFailureWindowSec = 60
	defaultAuthCoolingSec       = 900
	defaultAuthCacheRefreshSec  = 30
)

// AuthHealthConfig captures the runtime knobs. Mirrors
// configsync.AuthHealthConfig but kept locally to avoid an import cycle
// (runtime is consumed by everyone; configsync depends on model only).
type AuthHealthConfig struct {
	FailureThreshold int
	FailureWindowSec int
	CoolingSec       int
}

// AuthDegradedMarker is the JSON payload stored as one Redis hash value.
// Exported so admindebug / configsync can re-decode it for ops display.
type AuthDegradedMarker struct {
	PoolKeyID        string `json:"pool_key_id"`
	ProviderID       string `json:"provider_id,omitempty"`
	MarkedAtNs       int64  `json:"marked_at_ns"`
	ExpiresAtNs      int64  `json:"expires_at_ns"`
	MarkedByNode     string `json:"marked_by_node,omitempty"`
	ConsecutiveCount int    `json:"consecutive_count"`
	LastRequestID    string `json:"last_request_id,omitempty"`
}

// failureCounter is the in-memory per-key sliding-window 401 counter.
type failureCounter struct {
	count     int
	firstAtNs int64 // wall-clock ns of first failure in this window
	lastAtNs  int64
}

// OpsEmitter is the minimum interface AuthHealth needs to publish state-
// transition events. Audit Phase 7A (2026-05-24): runtime previously used
// EmitError for PoolKey health events; those are platform facts (not
// request-scoped), so they belong on OpsEvent per master design §8. The
// receiver type unchanged — observe.BufferedEmitter implements EmitOps
// the same way it implemented EmitError, so callers get a drop-in swap.
type OpsEmitter interface {
	EmitOps(e *model.OpsEvent)
}

// AuthHealth is the per-gateway-instance tracker. Hot path operates on
// in-memory counters (sync.Mutex protected); Redis writes only happen
// on state transitions (active→degraded and degraded→active). Reads
// (IsDegraded) consult the in-memory snapshot — never block on Redis
// from the request hot path. Snapshot is refreshed periodically by an
// external loop calling RefreshSnapshot.
//
// # Cross-instance freshness (P3-2, 2026-05-25 doc clarification)
//
// AuthHealth is "shared across gateway instances" only via the Redis
// hash — NOT in real time. When gateway-A marks a PoolKey degraded:
//
//  1. gateway-A writes Redis HSet (RecordFailure cross-threshold path).
//  2. gateway-B's planner keeps using the key UNTIL gateway-B's
//     RefreshSnapshot tick HGetAll's that Redis hash. The tick is
//     governed by AuthHealthConfig.CacheRefreshSec (default 30s) so
//     the worst-case staleness window on the OTHER instance is one
//     full refresh cycle.
//  3. Within a single instance, failures on the SAME key still aggregate
//     locally (countersMu), so gateway-B may independently cross the
//     threshold and also mark the key — but until then it sends up to
//     CacheRefreshSec-of-traffic into the doomed key.
//
// This is deliberate: the alternative (synchronous Redis Pub/Sub or
// per-request HGet) would push 10k+ ops/s onto Redis for a feature
// whose typical recovery time is minutes (admin re-issue) anyway. The
// 401/403 traffic during the lag still triggers ShouldFallback=true so
// the request itself doesn't hard-fail — it just costs one extra
// fallback attempt. Operators who need tighter cross-instance freshness
// can shorten CacheRefreshSec via PlatformConfig.AuthHealth.
//
// **NOT** in any way the same as the ScopedCB layer's cross-instance
// behaviour: ScopedCB state transitions are Redis Pub/Sub-driven and
// effectively immediate. AuthHealth is poll-based by design.
type AuthHealth struct {
	redis   infra.RedisClient
	nodeID  string
	emitter OpsEmitter

	cfg   atomic.Pointer[AuthHealthConfig]
	clock func() time.Time // injectable for deterministic tests

	countersMu sync.Mutex
	counters   map[string]*failureCounter // poolKeyID → counter

	snapshotMu sync.RWMutex
	// snapshot maps poolKeyID → providerID for keys currently in the
	// auth_degraded state. "Key is present" ⇔ degraded; the value is the
	// ProviderID so RecordSuccess can emit the recovery OpsEvent with the
	// same Provider correlation the degraded event carried (F1 review).
	snapshot   map[string]string
	snapshotAt time.Time

	// evidenceMu / lastDegradeEvidence — diagnostic snapshot of the
	// marker that drove the most recent degrade. NOT used for IsDegraded
	// (which still reads snapshot only). Read by AuthHealthEvidence so
	// planner / dispatch can show "why is this key marked dead":
	// consecutive_count, marked_at, last_request_id, etc.
	//
	// NOT cleared on RecordSuccess: kept as forensic evidence even after
	// the key recovers, until either (a) a fresh degrade overwrites it
	// or (b) the process restarts. The dead-keep is intentional —
	// operators investigating a flap want to see the trigger context,
	// and the memory cost (~200 bytes per ever-degraded key) is trivial.
	evidenceMu          sync.RWMutex
	lastDegradeEvidence map[string]AuthDegradedMarker

	// AUDIT-7 (2026-05-24): per-PoolKey serialisation lock for state-
	// transition + Redis-write operations. RecordFailure (HSet) and
	// RecordSuccess (HDel) for the SAME poolKeyID must commit to Redis
	// in the same order they mutate the in-memory snapshot — otherwise
	// concurrent fail+success pairs race at the Redis layer and Redis
	// can end up holding a stale marker (or missing a fresh one) for
	// up to one RefreshSnapshot cycle (~30s default).
	//
	// We use a sync.Map of per-key Mutex so distinct PoolKeys still
	// proceed in parallel. The map grows unbounded over time but in
	// practice the active PoolKey set is small (~hundreds), and Clear
	// reclaims its lock on admin re-issue.
	keyLocks sync.Map // poolKeyID → *sync.Mutex

	// P2-2 (2026-05-25): generation counter incremented by Clear before
	// it touches Redis. RefreshSnapshot reads this before HGetAll and
	// re-checks before its snapshot swap; mismatch ⇒ Clear committed
	// mid-refresh and the fresh map may still contain the marker that
	// Clear just deleted from Redis. Aborting the swap is safer than
	// resurrecting the marker (which would force admin Clear to wait
	// up to one full refresh cycle — typically 30-60s — before its
	// intent actually took effect in the planner's IsDegraded reads).
	clearGen atomic.Int64

	// P2-1 (2026-05-25): lock-free fast-path indicator for RecordSuccess.
	//
	// On the success path the dominant case (>99% of upstream-successful
	// requests in production) is a poolKeyID that has NO failure counter
	// AND NO degraded marker — i.e. the request hits a healthy key. The
	// pre-fix code still acquired keyLock + countersMu + snapshotMu on
	// that path just to find "nothing to do". Three lock acquires per
	// successful request at 10k+ RPS is wasted work.
	//
	// hasState mirrors "this poolKeyID is currently tracked in either
	// counters or snapshot". RecordFailure Stores it; RecordSuccess
	// (slow path) and Clear Delete it. The Load is sync.Map's lock-free
	// fast path. Invariant: hasState may have false POSITIVES (entry
	// lingers after RefreshSnapshot evicts a stale marker) — those are
	// resolved by the next RecordSuccess slow-path entering, finding no
	// work, and Deleting the entry. There are NO false negatives because
	// every writer Stores BEFORE releasing the map locks.
	hasState sync.Map // poolKeyID → struct{}
}

// NewAuthHealth constructs a tracker. nodeID lands in the Redis marker
// so an operator can correlate "which gateway first saw this dead key"
// against the gateway fleet. Zero-valued cfg fields fall back to the
// in-code defaults at evaluation time, not at construction time, so
// SetConfig hot-reloads don't need to re-resolve.
func NewAuthHealth(redis infra.RedisClient, nodeID string, emitter OpsEmitter, cfg AuthHealthConfig) *AuthHealth {
	ah := &AuthHealth{
		redis:    redis,
		nodeID:   nodeID,
		emitter:  emitter,
		clock:    time.Now,
		counters:            make(map[string]*failureCounter),
		snapshot:            make(map[string]string),
		lastDegradeEvidence: make(map[string]AuthDegradedMarker),
	}
	ah.cfg.Store(&cfg)
	return ah
}

// SetConfig swaps the runtime config atomically. Called by the platform
// applier when Redis Pub/Sub pushes a new PlatformConfig revision.
func (ah *AuthHealth) SetConfig(cfg AuthHealthConfig) {
	ah.cfg.Store(&cfg)
}

// keyLock returns the per-poolKeyID mutex used to serialise the
// snapshot-mutation + Redis-write sequence in RecordFailure/RecordSuccess/
// Clear. First caller for a given poolKeyID racks the LoadOrStore; all
// subsequent callers reuse the same *sync.Mutex.
func (ah *AuthHealth) keyLock(poolKeyID string) *sync.Mutex {
	if v, ok := ah.keyLocks.Load(poolKeyID); ok {
		return v.(*sync.Mutex)
	}
	m := &sync.Mutex{}
	actual, _ := ah.keyLocks.LoadOrStore(poolKeyID, m)
	return actual.(*sync.Mutex)
}

func (ah *AuthHealth) resolvedCfg() AuthHealthConfig {
	c := AuthHealthConfig{}
	if raw := ah.cfg.Load(); raw != nil {
		c = *raw
	}
	if c.FailureThreshold <= 0 {
		c.FailureThreshold = defaultAuthFailureThreshold
	}
	if c.FailureWindowSec <= 0 {
		c.FailureWindowSec = defaultAuthFailureWindowSec
	}
	if c.CoolingSec <= 0 {
		c.CoolingSec = defaultAuthCoolingSec
	}
	return c
}

// RecordFailure logs one upstream 401/403 for poolKeyID. When the
// per-key counter crosses FailureThreshold within FailureWindowSec, the
// key is marked auth_degraded in both the in-memory snapshot and the
// shared Redis hash, and an OpsEvent (Source=runtime, Operation=
// upstream_key_auth_degraded) is emitted (audit Phase 7A 2026-05-24
// migrated from ErrorEvent → OpsEvent). Already-degraded keys are de-
// duped: subsequent failures don't re-write Redis or re-emit.
func (ah *AuthHealth) RecordFailure(ctx context.Context, poolKeyID, providerID, requestID string) {
	if poolKeyID == "" {
		return
	}
	cfg := ah.resolvedCfg()
	now := ah.clock()
	nowNs := now.UnixNano()
	windowNs := int64(cfg.FailureWindowSec) * int64(time.Second)

	ah.countersMu.Lock()
	fc, ok := ah.counters[poolKeyID]
	if !ok || (nowNs-fc.firstAtNs) > windowNs {
		fc = &failureCounter{count: 1, firstAtNs: nowNs, lastAtNs: nowNs}
		ah.counters[poolKeyID] = fc
	} else {
		fc.count++
		fc.lastAtNs = nowNs
	}
	consecutiveCount := fc.count
	crossed := fc.count >= cfg.FailureThreshold
	ah.countersMu.Unlock()
	// P2-1: mark hasState before any further work so a concurrent
	// RecordSuccess on this key takes the slow path and reconciles
	// rather than fast-returning while a counter is in flight.
	ah.hasState.Store(poolKeyID, struct{}{})

	if !crossed {
		return
	}

	// AUDIT-7: hold the per-key lock across the snapshot mutation AND
	// the Redis HSet so a concurrent RecordSuccess on the same key can't
	// interleave its HDel between our snapshot update and our HSet
	// (which would leave Redis with a stale marker).
	kl := ah.keyLock(poolKeyID)
	kl.Lock()
	defer kl.Unlock()

	// De-dup: only first crossing writes Redis + emits event.
	ah.snapshotMu.Lock()
	_, alreadyDegraded := ah.snapshot[poolKeyID]
	ah.snapshot[poolKeyID] = providerID
	ah.snapshotMu.Unlock()
	if alreadyDegraded {
		return
	}

	expiresNs := nowNs + int64(cfg.CoolingSec)*int64(time.Second)
	marker := AuthDegradedMarker{
		PoolKeyID:        poolKeyID,
		ProviderID:       providerID,
		MarkedAtNs:       nowNs,
		ExpiresAtNs:      expiresNs,
		MarkedByNode:     ah.nodeID,
		ConsecutiveCount: consecutiveCount,
		LastRequestID:    requestID,
	}
	ah.evidenceMu.Lock()
	ah.lastDegradeEvidence[poolKeyID] = marker
	ah.evidenceMu.Unlock()
	bs, _ := json.Marshal(marker)
	if err := ah.redis.HSet(ctx, RedisKeyAuthDegraded, poolKeyID, string(bs)); err != nil {
		// Memory state already updated — local instance still skips
		// this key. Cross-instance sync will retry on next failure.
		slog.Error("auth_health: redis HSet failed; local degrade still in effect",
			"pool_key_id", poolKeyID, "provider_id", providerID, "error", err)
	} else {
		// Refresh Hash-level fallback TTL on every successful write. Per-
		// field TTL lives in the JSON payload; this EXPIRE is the safety
		// net that ensures the Hash key itself doesn't squat in Redis
		// forever after the fleet stops emitting auth-degrade events.
		// Best-effort — Expire failure is non-fatal (TTL stays at
		// whatever previous write set it to, or absent for legacy keys
		// — fine, we'll set it next write).
		if expErr := ah.redis.Expire(ctx, RedisKeyAuthDegraded, authDegradedHashTTLSeconds); expErr != nil {
			slog.Debug("auth_health: redis Expire on hash failed (non-fatal)",
				"pool_key_id", poolKeyID, "error", expErr)
		}
	}

	if ah.emitter != nil {
		// Audit Phase 7A (2026-05-24): platform-scoped key-health event,
		// emit as OpsEvent. Was ErrorEvent before retirement (master design §8).
		attrs := map[string]any{
			"pool_key_id":       poolKeyID,
			"consecutive_count": consecutiveCount,
		}
		if requestID != "" {
			attrs["request_id"] = requestID
		}
		ah.emitter.EmitOps(&model.OpsEvent{
			Version:    model.OpsEventVersion,
			EventType:  "ops",
			EventID:    "auth-degraded-" + poolKeyID + "-" + strconv.FormatInt(nowNs, 10),
			OccurredAt: time.Unix(0, nowNs).UTC(),
			Source:     "runtime",
			Operation:  model.OpsOperationUpstreamKeyAuthDegraded,
			Severity:   model.OpsSeverityWarn,
			Message:    "PoolKey marked auth_degraded after " + strconv.Itoa(consecutiveCount) + " consecutive upstream 401/403",
			ProviderID: providerID,
			Attributes: attrs,
		})
	}
}

// RecordSuccess resets the per-key counter on a 2xx upstream response.
// If the key was previously degraded (half-open success), removes the
// Redis marker and emits a recovery OpsEvent (Operation=upstream_key_
// recovered) so admin sees the key flip back online. (Pre-Phase-7A this
// was a recovery ErrorEvent.)
func (ah *AuthHealth) RecordSuccess(ctx context.Context, poolKeyID string) {
	if poolKeyID == "" {
		return
	}
	// P2-1 (2026-05-25): lock-free fast-path. The dominant case (>99% of
	// successful requests in production) is a poolKeyID with no failure
	// counter and no degraded marker — no work to do. hasState.Load is
	// the only operation in this branch; no keyLock, no countersMu, no
	// snapshotMu. Writers Store hasState before releasing the map locks
	// so false negatives are impossible; the only inaccuracy is rare
	// false positives (stale after RefreshSnapshot evict) which are
	// reconciled in the slow path below.
	if _, present := ah.hasState.Load(poolKeyID); !present {
		return
	}

	// AUDIT-7: see RecordFailure — same per-key serialisation; ensures
	// our HDel commits to Redis in the same order our snapshot delete
	// happens, relative to a concurrent RecordFailure HSet.
	kl := ah.keyLock(poolKeyID)
	kl.Lock()
	defer kl.Unlock()

	ah.countersMu.Lock()
	delete(ah.counters, poolKeyID)
	ah.countersMu.Unlock()

	ah.snapshotMu.Lock()
	providerID, wasDegraded := ah.snapshot[poolKeyID]
	delete(ah.snapshot, poolKeyID)
	ah.snapshotMu.Unlock()
	// P2-1: hasState only mirrors "key is tracked in counters OR snapshot".
	// Both are now deleted for this key, so drop the indicator. Done after
	// the map writes so a concurrent RecordFailure that races us re-Stores
	// after its own counter add — leaving hasState=true for that key,
	// which is correct.
	ah.hasState.Delete(poolKeyID)
	if !wasDegraded {
		return
	}

	if err := ah.redis.HDel(ctx, RedisKeyAuthDegraded, poolKeyID); err != nil {
		slog.Warn("auth_health: redis HDel on recovery failed",
			"pool_key_id", poolKeyID, "error", err)
	}
	if ah.emitter != nil {
		now := ah.clock()
		ah.emitter.EmitOps(&model.OpsEvent{
			Version:    model.OpsEventVersion,
			EventType:  "ops",
			EventID:    "auth-recovered-" + poolKeyID + "-" + strconv.FormatInt(now.UnixNano(), 10),
			OccurredAt: now.UTC(),
			Source:     "runtime",
			Operation:  model.OpsOperationUpstreamKeyRecovered,
			Severity:   model.OpsSeverityInfo,
			Message:    "PoolKey recovered after successful upstream response",
			// F1 (review): ProviderID mirrors the degraded event so alerting can
			// correlate the full degraded→recovered cycle on one PoolKey.
			ProviderID: providerID,
			Attributes: map[string]any{"pool_key_id": poolKeyID},
		})
	}
}

// IsDegraded is the hot-path query used by the routing planner to skip
// PoolKeys this gateway instance currently sees as auth_degraded. Reads
// from the in-memory snapshot only — no Redis round-trip in the
// request path. Cross-instance freshness comes from RefreshSnapshot.
func (ah *AuthHealth) IsDegraded(poolKeyID string) bool {
	ah.snapshotMu.RLock()
	defer ah.snapshotMu.RUnlock()
	_, ok := ah.snapshot[poolKeyID]
	return ok
}

// AuthHealthEvidence returns the diagnostic attrs explaining why this
// PoolKey is currently / was last marked auth_degraded:
// consecutive_count of 401/403, marked_at, last_request_id, node that
// observed it. Read only at planner-skip time so the Redis-mirror'd
// cross-instance degradation can be explained on the gateway responding
// to the request even when the failure was observed on a sibling.
//
// Returned map is empty (not nil) when no local record exists — this
// instance never saw the marker drive into open. Sibling instances that
// observed the failure carry the evidence; grep all instance logs.
func (ah *AuthHealth) AuthHealthEvidence(poolKeyID string) map[string]any {
	out := map[string]any{}
	if ah == nil {
		return out
	}
	ah.evidenceMu.RLock()
	m, ok := ah.lastDegradeEvidence[poolKeyID]
	ah.evidenceMu.RUnlock()
	if !ok {
		out["evidence_source"] = "auth_health_no_local_record"
		return out
	}
	out["evidence_source"] = "auth_health_last_degrade"
	out["auth_degraded_pool_key_id"] = m.PoolKeyID
	out["auth_degraded_provider_id"] = m.ProviderID
	out["auth_degraded_consecutive_count"] = m.ConsecutiveCount
	out["auth_degraded_marked_at"] = time.Unix(0, m.MarkedAtNs).UTC().Format(time.RFC3339Nano)
	out["auth_degraded_expires_at"] = time.Unix(0, m.ExpiresAtNs).UTC().Format(time.RFC3339Nano)
	if m.MarkedByNode != "" {
		out["auth_degraded_marked_by_node"] = m.MarkedByNode
	}
	if m.LastRequestID != "" {
		out["auth_degraded_last_request_id"] = m.LastRequestID
	}
	now := ah.clock().UnixNano()
	if m.MarkedAtNs > 0 && now >= m.MarkedAtNs {
		out["auth_degraded_age_sec"] = int(time.Duration(now-m.MarkedAtNs).Seconds())
	}
	return out
}

// RefreshSnapshot reconciles the in-memory snapshot with the Redis hash.
// Expired entries (ExpiresAtNs ≤ now) are excluded from the fresh
// snapshot and best-effort HDel'd from Redis as housekeeping. Corrupt
// (un-parseable) entries are also dropped. On Redis failure the stale
// snapshot is retained so the local instance keeps working with its
// last-known view.
//
// Called periodically by an external loop (typically every
// CacheRefreshSec from configsync). Not called from the request hot path.
//
// # P2-2 (2026-05-25): Clear-vs-Refresh ordering
//
// Pre-fix race: admin Clear runs concurrent with Refresh. Clear deletes
// the local snapshot entry + HDels Redis. Refresh's earlier HGetAll
// captured the marker BEFORE Clear's HDel; later Refresh's snapshot
// swap installs the captured (stale) marker back into memory,
// "resurrecting" the cleared key for up to one more refresh cycle.
//
// Fix: a generation counter (ah.clearGen) is bumped by Clear BEFORE
// any Redis op. Refresh snapshots the gen before HGetAll and re-reads
// it under snapshotMu before swapping. Mismatch ⇒ a Clear committed
// during our refresh window; abort the swap and log. The next refresh
// tick observes post-Clear state. Aborting is strictly safer than
// installing the resurrected marker (which would leak past Clear's
// intended atomicity for ~30-60s on a busy instance).
func (ah *AuthHealth) RefreshSnapshot(ctx context.Context) error {
	genBefore := ah.clearGen.Load()
	fields, err := ah.redis.HGetAll(ctx, RedisKeyAuthDegraded)
	if err != nil {
		slog.Warn("auth_health: redis HGetAll failed; using stale snapshot", "error", err)
		return err
	}
	nowNs := ah.clock().UnixNano()
	fresh := make(map[string]string, len(fields))
	freshEvidence := make(map[string]AuthDegradedMarker, len(fields))
	var expiredFields []string
	for keyID, raw := range fields {
		var m AuthDegradedMarker
		if jerr := json.Unmarshal([]byte(raw), &m); jerr != nil {
			slog.Warn("auth_health: corrupt marker in Redis, dropping",
				"pool_key_id", keyID, "raw", raw)
			expiredFields = append(expiredFields, keyID)
			continue
		}
		if m.ExpiresAtNs <= nowNs {
			expiredFields = append(expiredFields, keyID)
			continue
		}
		// F1 (review): preserve ProviderID off the Redis marker so a
		// RecordSuccess after a refresh-restart can still emit the
		// recovery OpsEvent with provider correlation.
		fresh[keyID] = m.ProviderID
		freshEvidence[keyID] = m
	}
	for _, f := range expiredFields {
		// Best-effort housekeeping; ignore HDel error — next refresh retries.
		_ = ah.redis.HDel(ctx, RedisKeyAuthDegraded, f)
	}

	ah.snapshotMu.Lock()
	if ah.clearGen.Load() != genBefore {
		ah.snapshotMu.Unlock()
		slog.Info("auth_health: Clear committed mid-refresh; skipping snapshot swap to avoid resurrecting stale marker",
			"clear_gen_before", genBefore,
			"clear_gen_now", ah.clearGen.Load())
		return nil
	}
	ah.snapshot = fresh
	ah.snapshotAt = ah.clock()
	ah.snapshotMu.Unlock()
	// Merge — don't replace. RefreshSnapshot only sees CURRENTLY-degraded
	// markers from Redis; if a key recovered between refreshes its
	// evidence is gone from Redis, but we want to preserve it locally as
	// forensic history. AuthHealthEvidence only consults evidence when
	// IsDegraded says skip, so stale entries on recovered keys are
	// harmless (planner reads snapshot, not evidence).
	ah.evidenceMu.Lock()
	for k, m := range freshEvidence {
		ah.lastDegradeEvidence[k] = m
	}
	ah.evidenceMu.Unlock()
	// P2-1: keep hasState consistent with the freshly-loaded snapshot so
	// RecordSuccess on a key newly-degraded-by-another-instance still
	// takes the slow path. Stale entries (key was in old snapshot but
	// not in fresh) self-clean on next RecordSuccess slow-path Delete.
	for k := range fresh {
		ah.hasState.Store(k, struct{}{})
	}
	return nil
}

// RunRefreshLoop drives RefreshSnapshot on a fixed interval until ctx
// is cancelled. interval ≤ 0 falls back to a sane default so callers
// without PlatformConfig.AuthHealth.CacheRefreshSec set don't spin or
// stall. Intended to run once per gateway process (cmd/gateway starts
// it on boot); cross-instance consistency cost is one HGETALL per
// interval.
func (ah *AuthHealth) RunRefreshLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Duration(defaultAuthCacheRefreshSec) * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = ah.RefreshSnapshot(ctx)
		}
	}
}

// Clear removes the auth_degraded marker for poolKeyID from both Redis
// and in-memory state, and resets the failure counter so the key gets a
// fresh threshold budget. Called by configsync when the PoolKey
// ciphertext changes (admin re-issued the key) — admin intent
// supersedes runtime observation.
func (ah *AuthHealth) Clear(ctx context.Context, poolKeyID string) {
	if poolKeyID == "" {
		return
	}
	// AUDIT-7: per-key serialisation as in RecordFailure/RecordSuccess.
	// Admin Clear races with normal traffic on the same key are rare but
	// not impossible (operator re-issues a key the same instant the
	// gateway is recording its last 401); we want admin intent to win
	// and stay in Redis.
	kl := ah.keyLock(poolKeyID)
	kl.Lock()
	defer kl.Unlock()

	// P2-2: bump clearGen BEFORE any other op so a concurrent
	// RefreshSnapshot that already HGetAll'd (and captured the
	// to-be-cleared marker) aborts its swap when it re-reads gen under
	// snapshotMu — avoiding the marker resurrection bug.
	ah.clearGen.Add(1)

	ah.countersMu.Lock()
	delete(ah.counters, poolKeyID)
	ah.countersMu.Unlock()

	ah.snapshotMu.Lock()
	delete(ah.snapshot, poolKeyID)
	ah.snapshotMu.Unlock()

	// P2-1: drop the fast-path indicator after both maps are clear.
	ah.hasState.Delete(poolKeyID)

	if err := ah.redis.HDel(ctx, RedisKeyAuthDegraded, poolKeyID); err != nil {
		slog.Warn("auth_health: redis HDel on Clear failed",
			"pool_key_id", poolKeyID, "error", err)
	}
}
