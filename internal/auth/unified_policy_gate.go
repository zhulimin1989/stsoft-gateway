package auth

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/tokencount"
)

// UnifiedPolicyGate is the single auth-chain entrypoint for runtime policy
// enforcement. Per design §7.4, it iterates the matched policies for the
// current request, dispatches each PolicyType to the corresponding evaluator
// from the registry, and short-circuits on the first reject.
//
// Execution order is fixed:
//
//  1. rate_limit   (RateLimitAdmissionEvaluator)
//  2. concurrency  (ConcurrencyAdmissionEvaluator)
//
// Provider-side budget is not driven from this gate — it requires an
// AttemptPlan that only exists post-routing, so it lives in providerctl.
//
// Token-quota policy_type retired 2026-05-20: cumulative token quota was
// deleted from the gateway. Balance is now expressed exclusively through
// BalanceGate (gw:key_balance flag) and per-key rate_limit + concurrency.
type UnifiedPolicyGate struct {
	registry        *PolicyEvaluatorRegistry
	emitter         observe.EventEmitter
	estimateOptions tokencount.BoundedOptions
}

// NewUnifiedPolicyGate constructs the registry-driven gate. The registry must
// already have at minimum a rate-limit admission evaluator registered.
func NewUnifiedPolicyGate(registry *PolicyEvaluatorRegistry, emitter observe.EventEmitter, opts ...tokencount.BoundedOptions) *UnifiedPolicyGate {
	g := &UnifiedPolicyGate{registry: registry, emitter: emitter}
	if len(opts) > 0 {
		g.estimateOptions = opts[0]
	}
	return g
}

func (g *UnifiedPolicyGate) Name() string { return "unified_policy_gate" }

