package auth

import (
	"context"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// RateLimitAdmissionRequest is the normalized input for rate-limit evaluators.
type RateLimitAdmissionRequest struct {
	RequestContext *model.RequestContext
	Policies       []model.EffectivePolicy
	Estimated      int
	WindowMillis   int64
}

// RateLimitAdmissionResult captures the outcome of one rate-limit evaluator pass.
type RateLimitAdmissionResult struct {
	Reservations []model.RateLimitReservation
	Decisions    []model.PolicyDecision
}

// RateLimitAdmissionEvaluator enforces rate-limit policies in a fixed window.
type RateLimitAdmissionEvaluator interface {
	Name() string
	Supports(policy model.EffectivePolicy) bool
	EvaluateRateLimit(ctx context.Context, req RateLimitAdmissionRequest) (*RateLimitAdmissionResult, error)
}

// ConcurrencyAdmissionRequest is the normalized input for concurrency evaluators.
type ConcurrencyAdmissionRequest struct {
	RequestContext *model.RequestContext
	Policies       []model.EffectivePolicy
}

// ConcurrencyAdmissionResult captures the outcome of one concurrency evaluator pass.
type ConcurrencyAdmissionResult struct {
	Leases    []model.ConcurrencyLease
	Decisions []model.PolicyDecision
}

// ConcurrencyAdmissionEvaluator acquires lease-based concurrency slots.
type ConcurrencyAdmissionEvaluator interface {
	Name() string
	Supports(policy model.EffectivePolicy) bool
	EvaluateConcurrency(ctx context.Context, req ConcurrencyAdmissionRequest) (*ConcurrencyAdmissionResult, error)
}

// BudgetAdmissionRequest is the normalized input for provider-side budget evaluators.
type BudgetAdmissionRequest struct {
	RequestContext *model.RequestContext
	Plan           model.AttemptPlan
	Policies       []model.EffectivePolicy
	Reserved       int
}

// BudgetAdmissionResult captures the outcome of one budget evaluator pass.
type BudgetAdmissionResult struct {
	Reservations []model.BudgetReservation
	Decisions    []model.PolicyDecision
}

// BudgetAdmissionEvaluator enforces provider/account-side accumulated budgets.
type BudgetAdmissionEvaluator interface {
	Name() string
	Supports(policy model.EffectivePolicy) bool
	EvaluateBudget(ctx context.Context, req BudgetAdmissionRequest) (*BudgetAdmissionResult, error)
}

// PolicyEvaluatorRegistry is the internal extension point for policy execution.
// The auth chain still registers AdmissionCheckers, while checker implementations
// delegate to evaluators chosen from this registry.
//
// Token-quota policy_type retired 2026-05-20: the gateway no longer enforces
// cumulative token quota. Balance lives on the publisher / control-plane side
// and reaches the gateway via the `gw:key_balance` flag consumed by BalanceGate.
type PolicyEvaluatorRegistry struct {
	rateLimitAdmission   []RateLimitAdmissionEvaluator
	concurrencyAdmission []ConcurrencyAdmissionEvaluator
	budgetAdmission      []BudgetAdmissionEvaluator
}

func NewPolicyEvaluatorRegistry() *PolicyEvaluatorRegistry {
	return &PolicyEvaluatorRegistry{}
}

func (r *PolicyEvaluatorRegistry) RegisterRateLimitAdmission(e RateLimitAdmissionEvaluator) {
	if r == nil || e == nil {
		return
	}
	r.rateLimitAdmission = append(r.rateLimitAdmission, e)
}

func (r *PolicyEvaluatorRegistry) RegisterConcurrencyAdmission(e ConcurrencyAdmissionEvaluator) {
	if r == nil || e == nil {
		return
	}
	r.concurrencyAdmission = append(r.concurrencyAdmission, e)
}

func (r *PolicyEvaluatorRegistry) RegisterBudgetAdmission(e BudgetAdmissionEvaluator) {
	if r == nil || e == nil {
		return
	}
	r.budgetAdmission = append(r.budgetAdmission, e)
}

func (r *PolicyEvaluatorRegistry) FindRateLimitAdmissionEvaluator(policies []model.EffectivePolicy) RateLimitAdmissionEvaluator {
	if r == nil || len(policies) == 0 {
		return nil
	}
	for _, evaluator := range r.rateLimitAdmission {
		if supportsAllPolicies(evaluator, policies) {
			return evaluator
		}
	}
	return nil
}

func (r *PolicyEvaluatorRegistry) FindConcurrencyAdmissionEvaluator(policies []model.EffectivePolicy) ConcurrencyAdmissionEvaluator {
	if r == nil || len(policies) == 0 {
		return nil
	}
	for _, evaluator := range r.concurrencyAdmission {
		if supportsAllPolicies(evaluator, policies) {
			return evaluator
		}
	}
	return nil
}

func (r *PolicyEvaluatorRegistry) FindBudgetAdmissionEvaluator(policies []model.EffectivePolicy) BudgetAdmissionEvaluator {
	if r == nil || len(policies) == 0 {
		return nil
	}
	for _, evaluator := range r.budgetAdmission {
		if supportsAllPolicies(evaluator, policies) {
			return evaluator
		}
	}
	return nil
}

type policySupporter interface {
	Supports(policy model.EffectivePolicy) bool
}

func supportsAllPolicies[T policySupporter](evaluator T, policies []model.EffectivePolicy) bool {
	for _, policy := range policies {
		if !evaluator.Supports(policy) {
			return false
		}
	}
	return true
}

// DefaultPolicyEvaluatorRegistry returns a registry with the canonical
// runtime evaluators wired up (rate_limit / concurrency / budget).
//
// `concurrency` is optional — pass nil to leave the concurrency evaluator
// unregistered (e.g. for unit tests that don't exercise concurrency).
//
// The `emitter` parameter is reserved for evaluator-internal observability
// hooks (currently unused; was consumed by the retired quota evaluator).
func DefaultPolicyEvaluatorRegistry(redis infra.RedisClient, _ observe.EventEmitter, concurrency engine.ConcurrencyLimiter) *PolicyEvaluatorRegistry {
	registry := NewPolicyEvaluatorRegistry()
	registry.RegisterRateLimitAdmission(newRedisRateLimitPolicyEvaluator(redis))
	registry.RegisterBudgetAdmission(newRedisBudgetPolicyEvaluator(redis))
	if concurrency != nil {
		registry.RegisterConcurrencyAdmission(newRedisConcurrencyPolicyEvaluator(concurrency))
	}
	return registry
}
