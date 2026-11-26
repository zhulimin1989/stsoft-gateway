package observe

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestRecordBindingShadow_BoundedLabels(t *testing.T) {
	bindingShadowTotal.Reset()
	bindingShadowMismatches.Reset()

	RecordBindingShadow("zhipu-prod", "match", "", false)
	RecordBindingShadow("zhipu-prod", "mismatch", "selected_binding_diff", true)
	RecordBindingShadow("", "", "", true)

	totalExpected := strings.TrimSpace(`
# HELP gw_binding_shadow_total Binding resolver shadow comparisons by provider and result.
# TYPE gw_binding_shadow_total counter
gw_binding_shadow_total{provider_id="unknown",result="unknown"} 1
gw_binding_shadow_total{provider_id="zhipu-prod",result="match"} 1
gw_binding_shadow_total{provider_id="zhipu-prod",result="mismatch"} 1
`)
	if err := testutil.CollectAndCompare(bindingShadowTotal, strings.NewReader(totalExpected+"\n")); err != nil {
		t.Errorf("total metric mismatch: %v", err)
	}

	mismatchExpected := strings.TrimSpace(`
# HELP gw_binding_shadow_mismatch_total Binding resolver shadow mismatches by provider and reason.
# TYPE gw_binding_shadow_mismatch_total counter
gw_binding_shadow_mismatch_total{provider_id="unknown",reason="unknown"} 1
gw_binding_shadow_mismatch_total{provider_id="zhipu-prod",reason="selected_binding_diff"} 1
`)
	if err := testutil.CollectAndCompare(bindingShadowMismatches, strings.NewReader(mismatchExpected+"\n")); err != nil {
		t.Errorf("mismatch metric mismatch: %v", err)
	}
}

func TestRecordOutboundSpecShadowMismatch_BoundedLabels(t *testing.T) {
	outboundSpecShadowMismatches.Reset()

	RecordOutboundSpecShadowMismatch("zhipu-prod", "path_prefix")
	RecordOutboundSpecShadowMismatch("", "")

	expected := strings.TrimSpace(`
# HELP gw_outbound_spec_shadow_mismatch_total OutboundSpec shadow mismatches between legacy plan fields and shadow outbound request spec.
# TYPE gw_outbound_spec_shadow_mismatch_total counter
gw_outbound_spec_shadow_mismatch_total{field="path_prefix",provider_id="zhipu-prod"} 1
gw_outbound_spec_shadow_mismatch_total{field="unknown",provider_id="unknown"} 1
`)
	if err := testutil.CollectAndCompare(outboundSpecShadowMismatches, strings.NewReader(expected+"\n")); err != nil {
		t.Errorf("metric mismatch: %v", err)
	}
}

func TestRecordResolvedAPITypeMiss_BoundedLabels(t *testing.T) {
	resolvedAPITypeMisses.Reset()

	RecordResolvedAPITypeMiss("zhipu-prod", "glm_typo")
	RecordResolvedAPITypeMiss("", "")

	expected := strings.TrimSpace(`
# HELP gw_resolved_api_type_miss_total Resolved api_type values that missed providerprofile.ResolveAPITypeSpec.
# TYPE gw_resolved_api_type_miss_total counter
gw_resolved_api_type_miss_total{provider_id="unknown",resolved_api_type="unknown"} 1
gw_resolved_api_type_miss_total{provider_id="zhipu-prod",resolved_api_type="glm_typo"} 1
`)
	if err := testutil.CollectAndCompare(resolvedAPITypeMisses, strings.NewReader(expected+"\n")); err != nil {
		t.Errorf("metric mismatch: %v", err)
	}
}

func TestRecordCapabilityShadowMismatch_BoundedLabels(t *testing.T) {
	capabilityShadowMismatches.Reset()

	RecordCapabilityShadowMismatch("/v1/chat/completions", "chat", "embeddings")
	RecordCapabilityShadowMismatch("", "embeddings", "chat")
	RecordCapabilityShadowMismatch("/v1/rerank", "", "chat")

	expected := strings.TrimSpace(`
# HELP gw_capability_shadow_mismatch_total Binding migration shadow mismatches between legacy CallType-derived capability and RequestContext.Capability.
# TYPE gw_capability_shadow_mismatch_total counter
gw_capability_shadow_mismatch_total{endpoint="/v1/chat/completions",legacy_capability="chat",new_capability="embeddings"} 1
gw_capability_shadow_mismatch_total{endpoint="unknown",legacy_capability="embeddings",new_capability="chat"} 1
`)
	if err := testutil.CollectAndCompare(capabilityShadowMismatches, strings.NewReader(expected+"\n")); err != nil {
		t.Errorf("metric mismatch: %v", err)
	}
}
