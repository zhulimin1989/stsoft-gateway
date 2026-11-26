package capabilityprofile

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/capabilityspec"
)

func TestMerge_UnionsProfiles(t *testing.T) {
	got, err := Merge([]string{"openai.chat_completions.base", "openai.chat_completions.tools"}, Contract{})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !contains(got.SupportedParams, capabilityspec.ParamMaxTokens) {
		t.Fatalf("missing base param max_tokens: %+v", got)
	}
	if !contains(got.SupportedParams, capabilityspec.ParamTools) || !contains(got.SupportedFeatures, capabilityspec.FeatureFunctionTools) {
		t.Fatalf("missing tools capability: %+v", got)
	}
}

func TestMerge_UnsupportedWins(t *testing.T) {
	got, err := Merge([]string{"openai.chat_completions.tools"}, Contract{
		UnsupportedParams:   []string{capabilityspec.ParamToolChoice},
		UnsupportedFeatures: []string{capabilityspec.FeatureFunctionTools},
	})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if contains(got.SupportedParams, capabilityspec.ParamToolChoice) {
		t.Fatalf("unsupported param still supported: %+v", got)
	}
	if contains(got.SupportedFeatures, capabilityspec.FeatureFunctionTools) {
		t.Fatalf("unsupported feature still supported: %+v", got)
	}
	if _, ok := got.ParamConstraints[capabilityspec.ParamToolChoice]; ok {
		t.Fatalf("unsupported param constraint leaked: %+v", got.ParamConstraints)
	}
}

func TestMerge_LocalConstraintOverridesProfile(t *testing.T) {
	got, err := Merge([]string{"openai.chat_completions.tools"}, Contract{
		ParamConstraints: map[string][]string{capabilityspec.ParamToolChoice: {"auto", "none"}},
	})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	values := got.ParamConstraints[capabilityspec.ParamToolChoice]
	if len(values) != 2 || values[0] != "auto" || values[1] != "none" {
		t.Fatalf("tool_choice constraints = %+v, want auto/none", values)
	}
}

func TestMerge_AnthropicToolsSupportsSerialToolIntent(t *testing.T) {
	got, err := Merge([]string{"anthropic.messages.tools"}, Contract{})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !contains(got.SupportedParams, capabilityspec.ParamParallelToolCalls) {
		t.Fatalf("parallel_tool_calls must be declared by anthropic tools profile: %+v", got.SupportedParams)
	}
	values := got.ParamConstraints[capabilityspec.ParamParallelToolCalls]
	if !contains(values, "true") || !contains(values, "false") {
		t.Fatalf("parallel_tool_calls constraints=%v, want true and false", values)
	}
}

func TestMerge_MiniMaxM3M27ProfileAllowsStreamingToolsButRejectsUnsupportedOpenAIParams(t *testing.T) {
	got, err := Merge([]string{"minimax.openai_chat.m3_m27"}, Contract{})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !contains(got.SupportedParams, capabilityspec.ParamStream) {
		t.Fatalf("MiniMax M3/M2.7 profile must keep stream support: %+v", got.SupportedParams)
	}
	if !contains(got.SupportedParams, capabilityspec.ParamTools) || !contains(got.SupportedParams, capabilityspec.ParamToolChoice) {
		t.Fatalf("MiniMax M3/M2.7 profile must support tool params: %+v", got.SupportedParams)
	}
	if !contains(got.SupportedFeatures, capabilityspec.FeatureFunctionTools) || !contains(got.SupportedFeatures, capabilityspec.FeatureStreamingTools) {
		t.Fatalf("MiniMax M3/M2.7 profile must support function and streaming tools: %+v", got.SupportedFeatures)
	}
	for _, param := range []string{
		capabilityspec.ParamStreamOptions,
		capabilityspec.ParamResponseFormat,
		capabilityspec.ParamReasoningEffort,
	} {
		if contains(got.SupportedParams, param) {
			t.Fatalf("MiniMax M3/M2.7 profile must not support %s: %+v", param, got.SupportedParams)
		}
	}
}

func TestMerge_MiniMaxM2M25ProfileKeepsStreamButRejectsTools(t *testing.T) {
	got, err := Merge([]string{"minimax.openai_chat.m2_m25_no_tools"}, Contract{})
	if err != nil {
		t.Fatalf("Merge: %v", err)
	}
	if !contains(got.SupportedParams, capabilityspec.ParamStream) {
		t.Fatalf("MiniMax M2/M2.1/M2.5 profile must keep stream support: %+v", got.SupportedParams)
	}
	for _, feature := range []string{capabilityspec.FeatureFunctionTools, capabilityspec.FeatureStreamingTools} {
		if contains(got.SupportedFeatures, feature) {
			t.Fatalf("MiniMax M2/M2.1/M2.5 profile must not support %s: %+v", feature, got.SupportedFeatures)
		}
	}
	for _, param := range []string{capabilityspec.ParamTools, capabilityspec.ParamToolChoice} {
		if contains(got.SupportedParams, param) {
			t.Fatalf("MiniMax M2/M2.1/M2.5 profile must not support %s: %+v", param, got.SupportedParams)
		}
	}
}

func TestMerge_UnknownProfile(t *testing.T) {
	if _, err := Merge([]string{"missing.profile"}, Contract{}); err == nil {
		t.Fatalf("expected unknown profile error")
	}
}

func contains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
