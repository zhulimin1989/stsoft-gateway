package routing

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// G4 D1 equivalence proof table (design/G4-wire-purity-migration.md §3.0 D1 +
// §7 commit 1).
//
// The planner now stamps OutboundSpec.AdapterBundle from the binding
// (CompatAPIType via providerprofile.ResolveAPITypeSpec, falling back to
// bindingspec.AdapterBundleKey(OutboundProtocol)). Zero-behavior-change proof:
// for EVERY live binding shape the stamped bundle must equal what the legacy
// hot path — bindingspec.AdapterBundleKey(outbound_protocol) — resolves.
//
// Rows cover all live outbound←profile combinations (2026-06-30 prod redis
// audit): anthropic←anthropic_native, openai←openai_compatible,
// openai←glm_coding (bridge, born pure-openai), glm_coding←glm_coding
// (native GLM coding line), gemini←gemini_native, plus the responses lines
// (openai_responses outbound / responses_to_chat bridge) and the zero-live
// vendor shapes (azure/doubao/cohere/glm/zhipu-alias) that the compiled
// publisher output can still express.
func TestBuildOutboundSpec_AdapterBundleEquivalenceTable(t *testing.T) {
	cases := []struct {
		name string
		// binding shape
		outboundProtocol string
		compatAPIType    string
		bridge           string
		// request shape
		inboundProtocol string
		capability      string
		requestContract string
		acceptProtocol  string
		// expectation
		wantBundle string
	}{
		{
			name:             "glm_coding_native_compat_glm_coding", // live: glm_coding←glm_coding (GLM coding付费线 native)
			outboundProtocol: bindingspec.OutboundGLMCoding,
			compatAPIType:    "glm_coding",
			inboundProtocol:  bindingspec.InboundOpenAI,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractChatCompletions,
			acceptProtocol:   bindingspec.InboundOpenAI,
			wantBundle:       "glm",
		},
		{
			name:             "glm_coding_native_no_compat_fallback", // legacy data without compat_api_type
			outboundProtocol: bindingspec.OutboundGLMCoding,
			compatAPIType:    "",
			inboundProtocol:  bindingspec.InboundOpenAI,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractChatCompletions,
			acceptProtocol:   bindingspec.InboundOpenAI,
			wantBundle:       "glm",
		},
		{
			name:             "anthropic_to_openai_bridge_no_compat", // live: openai←glm_coding (Claude Code桥线, born pure openai)
			outboundProtocol: bindingspec.OutboundOpenAI,
			compatAPIType:    "",
			bridge:           bindingspec.BridgeAnthropicToOpenAIChat,
			inboundProtocol:  bindingspec.InboundAnthropic,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractAnthropicMessages,
			acceptProtocol:   bindingspec.InboundAnthropic,
			wantBundle:       "openai",
		},
		{
			name:             "openai_native_no_compat", // live: openai←openai_compatible
			outboundProtocol: bindingspec.OutboundOpenAI,
			compatAPIType:    "",
			inboundProtocol:  bindingspec.InboundOpenAI,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractChatCompletions,
			acceptProtocol:   bindingspec.InboundOpenAI,
			wantBundle:       "openai",
		},
		{
			name:             "openai_native_compat_openai",
			outboundProtocol: bindingspec.OutboundOpenAI,
			compatAPIType:    "openai",
			inboundProtocol:  bindingspec.InboundOpenAI,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractChatCompletions,
			acceptProtocol:   bindingspec.InboundOpenAI,
			wantBundle:       "openai",
		},
		{
			name:             "anthropic_native_no_compat", // live: anthropic←anthropic_native
			outboundProtocol: bindingspec.OutboundAnthropic,
			compatAPIType:    "",
			inboundProtocol:  bindingspec.InboundAnthropic,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractAnthropicMessages,
			acceptProtocol:   bindingspec.InboundAnthropic,
			wantBundle:       "anthropic",
		},
		{
			name:             "anthropic_native_compat_anthropic",
			outboundProtocol: bindingspec.OutboundAnthropic,
			compatAPIType:    "anthropic",
			inboundProtocol:  bindingspec.InboundAnthropic,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractAnthropicMessages,
			acceptProtocol:   bindingspec.InboundAnthropic,
			wantBundle:       "anthropic",
		},
		{
			name:             "gemini_native_compat_gemini", // live: gemini←gemini_native
			outboundProtocol: bindingspec.OutboundGemini,
			compatAPIType:    "gemini",
			inboundProtocol:  bindingspec.InboundGemini,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractGeminiGenerate,
			acceptProtocol:   bindingspec.InboundGemini,
			wantBundle:       "gemini",
		},
		{
			name:             "openai_responses_native_compat_same_name", // responses dedicated line shape
			outboundProtocol: bindingspec.OutboundOpenAIResponses,
			compatAPIType:    "openai_responses",
			inboundProtocol:  bindingspec.InboundResponses,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractResponses,
			acceptProtocol:   bindingspec.InboundResponses,
			wantBundle:       "openai_responses",
		},
		{
			name:             "responses_to_chat_bridge_no_compat", // live: responses→chat 桥线 (outbound=openai)
			outboundProtocol: bindingspec.OutboundOpenAI,
			compatAPIType:    "",
			bridge:           bindingspec.BridgeResponsesToChat,
			inboundProtocol:  bindingspec.InboundResponses,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractResponses,
			acceptProtocol:   bindingspec.InboundResponses,
			wantBundle:       "openai",
		},
		{
			name:             "glm_native_compat_glm",
			outboundProtocol: bindingspec.OutboundGLM,
			compatAPIType:    "glm",
			inboundProtocol:  bindingspec.InboundOpenAI,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractChatCompletions,
			acceptProtocol:   bindingspec.InboundOpenAI,
			wantBundle:       "glm",
		},
		{
			name:             "glm_native_compat_zhipu_alias", // legacy vendor-name alias
			outboundProtocol: bindingspec.OutboundGLM,
			compatAPIType:    "zhipu",
			inboundProtocol:  bindingspec.InboundOpenAI,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractChatCompletions,
			acceptProtocol:   bindingspec.InboundOpenAI,
			wantBundle:       "glm",
		},
		{
			name:             "azure_openai_compat_azure",
			outboundProtocol: bindingspec.OutboundAzureOpenAI,
			compatAPIType:    "azure",
			inboundProtocol:  bindingspec.InboundOpenAI,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractChatCompletions,
			acceptProtocol:   bindingspec.InboundOpenAI,
			wantBundle:       "azure",
		},
		{
			name:             "doubao_ark_compat_doubao",
			outboundProtocol: bindingspec.OutboundDoubaoArk,
			compatAPIType:    "doubao",
			inboundProtocol:  bindingspec.InboundOpenAI,
			capability:       bindingspec.CapabilityChat,
			requestContract:  bindingspec.ContractChatCompletions,
			acceptProtocol:   bindingspec.InboundOpenAI,
			wantBundle:       "doubao",
		},
		{
			name:             "cohere_v2_compat_cohere_v2",
			outboundProtocol: bindingspec.OutboundCohereV2,
			compatAPIType:    "cohere_v2",
			inboundProtocol:  bindingspec.InboundOpenAI,
			capability:       bindingspec.CapabilityRerank,
			requestContract:  bindingspec.ContractRerank,
			acceptProtocol:   bindingspec.InboundOpenAI,
			wantBundle:       "cohere",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binding := ProtocolBinding{
				Name:             "b-" + tc.name,
				Priority:         1,
				OutboundProtocol: tc.outboundProtocol,
				CompatAPIType:    tc.compatAPIType,
				AuthScheme:       bindingspec.AuthBearer,
				Bridge:           tc.bridge,
				Accepts: []BindingAccept{{
					Protocol:        tc.acceptProtocol,
					Capabilities:    []string{tc.capability},
					RequestContract: tc.requestContract,
				}},
			}
			rc := &model.RequestContext{
				Model:           "m",
				InboundProtocol: tc.inboundProtocol,
				Capability:      tc.capability,
				RequestContract: tc.requestContract,
			}
			spec, _, _, err := buildOutboundSpecForBinding(rc, "prov-"+tc.name, binding)
			if err != nil {
				t.Fatalf("buildOutboundSpecForBinding: %v", err)
			}
			if spec.AdapterBundle != tc.wantBundle {
				t.Fatalf("AdapterBundle=%q, want %q; spec=%+v", spec.AdapterBundle, tc.wantBundle, spec)
			}
			// Equivalence proof: the stamped bundle must be identical to what
			// the legacy resolution path (AdapterBundleKey on the outbound
			// protocol enum) picks for this binding — this is the
			// zero-behavior-change guarantee for every live shape.
			legacy, ok := bindingspec.AdapterBundleKey(tc.outboundProtocol)
			if !ok {
				t.Fatalf("legacy AdapterBundleKey(%q) not registered", tc.outboundProtocol)
			}
			if spec.AdapterBundle != legacy {
				t.Fatalf("stamped bundle %q != legacy path bundle %q for outbound %q (compat=%q)",
					spec.AdapterBundle, legacy, tc.outboundProtocol, tc.compatAPIType)
			}
		})
	}
}

