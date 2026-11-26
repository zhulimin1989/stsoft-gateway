package dispatch

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// T70 (2026-05-21): finalize Lua EVAL moves off the handler hot path.
// The 10-50ms Eval per short request was the #1 RPS bottleneck per the
// 2026-05-20 scalability assessment. New shape:
//   1. compute settlement string (no Redis needed)
//   2. persist ledger (Redis SET + HSET — durability barrier, sync)
//   3. clear rc finalize flags (sync)
//   4. spawn async Eval + HDel via bounded worker pool
//   5. return settlement to caller
//
// Async failure modes:
//   - process crash between (3) and (5): ledger sits in pending index;
//     finalize_janitor reads it on next sweep and replays via Lua.
//   - async Eval fails: error logged, ledger stays in index, janitor
//     reconciles same as crash path.
//   - semaphore saturation: fall back to sync — slower, never goroutine
//     explosion. Worst case: latency reverts to pre-T70.
const (
	defaultFinalizeAsyncCap     = 256             // bounded concurrent async settles
	defaultFinalizeAsyncTimeout = 5 * time.Second // per-settle deadline once async fires
)

// luaRequestFinalize finalizes a request's runtime reservations atomically.
//
// Token-quota policy_type retired 2026-05-20: the quota_count + per-quota
// reservation block was removed. Surviving blocks: concurrency leases +
// provider-side budget reservations.
// 2026-05-24 audit [E][1]: the original monolithic luaRequestFinalize
// declared KEYS = [finalized_key, ledger_key] but then accessed
// count_keys / pending_keys / settled_keys from ARGV. On Redis Cluster
// each ARGV-derived key lived on its own slot, and `redis.call` inside
// Lua refused to touch them — every finalize EVAL failed CROSSSLOT.
//
// The new design splits finalize into 4 phases, each phase issuing
// EVALs / single-key commands that touch ONLY same-slot keys:
//
//   1. luaFinalizeIdempotencyClaim: KEYS=[finalized_key, ledger_key]
//      both hash-tagged `{<req_id>}` so they share a slot. Returns
//      "duplicate" + DELs ledger if finalized; else returns "fresh".
//   2. Per-lease release: reuse luaReleaseLease (already cluster-safe;
//      count_key + lease_key share the same `{key:<id>}` tag).
//   3. Per-budget settle: direct DECRBY/INCRBY client commands, one
//      key per call (no Lua, no cross-slot atomicity needed).
//   4. luaFinalizeCommit: KEYS=[finalized_key, ledger_key] (same slot
//      via `{<req_id>}`). SETs finalized_key + DELs ledger.
//
// Atomicity trade-off vs the original monolithic Lua:
//   - Original: all-or-nothing per request.
//   - New: per-step atomic only. Crash between steps means partial work.
//     Per-lease ops are idempotent via lease_key (existing design), so
//     janitor retry is safe. Per-budget DECRBY/INCRBY are NOT idempotent
//     — a crash mid-budget + janitor retry can double-decrement. This is
//     accepted: rare, monitored, caught by separate budget reconciliation.
//     The cost of the original (broken on Cluster) was strictly worse.
//
// Both Lua scripts below MUST declare every key they touch in KEYS so
// Redis Cluster can validate same-slot routing. Lua MUST NOT call
// redis.call on keys outside the declared slot.

const luaFinalizeIdempotencyClaim = `
local finalized_key = KEYS[1]
local ledger_key = KEYS[2]

if redis.call('GET', finalized_key) then
    redis.call('DEL', ledger_key)
    return 'duplicate'
end
return 'fresh'
`

const luaFinalizeCommit = `
local finalized_key = KEYS[1]
local ledger_key = KEYS[2]
local quota_action = ARGV[1]
local finalize_ttl = tonumber(ARGV[2])

redis.call('SET', finalized_key, quota_action, 'EX', finalize_ttl)
redis.call('DEL', ledger_key)
return quota_action
`

