package capabilityprofile

import (
	"fmt"
	"sort"

	"github.com/tokenplatform/gateway/internal/capabilityspec"
)

// Contract is the provider/binding capability fragment used by profile merge.
// It mirrors the capability fields on configsync.ProtocolBinding without
// importing configsync into this lower-level package.
type Contract struct {
	SupportedFeatures      []string
	UnsupportedFeatures    []string
	SupportedParams        []string
	UnsupportedParams      []string
	ParamConstraints       map[string][]string
	FeatureConstraints     map[string]string
	CombinationConstraints []CombinationConstraint
	RequestParamPolicy     map[string]RequestParamPolicy
	RequestFields          map[string]string
	ResponseFields         map[string]string
}

// CombinationConstraint describes cross-param rules that cannot be expressed
// by a single param allowlist or value enum.
type CombinationConstraint struct {
	When      map[string]string `json:"when,omitempty"`
	Requires  map[string]string `json:"requires,omitempty"`
	Conflicts map[string]string `json:"conflicts,omitempty"`
}

// Profile is a reusable capability contract template for a protocol contract,
// e.g. openai.chat_completions.tools.
type Profile struct {
	Name     string
	Includes []string
	Contract
}

// EffectiveCapability is the merged result of zero or more profiles plus a
// binding-local override. Unsupported entries win over supported entries.
type EffectiveCapability struct {
	SupportedFeatures      []string
	UnsupportedFeatures    []string
	SupportedParams        []string
	UnsupportedParams      []string
	ParamConstraints       map[string][]string
	FeatureConstraints     map[string]string
	CombinationConstraints []CombinationConstraint
	RequestParamPolicy     map[string]RequestParamPolicy
	RequestFields          map[string]string
	ResponseFields         map[string]string
}

// Merge returns the effective capability for profileNames overlaid with local.
func Merge(profileNames []string, local Contract) (EffectiveCapability, error) {
	acc := mutableCapability{}
	for _, name := range profileNames {
		if err := acc.addProfile(name, map[string]bool{}); err != nil {
			return EffectiveCapability{}, err
		}
	}
	acc.add(local)
	acc.removeUnsupported()
	return acc.freeze(), nil
}

func IsProfile(name string) bool {
	_, ok := builtins[name]
	return ok
}

