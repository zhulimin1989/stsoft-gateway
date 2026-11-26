package upstream

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerprofile"
)

// G4 D1: adapter resolution prefers the planner-stamped
// OutboundSpec.AdapterBundle and falls back to the legacy
// bindingspec.AdapterBundleKey(outbound_protocol) path when the stamp is
// absent (probe/minimal specs built outside the planner).
//
// Equivalence proof at the adapter level: for every live outbound protocol,
// a spec WITH the stamped bundle must resolve the exact same adapter
// instances as a spec WITHOUT it (legacy path). This is the runtime half of
// the routing-level stamping proof table.
func TestResolveAdaptersForPlan_StampEquivalentToLegacyPath(t *testing.T) {
	reg := NewDefaultAdapterRegistry(providerprofile.NewRegistry())

	protocols := []string{
		bindingspec.OutboundOpenAI,          // live: openai←openai_compatible / openai←glm_coding 桥线
		bindingspec.OutboundAnthropic,       // live: anthropic←anthropic_native
		bindingspec.OutboundGemini,          // live: gemini←gemini_native
		bindingspec.OutboundGLMCoding,       // live: glm_coding←glm_coding
		bindingspec.OutboundGLM,             // zero-live vendor shape, still compiled by publisher
		bindingspec.OutboundOpenAIResponses, // responses line
		bindingspec.OutboundDoubaoArk,
		bindingspec.OutboundAzureOpenAI,
		bindingspec.OutboundCohereV2,
	}

	for _, proto := range protocols {
		t.Run(proto, func(t *testing.T) {
			bundle, ok := bindingspec.AdapterBundleKey(proto)
			if !ok {
				t.Fatalf("AdapterBundleKey(%q) not registered", proto)
			}
			legacyPlan := model.AttemptPlan{
				ProviderID:   "p",
				OutboundSpec: &model.OutboundSpec{OutboundProtocol: proto},
			}
			stampedPlan := model.AttemptPlan{
				ProviderID:   "p",
				OutboundSpec: &model.OutboundSpec{OutboundProtocol: proto, AdapterBundle: bundle},
			}

			legacyReq := reg.ResolveRequestAdapterForPlan(legacyPlan)
			stampedReq := reg.ResolveRequestAdapterForPlan(stampedPlan)
			if legacyReq == nil || stampedReq == nil {
				t.Fatalf("request adapter nil: legacy=%v stamped=%v", legacyReq, stampedReq)
			}
			if legacyReq != stampedReq {
				t.Fatalf("request adapter diverged: legacy=%s stamped=%s", legacyReq.Name(), stampedReq.Name())
			}

			legacyResp := reg.ResolveResponseAdapterForPlan(legacyPlan)
			stampedResp := reg.ResolveResponseAdapterForPlan(stampedPlan)
			if legacyResp == nil || stampedResp == nil {
				t.Fatalf("response adapter nil: legacy=%v stamped=%v", legacyResp, stampedResp)
			}
			if legacyResp != stampedResp {
				t.Fatalf("response adapter diverged: legacy=%s stamped=%s", legacyResp.Name(), stampedResp.Name())
			}

			if lk, sk := reg.ResolveAdapterKeyForPlan(legacyPlan), reg.ResolveAdapterKeyForPlan(stampedPlan); lk != sk || sk != bundle {
				t.Fatalf("adapter key diverged: legacy=%q stamped=%q want=%q", lk, sk, bundle)
			}

			legacyBinding := reg.ResolveBindingForPlan(legacyPlan)
			stampedBinding := reg.ResolveBindingForPlan(stampedPlan)
			if legacyBinding != stampedBinding {
				t.Fatalf("provider binding diverged: legacy=%+v stamped=%+v", legacyBinding, stampedBinding)
			}
			if stampedBinding.BundleKey != bundle {
				t.Fatalf("BundleKey=%q, want %q", stampedBinding.BundleKey, bundle)
			}

			legacyRerank := reg.ResolveRerankAdapterForPlan(legacyPlan)
			stampedRerank := reg.ResolveRerankAdapterForPlan(stampedPlan)
			if legacyRerank != stampedRerank {
				t.Fatalf("rerank adapter diverged for %q", proto)
			}
			if proto == bindingspec.OutboundCohereV2 && stampedRerank == nil {
				t.Fatal("cohere_v2 must resolve a rerank adapter")
			}
		})
	}
}

