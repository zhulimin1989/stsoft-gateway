package routing

import (
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

func defaultSpecTestProvider(defaultBinding string) configsync.ProviderInfo {
	return configsync.ProviderInfo{
		ID:      "p1",
		BaseURL: "https://api.example.com",
		Status:  "active",
		ProtocolBindings: []configsync.ProtocolBinding{{
			Name:             "openai-chat",
			OutboundProtocol: "openai",
			PathPrefix:       "/v1",
			AuthScheme:       "bearer",
			TranslatorKey:    "passthrough",
			Accepts: []configsync.BindingAccept{{
				Protocol:        "openai",
				Capabilities:    []string{"chat"},
				RequestContract: "chat_completions",
			}},
		}},
		DefaultProtocolBinding: defaultBinding,
	}
}

func TestDefaultOutboundSpecResolver_ResolvesDefaultBinding(t *testing.T) {
	r := NewDefaultOutboundSpecResolver(MapProviderSnapshot{"p1": defaultSpecTestProvider("openai-chat")})
	spec, err := r.Resolve("p1", "gpt-4o")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if spec == nil || spec.BindingName != "openai-chat" || spec.PathTemplate != "/chat/completions" {
		t.Fatalf("spec=%+v, want openai-chat /chat/completions", spec)
	}
}

// ADR-0016 downstream lock: load-time pruning of the default binding clears
// default_protocol_binding to "". The probe-side resolver must fail closed for
// that provider only (per-call error, never a panic and never a provider-wide
// load failure).
func TestDefaultOutboundSpecResolver_ClearedDefaultFailsClosed(t *testing.T) {
	r := NewDefaultOutboundSpecResolver(MapProviderSnapshot{"p1": defaultSpecTestProvider("")})
	spec, err := r.Resolve("p1", "gpt-4o")
	if err == nil {
		t.Fatalf("cleared default_protocol_binding must fail closed, got spec=%+v", spec)
	}
	if !strings.Contains(err.Error(), "default_protocol_binding_required") {
		t.Fatalf("error=%v, want default_protocol_binding_required", err)
	}
}

// A default name that no longer exists in the binding set (the other dangling
// shape) must also fail closed per-call.
func TestDefaultOutboundSpecResolver_DanglingDefaultNameFailsClosed(t *testing.T) {
	r := NewDefaultOutboundSpecResolver(MapProviderSnapshot{"p1": defaultSpecTestProvider("no-such-binding")})
	spec, err := r.Resolve("p1", "gpt-4o")
	if err == nil {
		t.Fatalf("dangling default_protocol_binding must fail closed, got spec=%+v", spec)
	}
	if !strings.Contains(err.Error(), "default_binding_not_found") {
		t.Fatalf("error=%v, want default_binding_not_found", err)
	}
}

func TestDefaultOutboundSpecResolver_ProjectsStreamingUsageSupport(t *testing.T) {
	tests := []struct {
		name                string
		capabilityProfiles  []string
		unsupportedFeatures []string
		unsupportedParams   []string
		want                string
	}{
		{
			name:               "supported by streaming usage profile",
			capabilityProfiles: []string{"openai.chat_completions.streaming_usage"},
			want:               model.StreamingUsageSupportSupported,
		},
		{
			name:               "explicitly unsupported stream options wins",
			capabilityProfiles: []string{"openai.chat_completions.streaming_usage"},
			unsupportedParams:  []string{"stream_options"},
			want:               model.StreamingUsageSupportUnsupported,
		},
		{
			name: "missing capability is unknown",
			want: model.StreamingUsageSupportUnknown,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := defaultSpecTestProvider("openai-chat")
			binding := &provider.ProtocolBindings[0]
			binding.CapabilityProfiles = tt.capabilityProfiles
			binding.UnsupportedFeatures = tt.unsupportedFeatures
			binding.UnsupportedParams = tt.unsupportedParams

			r := NewDefaultOutboundSpecResolver(MapProviderSnapshot{"p1": provider})
			spec, err := r.Resolve("p1", "gpt-4o")
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if spec.StreamingUsageSupport != tt.want {
				t.Fatalf("StreamingUsageSupport=%q, want %q", spec.StreamingUsageSupport, tt.want)
			}
		})
	}
}

func TestBuildOutboundSpec_ProjectsRequestCorrelationModeFromBinding(t *testing.T) {
	rc := &model.RequestContext{
		Model:           "deepseek-v4-flash",
		InboundProtocol: bindingspec.InboundOpenAI,
		Capability:      bindingspec.CapabilityChat,
		RequestContract: bindingspec.ContractChatCompletions,
	}
	binding := ProtocolBinding{
		Name:                   "tokenhub-openai-chat",
		Accepts:                []BindingAccept{{Protocol: bindingspec.InboundOpenAI, Capabilities: []string{bindingspec.CapabilityChat}, RequestContract: bindingspec.ContractChatCompletions}},
		OutboundProtocol:       bindingspec.OutboundOpenAI,
		AuthScheme:             bindingspec.AuthBearer,
		RequestCorrelationMode: model.RequestCorrelationGatewayHeaderAndUserAgent,
	}

	spec, _, _, err := buildOutboundSpecForBinding(rc, "provider-without-special-case", binding)
	if err != nil {
		t.Fatalf("buildOutboundSpecForBinding: %v", err)
	}
	if spec.RequestCorrelationMode != model.RequestCorrelationGatewayHeaderAndUserAgent {
		t.Fatalf("RequestCorrelationMode=%q", spec.RequestCorrelationMode)
	}
}
