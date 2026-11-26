package routing

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestProtocolStrategyDecisionIgnoresRetiredLossSwitches(t *testing.T) {
	// ADR-0015 S1: product-level protocol_strategy ("passthrough_only") is a
	// retired loss switch — old config may still carry it and it must be
	// ignored, never rejected. Only AllowBridgeOnNativeFailure survives.
	got := synthesizeProtocolStrategyDecision(protocolStrategyDecisionInput{
		ProductPolicy: configsync.ProductProtocolPolicy{
			ProductID:                       "prod_protocol",
			ProtocolStrategy:                "passthrough_only",
			AllowHighLossBridgeWhenNoNative: false,
			AllowBridgeOnNativeFailure:      true,
		},
		ProductPolicyPresent: true,
		DedicatedEndpoint: &model.DedicatedUpstreamEndpoint{
			ProtocolStrategy: model.DedicatedProtocolStrategyPassthrough,
		},
	})

	if got.InvalidReason != "" {
		t.Fatalf("retired loss switches must not reject, got invalid reason %q", got.InvalidReason)
	}
	if !got.AllowBridgeOnNativeFailure {
		t.Fatalf("allow_bridge_on_native_failure should remain available for native-failure fallback policy")
	}
	if got.EffectiveProtocolStrategy != model.DedicatedProtocolStrategyPassthrough {
		t.Fatalf("effective strategy = %q, want dedicated endpoint channel", got.EffectiveProtocolStrategy)
	}
}