// The stamp WINS over the outbound protocol when both are present. This is
// the G4 P2 forward-lock: after the GLM coding republish flips
// outbound_protocol to "openai" with compat_api_type=glm_coding, the stamped
// bundle "glm" must keep selecting the Zhipu adapter (thinking/tool_stream
// injection), not the plain OpenAI one.
func TestResolveAdaptersForPlan_StampTakesPrecedenceOverOutboundProtocol(t *testing.T) {
	reg := NewDefaultAdapterRegistry(providerprofile.NewRegistry())

	plan := model.AttemptPlan{
		ProviderID: "p",
		OutboundSpec: &model.OutboundSpec{
			OutboundProtocol: bindingspec.OutboundOpenAI,
			AdapterBundle:    "glm",
		},
	}

	glmBundle, ok := reg.GetProtocolBundle("glm")
	if !ok {
		t.Fatal("glm bundle not registered")
	}
	openaiBundle, ok := reg.GetProtocolBundle("openai")
	if !ok {
		t.Fatal("openai bundle not registered")
	}

	got := reg.ResolveRequestAdapterForPlan(plan)
	if got != glmBundle.Request {
		t.Fatalf("request adapter=%v, want glm bundle request adapter", got)
	}
	if got == openaiBundle.Request {
		t.Fatal("request adapter must not fall back to the openai bundle when AdapterBundle=glm")
	}
	if gotResp := reg.ResolveResponseAdapterForPlan(plan); gotResp != glmBundle.Response {
		t.Fatalf("response adapter=%v, want glm bundle response adapter", gotResp)
	}
	if key := reg.ResolveAdapterKeyForPlan(plan); key != "glm" {
		t.Fatalf("adapter key=%q, want glm", key)
	}
	if binding := reg.ResolveBindingForPlan(plan); binding.BundleKey != "glm" || binding.UpstreamProtocol != bindingspec.OutboundOpenAI {
		t.Fatalf("binding=%+v, want BundleKey=glm UpstreamProtocol=openai", binding)
	}
}

// Fail-closed semantics are unchanged: a missing OutboundSpec, an empty
// spec, or an unknown outbound protocol still resolve to nil / empty so
// dispatch fails closed instead of guessing from provider_id.
func TestResolveAdaptersForPlan_FailClosedUnchanged(t *testing.T) {
	reg := NewDefaultAdapterRegistry(providerprofile.NewRegistry())

	cases := []struct {
		name string
		plan model.AttemptPlan
	}{
		{"nil_outbound_spec", model.AttemptPlan{ProviderID: "p"}},
		{"empty_outbound_spec", model.AttemptPlan{ProviderID: "p", OutboundSpec: &model.OutboundSpec{}}},
		{"unknown_outbound_protocol", model.AttemptPlan{ProviderID: "p", OutboundSpec: &model.OutboundSpec{OutboundProtocol: "not_registered"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := reg.ResolveRequestAdapterForPlan(tc.plan); got != nil {
				t.Fatalf("request adapter=%v, want nil", got)
			}
			if got := reg.ResolveResponseAdapterForPlan(tc.plan); got != nil {
				t.Fatalf("response adapter=%v, want nil", got)
			}
			if got := reg.ResolveRerankAdapterForPlan(tc.plan); got != nil {
				t.Fatalf("rerank adapter=%v, want nil", got)
			}
			if got := reg.ResolveAdapterKeyForPlan(tc.plan); got != "" {
				t.Fatalf("adapter key=%q, want empty", got)
			}
			if got := reg.ResolveBindingForPlan(tc.plan); got != (ProviderBinding{ProviderID: "p"}) {
				t.Fatalf("binding=%+v, want zero binding with provider id", got)
			}
		})
	}
}
