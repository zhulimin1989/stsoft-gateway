package auth

import (
	"context"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

// redisConcurrencyPolicyEvaluator implements ConcurrencyAdmissionEvaluator on top of
// engine.LeaseConcurrency (lease-aware counter — see lease_concurrency.go).
//
// It is the canonical concurrency evaluator the registry now points at; the
// legacy ConcurrencyChecker / StreamConcurrencyChecker have been deleted as
// part of the unified Policy refactor.
//
// #51-5 / #63 2026-05-26: limiter type tightened from
// engine.ConcurrencyLimiter (basic Acquire/Release) to
// engine.LeaseConcurrency (lease-aware). The basic interface's plain
// Acquire path doesn't create a lease key; finalize.luaReleaseLease
// then can't release the slot (DEL returns 0 → guards out the DECR),
// leaking count_key for the lease janitor to eventually reconcile.
// Pre-fix the evaluator silently accepted a non-lease limiter at
// construction and produced unrelease-able ConcurrencyLease records;
// post-fix it panics at construction so the bad wiring fails at
// startup rather than silently leaking in production.
type redisConcurrencyPolicyEvaluator struct {
	limiter engine.LeaseConcurrency
}

// newRedisConcurrencyPolicyEvaluator requires a LeaseConcurrency-
// capable limiter. nil is accepted (no-op shape for tests that only
// exercise the Supports / empty-policies paths).
//
// Panics when a non-nil limiter doesn't satisfy LeaseConcurrency —
// see the type doc above for why. Failing fast at construction
// prevents the latent leak in production wiring.
func newRedisConcurrencyPolicyEvaluator(limiter engine.ConcurrencyLimiter) *redisConcurrencyPolicyEvaluator {
	if limiter == nil {
		return &redisConcurrencyPolicyEvaluator{limiter: nil}
	}
	leaseLimiter, ok := limiter.(engine.LeaseConcurrency)
	if !ok {
		panic("auth: concurrency policy evaluator requires engine.LeaseConcurrency; " +
			"plain Acquire path leaks count_key because finalize uses luaReleaseLease which needs a lease key. #51-5")
	}
	return &redisConcurrencyPolicyEvaluator{limiter: leaseLimiter}
}

func (e *redisConcurrencyPolicyEvaluator) Name() string {
	return "redis_concurrency_policy_evaluator"
}

func (e *redisConcurrencyPolicyEvaluator) Supports(policy model.EffectivePolicy) bool {
	return isConcurrencyEffectivePolicy(policy)
}

func (e *redisConcurrencyPolicyEvaluator) EvaluateConcurrency(ctx context.Context, req ConcurrencyAdmissionRequest) (*ConcurrencyAdmissionResult, error) {
	result := &ConcurrencyAdmissionResult{}
	if len(req.Policies) == 0 || e.limiter == nil || req.RequestContext == nil {
		return result, nil
	}
	holderID := req.RequestContext.RequestID

	for _, policy := range req.Policies {
		// Balance-based dynamic CC cap removed 2026-05-14 (B7): gateway no
		// longer holds tenant balance / cost-per-call snapshots, so the
		// concurrency limit is taken at face value from the policy.
		effectiveLimit := int(policy.LimitValue)
		decision := model.PolicyDecision{
			PolicyID:        policy.PolicyID,
			PolicyType:      policy.PolicyType,
			ControlSemantic: policy.ControlSemantic,
			LimitValue:      policy.LimitValue,
			Result:          "pass",
		}
		// #51-5 / #63: lease-required path (only path now — constructor
		// rejects non-lease limiters). Pre-fix had an else branch that
		// fell back to plain Acquire, but the resulting ConcurrencyLease
		// records were not releasable by finalize.luaReleaseLease and
		// leaked count_key. Constructor guard removes the bug surface.
		_, err := e.limiter.AcquireWithLease(ctx, policy.RuntimeKeys.CountKey, holderID, effectiveLimit)
		if err == nil {
			// Heartbeat keeps the policy-level lease alive for
			// long streams (lease TTL default 120s < stream timeout).
			if leaseLim, ok := e.limiter.(engine.LeaseConcurrency); ok {
				engine.StartLeaseHeartbeat(ctx, leaseLim, policy.RuntimeKeys.CountKey, holderID)
			}
		}
		if err == engine.ErrConcurrencyExceeded {
			decision.Result = "reject"
			decision.DecisionBasis = "concurrency_exceeded"
			result.Decisions = append(result.Decisions, decision)
			return result, model.ErrConcurrencyExceeded
		}
		if err != nil {
			// fail-open: skip this policy without aborting subsequent ones
			decision.Result = "pass_fail_open"
			decision.DecisionBasis = "redis_error_fail_open"
			result.Decisions = append(result.Decisions, decision)
			continue
		}
		result.Leases = append(result.Leases, model.ConcurrencyLease{
			PolicyID: policy.PolicyID,
			Scope:    policy.Scope,
			ScopeID:  policy.ScopeID,
			Metric:   policy.Metric,
			CountKey: policy.RuntimeKeys.CountKey,
			LeaseKey: policy.RuntimeKeys.LeaseKey,
			HolderID: holderID,
			LeaseTTL: policy.Meta["lease_ttl"],
		})
		result.Decisions = append(result.Decisions, decision)
	}
	return result, nil
}