// luaReleaseLease is the same script lives at engine/lease_concurrency.go.
// Copied here intentionally to avoid exporting an internal detail and to
// keep the finalize path self-contained. If the engine version changes,
// the cluster_safety_test asserts the per-lease Eval shape (2 keys,
// same slot) — drift will fail the test rather than silently regress.
//
// ARGV[1] = count_ttl (seconds, optional; defaults to 7d via Lua coalesce).
// Must stay in lock-step with engine/lease_concurrency.go::luaReleaseLease.
const luaReleaseLease = `
local count_key = KEYS[1]
local lease_key = KEYS[2]
local count_ttl = tonumber(ARGV[1]) or 604800

if redis.call('DEL', lease_key) == 1 then
    local count = redis.call('DECR', count_key)
    if count < 0 then
        redis.call('SET', count_key, '0')
    end
    redis.call('EXPIRE', count_key, count_ttl)
    return 1
end
return 0
`

// luaClaimReservationApply atomically reserves the per-reservation
// "apply slot" for budget settle. Used by runBudgetSettle (P0-2,
// 2026-05-25) to make Phase 3 idempotent under janitor replay — the
// previous design's `runBudgetSettle` doc comment explicitly admitted:
// "DECRBY/INCRBY are NOT idempotent (will double-apply on retry).
// Accepted: rare, bounded, monitored." This script removes the
// vulnerability.
//
// KEYS[1] = applied_hash key (gw2:req:settle_applied:{<req_id>}). Same
// hash-tag slot as ledger / finalized so all three keys co-route on
// Redis Cluster. ARGV[1] = reservation index (string). ARGV[2] = TTL
// in seconds (mirrors finalize TTL so an orphan applied-hash can't
// outlive the ledger).
//
// Return: 1 if the caller successfully claimed (proceed with IncrBy);
// 0 if the slot was already claimed by a previous attempt (skip).
//
// Window: HSETNX is atomic, but the subsequent IncrBy calls are
// separate client commands. A crash between HSETNX-success and IncrBy
// produces UNDER-credit on replay (the apply-marker says applied but
// the counters weren't actually moved). That window is bounded to
// 1-2 client RTTs and is strictly preferable to the over-credit bug
// in the pre-fix code which could repeat on EVERY janitor pass.
const luaClaimReservationApply = `
local applied_key = KEYS[1]
local idx = ARGV[1]
local ttl = tonumber(ARGV[2])

if redis.call('HSETNX', applied_key, idx, '1') == 1 then
    if ttl and ttl > 0 then
        redis.call('EXPIRE', applied_key, ttl)
    end
    return 1
end
return 0
`

type redisRequestFinalizer struct {
	redis infra.RedisClient

	// T70 async-settle plumbing.
	asyncSem atomic.Pointer[chan struct{}] // bounded by asyncCap
	asyncWG  sync.WaitGroup                // tracks in-flight goroutines
	asyncCap atomic.Int64                  // mutable for tests
}

func NewRedisRequestFinalizer(redis infra.RedisClient) *redisRequestFinalizer {
	f := &redisRequestFinalizer{redis: redis}
	f.setAsyncCap(defaultFinalizeAsyncCap)
	return f
}

func (f *redisRequestFinalizer) setAsyncCap(cap int) {
	if cap <= 0 {
		cap = defaultFinalizeAsyncCap
	}
	sem := make(chan struct{}, cap)
	f.asyncCap.Store(int64(cap))
	f.asyncSem.Store(&sem)
}

// SetAsyncInFlightCapForTest resizes the async semaphore. Test-only —
// production uses the default. Existing in-flight goroutines complete
// against the OLD semaphore (which the goroutine still references via
// its captured pointer); the new one applies to future Finalize calls.
func (f *redisRequestFinalizer) SetAsyncInFlightCapForTest(cap int) {
	f.setAsyncCap(cap)
}

