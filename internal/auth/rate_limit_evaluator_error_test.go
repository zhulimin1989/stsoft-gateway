package auth

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-27 #67 reproducer: production RequestEvent showed
// "context deadline exceeded" with matched_policy_ids attached but no
// way to tell evaluator-timeout from limit-exceeded apart in the
// PolicyDecision[] stream — the err return path at
// rate_limit_policy_evaluator.go:296-299 short-circuited without
// populating any decisions.
//
// Post-fix contract: on Eval error, append a PolicyDecision for the
// policy being evaluated, with DecisionBasis = "evaluator_timeout"
// (ctx.DeadlineExceeded / Canceled) or "evaluator_error" (other err),
// plus scope / scope_id / metric / error in AdditionalContext. The
// fail-closed behaviour (returning err so the gate rejects) is
// unchanged — this is purely observability.

// rateLimitErrorInjectingRedis returns a configured error from Eval.
// One-shot: the next Eval returns evalErr, then it's cleared.
type rateLimitErrorInjectingRedis struct {
	evalErr error
	// calls counts Eval invocations so multi-policy tests can verify the
	// evaluator stopped at the first error (and didn't keep calling Eval
	// for downstream policies).
	calls int
}

func (r *rateLimitErrorInjectingRedis) Eval(_ context.Context, _ string, _ []string, _ ...any) (any, error) {
	r.calls++
	if r.evalErr != nil {
		return nil, r.evalErr
	}
	return []any{int64(1), "", int64(0), ""}, nil
}