func RegisteredProfiles() []string {
	out := make([]string, 0, len(builtins))
	for name := range builtins {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

var builtins = map[string]Profile{
	"openai.chat_completions.base": {
		Name: "openai.chat_completions.base",
		Contract: Contract{
			SupportedParams: []string{
				capabilityspec.ParamMaxTokens,
				capabilityspec.ParamTemperature,
				capabilityspec.ParamTopP,
				capabilityspec.ParamStop,
				capabilityspec.ParamPresencePenalty,
				capabilityspec.ParamFrequencyPenalty,
				capabilityspec.ParamSeed,
				capabilityspec.ParamStream,
			},
		},
	},
	"openai.chat_completions.tools": {
		Name: "openai.chat_completions.tools",
		Contract: Contract{
			SupportedFeatures: []string{capabilityspec.FeatureFunctionTools, capabilityspec.FeatureStreamingTools},
			SupportedParams:   []string{capabilityspec.ParamStream, capabilityspec.ParamTools, capabilityspec.ParamToolChoice},
			ParamConstraints: map[string][]string{
				capabilityspec.ParamToolChoice: {"auto", "none", "required", "named_function"},
			},
		},
	},
	"openai.chat_completions.structured_output": {
		Name: "openai.chat_completions.structured_output",
		Contract: Contract{
			SupportedFeatures: []string{capabilityspec.FeatureJSONMode, capabilityspec.FeatureJSONSchema},
			SupportedParams:   []string{capabilityspec.ParamResponseFormat},
			ParamConstraints: map[string][]string{
				capabilityspec.ParamResponseFormat: {"json_object", "json_schema"},
			},
		},
	},
	"openai.chat_completions.streaming_usage": {
		Name: "openai.chat_completions.streaming_usage",
		Contract: Contract{
			SupportedFeatures: []string{capabilityspec.FeatureStreamingUsage},
			SupportedParams:   []string{capabilityspec.ParamStreamOptions},
			ParamConstraints: map[string][]string{
				capabilityspec.ParamStreamOptions: {"include_usage"},
			},
			CombinationConstraints: []CombinationConstraint{
				{
					When: map[string]string{
						"stream_options.include_usage": "true",
					},
					Requires: map[string]string{
						capabilityspec.ParamStream: "true",
					},
				},
			},
		},
	},
	"openai.chat_completions.full": {
		Name: "openai.chat_completions.full",
		Includes: []string{
			"openai.chat_completions.base",
			"openai.chat_completions.tools",
			"openai.chat_completions.structured_output",
			"openai.chat_completions.streaming_usage",
		},
		Contract: Contract{
			SupportedFeatures: []string{
				capabilityspec.FeatureFunctionTools,
				capabilityspec.FeatureStreamingTools,
				capabilityspec.FeatureVision,
				capabilityspec.FeatureJSONMode,
				capabilityspec.FeatureJSONSchema,
				capabilityspec.FeatureStreamingUsage,
				capabilityspec.FeatureReasoning,
			},
			SupportedParams: []string{
				capabilityspec.ParamMaxTokens,
				capabilityspec.ParamTemperature,
				capabilityspec.ParamTopP,
				capabilityspec.ParamStop,
				capabilityspec.ParamPresencePenalty,
				capabilityspec.ParamFrequencyPenalty,
				capabilityspec.ParamSeed,
				capabilityspec.ParamReasoningEffort,
				capabilityspec.ParamTools,
				capabilityspec.ParamToolChoice,
				capabilityspec.ParamResponseFormat,
				capabilityspec.ParamStreamOptions,
				capabilityspec.ParamStream,
				capabilityspec.ParamParallelToolCalls,
				capabilityspec.ParamLogprobs,
				capabilityspec.ParamTopLogprobs,
				capabilityspec.ParamN,
			},
			ParamConstraints: map[string][]string{
				capabilityspec.ParamToolChoice:        {"auto", "none", "required", "named_function"},
				capabilityspec.ParamResponseFormat:    {"json_object", "json_schema"},
				capabilityspec.ParamStreamOptions:     {"include_usage"},
				capabilityspec.ParamParallelToolCalls: {"true", "false"},
			},
		},
	},
	"minimax.openai_chat.thinking": {
		Name: "minimax.openai_chat.thinking",
		Contract: Contract{
			SupportedFeatures: []string{capabilityspec.FeatureReasoning, capabilityspec.FeatureReasoningSplit},
			SupportedParams:   []string{capabilityspec.ParamThinking, capabilityspec.ParamReasoningSplit},
			ParamConstraints: map[string][]string{
				capabilityspec.ParamReasoningSplit: {"true", "false"},
			},
			CombinationConstraints: []CombinationConstraint{
				{
					When: map[string]string{
						capabilityspec.ParamReasoningSplit: "true",
					},
					Requires: map[string]string{
						capabilityspec.ParamThinking: "present",
					},
				},
			},
			RequestFields: map[string]string{
				capabilityspec.ParamThinking:       FieldActionPreserve,
				capabilityspec.ParamReasoningSplit: FieldActionPreserve,
			},
		},
	},
	"minimax.openai_chat.m3_m27": {
		Name:     "minimax.openai_chat.m3_m27",
		Includes: []string{"openai.chat_completions.base", "openai.chat_completions.tools"},
		Contract: Contract{
			UnsupportedFeatures: []string{
				capabilityspec.FeatureJSONMode,
				capabilityspec.FeatureJSONSchema,
				capabilityspec.FeatureReasoning,
			},
			UnsupportedParams: []string{
				capabilityspec.ParamParallelToolCalls,
				capabilityspec.ParamStreamOptions,
				capabilityspec.ParamResponseFormat,
				capabilityspec.ParamReasoningEffort,
				capabilityspec.ParamThinking,
				capabilityspec.ParamReasoningSplit,
			},
		},
	},
	"minimax.openai_chat.m2_m25_no_tools": {
		Name:     "minimax.openai_chat.m2_m25_no_tools",
		Includes: []string{"openai.chat_completions.base"},
		Contract: Contract{
			UnsupportedFeatures: []string{
				capabilityspec.FeatureFunctionTools,
				capabilityspec.FeatureStreamingTools,
				capabilityspec.FeatureJSONMode,
				capabilityspec.FeatureJSONSchema,
				capabilityspec.FeatureReasoning,
			},
			UnsupportedParams: []string{
				capabilityspec.ParamTools,
				capabilityspec.ParamToolChoice,
				capabilityspec.ParamParallelToolCalls,
				capabilityspec.ParamStreamOptions,
				capabilityspec.ParamResponseFormat,
				capabilityspec.ParamReasoningEffort,
				capabilityspec.ParamThinking,
				capabilityspec.ParamReasoningSplit,
			},
		},
	},
	"minimax.openai_chat.response_extensions": {
		Name: "minimax.openai_chat.response_extensions",
		Contract: Contract{
			ResponseFields: map[string]string{
				"reasoning_details":     FieldActionPreserveVendorExtra,
				"input_sensitive":       FieldActionPreserveVendorExtra,
				"input_sensitive_type":  FieldActionPreserveVendorExtra,
				"output_sensitive":      FieldActionPreserveVendorExtra,
				"output_sensitive_type": FieldActionPreserveVendorExtra,
				"base_resp":             FieldActionPreserveVendorExtra,
			},
		},
	},
	"openai.responses.base": {
		Name: "openai.responses.base",
		Contract: Contract{
			SupportedFeatures: []string{
				capabilityspec.FeatureResponsesStateful,
				capabilityspec.FeatureFunctionTools,
				capabilityspec.FeatureStreamingTools,
				capabilityspec.FeatureVision,
				capabilityspec.FeatureJSONMode,
				capabilityspec.FeatureJSONSchema,
				capabilityspec.FeatureReasoning,
				capabilityspec.FeatureStreamingUsage,
			},
			SupportedParams: []string{
				capabilityspec.ParamMaxTokens,
				capabilityspec.ParamTemperature,
				capabilityspec.ParamTopP,
				capabilityspec.ParamTools,
				capabilityspec.ParamToolChoice,
				capabilityspec.ParamResponseFormat,
				capabilityspec.ParamStream,
				capabilityspec.ParamStreamOptions,
				capabilityspec.ParamReasoningEffort,
			},
			ParamConstraints: map[string][]string{
				capabilityspec.ParamToolChoice:     {"auto", "none", "required", "named_function"},
				capabilityspec.ParamResponseFormat: {"json_object", "json_schema"},
				capabilityspec.ParamStreamOptions:  {"include_usage"},
			},
			CombinationConstraints: []CombinationConstraint{
				{
					When: map[string]string{
						"stream_options.include_usage": "true",
					},
					Requires: map[string]string{
						capabilityspec.ParamStream: "true",
					},
				},
			},
		},
	},
	"anthropic.messages.base": {
		Name: "anthropic.messages.base",
		Contract: Contract{
			SupportedFeatures: []string{capabilityspec.FeatureReasoning, capabilityspec.FeatureVision},
		},
	},
	"anthropic.messages.tools": {
		Name: "anthropic.messages.tools",
		Contract: Contract{
			SupportedFeatures: []string{capabilityspec.FeatureFunctionTools, capabilityspec.FeatureStreamingTools},
			SupportedParams:   []string{capabilityspec.ParamTools, capabilityspec.ParamToolChoice, capabilityspec.ParamParallelToolCalls},
			ParamConstraints: map[string][]string{
				capabilityspec.ParamParallelToolCalls: {"true", "false"},
			},
		},
	},
	"gemini.generate_content.base": {
		Name: "gemini.generate_content.base",
		Contract: Contract{
			SupportedFeatures: []string{capabilityspec.FeatureVision, capabilityspec.FeatureReasoning},
		},
	},
	"gemini.generate_content.tools": {
		Name: "gemini.generate_content.tools",
		Contract: Contract{
			SupportedFeatures: []string{capabilityspec.FeatureFunctionTools, capabilityspec.FeatureStreamingTools},
			SupportedParams:   []string{capabilityspec.ParamTools},
		},
	},
}

type mutableCapability struct {
	supportedFeatures      map[string]struct{}
	unsupportedFeatures    map[string]struct{}
	supportedParams        map[string]struct{}
	unsupportedParams      map[string]struct{}
	paramConstraints       map[string][]string
	featureConstraints     map[string]string
	combinationConstraints []CombinationConstraint
	requestParamPolicy     map[string]RequestParamPolicy
	requestFields          map[string]string
	responseFields         map[string]string
}

func (m *mutableCapability) addProfile(name string, visiting map[string]bool) error {
	profile, ok := builtins[name]
	if !ok {
		return fmt.Errorf("unknown capability profile: %s", name)
	}
	if visiting[name] {
		return fmt.Errorf("capability profile include cycle: %s", name)
	}
	visiting[name] = true
	for _, include := range profile.Includes {
		if err := m.addProfile(include, visiting); err != nil {
			return err
		}
	}
	delete(visiting, name)
	m.add(profile.Contract)
	return nil
}

func (m *mutableCapability) add(c Contract) {
	addAll(&m.supportedFeatures, c.SupportedFeatures)
	addAll(&m.unsupportedFeatures, c.UnsupportedFeatures)
	addAll(&m.supportedParams, c.SupportedParams)
	addAll(&m.unsupportedParams, c.UnsupportedParams)
	if len(c.ParamConstraints) > 0 {
		if m.paramConstraints == nil {
			m.paramConstraints = make(map[string][]string, len(c.ParamConstraints))
		}
		for k, v := range c.ParamConstraints {
			m.paramConstraints[k] = append([]string(nil), v...)
		}
	}
	if len(c.FeatureConstraints) > 0 {
		if m.featureConstraints == nil {
			m.featureConstraints = make(map[string]string, len(c.FeatureConstraints))
		}
		for k, v := range c.FeatureConstraints {
			m.featureConstraints[k] = v
		}
	}
	m.combinationConstraints = append(m.combinationConstraints, cloneCombinationConstraints(c.CombinationConstraints)...)
	mergeRequestParamPolicyMap(&m.requestParamPolicy, c.RequestParamPolicy)
	mergeStringMap(&m.requestFields, c.RequestFields)
	mergeStringMap(&m.responseFields, c.ResponseFields)
}

func (m *mutableCapability) removeUnsupported() {
	for k := range m.unsupportedFeatures {
		delete(m.supportedFeatures, k)
	}
	for k := range m.unsupportedParams {
		delete(m.supportedParams, k)
		delete(m.paramConstraints, k)
	}
}

func (m *mutableCapability) freeze() EffectiveCapability {
	return EffectiveCapability{
		SupportedFeatures:      keys(m.supportedFeatures),
		UnsupportedFeatures:    keys(m.unsupportedFeatures),
		SupportedParams:        keys(m.supportedParams),
		UnsupportedParams:      keys(m.unsupportedParams),
		ParamConstraints:       cloneStringSliceMap(m.paramConstraints),
		FeatureConstraints:     cloneStringMap(m.featureConstraints),
		CombinationConstraints: cloneCombinationConstraints(m.combinationConstraints),
		RequestParamPolicy:     cloneRequestParamPolicyMap(m.requestParamPolicy),
		RequestFields:          cloneStringMap(m.requestFields),
		ResponseFields:         cloneStringMap(m.responseFields),
	}
}

func mergeStringMap(target *map[string]string, values map[string]string) {
	if len(values) == 0 {
		return
	}
	if *target == nil {
		*target = make(map[string]string, len(values))
	}
	for k, v := range values {
		(*target)[k] = v
	}
}

func addAll(target *map[string]struct{}, values []string) {
	if len(values) == 0 {
		return
	}
	if *target == nil {
		*target = make(map[string]struct{}, len(values))
	}
	for _, v := range values {
		if v != "" {
			(*target)[v] = struct{}{}
		}
	}
}

func keys(in map[string]struct{}) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for k := range in {
		out = append(out, k)
	}
	return out
}

func cloneStringSliceMap(in map[string][]string) map[string][]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = append([]string(nil), v...)
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneCombinationConstraints(in []CombinationConstraint) []CombinationConstraint {
	if len(in) == 0 {
		return nil
	}
	out := make([]CombinationConstraint, 0, len(in))
	for _, c := range in {
		out = append(out, CombinationConstraint{
			When:      cloneStringMap(c.When),
			Requires:  cloneStringMap(c.Requires),
			Conflicts: cloneStringMap(c.Conflicts),
		})
	}
	return out
}

func mergeRequestParamPolicyMap(target *map[string]RequestParamPolicy, values map[string]RequestParamPolicy) {
	if len(values) == 0 {
		return
	}
	if *target == nil {
		*target = make(map[string]RequestParamPolicy, len(values))
	}
	for k, v := range values {
		v.AllowedValues = append([]string(nil), v.AllowedValues...)
		(*target)[k] = v
	}
}

func cloneRequestParamPolicyMap(in map[string]RequestParamPolicy) map[string]RequestParamPolicy {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]RequestParamPolicy, len(in))
	mergeRequestParamPolicyMap(&out, in)
	return out
}