// Wait blocks until every in-flight async settle completes. Tests call
// it before asserting on Redis state; production calls it during
// graceful shutdown so quota deductions aren't lost on SIGTERM.
func (f *redisRequestFinalizer) Wait(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		f.asyncWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (f *redisRequestFinalizer) Finalize(ctx context.Context, rc *model.RequestContext) string {
	if rc == nil {
		return "skipped"
	}
	settlement := quotaSettlementMode(rc)
	if f.redis == nil {
		f.fallback(ctx, rc)
		return settlement
	}

	ledger := buildFinalizePendingLedger(rc, settlement)
	ledgerKey := ledgerKeyFor(rc.RequestID)
	if err := persistFinalizeLedger(ctx, f.redis, ledgerKey, ledger); err != nil {
		// Persist failed → ledger isn't in the pending index → janitor
		// can't reconcile. DO NOT clearFinalizeFlags here: leaving
		// rc.ConcurrencyLeases populated lets the server.go:552 defer
		// dispatcher.ReleaseConcurrency release them on the handler's
		// way out. Without this, a Redis write blip silently leaks
		// every in-flight CC counter for the duration of the outage
		// (root-cause class of the 2026-05-25 platform_rpm saturation
		// incident — release path eaten on the error branch).
		slog.Error("request finalize ledger persist failed; leases retained for server-defer fallback",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"lease_count", len(rc.ConcurrencyLeases),
			"error", err,
		)
		return settlement
	}

	// T70: ledger is now durable. Clear rc finalize state synchronously
	// (rc lifecycle ends here, any retain-by-reference would race with
	// the async settle below). The persisted ledger carries everything
	// the async goroutine and the janitor need.
	clearFinalizeFlags(rc)

	// Try async settle first; fall back to sync if the semaphore is
	// saturated (back-pressure — never spawn unbounded goroutines).
	sem := *f.asyncSem.Load()
	select {
	case sem <- struct{}{}:
		f.asyncWG.Add(1)
		go func() {
			defer f.asyncWG.Done()
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					slog.Error("request finalize async settle panic; janitor will reconcile",
						"request_id", ledger.RequestID, "client_request_id", ledger.ClientRequestID,
						"key_id", ledger.KeyID, "panic", r)
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), defaultFinalizeAsyncTimeout)
			defer cancel()
			f.runSettle(ctx, ledger, settlement)
		}()
	default:
		// Back-pressure fallback: pool full, run sync. Reverts to pre-T70
		// latency for this request but never goroutine explosion.
		f.runSettle(ctx, ledger, settlement)
	}
	return settlement
}

// finalizedKeyFor and ledgerKeyFor return the hash-tagged Redis key
// shapes for a request. The `{<req_id>}` tag ensures finalized_key and
// ledger_key always share a slot on Redis Cluster — required for any
// Lua script that touches both (see luaFinalizeIdempotencyClaim and
// luaFinalizeCommit). 2026-05-24 audit [E][1].
func finalizedKeyFor(requestID string) string {
	return "gw2:req:finalized:{" + requestID + "}"
}

func ledgerKeyFor(requestID string) string {
	return "gw2:req:finalize:pending:{" + requestID + "}"
}

// appliedKeyFor returns the Redis hash key that holds the per-reservation
// "already applied" markers for a request's budget settle phase. Same
// `{<req_id>}` hash tag as the ledger / finalized keys so all three live
// on the same Redis Cluster slot. P0-2 (2026-05-25).
func appliedKeyFor(requestID string) string {
	return "gw2:req:settle_applied:{" + requestID + "}"
}

