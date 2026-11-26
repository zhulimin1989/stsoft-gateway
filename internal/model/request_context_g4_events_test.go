package model

import "testing"

// G4 P1 (R9): every attempt event must carry the adapter bundle that
// executed it plus the pre-normalization vendor protocol, so dashboards can
// re-key BEFORE P2 flips upstream_protocol from glm_coding to openai.
func TestAddAttempt_CarriesAdapterBundleAndLegacyProtocol(t *testing.T) {
	rc := NewRequestContext(60000)
	plan := AttemptPlan{
		ProviderID: "zhipu-coding",
		OutboundSpec: &OutboundSpec{
			BindingName:      "glm-coding-chat",
			OutboundProtocol: "openai",
			AdapterBundle:    "glm",
			LegacyProtocol:   "glm_coding",
		},
	}
	rc.AddAttempt(plan, 0, &UpstreamResult{Success: true, StatusCode: 200}, "success")

	if len(rc.EventAttempts) != 1 {
		t.Fatalf("attempts=%d, want 1", len(rc.EventAttempts))
	}
	attempt := rc.EventAttempts[0]
	if attempt.AdapterBundle != "glm" {
		t.Fatalf("attempt.AdapterBundle=%q, want glm", attempt.AdapterBundle)
	}
	if attempt.LegacyProtocol != "glm_coding" {
		t.Fatalf("attempt.LegacyProtocol=%q, want glm_coding", attempt.LegacyProtocol)
	}
}

func TestAddAttempt_NilSpecLeavesG4FieldsEmpty(t *testing.T) {
	rc := NewRequestContext(60000)
	rc.AddAttempt(AttemptPlan{ProviderID: "p"}, 0, nil, "no_spec")
	attempt := rc.EventAttempts[0]
	if attempt.AdapterBundle != "" || attempt.LegacyProtocol != "" {
		t.Fatalf("nil-spec attempt must leave G4 fields empty: %+v", attempt)
	}
}

func TestAddAttempt_PureBindingHasEmptyLegacyProtocol(t *testing.T) {
	rc := NewRequestContext(60000)
	plan := AttemptPlan{
		ProviderID: "openai",
		OutboundSpec: &OutboundSpec{
			BindingName:      "openai-chat",
			OutboundProtocol: "openai",
			AdapterBundle:    "openai",
		},
	}
	rc.AddAttempt(plan, 0, &UpstreamResult{Success: true, StatusCode: 200}, "success")
	attempt := rc.EventAttempts[0]
	if attempt.AdapterBundle != "openai" {
		t.Fatalf("attempt.AdapterBundle=%q, want openai", attempt.AdapterBundle)
	}
	if attempt.LegacyProtocol != "" {
		t.Fatalf("attempt.LegacyProtocol=%q, want empty for pure binding", attempt.LegacyProtocol)
	}
}
