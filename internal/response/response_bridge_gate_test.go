package response

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
)

func TestResponseBridgeGate_SameWireAllowed(t *testing.T) {
	if !IsResponseTransformAllowed(bindingspec.InboundOpenAI, bindingspec.OutboundOpenAI, "") {
		t.Fatal("same-wire OpenAI response transform should be allowed without a bridge")
	}
}

func TestResponseBridgeGate_CrossProtocolWithoutBridgeRejected(t *testing.T) {
	if IsResponseTransformAllowed(bindingspec.InboundAnthropic, bindingspec.OutboundOpenAI, "") {
		t.Fatal("cross-protocol response transform must require an explicit bridge")
	}
	if got := ResponseTransformRejectReason(bindingspec.InboundAnthropic, bindingspec.OutboundOpenAI, ""); got != bindingspec.CrossProtocolBridgeRequired {
		t.Fatalf("reject reason=%q, want %q", got, bindingspec.CrossProtocolBridgeRequired)
	}
}

func TestResponseBridgeGate_WhitelistedAnthropicToOpenAIAllowed(t *testing.T) {
	if !IsResponseTransformAllowed(bindingspec.InboundAnthropic, bindingspec.OutboundOpenAI, bindingspec.BridgeAnthropicToOpenAIChat) {
		t.Fatal("anthropic_to_openai_chat bridge should allow Anthropic client responses from OpenAI-family upstreams")
	}
}

func TestResponseBridgeGate_WhitelistedResponsesToChatAllowed(t *testing.T) {
	if !IsResponseTransformAllowed(bindingspec.InboundResponses, bindingspec.OutboundOpenAI, bindingspec.BridgeResponsesToChat) {
		t.Fatal("responses_to_chat bridge should allow Responses client responses from OpenAI chat upstreams")
	}
	if !IsResponseTransformAllowed(bindingspec.InboundResponses, bindingspec.OutboundGLM, bindingspec.BridgeResponsesToChat) {
		t.Fatal("responses_to_chat bridge should allow Responses client responses from OpenAI-wire GLM chat upstreams")
	}
}

func TestResponseBridgeGate_GeminiCrossProtocolTransformsRejected(t *testing.T) {
	cases := []struct {
		name     string
		inbound  string
		outbound string
		bridge   string
		want     string
	}{
		{
			name:     "gemini_to_openai_without_bridge",
			inbound:  bindingspec.InboundGemini,
			outbound: bindingspec.OutboundOpenAI,
			want:     bindingspec.CrossProtocolBridgeRequired,
		},
		{
			name:     "gemini_to_responses_without_bridge",
			inbound:  bindingspec.InboundGemini,
			outbound: bindingspec.OutboundOpenAIResponses,
			want:     bindingspec.CrossProtocolBridgeRequired,
		},
		{
			name:     "gemini_to_openai_with_anthropic_bridge_mismatch",
			inbound:  bindingspec.InboundGemini,
			outbound: bindingspec.OutboundOpenAI,
			bridge:   bindingspec.BridgeAnthropicToOpenAIChat,
			want:     bindingspec.CrossProtocolBridgeKindMismatch,
		},
		{
			name:     "gemini_to_responses_with_responses_bridge_mismatch",
			inbound:  bindingspec.InboundGemini,
			outbound: bindingspec.OutboundOpenAIResponses,
			bridge:   bindingspec.BridgeResponsesToChat,
			want:     bindingspec.CrossProtocolBridgeKindMismatch,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if IsResponseTransformAllowed(tc.inbound, tc.outbound, tc.bridge) {
				t.Fatalf("gemini cross-protocol response transform unexpectedly allowed: inbound=%s outbound=%s bridge=%s", tc.inbound, tc.outbound, tc.bridge)
			}
			if got := ResponseTransformRejectReason(tc.inbound, tc.outbound, tc.bridge); got != tc.want {
				t.Fatalf("reject reason=%q, want %q", got, tc.want)
			}
		})
	}
}

func TestResponseBridgeGate_UnknownBridgeRejected(t *testing.T) {
	if IsResponseTransformAllowed(bindingspec.InboundAnthropic, bindingspec.OutboundOpenAI, "moonshot_to_mars") {
		t.Fatal("unknown bridge must be rejected")
	}
	if got := ResponseTransformRejectReason(bindingspec.InboundAnthropic, bindingspec.OutboundOpenAI, "moonshot_to_mars"); got != bindingspec.CrossProtocolBridgeUnknown {
		t.Fatalf("reject reason=%q, want %q", got, bindingspec.CrossProtocolBridgeUnknown)
	}
}

func TestResponseBridgeGate_KindMismatchRejected(t *testing.T) {
	if IsResponseTransformAllowed(bindingspec.InboundAnthropic, bindingspec.OutboundOpenAI, bindingspec.BridgeResponsesToChat) {
		t.Fatal("responses_to_chat bridge must not authorize Anthropic client response transforms")
	}
	if got := ResponseTransformRejectReason(bindingspec.InboundAnthropic, bindingspec.OutboundOpenAI, bindingspec.BridgeResponsesToChat); got != bindingspec.CrossProtocolBridgeKindMismatch {
		t.Fatalf("reject reason=%q, want %q", got, bindingspec.CrossProtocolBridgeKindMismatch)
	}
}