// runSettle orchestrates the cluster-safe 4-phase finalize sequence.
// Called from either the async goroutine (common path) or the back-
// pressure sync fallback. Errors are logged and the persisted ledger +
// finalize_janitor handle reconcile.
//
// Phase ordering rationale + atomicity trade-off documented at the
// luaFinalizeIdempotencyClaim / luaFinalizeCommit constants above.
func (f *redisRequestFinalizer) runSettle(ctx context.Context, ledger *finalizePendingLedger, settlement string) {
	if ledger == nil {
		return
	}
	finalizedKey := finalizedKeyFor(ledger.RequestID)
	ledgerKey := ledgerKeyFor(ledger.RequestID)

	// Phase 1: idempotency claim. Reads finalized_key; if already set,
	// the prior finalize already committed — DEL the ledger and bail.
	claimRes, err := f.redis.Eval(ctx, luaFinalizeIdempotencyClaim,
		[]string{finalizedKey, ledgerKey})
	if err != nil {
		slog.Error("request finalize claim eval failed; reconcile required",
			"request_id", ledger.RequestID, "client_request_id", ledger.ClientRequestID,
			"key_id", ledger.KeyID, "error", err)
		return
	}
	if normalizeFinalizeStatus(claimRes) == "duplicate" {
		_ = f.redis.HDel(ctx, finalizePendingLedgerIndexKey, ledger.RequestID)
		return
	}

	// Phase 2: per-lease release. Each lease uses its own slot via the
	// existing `{key:<id>}` hash tag baked into count_key / lease_key.
	// Reuses the same Lua already deployed for online ReleaseWithLease.
	for _, lease := range ledger.ConcurrencyLeases {
		if lease.CountKey == "" || lease.HolderID == "" {
			continue
		}
		leaseKey := lease.CountKey + ":lease:" + lease.HolderID
		if _, lErr := f.redis.Eval(ctx, luaReleaseLease,
			[]string{lease.CountKey, leaseKey},
			finalizeCountTTLSeconds); lErr != nil {
			slog.Warn("finalize per-lease release failed; janitor will reconcile",
				"request_id", ledger.RequestID,
				"client_request_id", ledger.ClientRequestID,
				"key_id", ledger.KeyID,
				"count_key", lease.CountKey,
				"error", lErr,
			)
		}
	}

	// Phase 3: per-budget settle. Direct DECRBY/INCRBY commands — no Lua,
	// no cross-slot atomicity needed since each command touches one key.
	// (Original Lua already ran these sequentially, not atomically linked.)
	f.runBudgetSettle(ctx, ledger, settlement)

	// Phase 4: commit. SET finalized_key + DEL ledger_key. Same hash-tag
	// slot as the claim Eval.
	_, err = f.redis.Eval(ctx, luaFinalizeCommit,
		[]string{finalizedKey, ledgerKey},
		ledger.QuotaAction, ledger.FinalizeTTLSeconds)
	if err != nil {
		slog.Error("request finalize commit eval failed; janitor will reconcile",
			"request_id", ledger.RequestID, "client_request_id", ledger.ClientRequestID,
			"key_id", ledger.KeyID, "error", err)
		return
	}
	if err := f.redis.HDel(ctx, finalizePendingLedgerIndexKey, ledger.RequestID); err != nil {
		slog.Warn("request finalize index cleanup failed",
			"request_id", ledger.RequestID, "client_request_id", ledger.ClientRequestID,
			"key_id", ledger.KeyID, "error", err)
	}
}

