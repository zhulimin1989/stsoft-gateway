package auth

import (
	"context"
	"fmt"
	"time"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// luaBudgetReserve performs a pending+settled budget check and increments the
// pending counter atomically. It mirrors the inner `mode == 'budget'` branch of
// the legacy combined_provider_gate Lua but is addressable by evaluator-level
// (pending_key, settled_key, limit, incr) tuples.
//
// 2026-05-27 cluster-compat: this script now runs PER POLICY (one EVAL
// per policy). The previous "combined" multi-policy form built KEYS
// with 2N entries; on Redis Cluster different policies' pending/settled
// keys hashed to different slots and the combined EVAL tripped
// CROSSSLOT. Per-policy EVAL plus hashtag pinning via pinSlotHashtag
// (see rate_limit_policy_evaluator.go) guarantees pending+settled for
// one policy share a slot.
//
// KEYS[1] = pending_key (slot-pinned)
// KEYS[2] = settled_key (slot-pinned, same hashtag as pending_key)
// ARGV[1] = limit
// ARGV[2] = incr
// ARGV[3] = ttl_seconds
//
// Returns {1, 0, 0, 0} on pass.
// Returns {0, 1, pending, settled} on reject (the "1" was the policy
// index in the combined script; preserved as 1 for compatibility with
// callers that key off positional shape — kept simple since we only
// EVAL one policy at a time).
//
// Atomicity note (cluster-compat trade-off): per-policy EVAL means
// rejection of budget policy K does NOT roll back the pending increments
// applied to policies 1..K-1 in the same request. Pre-fix combined Lua
// gave all-or-nothing across policies. The over-reserve here is bounded
// to Reserved per policy and is reconciled at finalize (rollback) /
// janitor sweep. We accept the over-reserve for now in exchange for
// Cluster compatibility — see luaRateLimitWindow for the symmetric
// reasoning.
const luaBudgetReserve = `
local pending_key = KEYS[1]
local settled_key = KEYS[2]
local limit       = tonumber(ARGV[1])
local incr        = tonumber(ARGV[2])
local ttl_seconds = tonumber(ARGV[3] or '0')

local function align_counter_ttl(key, ttl)
    if key == '' then
        return
    end
    if ttl > 0 then
        redis.call('EXPIRE', key, ttl)
    else
        redis.call('PERSIST', key)
    end
end

if limit <= 0 then
    return {1, 0, 0, 0}
end

local pending = tonumber(redis.call('GET', pending_key) or '0')
local settled = tonumber(redis.call('GET', settled_key) or '0')
if pending + settled + incr > limit then
    return {0, 1, pending, settled}
end
if incr > 0 then
    redis.call('INCRBY', pending_key, incr)
    align_counter_ttl(pending_key, ttl_seconds)
    align_counter_ttl(settled_key, ttl_seconds)
end
return {1, 0, 0, 0}
`

// redisBudgetPolicyEvaluator implements BudgetAdmissionEvaluator on top of Redis.
// Provider-side controllers can call this directly; the legacy
// CombinedProviderGate continues to wrap it for now.
type redisBudgetPolicyEvaluator struct {
	redis infra.RedisClient
}

func newRedisBudgetPolicyEvaluator(redis infra.RedisClient) *redisBudgetPolicyEvaluator {
	return &redisBudgetPolicyEvaluator{redis: redis}
}

func (e *redisBudgetPolicyEvaluator) Name() string { return "redis_budget_policy_evaluator" }

func (e *redisBudgetPolicyEvaluator) Supports(policy model.EffectivePolicy) bool {
	if policy.PolicyType != "budget" {
		return false
	}
	if policy.Unlimited || policy.LimitValue <= 0 {
		return false
	}
	if policy.RuntimeKeys.PendingKey == "" || policy.RuntimeKeys.SettledKey == "" {
		return false
	}
	return true
}

func (e *redisBudgetPolicyEvaluator) EvaluateBudget(ctx context.Context, req BudgetAdmissionRequest) (*BudgetAdmissionResult, error) {
	result := &BudgetAdmissionResult{}
	if len(req.Policies) == 0 || e.redis == nil {
		return result, nil
	}
	if req.Reserved <= 0 {
		req.Reserved = 1
	}

	now := time.Now().UTC()
	decisions := make([]model.PolicyDecision, 0, len(req.Policies))
	reservations := make([]model.BudgetReservation, 0, len(req.Policies))

	// 2026-05-27 cluster-compat: EVAL per policy. Pre-fix code batched
	// N policies into one EVAL with 2N keys, which on Redis Cluster
	// tripped CROSSSLOT (different policies → different scope_ids →
	// different hash slots). Per-policy EVAL with hashtag pinning
	// (pinSlotHashtag) co-locates pending+settled for one policy in the
	// same slot. See luaBudgetReserve comments for the partial-failure
	// atomicity trade-off.
	for i, policy := range req.Policies {
		// Tag picks policy_id so pending+settled for THIS policy share
		// one hashtag. Falling back to scope_id is unnecessary — policy_id
		// is required and unique per policy.
		tag := policy.PolicyID
		if tag == "" {
			tag = policy.ScopeID
		}
		pendingKey := pinSlotHashtag(tag, policy.RuntimeKeys.PendingKey)
		settledKey := pinSlotHashtag(tag, policy.RuntimeKeys.SettledKey)
		ttl := model.PolicyRetentionTTLSeconds(policy, now)
		args := []any{policy.LimitValue, req.Reserved, ttl}

		raw, err := e.redis.Eval(ctx, luaBudgetReserve, []string{pendingKey, settledKey}, args...)
		if err != nil {
			return result, err
		}
		values, ok := raw.([]any)
		if !ok || len(values) < 1 {
			return result, fmt.Errorf("unexpected budget eval result")
		}

		if engine.ToInt64(values[0]) == 0 {
			// Reject: synthesize decisions[] up to and including this
			// failed policy. Earlier policies that already passed had
			// their pending keys incremented — finalize/janitor will
			// reconcile if the request is ultimately rejected upstream.
			pending := int64(0)
			settled := int64(0)
			if len(values) >= 3 {
				pending = engine.ToInt64(values[2])
			}
			if len(values) >= 4 {
				settled = engine.ToInt64(values[3])
			}
			decisions = append(decisions, model.PolicyDecision{
				PolicyID:        policy.PolicyID,
				PolicyType:      policy.PolicyType,
				ControlSemantic: policy.ControlSemantic,
				LimitValue:      policy.LimitValue,
				Result:          "reject",
				DecisionBasis:   "budget_exceeded",
				UsedBefore:      pending + settled,
				UsedAfter:       pending + settled + int64(req.Reserved),
				AdditionalContext: map[string]any{
					"pending": pending,
					"settled": settled,
				},
			})
			result.Decisions = decisions
			result.Reservations = reservations // keep already-applied for rollback
			return result, fmt.Errorf("budget evaluator: over budget (policy %s, index %d)", policy.PolicyID, i)
		}

		reservations = append(reservations, model.BudgetReservation{
			PolicyID:            policy.PolicyID,
			Scope:               policy.Scope,
			ScopeID:             policy.ScopeID,
			Metric:              policy.Metric,
			PeriodID:            policy.PeriodID,
			RetentionTTLSeconds: ttl,
			PendingKey:          pendingKey,
			SettledKey:          settledKey,
			Reserved:            req.Reserved,
		})
		decisions = append(decisions, model.PolicyDecision{
			PolicyID:        policy.PolicyID,
			PolicyType:      policy.PolicyType,
			ControlSemantic: policy.ControlSemantic,
			LimitValue:      policy.LimitValue,
			Result:          "pass",
		})
	}

	result.Reservations = reservations
	result.Decisions = decisions
	return result, nil
}