func (g *UnifiedPolicyGate) Check(r *http.Request, rc *model.RequestContext) error {
	if rc == nil || rc.Meta == nil {
		return nil
	}
	matched := EnsureMatchedPolicies(rc)
	components := g.plannedComponents(matched)
	if len(components) == 0 {
		rc.PolicyGate = model.PolicyGateResult{}
		// Triage observability for "RPM/TPM 限制无效" symptom — without
		// this line, operators have no slog signal that admission ran
		// against zero matched policies. policy_count_in_meta is the
		// discriminator:
		//   = 0 → publisher never wrote any Policies entry (or didn't
		//         write any to this key's KeyMeta)
		//   > 0 → policies exist but matchesRateLimitPolicy/Subject
		//         filtered them out (wrong scope_id, empty Window,
		//         LimitValue <= 0, etc.)
		// Logged at Debug — production traffic shouldn't churn this
		// at Info level, but a `--log-level=debug` filter on a single
		// request_id surfaces the answer in one grep.
		// 2026-05-26: hot-path slog.Debug 关闭(每请求 admission 触发,
		// 生产无价值;重新启用时取消注释,policyCount 计算和 slog.Debug 一起)。
		// policyCount := 0
		// if rc.Meta != nil {
		// 	policyCount = len(rc.Meta.Policies)
		// }
		// slog.Debug("policy_gate empty match",
		// 	"request_id", rc.RequestID,
		// 	"client_request_id", rc.ClientRequestID,
		// 	"key_id", rc.KeyID,
		// 	"policy_count_in_meta", policyCount,
		// )
		return nil
	}

	rc.PolicyGate = model.PolicyGateResult{
		Executed:          true,
		Decision:          "pass",
		CheckedComponents: componentLabels(components),
	}
	if matched != nil {
		summary := matched.Summary()
		if summary != nil {
			rc.PolicyGate.MatchedPolicyTotal = summary.TotalCount
		}
	}

	for _, component := range components {
		before := captureGateState(rc)
		err := g.runComponent(r.Context(), rc, component)
		decision := "pass"
		if err != nil {
			decision = "reject"
			rc.PolicyGate.Decision = "reject"
			rc.PolicyGate.FailedComponent = component.label
		}
		rc.PolicyGate.Components = append(rc.PolicyGate.Components, buildComponentResult(component, before, rc, decision))
		if err != nil {
			attrs := withMatchedPolicyAttrs(rc, map[string]any{
				"checked_components": rc.PolicyGate.CheckedComponents,
				"failed_component":   component.label,
				"failed_policy_ids":  component.policyIDs,
				"decision_basis":     "policy_gate_reject",
			})
			// Capture the underlying APIError details so the slog + RequestEvent
			// carry "WHAT specifically failed" (rpm_exceeded / tpm_exceeded /
			// concurrency_exceeded, current/limit/remaining counters via
			// Metadata) — without this, operators only see policy_gate_reject
			// and have to spelunk through policy IDs to find the limit hit.
			if apiErr, ok := err.(*model.APIError); ok {
				attrs["reject_type"] = apiErr.Type
				attrs["reject_code"] = apiErr.Code
				if apiErr.Message != "" {
					attrs["reject_message"] = apiErr.Message
				}
				if apiErr.RetryAfter > 0 {
					attrs["retry_after_sec"] = apiErr.RetryAfter
				}
				for k, v := range apiErr.Metadata {
					attrs["reject_meta_"+k] = v
				}
			}
			observe.RecordDecision(rc, "auth", g.Name(), "reject", "summary", model.EventPriorityCritical, attrs)
			// slog at the moment of decision so a single grep on request_id
			// surfaces "which policy component + which limit + current/limit
			// counters" without joining events. Same pattern as routing
			// rejected / upstream_plans_exhausted.
			slogArgs := []any{
				"request_id", rc.RequestID,
				"client_request_id", rc.ClientRequestID,
				"key_id", rc.KeyID,
				"failed_component", component.label,
				"failed_policy_ids", component.policyIDs,
			}
			for k, v := range attrs {
				if k == "checked_components" || k == "decision_basis" ||
					k == "failed_component" || k == "failed_policy_ids" {
					continue
				}
				slogArgs = append(slogArgs, k, v)
			}
			slog.Warn("policy_gate_reject", slogArgs...)
			// Push the same attrs into rc.FailureRejectAttrs so RequestEvent
			// carries them under event.Error.RejectAttrs — request_id reverse
			// lookup off the event store works without joining decision steps.
			if rc.FailureRejectAttrs == nil {
				rc.FailureRejectAttrs = make(map[string]any, len(attrs))
			}
			for k, v := range attrs {
				rc.FailureRejectAttrs[k] = v
			}
			return err
		}
	}

	observe.RecordDecision(rc, "auth", g.Name(), "pass", "summary", model.EventPriorityNormal, withMatchedPolicyAttrs(rc, map[string]any{
		"checked_components": rc.PolicyGate.CheckedComponents,
		"decision_basis":     "policy_gate_pass",
	}))
	return nil
}

// gateComponent describes a single matched policy type that the gate will run.
type gateComponent struct {
	label     string
	policies  []model.EffectivePolicy
	policyIDs []string
	checker   string // evaluator name for observability
}

func (g *UnifiedPolicyGate) plannedComponents(matched *model.PolicyMatchSet) []gateComponent {
	var components []gateComponent
	if matched == nil {
		return components
	}
	if len(matched.RateLimit) > 0 {
		components = append(components, gateComponent{
			label:     "rate_limit",
			policies:  matched.RateLimit,
			policyIDs: policyIDsFromPolicies(matched.RateLimit),
		})
	}
	if len(matched.Concurrency) > 0 {
		components = append(components, gateComponent{
			label:     "concurrency",
			policies:  matched.Concurrency,
			policyIDs: policyIDsFromPolicies(matched.Concurrency),
		})
	}
	return components
}