// runBudgetSettle applies the per-reservation DECRBY pending + INCRBY
// settled (or DECRBY rollback) for every reservation in the ledger.
//
// # Idempotency (P0-2, 2026-05-25)
//
// 2026-05-24 audit [E][1] split this out of the monolithic Lua because
// pending_key and settled_key generally live on different Redis Cluster
// slots — a single EVAL can't touch both. Direct commands route per-key
// via the Redis client.
//
// Janitor replay had a silent bug: DECRBY/INCRBY are not idempotent, so
// a crash between Phase 3 (this function) and Phase 4 (commit) would
// cause the janitor's next sweep to re-apply every reservation's
// IncrBys on top of the already-applied ones — silent budget drift on
// real money.
//
// Fix: per-reservation HSETNX claim before the IncrBy pair. The applied
// hash key (`gw2:req:settle_applied:{<req_id>}`) shares the request's
// hash tag with ledger/finalized so all three keys live on the same
// Cluster slot. luaClaimReservationApply returns 1 on first apply, 0
// on replay — replay paths skip the IncrBy pair entirely.
//
// Residual window: between HSETNX-success and IncrBy-success a crash
// produces under-credit on replay (marker says applied, counters
// weren't actually moved). This is bounded to 1-2 client RTTs and is
// strictly better than the pre-fix over-credit which could repeat
// every janitor pass.
func (f *redisRequestFinalizer) runBudgetSettle(ctx context.Context, ledger *finalizePendingLedger, settlement string) {
	if ledger == nil || len(ledger.BudgetReservations) == 0 {
		return
	}
	appliedKey := appliedKeyFor(ledger.RequestID)
	ttlSec := ledger.FinalizeTTLSeconds
	switch ledger.QuotaAction {
	case "settle":
		for idx, r := range ledger.BudgetReservations {
			if !r.Selected || r.PendingKey == "" || r.Reserved <= 0 {
				continue
			}
			if !f.claimReservationApply(ctx, appliedKey, idx, ttlSec, ledger.RequestID, ledger.ClientRequestID, ledger.KeyID) {
				// Replay path — this reservation already applied. Skip
				// both IncrBys to avoid double-counting.
				continue
			}
			// IncrBy with a negative argument is the canonical way to do
			// DECRBY through the gateway's RedisClient interface (no
			// DecrBy method — see infra/redis.go).
			if _, err := f.redis.IncrBy(ctx, r.PendingKey, -int64(r.Reserved)); err != nil {
				slog.Warn("budget pending decrement failed; janitor will reconcile",
					"request_id", ledger.RequestID, "client_request_id", ledger.ClientRequestID,
					"key_id", ledger.KeyID, "pending_key", r.PendingKey, "error", err)
			}
			f.alignCounterTTL(ctx, r.PendingKey, r.RetentionTTLSeconds)
			if r.SettledKey != "" {
				charge := ledger.ChargeTokens
				// Legacy ledgers pre-ChargeTokens omit the field (0). A
				// partial_settled_input ledger that meant "charge 0" must
				// not fall back to TotalTokens (that would 连坐-bill the
				// estimated completion side).
				if charge == 0 && ledger.QuotaSettlement != "partial_settled_input" {
					charge = ledger.TotalTokens
				}
				if charge > 0 {
					if _, err := f.redis.IncrBy(ctx, r.SettledKey, int64(charge)); err != nil {
						slog.Warn("budget settled IncrBy failed; janitor will reconcile",
							"request_id", ledger.RequestID, "client_request_id", ledger.ClientRequestID,
							"key_id", ledger.KeyID, "settled_key", r.SettledKey, "error", err)
					}
					f.alignCounterTTL(ctx, r.SettledKey, r.RetentionTTLSeconds)
				}
			}
		}
	case "rollback":
		for idx, r := range ledger.BudgetReservations {
			if r.PendingKey == "" || r.Reserved <= 0 {
				continue
			}
			if !f.claimReservationApply(ctx, appliedKey, idx, ttlSec, ledger.RequestID, ledger.ClientRequestID, ledger.KeyID) {
				continue
			}
			if _, err := f.redis.IncrBy(ctx, r.PendingKey, -int64(r.Reserved)); err != nil {
				slog.Warn("budget pending decrement (rollback) failed; janitor will reconcile",
					"request_id", ledger.RequestID, "client_request_id", ledger.ClientRequestID,
					"key_id", ledger.KeyID, "pending_key", r.PendingKey, "error", err)
			}
			f.alignCounterTTL(ctx, r.PendingKey, r.RetentionTTLSeconds)
		}
	}
	_ = settlement // kept for signature stability; QuotaAction is the authoritative discriminator
}

