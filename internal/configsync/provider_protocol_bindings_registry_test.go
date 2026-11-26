package configsync

import (
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
)

func TestValidateProviderProtocolBindingsRegistry_Valid(t *testing.T) {
	p := validProviderWithProtocolBinding()
	p.ProtocolBindings[0].TranslatorKey = "standard_to_openai"
	if err := ValidateProviderProtocolBindingsRegistry(p); err != nil {
		t.Fatalf("ValidateProviderProtocolBindingsRegistry: %v", err)
	}
}

func TestValidateProviderProtocolBindingsRegistry_PassthroughSkipsMatrix(t *testing.T) {
	p := validProviderWithProtocolBinding()
	p.ProtocolBindings[0].TranslatorKey = "passthrough"
	if err := ValidateProviderProtocolBindingsRegistry(p); err != nil {
		t.Fatalf("passthrough should not require matrix entry: %v", err)
	}
}

func TestValidateProviderProtocolBindingsRegistry_RejectsUnknownCodeBoundFields(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ProviderInfo)
	}{
		{"unknown inbound", func(p *ProviderInfo) { p.ProtocolBindings[0].Accepts[0].Protocol = "openai_compat" }},
		{"unknown capability", func(p *ProviderInfo) { p.ProtocolBindings[0].Accepts[0].Capabilities = []string{"embed"} }},
		{"unknown contract", func(p *ProviderInfo) { p.ProtocolBindings[0].Accepts[0].RequestContract = "chat" }},
		{"unknown outbound", func(p *ProviderInfo) { p.ProtocolBindings[0].OutboundProtocol = "zhipu" }},
		{"unknown auth", func(p *ProviderInfo) { p.ProtocolBindings[0].AuthScheme = "api-key" }},
		{"unknown translator", func(p *ProviderInfo) { p.ProtocolBindings[0].TranslatorKey = "openai_to_glm" }},
		{"unknown compat", func(p *ProviderInfo) { p.ProtocolBindings[0].CompatAPIType = "glm_typo" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := validProviderWithProtocolBinding()
			p.ProtocolBindings[0].TranslatorKey = "passthrough"
			tc.mutate(&p)
			if err := ValidateProviderProtocolBindingsRegistry(p); err == nil {
				t.Fatal("expected registry validation error")
			}
		})
	}
}

// F3 (design §14): the outbound protocol must be able to express every
// declared (capability, request_contract). A glm binding that accepts
// count_tokens has no upstream verb for it and must be rejected at startup,
// not deferred to a request-time path_template_not_found.
func TestValidateProviderProtocolBindingsRegistry_RejectsCapabilityNotExpressibleByOutbound(t *testing.T) {
	p := validProviderWithProtocolBinding()
	p.ProtocolBindings[0].OutboundProtocol = "glm"
	p.ProtocolBindings[0].AuthScheme = "bearer"
	p.ProtocolBindings[0].TranslatorKey = "passthrough"
	p.ProtocolBindings[0].Accepts[0] = BindingAccept{
		Protocol:        "anthropic",
		Capabilities:    []string{"count_tokens"},
		RequestContract: "anthropic_count_tokens",
	}
	if err := ValidateProviderProtocolBindingsRegistry(p); err == nil {
		t.Fatal("expected capability_not_supported_by_outbound startup error")
	}
}

func TestValidateProviderProtocolBindingsRegistry_RejectsUnsupportedTranslatorMatrix(t *testing.T) {
	p := validProviderWithProtocolBinding()
	p.ProtocolBindings[0].OutboundProtocol = "anthropic"
	p.ProtocolBindings[0].CompatAPIType = "anthropic"
	p.ProtocolBindings[0].TranslatorKey = "standard_to_openai" // registered translator, wrong matrix for openai->anthropic
	if err := ValidateProviderProtocolBindingsRegistry(p); err == nil {
		t.Fatal("expected unsupported translator matrix error")
	}
}