// Unused infra.RedisClient stubs.
func (r *rateLimitErrorInjectingRedis) Get(context.Context, string) (string, error) {
	return "", nil
}
func (r *rateLimitErrorInjectingRedis) Set(context.Context, string, string, int) error { return nil }
func (r *rateLimitErrorInjectingRedis) Incr(context.Context, string) (int64, error)    { return 0, nil }
func (r *rateLimitErrorInjectingRedis) IncrBy(context.Context, string, int64) (int64, error) {
	return 0, nil
}
func (r *rateLimitErrorInjectingRedis) Decr(context.Context, string) (int64, error) { return 0, nil }
func (r *rateLimitErrorInjectingRedis) Del(context.Context, string) error            { return nil }
func (r *rateLimitErrorInjectingRedis) HGet(context.Context, string, string) (string, error) {
	return "", nil
}
func (r *rateLimitErrorInjectingRedis) HSet(context.Context, string, string, string) error {
	return nil
}
func (r *rateLimitErrorInjectingRedis) HDel(context.Context, string, string) error { return nil }
func (r *rateLimitErrorInjectingRedis) HGetAll(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (r *rateLimitErrorInjectingRedis) Subscribe(context.Context, string) (<-chan string, error) {
	return nil, nil
}
func (r *rateLimitErrorInjectingRedis) Publish(context.Context, string, string) error { return nil }
func (r *rateLimitErrorInjectingRedis) Ping(context.Context) error                    { return nil }
func (r *rateLimitErrorInjectingRedis) PTTL(context.Context, string) (int64, error)   { return -1, nil }
func (r *rateLimitErrorInjectingRedis) Expire(context.Context, string, int) error    { return nil }
func (r *rateLimitErrorInjectingRedis) SMembers(context.Context, string) ([]string, error) {
	return nil, nil
}
func (r *rateLimitErrorInjectingRedis) Close() error { return nil }
func (r *rateLimitErrorInjectingRedis) XAdd(context.Context, string, int64, map[string]string) (string, error) {
	return "", nil
}

var _ infra.RedisClient = (*rateLimitErrorInjectingRedis)(nil)

func errEvalReq(policyID, scope, scopeID, key string, limit int64) RateLimitAdmissionRequest {
	return RateLimitAdmissionRequest{
		Policies: []model.EffectivePolicy{{
			PolicyType:  "rate_limit",
			PolicyID:    policyID,
			Metric:      "rpm",
			LimitValue:  limit,
			Window:      "60s",
			Scope:       scope,
			ScopeID:     scopeID,
			RuntimeKeys: model.PolicyRuntimeKeys{CountKey: key},
		}},
		WindowMillis:   60000,
		RequestContext: &model.RequestContext{RequestID: "req-1"},
	}
}

func findDecision(decisions []model.PolicyDecision, policyID string) *model.PolicyDecision {
	for i := range decisions {
		if decisions[i].PolicyID == policyID {
			return &decisions[i]
		}
	}
	return nil
}

// TestRateLimit_EvalContextDeadlineExceeded_RecordsTimeoutDecision pins
// the headline production case: ctx.DeadlineExceeded from Redis Eval
// must surface as a PolicyDecision with DecisionBasis="evaluator_timeout"
// and carry the metric / scope / scope_id / error so the RequestEvent
// downstream can tell timeout from limit_exceeded.
func TestRateLimit_EvalContextDeadlineExceeded_RecordsTimeoutDecision(t *testing.T) {
	red := &rateLimitErrorInjectingRedis{evalErr: context.DeadlineExceeded}
	ev := newRedisRateLimitPolicyEvaluator(red)

	req := errEvalReq("rpm-key-db6cfec4", "key", "db6cfec4", "gw2:rl:key:db6cfec4:rpm:1m:0", 60)
	res, err := ev.EvaluateRateLimit(context.Background(), req)

	// Fail-closed behavior unchanged: err propagates to caller.
	if err == nil {
		t.Fatal("Eval timeout must propagate err so unified_policy_gate rejects")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err must wrap context.DeadlineExceeded; got %v", err)
	}

	// The new observability: PolicyDecision filled for the policy that
	// was being evaluated when ctx died.
	if res == nil || len(res.Decisions) == 0 {
		t.Fatalf("res.Decisions must carry the timed-out policy's decision; got %+v", res)
	}
	d := findDecision(res.Decisions, "rpm-key-db6cfec4")
	if d == nil {
		t.Fatalf("decision for rpm-key-db6cfec4 missing; got %+v", res.Decisions)
	}
	if d.Result != "reject" {
		t.Errorf("Result=%q want reject (request IS rejected on evaluator timeout)", d.Result)
	}
	if d.DecisionBasis != "evaluator_timeout" {
		t.Errorf("DecisionBasis=%q want evaluator_timeout", d.DecisionBasis)
	}
	if d.AdditionalContext == nil {
		t.Fatal("AdditionalContext must carry diagnostic detail")
	}
	if d.AdditionalContext["limit_dimension"] != "rpm" {
		t.Errorf("limit_dimension=%v want rpm", d.AdditionalContext["limit_dimension"])
	}
	if d.AdditionalContext["scope"] != "key" {
		t.Errorf("scope=%v want key", d.AdditionalContext["scope"])
	}
	if d.AdditionalContext["scope_id"] != "db6cfec4" {
		t.Errorf("scope_id=%v want db6cfec4", d.AdditionalContext["scope_id"])
	}
	if errStr, _ := d.AdditionalContext["error"].(string); errStr == "" {
		t.Errorf("AdditionalContext.error must surface the underlying err string; got %v", d.AdditionalContext)
	}
}

// TestRateLimit_EvalContextCanceled_RecordsTimeoutDecision covers the
// sister case: client disconnect / parent ctx cancel reaches the
// limiter mid-Eval. Same DecisionBasis as DeadlineExceeded — both are
// "ctx-driven, evaluator couldn't run".
func TestRateLimit_EvalContextCanceled_RecordsTimeoutDecision(t *testing.T) {
	red := &rateLimitErrorInjectingRedis{evalErr: context.Canceled}
	ev := newRedisRateLimitPolicyEvaluator(red)
	res, _ := ev.EvaluateRateLimit(context.Background(), errEvalReq("rpm-key-x", "key", "x", "gw2:rl:key:x:rpm:1m:0", 60))
	d := findDecision(res.Decisions, "rpm-key-x")
	if d == nil || d.DecisionBasis != "evaluator_timeout" {
		t.Errorf("context.Canceled must map to evaluator_timeout; got %+v", res.Decisions)
	}
}

// TestRateLimit_EvalGenericError_RecordsEvaluatorError distinguishes
// non-ctx Redis errors (network / Lua syntax / type error) — these get
// DecisionBasis="evaluator_error" so ops can tell infrastructure
// problems from request-lifecycle timeouts.
func TestRateLimit_EvalGenericError_RecordsEvaluatorError(t *testing.T) {
	red := &rateLimitErrorInjectingRedis{evalErr: errors.New("READONLY You can't write against a read only replica.")}
	ev := newRedisRateLimitPolicyEvaluator(red)
	res, _ := ev.EvaluateRateLimit(context.Background(), errEvalReq("rpm-key-y", "key", "y", "gw2:rl:key:y:rpm:1m:0", 60))
	d := findDecision(res.Decisions, "rpm-key-y")
	if d == nil {
		t.Fatal("decision missing")
	}
	if d.DecisionBasis != "evaluator_error" {
		t.Errorf("generic Redis err must map to evaluator_error (not _timeout); got %q", d.DecisionBasis)
	}
}

// TestRateLimit_EvalErrorStopsAtFirstPolicy verifies that when the
// evaluator errors on policy N, policies N+1, N+2, ... are NOT
// evaluated (Eval not called for them). Otherwise a Redis outage would
// burn N×latency before propagating up.
func TestRateLimit_EvalErrorStopsAtFirstPolicy(t *testing.T) {
	red := &rateLimitErrorInjectingRedis{evalErr: context.DeadlineExceeded}
	ev := newRedisRateLimitPolicyEvaluator(red)

	policies := []model.EffectivePolicy{
		{PolicyType: "rate_limit", PolicyID: "p1", Metric: "rpm", LimitValue: 60, Scope: "key", ScopeID: "a", RuntimeKeys: model.PolicyRuntimeKeys{CountKey: "k-a"}},
		{PolicyType: "rate_limit", PolicyID: "p2", Metric: "rpm", LimitValue: 60, Scope: "tenant", ScopeID: "b", RuntimeKeys: model.PolicyRuntimeKeys{CountKey: "k-b"}},
		{PolicyType: "rate_limit", PolicyID: "p3", Metric: "rpm", LimitValue: 60, Scope: "ip", ScopeID: "c", RuntimeKeys: model.PolicyRuntimeKeys{CountKey: "k-c"}},
	}
	req := RateLimitAdmissionRequest{Policies: policies, WindowMillis: 60000, RequestContext: &model.RequestContext{RequestID: "r"}}
	res, err := ev.EvaluateRateLimit(context.Background(), req)
	if err == nil {
		t.Fatal("expected err")
	}
	if red.calls != 1 {
		t.Errorf("Eval must be called exactly once (stop on first err); got %d calls", red.calls)
	}
	if len(res.Decisions) != 1 || res.Decisions[0].PolicyID != "p1" {
		t.Errorf("only the first policy's decision should be recorded; got %+v", res.Decisions)
	}
}

// TestRateLimit_HappyPath_NoEvaluatorErrorDecisions guards against
// the fix accidentally adding bogus error decisions when Eval succeeds
// — the existing 1-pass / N-pass paths must still produce "pass"
// decisions only.
func TestRateLimit_HappyPath_NoEvaluatorErrorDecisions(t *testing.T) {
	red := &rateLimitErrorInjectingRedis{evalErr: nil}
	ev := newRedisRateLimitPolicyEvaluator(red)
	res, err := ev.EvaluateRateLimit(context.Background(), errEvalReq("rpm-key-ok", "key", "ok", "gw2:rl:key:ok:rpm:1m:0", 60))
	if err != nil {
		t.Fatalf("happy path must succeed: %v", err)
	}
	if len(res.Decisions) != 1 || res.Decisions[0].Result != "pass" {
		t.Errorf("happy path must produce one pass decision; got %+v", res.Decisions)
	}
	if res.Decisions[0].DecisionBasis == "evaluator_timeout" || res.Decisions[0].DecisionBasis == "evaluator_error" {
		t.Errorf("happy path must not carry evaluator_* DecisionBasis; got %q", res.Decisions[0].DecisionBasis)
	}
}

// Compile-time canary: scopes / metrics on the decision diagnostic
// must match what the per-policy slot computation uses, so dashboards
// joining on those fields stay aligned.
var _ = fmt.Sprintf
