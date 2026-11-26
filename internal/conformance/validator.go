package conformance

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

type ValidationOptions struct {
	RequireFixtures         bool
	RequiredScenarios       []string
	RequiredProviders       []string
	RequiredProfileCoverage map[string][]string
}

type ValidationResult struct {
	Checked    int
	ByProvider map[string]int
	ByScenario map[string]int
	ByProfile  map[string]int
	Failures   []string
}

func ValidateFixtureDir(dir string, opts ValidationOptions) ValidationResult {
	result := ValidationResult{
		ByProvider: map[string]int{},
		ByScenario: map[string]int{},
		ByProfile:  map[string]int{},
	}
	profileScenarios := map[string]map[string]int{}
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		result.Failures = append(result.Failures, fmt.Sprintf("glob fixtures: %v", err))
		return result
	}
	sort.Strings(paths)
	if len(paths) == 0 && opts.RequireFixtures {
		result.Failures = append(result.Failures, "no conformance fixtures found")
	}
	for _, path := range paths {
		fixture, err := LoadFixtureFile(path)
		if err != nil {
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", filepath.Base(path), err))
			continue
		}
		result.Checked++
		result.ByProvider[fixture.Provider]++
		result.ByScenario[fixture.Scenario]++
		for _, profile := range fixtureDeclaredProfiles(fixture) {
			result.ByProfile[profile]++
			if profileScenarios[profile] == nil {
				profileScenarios[profile] = map[string]int{}
			}
			profileScenarios[profile][fixture.Scenario]++
		}
		if err := ValidateFixtureShape(fixture); err != nil {
			result.Failures = append(result.Failures, fmt.Sprintf("%s: %v", filepath.Base(path), err))
		}
	}
	for _, scenario := range opts.RequiredScenarios {
		if result.ByScenario[scenario] == 0 {
			result.Failures = append(result.Failures, fmt.Sprintf("missing required scenario: %s", scenario))
		}
	}
	for _, provider := range opts.RequiredProviders {
		if result.ByProvider[provider] == 0 {
			result.Failures = append(result.Failures, fmt.Sprintf("missing required provider: %s", provider))
		}
	}
	for _, profile := range sortedProfileRequirementKeys(opts.RequiredProfileCoverage) {
		if result.ByProfile[profile] == 0 {
			continue
		}
		for _, scenario := range opts.RequiredProfileCoverage[profile] {
			if profileScenarios[profile][scenario] == 0 {
				result.Failures = append(result.Failures, fmt.Sprintf("profile %s declares capability but lacks required fixture scenario: %s", profile, scenario))
			}
		}
	}
	return result
}

func LoadFixtureFile(path string) (Fixture, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Fixture{}, err
	}
	var fixture Fixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		return Fixture{}, err
	}
	return fixture, nil
}

