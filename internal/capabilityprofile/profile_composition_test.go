package capabilityprofile

import "testing"

func TestMerge_ProfileIncludesAndMiniMaxExtension(t *testing.T) {
	effective, err := Merge([]string{
		"openai.chat_completions.full",
		"minimax.openai_chat.thinking",
		"minimax.openai_chat.response_extensions",
	}, Contract{
		UnsupportedParams: []string{"logprobs"},
	})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !has(effective.SupportedParams, "tools") {
		t.Fatal("openai.chat_completions.full must inherit tools profile params")
	}
	if !has(effective.SupportedParams, "stream_options") {
		t.Fatal("openai.chat_completions.full must inherit streaming usage params")
	}
	if !has(effective.SupportedParams, "thinking") || !has(effective.SupportedParams, "reasoning_split") {
		t.Fatalf("minimax extension params missing: %+v", effective.SupportedParams)
	}
	if has(effective.SupportedParams, "logprobs") {
		t.Fatalf("local unsupported_params must override inherited support: %+v", effective.SupportedParams)
	}
	if got := effective.RequestFields["thinking"]; got != "preserve" {
		t.Fatalf("RequestFields[thinking]=%q, want preserve", got)
	}
	if got := effective.ResponseFields["reasoning_details"]; got != "preserve_vendor_extra" {
		t.Fatalf("ResponseFields[reasoning_details]=%q, want preserve_vendor_extra", got)
	}
	if len(effective.CombinationConstraints) < 2 {
		t.Fatalf("CombinationConstraints len=%d, want inherited stream_usage and minimax constraints", len(effective.CombinationConstraints))
	}
}

func has(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