// Unknown outbound protocols must not gain a bundle from stamping: the spec
// carries an empty AdapterBundle so adapter resolution stays fail-closed
// exactly like the legacy path (nil adapter at dispatch).
func TestBuildOutboundSpec_AdapterBundleUnknownCompatFallsBackToOutbound(t *testing.T) {
	binding := ProtocolBinding{
		Name:             "b-unknown-compat",
		Priority:         1,
		OutboundProtocol: bindingspec.OutboundOpenAI,
		CompatAPIType:    "definitely_not_registered",
		AuthScheme:       bindingspec.AuthBearer,
		Accepts: []BindingAccept{{
			Protocol:        bindingspec.InboundOpenAI,
			Capabilities:    []string{bindingspec.CapabilityChat},
			RequestContract: bindingspec.ContractChatCompletions,
		}},
	}
	rc := &model.RequestContext{
		Model:           "m",
		InboundProtocol: bindingspec.InboundOpenAI,
		Capability:      bindingspec.CapabilityChat,
		RequestContract: bindingspec.ContractChatCompletions,
	}
	spec, _, _, err := buildOutboundSpecForBinding(rc, "prov-unknown-compat", binding)
	if err != nil {
		t.Fatalf("buildOutboundSpecForBinding: %v", err)
	}
	if spec.AdapterBundle != "openai" {
		t.Fatalf("AdapterBundle=%q, want fallback to outbound-protocol bundle %q", spec.AdapterBundle, "openai")
	}
}
