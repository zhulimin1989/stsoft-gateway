package dispatch

import (
	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

func protocolStrategyPlanIsBridge(plan model.AttemptPlan) bool {
	return plan.OutboundSpec != nil && plan.OutboundSpec.Bridge != ""
}

func protocolStrategyPlanIsNativePassthrough(rc *model.RequestContext, plan model.AttemptPlan) bool {
	return rc != nil &&
		plan.OutboundSpec != nil &&
		plan.OutboundSpec.Bridge == "" &&
		bindingspec.SameWireProtocol(rc.InboundProtocol, plan.OutboundSpec.OutboundProtocol)
}

func protocolStrategyBridgeBlockAfterNativeFailure(plan model.AttemptPlan, nativeFailureClass model.ErrorClass) (model.ProtocolStrategyTrace, string) {
	trace := plan.ProtocolStrategyTrace
	if nativeFailureClass == "" || !protocolStrategyPlanIsBridge(plan) {
		return trace, ""
	}
	trace.Degraded = true
	trace.DegradationSource = model.ProtocolStrategyDegradationNativeFailure
	if !trace.AllowBridgeOnNativeFailure {
		trace.ReasonCode = model.ProtocolStrategyReasonBridgeOnNativeFailureBlocked
		return trace, trace.ReasonCode
	}
	switch nativeFailureClass {
	case model.ErrClassTransientServer, model.ErrClassTransientNetwork:
		return trace, ""
	default:
		trace.ReasonCode = model.ProtocolStrategyReasonBridgeOnNativeFailureBlocked
		return trace, trace.ReasonCode
	}
}

func protocolStrategyTraceForAttempt(plan model.AttemptPlan, nativeFailureClass model.ErrorClass) model.ProtocolStrategyTrace {
	trace := plan.ProtocolStrategyTrace
	if nativeFailureClass != "" && protocolStrategyPlanIsBridge(plan) {
		trace.Degraded = true
		trace.DegradationSource = model.ProtocolStrategyDegradationNativeFailure
	}
	return trace
}
