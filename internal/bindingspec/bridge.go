package bindingspec

// BridgeRejectReason returns the canonical reject reason for a binding tuple.
// Empty means the binding is allowed by protocol-family and bridge policy.
func BridgeRejectReason(bridge, inboundProtocol, outboundProtocol, capability, requestContract string) string {
	if bridge != "" && !IsBridge(bridge) {
		return CrossProtocolBridgeUnknown
	}
	if capability != CapabilityChat {
		if bridge != "" {
			return CrossProtocolBridgeKindMismatch
		}
		return ""
	}
	if SameWireProtocol(inboundProtocol, outboundProtocol) {
		if bridge != "" {
			return CrossProtocolBridgeKindMismatch
		}
		return ""
	}
	if bridge == "" {
		return CrossProtocolBridgeRequired
	}
	if !bridgeMatchesTuple(bridge, inboundProtocol, outboundProtocol, capability, requestContract) {
		return CrossProtocolBridgeKindMismatch
	}
	return ""
}

// TranslatorForBridge returns the translator a declared bridge is expected to
// use. The bridge is admission policy; this keeps the converter selection
// explicit without adding a bridge-specific translator implementation.
func TranslatorForBridge(bridge string) (string, bool) {
	switch bridge {
	case BridgeAnthropicToOpenAIChat:
		return TranslatorStandardToOpenAI, true
	case BridgeResponsesToChat:
		return TranslatorResponsesToChat, true
	default:
		return "", false
	}
}

func bridgeMatchesTuple(bridge, inboundProtocol, outboundProtocol, capability, requestContract string) bool {
	if capability != CapabilityChat {
		return false
	}
	switch bridge {
	case BridgeAnthropicToOpenAIChat:
		return inboundProtocol == InboundAnthropic &&
			requestContract == ContractAnthropicMessages &&
			WireProfileForProtocol(outboundProtocol) == OutboundOpenAI
	case BridgeResponsesToChat:
		return inboundProtocol == InboundResponses &&
			requestContract == ContractResponses &&
			WireProfileForProtocol(outboundProtocol) == OutboundOpenAI
	default:
		return false
	}
}
