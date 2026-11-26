package routing

import (
	"errors"
	"testing"
)

func TestSummarizeProviderBindingRejects_AggregatesReasons(t *testing.T) {
	resolved := ResolvedBinding{RejectReasons: map[string]string{
		"glm":      "protocol_denied",
		"openai":   "protocol_denied",
		"fallback": "binding_not_matched",
	}}

	summary := SummarizeProviderBindingRejects("zhipu", resolved, errors.New("binding_not_available"))
	if summary.ProviderID != "zhipu" || summary.Result != "reject" || summary.Reason != "binding_not_available" {
		t.Fatalf("unexpected summary header: %+v", summary)
	}
	if summary.RejectedBindings != 3 {
		t.Fatalf("RejectedBindings=%d, want 3", summary.RejectedBindings)
	}
	if summary.ReasonCounts["protocol_denied"] != 2 || summary.ReasonCounts["binding_not_matched"] != 1 {
		t.Fatalf("reason counts mismatch: %#v", summary.ReasonCounts)
	}
	if summary.BindingReasons["glm"] != "protocol_denied" {
		t.Fatalf("binding reasons missing: %#v", summary.BindingReasons)
	}
}

func TestSummarizeProviderBindingRejects_SelectedStillCarriesPriorRejects(t *testing.T) {
	resolved := ResolvedBinding{Binding: validProtocolBinding(), RejectReasons: map[string]string{"other": "binding_not_matched"}}
	summary := SummarizeProviderBindingRejects("zhipu", resolved, nil)
	if summary.Result != "selected" || summary.Reason != "" {
		t.Fatalf("selected summary mismatch: %+v", summary)
	}
	if summary.ReasonCounts["binding_not_matched"] != 1 {
		t.Fatalf("selected prior reject not counted: %#v", summary.ReasonCounts)
	}
}

func TestSummarizeProviderBindingRejects_ClonesRejectMap(t *testing.T) {
	rejects := map[string]string{"a": "binding_not_matched"}
	resolved := ResolvedBinding{RejectReasons: rejects}
	summary := SummarizeProviderBindingRejects("p", resolved, errors.New("binding_not_available"))
	rejects["a"] = "mutated"
	if summary.BindingReasons["a"] != "binding_not_matched" {
		t.Fatalf("summary must clone reject map, got %#v", summary.BindingReasons)
	}
}
