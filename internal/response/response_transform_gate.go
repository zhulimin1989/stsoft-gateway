package response

import (
	"strings"

	"github.com/tokenplatform/gateway/internal/bindingspec"
)

// ResponseTransformPolicy is the response-side protocol contract selected by
// routing for one executed attempt.
type ResponseTransformPolicy struct {
	InboundProtocol  string
	OutboundProtocol string
	BridgeKind       string
}

func (p ResponseTransformPolicy) RejectReason() string {
	return ResponseTransformRejectReason(p.InboundProtocol, p.OutboundProtocol, p.BridgeKind)
}

func (p ResponseTransformPolicy) Allowed() bool {
	return p.RejectReason() == ""
}

func (p ResponseTransformPolicy) AllowsRawFallback() bool {
	return strings.TrimSpace(p.BridgeKind) == "" &&
		bindingspec.SameWireProtocol(p.InboundProtocol, p.OutboundProtocol)
}

// IsResponseTransformAllowed reports whether a response parser/formatter pair
// may be composed for the selected inbound/outbound protocol tuple.
func IsResponseTransformAllowed(inboundProtocol, outboundProtocol, bridgeKind string) bool {
	return ResponseTransformRejectReason(inboundProtocol, outboundProtocol, bridgeKind) == ""
}

// ResponseTransformRejectReason mirrors the request-side bridge policy for
// response conversion: same-wire tuples are allowed without a bridge, and
// cross-protocol tuples must use one of the explicit bridge whitelist entries.
func ResponseTransformRejectReason(inboundProtocol, outboundProtocol, bridgeKind string) string {
	inboundProtocol = strings.TrimSpace(inboundProtocol)
	outboundProtocol = strings.TrimSpace(outboundProtocol)
	bridgeKind = strings.TrimSpace(bridgeKind)

	if bridgeKind != "" && !bindingspec.IsBridge(bridgeKind) {
		return bindingspec.CrossProtocolBridgeUnknown
	}
	if bindingspec.SameWireProtocol(inboundProtocol, outboundProtocol) {
		if bridgeKind != "" {
			return bindingspec.CrossProtocolBridgeKindMismatch
		}
		return ""
	}
	if bridgeKind == "" {
		return bindingspec.CrossProtocolBridgeRequired
	}
	switch bridgeKind {
	case bindingspec.BridgeAnthropicToOpenAIChat:
		if inboundProtocol == bindingspec.InboundAnthropic &&
			bindingspec.WireProfileForProtocol(outboundProtocol) == bindingspec.OutboundOpenAI {
			return ""
		}
	case bindingspec.BridgeResponsesToChat:
		if inboundProtocol == bindingspec.InboundResponses &&
			bindingspec.WireProfileForProtocol(outboundProtocol) == bindingspec.OutboundOpenAI {
			return ""
		}
	}
	return bindingspec.CrossProtocolBridgeKindMismatch
}
