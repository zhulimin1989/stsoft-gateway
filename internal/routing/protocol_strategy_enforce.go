package routing

import (
	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/responsesadmit"
)

const (
	protocolStrategyReasonNativePassthrough               = model.ProtocolStrategyReasonNativePassthrough
	protocolStrategyReasonBridgeLowLoss                   = model.ProtocolStrategyReasonBridgeLowLoss
	protocolStrategyReasonBridgeHighLossAllowed           = model.ProtocolStrategyReasonBridgeHighLossAllowed
	protocolStrategyReasonResponsesStatefulRequiresNative = model.ProtocolStrategyReasonResponsesStatefulRequiresNative
	protocolStrategyReasonNoBinding                       = model.ProtocolStrategyReasonNoBinding

	protocolStrategyDegradationNoNative = model.ProtocolStrategyDegradationNoNative
)

type protocolStrategyRejectError struct {
	reason string
}

func (e protocolStrategyRejectError) Error() string {
	return e.reason
}

func (p *DefaultPlanner) enforceProtocolStrategyForRoute(rc *model.RequestContext, route model.ModelRoute, spec *model.OutboundSpec, dedicated *model.DedicatedUpstreamEndpoint) (model.ProtocolStrategyTrace, error) {
	productPolicy, present := p.productProtocolPolicy(rc)
	decision := synthesizeProtocolStrategyDecision(protocolStrategyDecisionInput{
		ProductPolicy:        productPolicy,
		ProductPolicyPresent: present,
		DedicatedEndpoint:    dedicated,
	})
	trace := model.ProtocolStrategyTrace{
		EffectiveProtocolStrategy:       decision.EffectiveProtocolStrategy,
		EffectiveProtocolStrategySource: decision.EffectiveProtocolStrategySource,
		AllowBridgeOnNativeFailure:      decision.AllowBridgeOnNativeFailure,
	}
	if spec == nil {
		trace.ReasonCode = protocolStrategyReasonNoBinding
		recordProtocolStrategyDecision(rc, trace, "reject", spec)
		return trace, protocolStrategyRejectError{reason: trace.ReasonCode}
	}
	if trace.EffectiveProtocolStrategy == "" {
		trace.EffectiveProtocolStrategy = protocolStrategyForOutboundSpec(spec)
	}
	trace.Bridge = spec.Bridge
	if spec.Bridge == "" {
		trace.ReasonCode = protocolStrategyReasonNativePassthrough
		recordProtocolStrategyDecision(rc, trace, "allow", spec)
		return trace, nil
	}

	trace.Degraded = true
	trace.DegradationSource = protocolStrategyDegradationNoNative
	if tier, ok := bindingspec.BridgeLossyTier(spec.Bridge); ok {
		trace.BridgeLossyTier = tier
	} else {
		trace.BridgeLossyTier = bindingspec.LossyTierHigh
	}
	if reason := responsesAdmittedSubsetRejectReason(rc, spec.Bridge); reason != "" {
		trace.ReasonCode = reason
		recordProtocolStrategyDecision(rc, trace, "reject", spec)
		return trace, protocolStrategyRejectError{reason: trace.ReasonCode}
	}
	if trace.BridgeLossyTier == bindingspec.LossyTierHigh {
		trace.ReasonCode = protocolStrategyReasonBridgeHighLossAllowed
	} else {
		trace.ReasonCode = protocolStrategyReasonBridgeLowLoss
	}
	recordProtocolStrategyDecision(rc, trace, "allow", spec)
	return trace, nil
}

func (p *DefaultPlanner) productProtocolPolicy(rc *model.RequestContext) (configsync.ProductProtocolPolicy, bool) {
	if p == nil || rc == nil || rc.ProductID == "" {
		return configsync.ProductProtocolPolicy{}, false
	}
	return p.ProductRouteIndex().ProtocolPolicy(rc.ProductID)
}

func responsesAdmittedSubsetRejectReason(rc *model.RequestContext, bridge string) string {
	if rc == nil {
		return ""
	}
	// G6 R8: input assembly lives in responsesadmit.InputFromContext — the
	// single source shared with dispatch's final-selection enforcement.
	return responsesadmit.Decide(responsesadmit.InputFromContext(rc, bridge)).PlannerReasonCode()
}

func protocolStrategyForOutboundSpec(spec *model.OutboundSpec) string {
	if spec == nil {
		return ""
	}
	switch spec.Bridge {
	case "":
		return model.DedicatedProtocolStrategyPassthrough
	case bindingspec.BridgeResponsesToChat:
		return model.DedicatedProtocolStrategyResponsesToChat
	case bindingspec.BridgeAnthropicToOpenAIChat:
		return model.DedicatedProtocolStrategyAnthropicToChat
	default:
		return spec.Bridge
	}
}

func recordProtocolStrategyDecision(rc *model.RequestContext, trace model.ProtocolStrategyTrace, result string, spec *model.OutboundSpec) {
	if rc == nil {
		return
	}
	rc.ProtocolStrategyTrace = trace
	attrs := map[string]any{
		"effective_protocol_strategy":        trace.EffectiveProtocolStrategy,
		"effective_protocol_strategy_source": trace.EffectiveProtocolStrategySource,
		"effective_max_allowed_loss":         trace.EffectiveMaxAllowedLoss,
		"bridge":                             trace.Bridge,
		"responses_mode":                     responsesModeForOutboundSpec(spec),
		"bridge_lossy_tier":                  trace.BridgeLossyTier,
		"degraded":                           trace.Degraded,
		"degradation_source":                 trace.DegradationSource,
		"reason_code":                        trace.ReasonCode,
	}
	addOutboundTraceAttrs(attrs, spec)
	observe.RecordBindingDecisionTrace(rc, "protocol_strategy", result, trace.ReasonCode, attrs)
}

func protocolStrategyRejectAttrs(route model.ModelRoute, trace model.ProtocolStrategyTrace, err error, spec *model.OutboundSpec) map[string]any {
	attrs := map[string]any{
		"evidence_source":                    "protocol_strategy",
		"reject_stage":                       "protocol_strategy",
		"provider_id":                        route.ProviderID,
		"binding_error":                      err.Error(),
		"reason_code":                        trace.ReasonCode,
		"effective_protocol_strategy":        trace.EffectiveProtocolStrategy,
		"effective_protocol_strategy_source": trace.EffectiveProtocolStrategySource,
		"effective_max_allowed_loss":         trace.EffectiveMaxAllowedLoss,
		"bridge":                             trace.Bridge,
		"responses_mode":                     responsesModeForOutboundSpec(spec),
		"bridge_lossy_tier":                  trace.BridgeLossyTier,
		"degraded":                           trace.Degraded,
		"degradation_source":                 trace.DegradationSource,
	}
	addOutboundTraceAttrs(attrs, spec)
	return attrs
}

func addOutboundTraceAttrs(attrs map[string]any, spec *model.OutboundSpec) {
	if attrs == nil || spec == nil {
		return
	}
	attrs["response_bridge"] = spec.Bridge
	attrs["translator"] = spec.TranslatorKey
}