func (g *UnifiedPolicyGate) runComponent(ctx context.Context, rc *model.RequestContext, component gateComponent) error {
	switch component.label {
	case "rate_limit":
		return g.runRateLimit(ctx, rc, component.policies)
	case "concurrency":
		return g.runConcurrency(ctx, rc, component.policies)
	default:
		return nil
	}
}

func (g *UnifiedPolicyGate) runRateLimit(ctx context.Context, rc *model.RequestContext, policies []model.EffectivePolicy) error {
	evaluator := g.registry.FindRateLimitAdmissionEvaluator(policies)
	if evaluator == nil {
		slog.Error("no rate_limit evaluator registered", "request_id", rc.RequestID, "client_request_id", rc.ClientRequestID, "key_id", rc.KeyID, "policy_count", len(policies))
		return nil
	}
	estimated := estimateTokensWithOptions(ctx, rc, g.estimateOptions)
	res, err := evaluator.EvaluateRateLimit(ctx, RateLimitAdmissionRequest{
		RequestContext: rc,
		Policies:       policies,
		Estimated:      estimated,
		WindowMillis:   60000,
	})
	if res != nil {
		rc.RateLimitReservations = append(rc.RateLimitReservations, res.Reservations...)
		rc.PolicyDecisions = append(rc.PolicyDecisions, res.Decisions...)
		if estimated > 0 {
			rc.EstimatedTotal = estimated
		}
	}
	if err != nil && rc.UpstreamRetryAfterMs <= 0 {
		rc.UpstreamRetryAfterMs = 60000
	}
	return err
}

func (g *UnifiedPolicyGate) runConcurrency(ctx context.Context, rc *model.RequestContext, policies []model.EffectivePolicy) error {
	evaluator := g.registry.FindConcurrencyAdmissionEvaluator(policies)
	if evaluator == nil {
		slog.Error("no concurrency evaluator registered", "request_id", rc.RequestID, "client_request_id", rc.ClientRequestID, "key_id", rc.KeyID, "policy_count", len(policies))
		return nil
	}
	res, err := evaluator.EvaluateConcurrency(ctx, ConcurrencyAdmissionRequest{
		RequestContext: rc,
		Policies:       policies,
	})
	if res != nil {
		rc.ConcurrencyLeases = append(rc.ConcurrencyLeases, res.Leases...)
		rc.PolicyDecisions = append(rc.PolicyDecisions, res.Decisions...)
	}
	return err
}

func componentLabels(components []gateComponent) []string {
	if len(components) == 0 {
		return nil
	}
	out := make([]string, 0, len(components))
	for _, component := range components {
		out = append(out, component.label)
	}
	return out
}

type gateStateSnapshot struct {
	maxTokens         int
	estimatedTotal    int
	concurrencyLeases int
}

func captureGateState(rc *model.RequestContext) gateStateSnapshot {
	if rc == nil {
		return gateStateSnapshot{}
	}
	return gateStateSnapshot{
		maxTokens:         rc.MaxTokens,
		estimatedTotal:    rc.EstimatedTotal,
		concurrencyLeases: len(rc.ConcurrencyLeases),
	}
}

func buildComponentResult(component gateComponent, before gateStateSnapshot, rc *model.RequestContext, decision string) model.PolicyGateComponentResult {
	result := model.PolicyGateComponentResult{
		Component:       component.label,
		Checker:         component.checker,
		Decision:        decision,
		MaxTokensBefore: before.maxTokens,
		PolicyIDs:       append([]string(nil), component.policyIDs...),
	}
	if rc != nil {
		result.MaxTokensAfter = rc.MaxTokens
		result.EstimatedTotal = rc.EstimatedTotal
		result.LeaseDelta = len(rc.ConcurrencyLeases) - before.concurrencyLeases
	}
	return result
}

func policyIDsFromPolicies(policies []model.EffectivePolicy) []string {
	if len(policies) == 0 {
		return nil
	}
	out := make([]string, 0, len(policies))
	for _, policy := range policies {
		if policy.PolicyID != "" {
			out = append(out, policy.PolicyID)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
