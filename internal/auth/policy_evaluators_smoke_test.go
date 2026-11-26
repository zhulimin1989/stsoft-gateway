package auth

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestRateLimitEvaluator_Supports(t *testing.T) {
	e := newRedisRateLimitPolicyEvaluator(nil)
	good := model.EffectivePolicy{
		PolicyType:  "rate_limit",
		Metric:      "rpm",
		LimitValue:  60,
		Window:      "60s",
		RuntimeKeys: model.PolicyRuntimeKeys{CountKey: "gw2:rl:key:k1:rpm:1m:0"},
	}
	if !e.Supports(good) {
		t.Fatalf("rate_limit policy should be supported")
	}
	if e.Supports(model.EffectivePolicy{PolicyType: "quota"}) {
		t.Fatalf("quota policy must not match rate_limit evaluator")
	}
}

func TestRateLimitEvaluator_NoPoliciesIsNoop(t *testing.T) {
	e := newRedisRateLimitPolicyEvaluator(nil)
	res, err := e.EvaluateRateLimit(context.Background(), RateLimitAdmissionRequest{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res == nil || len(res.Reservations) != 0 || len(res.Decisions) != 0 {
		t.Fatalf("expected empty result, got %+v", res)
	}
}

func TestConcurrencyEvaluator_Supports(t *testing.T) {
	e := newRedisConcurrencyPolicyEvaluator(nil)
	good := model.EffectivePolicy{
		PolicyType:  "concurrency",
		Metric:      "cc",
		LimitValue:  10,
		RuntimeKeys: model.PolicyRuntimeKeys{CountKey: "gw2:cc:provider:openai:cc:count"},
	}
	if !e.Supports(good) {
		t.Fatalf("concurrency policy should be supported")
	}
	if e.Supports(model.EffectivePolicy{PolicyType: "rate_limit", Metric: "rpm"}) {
		t.Fatalf("rate_limit policy must not match concurrency evaluator")
	}
}

func TestConcurrencyEvaluator_NoPoliciesIsNoop(t *testing.T) {
	e := newRedisConcurrencyPolicyEvaluator(nil)
	res, err := e.EvaluateConcurrency(context.Background(), ConcurrencyAdmissionRequest{
		RequestContext: model.NewRequestContext(60000),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res == nil || len(res.Leases) != 0 {
		t.Fatalf("expected empty result, got %+v", res)
	}
}

func TestBudgetEvaluator_Supports(t *testing.T) {
	e := newRedisBudgetPolicyEvaluator(nil)
	good := model.EffectivePolicy{
		PolicyType: "budget",
		Metric:     "tokens_total",
		LimitValue: 100000,
		RuntimeKeys: model.PolicyRuntimeKeys{
			PendingKey: "gw2:budget:provider:openai:tokens_total:202605:pending",
			SettledKey: "gw2:budget:provider:openai:tokens_total:202605:settled",
		},
	}
	if !e.Supports(good) {
		t.Fatalf("budget policy should be supported")
	}
	if e.Supports(model.EffectivePolicy{PolicyType: "budget", Unlimited: true}) {
		t.Fatalf("unlimited budget must not be admitted by hard-reject evaluator")
	}
	if e.Supports(model.EffectivePolicy{PolicyType: "quota"}) {
		t.Fatalf("quota policy must not match budget evaluator")
	}
}

func TestBudgetEvaluator_NoPoliciesIsNoop(t *testing.T) {
	e := newRedisBudgetPolicyEvaluator(nil)
	res, err := e.EvaluateBudget(context.Background(), BudgetAdmissionRequest{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res == nil || len(res.Reservations) != 0 {
		t.Fatalf("expected empty result, got %+v", res)
	}
}

func TestPolicyResolver_NilContextIsNoop(t *testing.T) {
	r := NewPolicyResolver()
	if err := r.Check(nil, nil); err != nil {
		t.Fatalf("nil rc should not error, got %v", err)
	}
	if got := EnsureMatchedPolicies(nil); got != nil {
		t.Fatalf("nil rc should yield nil match set, got %+v", got)
	}
}

func TestPolicyResolver_PopulatesMatched(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.KeyID = "k1"
	rc.RequestID = "req-1"
	rc.Model = "gpt-4o"
	rc.Meta = &model.KeyMeta{
		SchemaVersion: 2,
		KeyID:         "k1",
		Policies: []model.EffectivePolicy{
			{
				Version: 2, PolicyID: "rl1", PolicyType: "rate_limit", ControlSemantic: "window_reject",
				SubjectSide: "user", Scope: "key", ScopeID: "k1", Metric: "rpm",
				LimitValue: 60, Window: "60s",
				RuntimeKeys: model.PolicyRuntimeKeys{Family: "rl", CountSuffix: "key:k1:rpm:60s:{window_id}"},
			},
		},
	}
	r := NewPolicyResolver()
	if err := r.Check(nil, rc); err != nil {
		t.Fatalf("unexpected resolver error: %v", err)
	}
	if !rc.MatchedPolicies.Resolved {
		t.Fatalf("expected matched policies resolved")
	}
	if len(rc.MatchedPolicies.RateLimit) != 1 {
		t.Fatalf("expected 1 rate_limit match, got %d", len(rc.MatchedPolicies.RateLimit))
	}
}
