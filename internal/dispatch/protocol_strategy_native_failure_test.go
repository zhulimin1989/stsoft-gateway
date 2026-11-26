package dispatch

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestProtocolStrategyBridgeBlockAfterNativeFailure(t *testing.T) {
	basePlan := model.AttemptPlan{
		OutboundSpec: &model.OutboundSpec{
			Bridge:           bindingspec.BridgeResponsesToChat,
			OutboundProtocol: bindingspec.OutboundOpenAI,
		},
		ProtocolStrategyTrace: model.ProtocolStrategyTrace{
			EffectiveProtocolStrategy:  "auto",
			EffectiveMaxAllowedLoss:    "low",
			Bridge:                     bindingspec.BridgeResponsesToChat,
			BridgeLossyTier:            bindingspec.LossyTierLow,
			Degraded:                   true,
			DegradationSource:          model.ProtocolStrategyDegradationNoNative,
			ReasonCode:                 model.ProtocolStrategyReasonBridgeLowLoss,
			AllowBridgeOnNativeFailure: true,
		},
	}

	tests := []struct {
		name       string
		class      model.ErrorClass
		allow      bool
		wantReason string
	}{
		{name: "no native failure does not block", class: model.ErrClassNone, allow: true},
		{name: "transient server allowed when switch is on", class: model.ErrClassTransientServer, allow: true},
		{name: "transient network allowed when switch is on", class: model.ErrClassTransientNetwork, allow: true},
		{name: "transient server blocked when switch is off", class: model.ErrClassTransientServer, allow: false, wantReason: model.ProtocolStrategyReasonBridgeOnNativeFailureBlocked},
		{name: "429 key rate limit blocked even when switch is on", class: model.ErrClassRateLimitKey, allow: true, wantReason: model.ProtocolStrategyReasonBridgeOnNativeFailureBlocked},
		{name: "429 provider rate limit blocked even when switch is on", class: model.ErrClassRateLimitProvider, allow: true, wantReason: model.ProtocolStrategyReasonBridgeOnNativeFailureBlocked},
		{name: "4xx client error blocked even when switch is on", class: model.ErrClassTerminalClient, allow: true, wantReason: model.ProtocolStrategyReasonBridgeOnNativeFailureBlocked},
		{name: "auth error blocked even when switch is on", class: model.ErrClassAuthInvalidKey, allow: true, wantReason: model.ProtocolStrategyReasonBridgeOnNativeFailureBlocked},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := basePlan
			plan.ProtocolStrategyTrace.AllowBridgeOnNativeFailure = tt.allow
			trace, reason := protocolStrategyBridgeBlockAfterNativeFailure(plan, tt.class)
			if reason != tt.wantReason {
				t.Fatalf("reason=%q, want %q trace=%+v", reason, tt.wantReason, trace)
			}
			if tt.class != model.ErrClassNone && protocolStrategyPlanIsBridge(plan) && trace.DegradationSource != model.ProtocolStrategyDegradationNativeFailure {
				t.Fatalf("degradation_source=%q, want native_failure", trace.DegradationSource)
			}
		})
	}
}
