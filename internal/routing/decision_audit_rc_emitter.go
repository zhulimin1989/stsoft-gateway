package routing

import (
	"context"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// RequestContextDecisionEmitter implements DecisionAuditEmitter by appending
// a step to the in-flight RequestContext's EventDecisionSteps. The step is
// later serialized by observe.BuildRequestEvent into
// request_event.decision.steps[]. Control-server consumes that path (see
// spec 2026-05-12-cp-routing-feedback-loop-design.md §1 / Decision Audit).
//
// If ctx has no RequestContext bound (admin/test invocations of the
// selector), Emit is a no-op rather than panicking — process-level
// invocations of the selector outside the request hot path are legitimate.
type RequestContextDecisionEmitter struct{}

// NewRequestContextDecisionEmitter returns a singleton-friendly emitter.
// Stateless; safe for concurrent use.
func NewRequestContextDecisionEmitter() RequestContextDecisionEmitter {
	return RequestContextDecisionEmitter{}
}

// Emit converts the audit into a RequestEventDecisionStep and appends it
// to rc.EventDecisionSteps. The step's Attributes carry the full candidate
// state map, buffer candidate scope keys, and override match scope so
// control-server can reconstruct "why X was picked" from a single event.
func (RequestContextDecisionEmitter) Emit(ctx context.Context, audit DecisionAudit) {
	rc, ok := model.RequestContextFromContext(ctx)
	if !ok {
		return
	}
	if audit.ProductRoute != nil {
		emitProductRouteDecisionStep(rc, *audit.ProductRoute)
		return
	}

	bufferKeys := make([]string, 0, len(audit.BufferCandidates))
	for _, r := range audit.BufferCandidates {
		bufferKeys = append(bufferKeys, ScopeKey(Scope{
			ProviderID:    r.ProviderID,
			BaseURL:       r.BaseURL,
			UpstreamModel: r.UpstreamName,
		}))
	}

	detail := ""
	if audit.Chosen.ProviderID != "" {
		detail = ScopeKey(Scope{
			ProviderID:    audit.Chosen.ProviderID,
			BaseURL:       audit.Chosen.BaseURL,
			UpstreamModel: audit.Chosen.UpstreamName,
		})
	}

	attrs := map[string]any{
		"candidates":        audit.CandidateState,
		"buffer_candidates": bufferKeys,
		"override_match":    audit.OverrideMatch,
	}

	rc.EventDecisionSteps = append(rc.EventDecisionSteps, model.RequestEventDecisionStep{
		Stage:      "routing",
		Component:  "shadow_selector",
		StepCode:   audit.ReasonCode,
		Result:     "selected",
		Detail:     detail,
		RecordedAt: time.Now().UnixNano(),
		Attributes: attrs,
	})
}

func emitProductRouteDecisionStep(rc *model.RequestContext, decision ProductRouteDecision) {
	result := decision.Mode
	if result == "" {
		result = ProductRouteModeNone
	}
	stepCode := decision.DecisionReason
	if decision.Error != nil && decision.Error.Code != "" {
		stepCode = decision.Error.Code
	}
	attrs := map[string]any{
		"product_id":             decision.ProductID,
		"assignment_id":          decision.AssignmentID,
		"assignment_mode":        decision.AssignmentMode,
		"target_type":            decision.TargetType,
		"target_id":              decision.TargetID,
		"primary_candidates":     productRouteAuditCandidates(decision.PrimaryCandidates),
		"default_candidates":     productRouteAuditCandidates(decision.DefaultCandidates),
		"current_providers":      decision.CurrentProviders,
		"chosen_vs_current_diff": decision.ChosenVsCurrentDiff,
		"policy_revision":        decision.PolicyRevision,
		"route_graph_revision":   decision.RouteGraphRevision,
		"snapshot_epoch":         decision.SnapshotEpoch,
		"requested_model":        decision.RequestedModel,
		"resolved_model":         decision.ResolvedModel,
		"decision_reason":        decision.DecisionReason,
	}
	if decision.Error != nil {
		attrs["error_code"] = decision.Error.Code
		attrs["error_message"] = decision.Error.Message
	}
	rc.AddDecisionStep("routing", "product_route_resolver", stepCode, result, decision.TargetID, model.EventPriorityDetail, attrs)
}

func productRouteAuditCandidates(candidates []ProductRouteCandidate) []map[string]any {
	if len(candidates) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(candidates))
	for _, candidate := range candidates {
		out = append(out, map[string]any{
			"product_channel_id": candidate.ProductChannelID,
			"channel_id":         candidate.ChannelID,
			"provider_id":        candidate.ProviderID,
			"priority":           candidate.Priority,
			"weight":             candidate.Weight,
			"role":               candidate.Role,
			"max_rpm":            candidate.MaxRPM,
			"max_tpm":            candidate.MaxTPM,
			"status":             candidate.Status,
		})
	}
	return out
}
