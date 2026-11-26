package observe

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestRecordBindingDecisionTrace_RedactsUnsafeAttrs(t *testing.T) {
	rc := model.NewRequestContext(1000)
	defer model.ReleaseRequestContext(rc)

	RecordBindingDecisionTrace(rc, "binding_shadow", "mismatch", "shadow diff", map[string]any{
		"request_id":         "req-1",
		"selected_key_id":    "key-id-safe",
		"authorization":      "Bearer secret",
		"upstream_api_key":   "sk-secret",
		"raw_body":           `{"secret":"body"}`,
		"sensitive_metadata": map[string]any{"tenant_secret": "x"},
		"binding_shadow_diff": map[string]any{
			"provider_id":     "zhipu-prod",
			"new_path_prefix": "/api/paas/v4",
			"accepted":        false,
			"authorization":   "Bearer secret",
			"raw_body":        "secret-body",
		},
	})

	if len(rc.EventDecisionSteps) != 1 {
		t.Fatalf("expected one decision step, got %d", len(rc.EventDecisionSteps))
	}
	step := rc.EventDecisionSteps[0]
	if step.Stage != "routing" || step.Component != "binding_shadow" {
		t.Fatalf("unexpected decision step: %+v", step)
	}
	if step.StepCode != "routing.binding_shadow" {
		t.Fatalf("step code=%q, want routing.binding_shadow", step.StepCode)
	}
	attrs := step.Attributes
	if attrs["request_id"] != "req-1" || attrs["selected_key_id"] != "key-id-safe" {
		t.Fatalf("safe attrs missing: %#v", attrs)
	}
	for _, forbidden := range []string{"authorization", "upstream_api_key", "raw_body", "sensitive_metadata"} {
		if _, ok := attrs[forbidden]; ok {
			t.Fatalf("unsafe attr %q leaked: %#v", forbidden, attrs)
		}
	}
	diff, ok := attrs["binding_shadow_diff"].(map[string]any)
	if !ok {
		t.Fatalf("binding_shadow_diff missing or wrong type: %#v", attrs["binding_shadow_diff"])
	}
	if diff["provider_id"] != "zhipu-prod" || diff["new_path_prefix"] != "/api/paas/v4" || diff["accepted"] != false {
		t.Fatalf("safe diff attrs missing: %#v", diff)
	}
	for _, forbidden := range []string{"authorization", "raw_body"} {
		if _, ok := diff[forbidden]; ok {
			t.Fatalf("unsafe diff attr %q leaked: %#v", forbidden, diff)
		}
	}
}

func TestRecordBindingDecisionTrace_DefaultComponentAndNilSafe(t *testing.T) {
	RecordBindingDecisionTrace(nil, "binding_shadow", "match", "", nil)

	rc := model.NewRequestContext(1000)
	defer model.ReleaseRequestContext(rc)
	RecordBindingDecisionTrace(rc, "", "match", "", map[string]any{"unknown": "dropped"})

	if len(rc.EventDecisionSteps) != 1 {
		t.Fatalf("expected one decision step, got %d", len(rc.EventDecisionSteps))
	}
	step := rc.EventDecisionSteps[0]
	if step.Component != "binding_resolver" || step.StepCode != "routing.binding_resolver" {
		t.Fatalf("default component not applied: %+v", step)
	}
	if len(step.Attributes) != 0 {
		t.Fatalf("unknown attrs should be dropped: %#v", step.Attributes)
	}
}
