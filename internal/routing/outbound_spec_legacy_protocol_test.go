package routing

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// G4 P1: after configsync load normalization rewrites a legacy vendor
// outbound protocol to its pure dialect, the binding carries the original
// value in LegacyOutboundProtocol. The planner must
//
//  1. keep the vendor adapter bundle selected even when compat_api_type is
//     absent (D1 second preference — covers compat-less legacy data), and
//  2. stamp OutboundSpec.LegacyProtocol so attempt/request events can carry
//     the pre-G4 grouping key (R9).
func TestBuildOutboundSpec_LegacyOutboundProtocolPreservesBundle(t *testing.T) {
	cases := []struct {
		name           string
		legacyProtocol string
		compatAPIType  string
		wantBundle     string
	}{
		// live GLM coding shape: compat present — compat rule wins, legacy
		// value must agree (P0 pin: bundle == AdapterBundleKey(legacy)).
		{"glm_coding_with_compat", "glm_coding", "glm_coding", "glm"},
		// compat-less legacy data: the ORIGINAL vendor value is the only
		// bundle signal left after normalization.
		{"glm_coding_no_compat", "glm_coding", "", "glm"},
		{"glm_no_compat", "glm", "", "glm"},
		{"doubao_ark_no_compat", "doubao_ark", "", "doubao"},
		{"azure_openai_no_compat", "azure_openai", "", "azure"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binding := ProtocolBinding{
				Name:                   "b-" + tc.name,
				Priority:               1,
				OutboundProtocol:       bindingspec.OutboundOpenAI, // post-normalization
				LegacyOutboundProtocol: tc.legacyProtocol,
				CompatAPIType:          tc.compatAPIType,
				PathPrefix:             "/api/coding/paas/v4",
				AuthScheme:             bindingspec.AuthBearer,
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
			spec, _, _, err := buildOutboundSpecForBinding(rc, "prov", binding)
			if err != nil {
				t.Fatalf("buildOutboundSpecForBinding: %v", err)
			}
			if spec.AdapterBundle != tc.wantBundle {
				t.Fatalf("AdapterBundle=%q, want %q (legacy=%q compat=%q)",
					spec.AdapterBundle, tc.wantBundle, tc.legacyProtocol, tc.compatAPIType)
			}
			// Bundle-equivalence pin: normalized selection must equal what
			// the pre-normalization binding (vendor outbound enum) resolved.
			preNormalization, ok := bindingspec.AdapterBundleKey(tc.legacyProtocol)
			if !ok || spec.AdapterBundle != preNormalization {
				t.Fatalf("bundle %q != pre-normalization bundle %q (ok=%v)", spec.AdapterBundle, preNormalization, ok)
			}
			if spec.LegacyProtocol != tc.legacyProtocol {
				t.Fatalf("spec.LegacyProtocol=%q, want %q", spec.LegacyProtocol, tc.legacyProtocol)
			}
			// PathPrefix / auth flow through untouched.
			if spec.PathPrefix != "/api/coding/paas/v4" || spec.AuthScheme != bindingspec.AuthBearer {
				t.Fatalf("spec URL/auth fields mutated: %+v", spec)
			}
		})
	}
}

func TestBuildOutboundSpec_PureBindingHasEmptyLegacyProtocol(t *testing.T) {
	binding := ProtocolBinding{
		Name:             "b-pure",
		Priority:         1,
		OutboundProtocol: bindingspec.OutboundOpenAI,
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
	spec, _, _, err := buildOutboundSpecForBinding(rc, "prov", binding)
	if err != nil {
		t.Fatalf("buildOutboundSpecForBinding: %v", err)
	}
	if spec.LegacyProtocol != "" {
		t.Fatalf("LegacyProtocol=%q, want empty for pure binding", spec.LegacyProtocol)
	}
	if spec.AdapterBundle != "openai" {
		t.Fatalf("AdapterBundle=%q, want openai", spec.AdapterBundle)
	}
}