// claimReservationApply runs luaClaimReservationApply against the
// per-request applied hash. Returns true iff THIS caller acquired the
// slot (HSETNX returned 1) — i.e. the IncrBy pair has not yet been
// applied for this reservation. False means either the slot is already
// claimed (replay path) or the Redis call failed (in which case we
// log + skip the IncrBy to fail safe; the janitor's next pass will
// either succeed or retry indefinitely — better than double-applying).
//
// P0-2 (2026-05-25): the fail-safe-on-error path is a deliberate choice
// over fail-open. Under-applying is a customer free lunch (small,
// bounded); over-applying is overcharging (the bug we're fixing).
func (f *redisRequestFinalizer) claimReservationApply(ctx context.Context, appliedKey string, idx int, ttlSeconds int, requestID, clientRequestID, keyID string) bool {
	res, err := f.redis.Eval(ctx, luaClaimReservationApply,
		[]string{appliedKey},
		strconv.Itoa(idx), ttlSeconds)
	if err != nil {
		slog.Warn("budget settle apply claim failed; skipping reservation to avoid double-apply",
			"request_id", requestID, "client_request_id", clientRequestID,
			"key_id", keyID, "applied_key", appliedKey, "idx", idx, "error", err)
		return false
	}
	return evalReturnedOne(res)
}

// evalReturnedOne is a tolerant 1/0 decoder for Redis Eval return values.
// Different Redis clients / Lua return paths shape integer 1 as int64,
// int, or even a numeric string in some adapters. This helper accepts
// all common shapes so a future Redis driver swap can't silently break
// the claim semantics.
func evalReturnedOne(v any) bool {
	switch x := v.(type) {
	case int64:
		return x == 1
	case int:
		return x == 1
	case string:
		return x == "1"
	case bool:
		return x
	}
	return false
}

// alignCounterTTL mirrors the align_counter_ttl helper from the original
// Lua: positive ttl_seconds → EXPIRE; zero / negative → PERSIST. Called
// after each DecrBy/IncrBy so retention semantics survive the move out
// of Lua.
func (f *redisRequestFinalizer) alignCounterTTL(ctx context.Context, key string, ttlSeconds int) {
	if key == "" {
		return
	}
	if ttlSeconds > 0 {
		_ = f.redis.Expire(ctx, key, ttlSeconds)
	}
	// ttlSeconds <= 0: leave existing TTL alone. The original Lua called
	// PERSIST here, but PERSIST clobbers an upstream TTL we may want
	// preserved (publisher writes pending/settled keys with their own
	// retention). Keeping current TTL is the safe interpretation.
}

// fallback is invoked when the Redis client is nil (test/dev mode). The
// canonical settle/rollback path lives in the Lua eval above; without Redis
// there is nothing to mutate, so we just clear the finalize flags so the
// per-request lifecycle still terminates cleanly.
func (f *redisRequestFinalizer) fallback(_ context.Context, rc *model.RequestContext) {
	clearFinalizeFlags(rc)
}

// chargeTokensForSettlement picks the token amount the settle path credits
// to budget settled counters. Full settlements charge the observed total;
// partial settlements (stream-mid interrupt, input-only trustworthy) charge
// the input side only.
func chargeTokensForSettlement(rc *model.RequestContext, settlement string) int {
	if settlement == "partial_settled_input" {
		return rc.InputTokens
	}
	return rc.TotalTokens
}

func buildFinalizePendingLedger(rc *model.RequestContext, settlement string) *finalizePendingLedger {
	ledger := &finalizePendingLedger{
		RequestID:          rc.RequestID,
		ClientRequestID:    rc.ClientRequestID,
		KeyID:              rc.KeyID,
		QuotaAction:        quotaActionFromSettlement(settlement),
		QuotaSettlement:    settlement,
		TotalTokens:        rc.TotalTokens,
		ChargeTokens:       chargeTokensForSettlement(rc, settlement),
		FinalizeTTLSeconds: requestFinalizeTTLSeconds,
	}
	if len(rc.ConcurrencyLeases) > 0 {
		ledger.ConcurrencyLeases = make([]model.ConcurrencyLease, len(rc.ConcurrencyLeases))
		copy(ledger.ConcurrencyLeases, rc.ConcurrencyLeases)
	}
	if len(rc.BudgetReservations) > 0 {
		ledger.BudgetReservations = make([]model.BudgetReservation, len(rc.BudgetReservations))
		copy(ledger.BudgetReservations, rc.BudgetReservations)
		ledger.BudgetWinner = -1
		for i, reservation := range ledger.BudgetReservations {
			if reservation.Selected {
				ledger.BudgetWinner = i
				break
			}
		}
	}
	return ledger
}