func TestProtocolBindingValidate_KnownBridgeAllowed(t *testing.T) {
	p := validProviderWithProtocolBinding()
	p.ProtocolBindings[0].Name = "anthropic-to-openai-chat"
	p.ProtocolBindings[0].Accepts[0].Protocol = bindingspec.InboundAnthropic
	p.ProtocolBindings[0].Accepts[0].RequestContract = bindingspec.ContractAnthropicMessages
	p.ProtocolBindings[0].OutboundProtocol = bindingspec.OutboundOpenAI
	p.ProtocolBindings[0].TranslatorKey = bindingspec.TranslatorStandardToOpenAI
	p.ProtocolBindings[0].Bridge = bindingspec.BridgeAnthropicToOpenAIChat
	p.ProtocolBindings[0].AuthScheme = bindingspec.AuthBearer
	p.DefaultProtocolBinding = p.ProtocolBindings[0].Name

	if err := ValidateProviderProtocolBindingsRegistry(p); err != nil {
		t.Fatalf("ValidateProviderProtocolBindingsRegistry: %v", err)
	}
}

func TestProtocolBindingValidate_UnknownBridgeRejected(t *testing.T) {
	p := validProviderWithProtocolBinding()
	p.ProtocolBindings[0].Bridge = "moonshot_to_mars"

	err := ValidateProviderProtocolBindingsRegistry(p)
	if err == nil {
		t.Fatal("expected unknown bridge to be rejected")
	}
	if !strings.Contains(err.Error(), "cross_protocol_bridge_unknown") {
		t.Fatalf("error=%v, want cross_protocol_bridge_unknown", err)
	}
}

func TestValidate_EmptyTranslatorCrossProtocolRejected(t *testing.T) {
	p := validProviderWithProtocolBinding()
	p.ProtocolBindings[0].Name = "anthropic-to-openai-chat"
	p.ProtocolBindings[0].Accepts[0].Protocol = bindingspec.InboundAnthropic
	p.ProtocolBindings[0].Accepts[0].RequestContract = bindingspec.ContractAnthropicMessages
	p.ProtocolBindings[0].OutboundProtocol = bindingspec.OutboundOpenAI
	p.ProtocolBindings[0].TranslatorKey = ""
	p.ProtocolBindings[0].AuthScheme = bindingspec.AuthBearer
	p.DefaultProtocolBinding = p.ProtocolBindings[0].Name

	err := ValidateProviderProtocolBindingsRegistry(p)
	if err == nil {
		t.Fatal("expected empty-translator cross-protocol binding to be rejected")
	}
	if !strings.Contains(err.Error(), bindingspec.CrossProtocolBridgeRequired) {
		t.Fatalf("error=%v, want %s", err, bindingspec.CrossProtocolBridgeRequired)
	}
}

func TestValidate_EmptyTranslatorSameWireAllowed(t *testing.T) {
	p := validProviderWithProtocolBinding()
	p.ProtocolBindings[0].TranslatorKey = ""
	if err := ValidateProviderProtocolBindingsRegistry(p); err != nil {
		t.Fatalf("same-wire empty translator should be allowed: %v", err)
	}
}

