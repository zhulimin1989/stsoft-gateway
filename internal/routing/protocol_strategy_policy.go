package routing

import (
	"strings"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

const (
	protocolStrategySourceDedicated = "dedicated"
	protocolStrategySourceBinding   = "binding"
)

// protocolStrategyDecisionInput no longer carries the ModelRoute: route-level
// protocol_strategy / protocol_strategy_override are retired loss switches
// (ADR-0015 S1) — parsed for config back-compat, never consumed.
type protocolStrategyDecisionInput struct {
	ProductPolicy        configsync.ProductProtocolPolicy
	ProductPolicyPresent bool
	DedicatedEndpoint    *model.DedicatedUpstreamEndpoint
}

type protocolStrategyDecision struct {
	EffectiveProtocolStrategy       string
	EffectiveProtocolStrategySource string
	AllowBridgeOnNativeFailure      bool
	InvalidReason                   string
}

func synthesizeProtocolStrategyDecision(input protocolStrategyDecisionInput) protocolStrategyDecision {
	decision := protocolStrategyDecision{
		EffectiveProtocolStrategySource: protocolStrategySourceBinding,
	}
	if input.ProductPolicyPresent || !productProtocolPolicyEmpty(input.ProductPolicy) {
		decision.AllowBridgeOnNativeFailure = input.ProductPolicy.AllowBridgeOnNativeFailure
	}
	if input.DedicatedEndpoint != nil {
		if strategy := strings.TrimSpace(input.DedicatedEndpoint.ProtocolStrategy); strategy != "" {
			decision.EffectiveProtocolStrategy = strategy
		}
		decision.EffectiveProtocolStrategySource = protocolStrategySourceDedicated
	}
	return decision
}

func productProtocolPolicyEmpty(policy configsync.ProductProtocolPolicy) bool {
	return policy.ProductID == "" &&
		strings.TrimSpace(policy.ProtocolStrategy) == "" &&
		!policy.AllowHighLossBridgeWhenNoNative &&
		!policy.AllowBridgeOnNativeFailure
}