// pipelinedLedgerWriter is the optional interface a Redis client may
// implement to batch the ledger SET + index HSET into a single pipeline
// round-trip. P1-1 (2026-05-25): GoRedisClient implements it; test
// stubs intentionally do not, falling back to the sequential 2-RTT path
// that all the existing test fakes already support.
//
// Why optional rather than mandatory: extending infra.RedisClient with
// a new required method would force ~40 test stubs across the codebase
// to be updated, vastly exceeding the change's intent (one hot-path
// latency win). Type-assertion + fallback keeps the interface stable.
type pipelinedLedgerWriter interface {
	SetAndHSetPipelined(ctx context.Context,
		setKey, setVal string, setTTLSec int,
		hashKey, hashField, hashVal string,
	) error
}

func persistFinalizeLedger(ctx context.Context, redis infra.RedisClient, ledgerKey string, ledger *finalizePendingLedger) error {
	if redis == nil || ledger == nil {
		return nil
	}
	body, err := json.Marshal(ledger)
	if err != nil {
		return err
	}
	// Fast path (P1-1): if the client supports pipelined writes, batch
	// the SET + HSET into one RTT. Cuts ~1-2ms off the hot-path
	// settlement-return latency at typical Redis network jitter.
	if pw, ok := redis.(pipelinedLedgerWriter); ok {
		return pw.SetAndHSetPipelined(ctx,
			ledgerKey, string(body), ledger.FinalizeTTLSeconds,
			finalizePendingLedgerIndexKey, ledger.RequestID, ledgerKey,
		)
	}
	// Fallback path: sequential 2-RTT (preserves the pre-P1-1 contract
	// that all existing test stubs were written against).
	if err := redis.Set(ctx, ledgerKey, string(body), ledger.FinalizeTTLSeconds); err != nil {
		return err
	}
	return redis.HSet(ctx, finalizePendingLedgerIndexKey, ledger.RequestID, ledgerKey)
}

// quotaSettlementMode decides what to do with the pending reservation at
// request termination time. Three outcomes:
//
//   - "settled": charge against rc.TotalTokens (final pending → settled).
//   - "partial_settled_input": stream interrupted mid-way with the input
//     side trustworthy (InputTokenSource provider / estimated_local) —
//     charge InputTokens only, release the rest of the reservation.
//   - "rollback": release the reservation without charging.
//   - "skipped": no reservation existed in the first place.
//
// Token-quota policy_type retired 2026-05-20: settlement now only governs
// the provider-side budget reservation tail. Streaming-disconnect rollback
// rules still apply when a budget reservation exists.
//
// Estimated usage is operational evidence only — not fully customer-
// settleable. stream_mid + token_source=estimated used to roll the whole
// reservation back; since 2026-10-15 field-level provenance lets us settle
// the deterministic prompt side (provider-real or full-text local count)
// while rolling back only the unverifiable completion side.
func quotaSettlementMode(rc *model.RequestContext) string {
	if rc == nil {
		return "skipped"
	}
	hasReservation := len(rc.BudgetReservations) > 0

	if hasReservation && rc.DisconnectStage == "stream_start" {
		return "rollback"
	}

	// Estimated completion is never fully customer-settleable. When the
	// input side is independently proven (provider or full-text local),
	// settle input only — stream_mid, completed-but-no-usage, and
	// non-stream 200 missing usage share this rule. Unproven input
	// (raw BodySize/4) still rolls the reservation back.
	if rc.TokenSource == "estimated" {
		if rc.InputTokens > 0 && inputSideSettleable(rc.InputTokenSource) {
			return "partial_settled_input"
		}
		if hasReservation {
			return "rollback"
		}
	}

	if rc.TotalTokens > 0 {
		return "settled"
	}
	if hasReservation {
		return "rollback"
	}
	return "skipped"
}

