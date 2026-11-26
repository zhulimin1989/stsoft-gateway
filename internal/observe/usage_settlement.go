package observe

import (
	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// usageSemantic projects the outbound wire family. Token authority stays
// on token_source: DeepSeek/Kimi/Doubao/Zhipu are openai_chat even when
// the stream fell back to estimated.
func usageSemantic(rc *model.RequestContext) string {
	proto := usageEvidenceProtocol(rc)
	switch bindingspec.WireProfileForProtocol(proto) {
	case bindingspec.OutboundOpenAI:
		return model.UsageSemanticOpenAIChat
	case bindingspec.OutboundOpenAIResponses:
		return model.UsageSemanticOpenAIResponses
	case bindingspec.OutboundAnthropic:
		return model.UsageSemanticAnthropic
	case bindingspec.OutboundGemini:
		return model.UsageSemanticGemini
	case bindingspec.OutboundCohereV2:
		return model.UsageSemanticCohere
	case bindingspec.OutboundArk:
		return model.UsageSemanticArk
	default:
		return proto
	}
}

func streamProducedChunks(rc *model.RequestContext) bool {
	if rc == nil {
		return false
	}
	return rc.SSEOutputChars > 0 || len(rc.SSEOutputText) > 0 || rc.TTFBMs > 0 ||
		rc.OutputTokens > 0 || rc.FinishReason != ""
}

// settlementReason is an event-only explanation of why this request's
// numbers are (or are not) customer-settleable. It does not change
// quotaSettlementMode or Billing policy.
func settlementReason(rc *model.RequestContext) string {
	if rc == nil {
		return model.SettlementReasonNoChunksNoUsage
	}
	if rc.TokenSource == "provider" && rc.TotalTokens > 0 {
		return model.SettlementReasonFinalUsagePresent
	}
	// Non-streaming success with locally-counted usage: the whole body is in
	// hand, so the estimate is a different (higher-trust) class than a
	// stream-interrupted one and settles under its own policy.
	if !rc.Stream && rc.TokenSource == "estimated" && rc.TotalTokens > 0 &&
		rc.StatusCode >= 200 && rc.StatusCode < 300 {
		return model.SettlementReasonNonstreamFullBodyEstimated
	}
	if !streamProducedChunks(rc) {
		return model.SettlementReasonNoChunksNoUsage
	}
	if rc.StreamEndReason == model.StreamEndClientDisconnect {
		return model.SettlementReasonClientGoneAfterChunks
	}
	if rc.StreamEndReason == model.StreamEndServerShutdown {
		return model.SettlementReasonServerShutdownAfterChunks
	}
	if rc.StreamEndReason == model.StreamEndNormal {
		return model.SettlementReasonStreamEndedEstimated
	}
	return model.SettlementReasonUpstreamEOFMissingUsage
}