func TestValidateProviderProtocolBindingsRegistry_ValidatesCapabilityContract(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*ProviderInfo)
	}{
		{"unknown profile", func(p *ProviderInfo) { p.ProtocolBindings[0].CapabilityProfiles = []string{"openai.chat.typo"} }},
		{"unknown supported feature", func(p *ProviderInfo) { p.ProtocolBindings[0].SupportedFeatures = []string{"tools"} }},
		{"unknown unsupported feature", func(p *ProviderInfo) { p.ProtocolBindings[0].UnsupportedFeatures = []string{"bad_feature"} }},
		{"unknown supported param", func(p *ProviderInfo) { p.ProtocolBindings[0].SupportedParams = []string{"bad_param"} }},
		{"unknown unsupported param", func(p *ProviderInfo) { p.ProtocolBindings[0].UnsupportedParams = []string{"bad_param"} }},
		{"unknown param constraint", func(p *ProviderInfo) {
			p.ProtocolBindings[0].ParamConstraints = map[string][]string{"bad_param": {"x"}}
		}},
		{"unknown feature constraint", func(p *ProviderInfo) {
			p.ProtocolBindings[0].FeatureConstraints = map[string]string{"bad_feature": "false"}
		}},
		{"unknown combination field", func(p *ProviderInfo) {
			p.ProtocolBindings[0].CombinationConstraints = []capabilityprofile.CombinationConstraint{{
				When:     map[string]string{"bad_param": "true"},
				Requires: map[string]string{"stream": "true"},
			}}
		}},
		{"empty combination requires", func(p *ProviderInfo) {
			p.ProtocolBindings[0].CombinationConstraints = []capabilityprofile.CombinationConstraint{{
				When: map[string]string{"stream_options.include_usage": "true"},
			}}
		}},
		{"unknown request param policy param", func(p *ProviderInfo) {
			p.ProtocolBindings[0].RequestParamPolicy = map[string]capabilityprofile.RequestParamPolicy{
				"bad_param": {OnMismatch: "reject"},
			}
		}},
		{"unknown request param policy action", func(p *ProviderInfo) {
			p.ProtocolBindings[0].RequestParamPolicy = map[string]capabilityprofile.RequestParamPolicy{
				"temperature": {UpstreamBehavior: "fixed", FixedValue: "1", OnMismatch: "silently_fix"},
			}
		}},
		{"unknown field disposition action", func(p *ProviderInfo) {
			p.ProtocolBindings[0].FieldDisposition = &FieldDispositionConfig{Request: map[string]string{"thinking": "presrve"}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := validProviderWithProtocolBinding()
			tc.mut(&p)
			if err := ValidateProviderProtocolBindingsRegistry(p); err == nil {
				t.Fatalf("expected invalid capability contract")
			}
		})
	}
}

func TestValidateProviderProtocolBindingsRegistry_AcceptsCapabilityContract(t *testing.T) {
	p := validProviderWithProtocolBinding()
	p.ProtocolBindings[0].CapabilityProfiles = []string{"openai.chat_completions.base", "openai.chat_completions.tools"}
	p.ProtocolBindings[0].SupportedFeatures = []string{"function_tools"}
	p.ProtocolBindings[0].UnsupportedFeatures = []string{"streaming_tools"}
	p.ProtocolBindings[0].SupportedParams = []string{"tools", "tool_choice"}
	p.ProtocolBindings[0].UnsupportedParams = []string{"reasoning_effort"}
	p.ProtocolBindings[0].ParamConstraints = map[string][]string{"tool_choice": {"auto", "none"}}
	p.ProtocolBindings[0].FeatureConstraints = map[string]string{"streaming_tools": "false"}
	p.ProtocolBindings[0].CombinationConstraints = []capabilityprofile.CombinationConstraint{{
		When:     map[string]string{"stream_options.include_usage": "true"},
		Requires: map[string]string{"stream": "true"},
	}}
	p.ProtocolBindings[0].RequestParamPolicy = map[string]capabilityprofile.RequestParamPolicy{
		"temperature": {
			Category:         "sampling",
			UpstreamBehavior: "fixed",
			FixedValue:       "1",
			OnEqual:          "omit",
			OnMismatch:       "omit_with_warning",
		},
	}
	enabled := true
	p.ProtocolBindings[0].CompatibilityMode = &capabilityprofile.CompatibilityMode{OpenAIClientDefaults: &enabled}
	p.ProtocolBindings[0].FieldDisposition = &FieldDispositionConfig{
		Request:  map[string]string{"thinking": "preserve"},
		Response: map[string]string{"reasoning_details": "preserve_vendor_extra"},
	}
	if err := ValidateProviderProtocolBindingsRegistry(p); err != nil {
		t.Fatalf("ValidateProviderProtocolBindingsRegistry: %v", err)
	}
}
