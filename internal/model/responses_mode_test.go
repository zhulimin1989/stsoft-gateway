package model

import "testing"

// PR-RM-B: ResponsesModeForApiType is the pure api_type mapping planner +
// dispatch rely on without coupling to rc state.
// Pin its mapping table so future api_type additions (e.g. "anthropic_responses",
// hypothetical) make a conscious decision about Native vs Compatible.
func TestResponsesModeForApiType(t *testing.T) {
	tests := []struct {
		apiType string
		want    string
	}{
		{apiType: "openai_responses", want: ResponsesModeNativePassthrough},
		{apiType: "openai", want: ResponsesModeCompatible},
		{apiType: "anthropic", want: ResponsesModeCompatible},
		{apiType: "gemini", want: ResponsesModeCompatible},
		{apiType: "glm", want: ResponsesModeCompatible},
		{apiType: "glm_coding", want: ResponsesModeCompatible},
		// Empty is the "unknown / test fixture" sentinel — must NOT flip to
		// either mode. Callers treat "" as "ResponsesContract irrelevant".
		{apiType: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.apiType, func(t *testing.T) {
			if got := ResponsesModeForApiType(tt.apiType); got != tt.want {
				t.Fatalf("ResponsesModeForApiType(%q) = %q, want %q", tt.apiType, got, tt.want)
			}
		})
	}
}

func TestResponsesModeEmulatedConstant(t *testing.T) {
	if ResponsesModeEmulated != "emulated" {
		t.Fatalf("ResponsesModeEmulated = %q, want emulated", ResponsesModeEmulated)
	}
}