func ValidateFixtureShape(f Fixture) error {
	if f.Provider == "" {
		return fmt.Errorf("provider is required")
	}
	if f.Model == "" {
		return fmt.Errorf("model is required")
	}
	if f.OutboundProtocol == "" {
		return fmt.Errorf("outbound_protocol is required")
	}
	if f.Scenario == "" {
		return fmt.Errorf("scenario is required")
	}
	if len(f.Request.ClientBody) == 0 && len(f.Response.RawBody) == 0 && len(f.Stream.RawEvents) == 0 && f.Admission.ExpectedDecision == "" && f.Config.ExpectedOutboundSpec.BindingName == "" && f.Validation.Provider.ID == "" {
		return fmt.Errorf("request.client_body, response.raw_body, stream.raw_events, admission.expected_decision, config.expected_outbound_spec, or validation.provider is required")
	}
	if len(f.Request.ExpectedRemovedFields) > 0 && len(f.Request.RequestParamPolicy) == 0 {
		return fmt.Errorf("request_param_policy is required when expected_removed_fields is set")
	}
	if len(f.Request.ExpectedEvidence) > 0 && len(f.Request.RequestParamPolicy) == 0 {
		return fmt.Errorf("request_param_policy is required when expected_evidence is set")
	}
	for i, evidence := range f.Request.ExpectedEvidence {
		if evidence.Direction == "" || evidence.FieldPath == "" || evidence.Action == "" {
			return fmt.Errorf("request.expected_evidence[%d] direction/field_path/action are required", i)
		}
		if evidence.Reason == "" || evidence.PolicyRef == "" {
			return fmt.Errorf("request.expected_evidence[%d] reason/policy_ref are required", i)
		}
		if evidence.ClientValue == "" {
			return fmt.Errorf("request.expected_evidence[%d] client_value is required", i)
		}
		if evidence.ProviderID == "" || evidence.ProtocolFrom == "" || evidence.ProtocolTo == "" {
			return fmt.Errorf("request.expected_evidence[%d] provider_id/protocol_from/protocol_to are required", i)
		}
	}
	if len(f.Response.ExpectedVendorExtras) > 0 && len(f.Response.RawBody) == 0 {
		return fmt.Errorf("response.raw_body is required when expected_vendor_extras is set")
	}
	if len(f.Response.ExpectedReasoningDetails) > 0 && len(f.Response.RawBody) == 0 {
		return fmt.Errorf("response.raw_body is required when expected_reasoning_details is set")
	}
	if f.Response.ExpectedReasoningContent != "" && len(f.Response.RawBody) == 0 {
		return fmt.Errorf("response.raw_body is required when expected_reasoning_content is set")
	}
	if len(f.Response.ExpectedTokenExtras) > 0 && len(f.Response.RawBody) == 0 {
		return fmt.Errorf("response.raw_body is required when expected_token_extras is set")
	}
	if len(f.Stream.ExpectedTextDeltas) > 0 && len(f.Stream.RawEvents) == 0 {
		return fmt.Errorf("stream.raw_events is required when expected_text_deltas is set")
	}
	if len(f.Stream.ExpectedReasoningDeltas) > 0 && len(f.Stream.RawEvents) == 0 {
		return fmt.Errorf("stream.raw_events is required when expected_reasoning_deltas is set")
	}
	if len(f.Stream.ExpectedToolCallDeltas) > 0 && len(f.Stream.RawEvents) == 0 {
		return fmt.Errorf("stream.raw_events is required when expected_tool_call_deltas is set")
	}
	if len(f.Stream.ExpectedUsageTokenExtras) > 0 && len(f.Stream.RawEvents) == 0 {
		return fmt.Errorf("stream.raw_events is required when expected_usage_token_extras is set")
	}
	if f.Admission.ExpectedDecision != "" {
		if f.Admission.Binding.Name == "" {
			return fmt.Errorf("admission.binding.name is required")
		}
		if f.Admission.Binding.TranslatorKey == "" {
			return fmt.Errorf("admission.binding.translator_key is required")
		}
	}
	if f.Config.ExpectedOutboundSpec.BindingName != "" {
		if f.Config.RequestContext.Model == "" {
			return fmt.Errorf("config.request_context.model is required")
		}
		if len(f.Config.ModelCatalog) == 0 {
			return fmt.Errorf("config.model_catalog is required")
		}
		if len(f.Config.Routes) == 0 {
			return fmt.Errorf("config.routes is required")
		}
		if len(f.Config.Providers) == 0 {
			return fmt.Errorf("config.providers is required")
		}
	}
	if f.Validation.Provider.ID != "" {
		if !f.Validation.ExpectedValid && f.Validation.ExpectedErrorContains == "" {
			return fmt.Errorf("validation.expected_error_contains is required for invalid validation fixtures")
		}
	}
	return nil
}

func fixtureDeclaredProfiles(f Fixture) []string {
	seen := map[string]struct{}{}
	add := func(profile string) {
		if profile != "" {
			seen[profile] = struct{}{}
		}
	}
	for _, profile := range f.Profiles {
		add(profile)
	}
	for _, profile := range f.Admission.Binding.CapabilityProfiles {
		add(profile)
	}
	for _, provider := range f.Config.Providers {
		for _, binding := range provider.ProtocolBindings {
			for _, profile := range binding.CapabilityProfiles {
				add(profile)
			}
		}
	}
	for _, binding := range f.Validation.Provider.ProtocolBindings {
		for _, profile := range binding.CapabilityProfiles {
			add(profile)
		}
	}
	out := make([]string, 0, len(seen))
	for profile := range seen {
		out = append(out, profile)
	}
	sort.Strings(out)
	return out
}

func sortedProfileRequirementKeys(requirements map[string][]string) []string {
	keys := make([]string, 0, len(requirements))
	for key := range requirements {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
