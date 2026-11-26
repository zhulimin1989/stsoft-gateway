package conformance

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

var defaultReleaseProviders = []string{
	"deepseek",
	"minimax",
	"moonshot",
	"openai",
	"qwen",
	"validation",
	"zhipu",
}

var defaultReleaseScenarios = []string{
	"admission_allow",
	"admission_combination_reject",
	"admission_translator_reject",
	"admission_value_reject",
	"config_policy_merge",
	"config_validation_reject",
	"config_validation_valid",
	"field_disposition_evidence",
	"fixed_sampling_defaults",
	"reasoning",
	"response_vendor_extensions",
	"stream_reasoning_usage",
	"stream_tool_calls",
	"tools_stream_usage",
	"usage",
}

var defaultReleaseProfileCoverage = map[string][]string{
	"minimax.openai_chat.response_extensions": {"response_vendor_extensions"},
	"minimax.openai_chat.thinking":            {"admission_combination_reject"},
	"openai.chat_completions.full":            {"tools_stream_usage"},
	"openai.chat_completions.streaming_usage": {"admission_combination_reject"},
	"openai.chat_completions.tools":           {"admission_allow", "admission_value_reject"},
}

func DefaultReleaseValidationOptions() ValidationOptions {
	return ValidationOptions{
		RequireFixtures:         true,
		RequiredProviders:       append([]string(nil), defaultReleaseProviders...),
		RequiredScenarios:       append([]string(nil), defaultReleaseScenarios...),
		RequiredProfileCoverage: cloneProfileCoverageRequirements(defaultReleaseProfileCoverage),
	}
}

func RunReleaseGate(dir string) ValidationResult {
	return ValidateFixtureDir(dir, DefaultReleaseValidationOptions())
}

func FormatValidationText(result ValidationResult) string {
	var b strings.Builder
	status := "PASS"
	if len(result.Failures) > 0 {
		status = "FAIL"
	}
	fmt.Fprintf(&b, "conformance: %s\n", status)
	fmt.Fprintf(&b, "checked: %d\n", result.Checked)
	writeCountMap(&b, "providers", result.ByProvider)
	writeCountMap(&b, "scenarios", result.ByScenario)
	writeCountMap(&b, "profiles", result.ByProfile)
	if len(result.Failures) > 0 {
		b.WriteString("failures:\n")
		for _, failure := range result.Failures {
			fmt.Fprintf(&b, "- %s\n", failure)
		}
	}
	return b.String()
}

func FormatValidationJSON(result ValidationResult) ([]byte, error) {
	return json.MarshalIndent(result, "", "  ")
}

func writeCountMap(b *strings.Builder, title string, values map[string]int) {
	b.WriteString(title)
	b.WriteString(":\n")
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Fprintf(b, "- %s: %d\n", key, values[key])
	}
}

func cloneProfileCoverageRequirements(in map[string][]string) map[string][]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string][]string, len(in))
	for profile, scenarios := range in {
		out[profile] = append([]string(nil), scenarios...)
	}
	return out
}
