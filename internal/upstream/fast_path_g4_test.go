package upstream

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// G4 P1 equivalence lock for the two vendor-execution behavior tables that
// were keyed by the exact outbound protocol string:
//
//   - outboundBodyRewriteTriggerKeys ("openai" → max_tokens forces convert)
//   - modelAliasPatchPassthroughPairs ((openai, openai) may alias-patch raw)
//
// Pre-G4 the GLM coding line carried outbound=glm_coding, which matched
// NEITHER table: a max_tokens body zero-copied untouched, and a model-alias
// mismatch always took the full convert path (chat.Zhipu.BuildRequest with
// std → reasoning_effort→thinking swap). After load normalization the same
// line reads outbound=openai — if these decisions still keyed on the
// protocol string, max_tokens bodies would suddenly detour through convert
// (max_tokens→max_completion_tokens rewrite GLM doesn't read) and alias
// mismatches would raw-patch WITHOUT the std-aware zhipu body adaptation
// (risk R2, silent reasoning loss). Keying on the planner-stamped adapter
// bundle keeps both decisions attached to the vendor execution profile:
// bundle "glm" is absent from both tables, exactly like outbound
// "glm_coding" was; for pure lines bundle key == protocol name, so nothing
// else moves.
func glmCodingNormalizedPlan() model.AttemptPlan {
	return model.AttemptPlan{
		ProviderID:    "zhipu-coding",
		UpstreamModel: "glm-4.7",
		OutboundSpec: &model.OutboundSpec{
			BindingName:      "glm-coding-chat",
			OutboundProtocol: "openai", // post-normalization
			AdapterBundle:    "glm",    // preserved vendor bundle
			LegacyProtocol:   "glm_coding",
			PathPrefix:       "/api/coding/paas/v4",
			AuthScheme:       "bearer",
		},
	}
}

func pureOpenAIPlan() model.AttemptPlan {
	return model.AttemptPlan{
		ProviderID:    "openai",
		UpstreamModel: "gpt-4o",
		OutboundSpec: &model.OutboundSpec{
			BindingName:      "openai-chat",
			OutboundProtocol: "openai",
			AdapterBundle:    "openai",
			PathPrefix:       "/v1",
			AuthScheme:       "bearer",
		},
	}
}

func TestCanZeroCopyPassthrough_GLMBundleKeepsMaxTokensZeroCopy(t *testing.T) {
	p := DefaultFastPathPolicy()
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         []byte(`{"model":"glm-4.7","max_tokens":64,"messages":[]}`),
		Hints:           model.RoutingHints{Model: "glm-4.7"},
	}
	if !p.CanZeroCopyPassthrough(rc, glmCodingNormalizedPlan(), "openai") {
		t.Fatal("max_tokens body must still zero-copy on the glm bundle (pre-G4 glm_coding behavior); " +
			"forcing convert would rewrite max_tokens into a field GLM does not read")
	}
}

func TestCanZeroCopyPassthrough_OpenAIBundleMaxTokensStillForcesConvert(t *testing.T) {
	p := DefaultFastPathPolicy()
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         []byte(`{"model":"gpt-4o","max_tokens":64,"messages":[]}`),
		Hints:           model.RoutingHints{Model: "gpt-4o"},
	}
	if p.CanZeroCopyPassthrough(rc, pureOpenAIPlan(), "openai") {
		t.Fatal("openai bundle must keep the max_tokens convert detour " +
			"(docs/2026-05-20-fast-path-max-tokens-bug.md)")
	}
}

func TestSameWireModelAliasPatch_GLMBundleStaysConvertPath(t *testing.T) {
	p := DefaultFastPathPolicy()
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         []byte(`{"model":"glm-alias","messages":[]}`),
		Hints:           model.RoutingHints{Model: "glm-alias"}, // != UpstreamModel glm-4.7
	}
	if canSameWireModelAliasPatch(p, rc, glmCodingNormalizedPlan(), "openai") {
		t.Fatal("model-alias mismatch on the glm bundle must keep the full convert path " +
			"(raw patch would skip the std-aware reasoning_effort→thinking swap — R2)")
	}
}

func TestSameWireModelAliasPatch_OpenAIBundleStillAllowed(t *testing.T) {
	p := DefaultFastPathPolicy()
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         []byte(`{"model":"gpt-alias","messages":[]}`),
		Hints:           model.RoutingHints{Model: "gpt-alias"}, // != UpstreamModel gpt-4o
	}
	if !canSameWireModelAliasPatch(p, rc, pureOpenAIPlan(), "openai") {
		t.Fatal("(openai inbound, openai bundle) alias patch must stay allowed (pre-G4 behavior)")
	}
}

// Plans without an OutboundSpec (probe/legacy shims) fall back to the
// upstream protocol string — the pre-G4 keying, unchanged.
func TestVendorBehaviorKey_NoSpecFallsBackToProtocol(t *testing.T) {
	p := DefaultFastPathPolicy()
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         []byte(`{"model":"gpt-4o","max_tokens":64}`),
		Hints:           model.RoutingHints{Model: "gpt-4o"},
	}
	if p.CanZeroCopyPassthrough(rc, model.AttemptPlan{UpstreamModel: "gpt-4o"}, "openai") {
		t.Fatal("no-spec plan must keep protocol-string keying: openai + max_tokens forces convert")
	}
}