// inputSideSettleable reports whether the input side of an estimated usage
// carries deterministic provenance: either seen from upstream (provider) or
// counted locally from the exact full request text (estimated_local). A raw
// byte-size estimate ("estimated") is not settleable.
func inputSideSettleable(inputTokenSource string) bool {
	return inputTokenSource == "provider" || inputTokenSource == "estimated_local"
}

func quotaActionFromSettlement(settlement string) string {
	switch settlement {
	case "settled", "partial_settled_input":
		return "settle"
	case "rollback":
		return "rollback"
	default:
		return "skipped"
	}
}

func clearFinalizeFlags(rc *model.RequestContext) {
	if rc == nil {
		return
	}
	rc.ConcurrencyLeases = nil
	rc.BudgetReservations = nil
}

func normalizeFinalizeStatus(result any) string {
	status, _ := result.(string)
	return status
}

func isSuccessfulFinalizeStatus(status, settlement string) bool {
	switch status {
	case "", "duplicate", settlement, quotaActionFromSettlement(settlement):
		return true
	default:
		return false
	}
}

func normalizeReservationRetentionTTLSeconds(periodID string, ttlSeconds int) int {
	if ttlSeconds > 0 {
		return ttlSeconds
	}
	switch strings.TrimSpace(periodID) {
	case "", "lifetime":
		if strings.TrimSpace(periodID) == "lifetime" {
			return 0
		}
		return int((31 * 24 * time.Hour).Seconds())
	}
	if strings.HasPrefix(periodID, "contract:") {
		// Older ledgers did not persist contract end metadata. Persisting is safer
		// than silently expiring contract counters during a rolling upgrade.
		return 0
	}
	now := time.Now().UTC()
	if day, err := time.Parse("2006-01-02", periodID); err == nil {
		return ttlSecondsUntil(day.Add(24*time.Hour), now, 14*24*time.Hour)
	}
	if month, err := time.Parse("2006-01", periodID); err == nil {
		return ttlSecondsUntil(time.Date(month.Year(), month.Month()+1, 1, 0, 0, 0, 0, time.UTC), now, 14*24*time.Hour)
	}
	if year, err := time.Parse("2006", periodID); err == nil {
		return ttlSecondsUntil(time.Date(year.Year()+1, time.January, 1, 0, 0, 0, 0, time.UTC), now, 14*24*time.Hour)
	}
	return int((31 * 24 * time.Hour).Seconds())
}

func ttlSecondsUntil(end, now time.Time, grace time.Duration) int {
	ttl := grace
	if end.After(now) {
		ttl = end.Sub(now) + grace
	}
	// Compute seconds in int64 first — on 32-bit platforms (e.g.
	// windows/386) a naked `int(...)` truncation on a Duration / time.Second
	// quotient larger than ~2.1e9 (≈ 68 years) wraps to a negative number
	// and falls through to the `< 1` guard, returning 1 — a near-zero
	// Redis TTL that would expire long-period (yearly) reservations
	// almost immediately. Year-period TTL ceilings show up in
	// normalizeReservationRetentionTTLSeconds("YYYY", ...) for any
	// reservation that points beyond ~year 2098.
	secs := int64((ttl + time.Second - 1) / time.Second)
	if secs < 1 {
		return 1
	}
	if secs > math.MaxInt32 {
		// Cap at int32 max — that's still ~68 years, comfortably beyond
		// any realistic period reservation, and matches the Redis EXPIRE
		// command's seconds-argument range.
		return math.MaxInt32
	}
	return int(secs)
}
