// Package capabilityspec defines request semantic features and params used by
// binding capability contracts. It is taxonomy only: provider/model support for
// these names remains runtime configuration.
package capabilityspec

import "sort"

const (
	FeatureFunctionTools     = "function_tools"
	FeatureStreamingTools    = "streaming_tools"
	FeatureVision            = "vision"
	FeatureJSONMode          = "json_mode"
	FeatureJSONSchema        = "json_schema"
	FeatureReasoning         = "reasoning"
	FeatureReasoningSplit    = "reasoning_split"
	FeatureStreamingUsage    = "streaming_usage"
	FeatureResponsesStateful = "responses_stateful"
	FeatureMCPTools          = "mcp_tools"
	FeatureWebSearch         = "web_search"
	FeatureCodeInterpreter   = "code_interpreter"
	FeatureServerSideTools   = "server_side_tools"
)

const (
	ParamTools             = "tools"
	ParamToolChoice        = "tool_choice"
	ParamResponseFormat    = "response_format"
	ParamReasoningEffort   = "reasoning_effort"
	ParamThinking          = "thinking"
	ParamReasoningSplit    = "reasoning_split"
	ParamStreamOptions     = "stream_options"
	ParamStream            = "stream"
	ParamParallelToolCalls = "parallel_tool_calls"
	ParamSeed              = "seed"
	ParamLogprobs          = "logprobs"
	ParamTopLogprobs       = "top_logprobs"
	ParamMaxTokens         = "max_tokens"
	ParamTemperature       = "temperature"
	ParamTopP              = "top_p"
	ParamStop              = "stop"
	ParamPresencePenalty   = "presence_penalty"
	ParamFrequencyPenalty  = "frequency_penalty"
	ParamN                 = "n"
)

var features = map[string]struct{}{
	FeatureFunctionTools:     {},
	FeatureStreamingTools:    {},
	FeatureVision:            {},
	FeatureJSONMode:          {},
	FeatureJSONSchema:        {},
	FeatureReasoning:         {},
	FeatureReasoningSplit:    {},
	FeatureStreamingUsage:    {},
	FeatureResponsesStateful: {},
	FeatureMCPTools:          {},
	FeatureWebSearch:         {},
	FeatureCodeInterpreter:   {},
	FeatureServerSideTools:   {},
}

var params = map[string]struct{}{
	ParamTools:             {},
	ParamToolChoice:        {},
	ParamResponseFormat:    {},
	ParamReasoningEffort:   {},
	ParamThinking:          {},
	ParamReasoningSplit:    {},
	ParamStreamOptions:     {},
	ParamStream:            {},
	ParamParallelToolCalls: {},
	ParamSeed:              {},
	ParamLogprobs:          {},
	ParamTopLogprobs:       {},
	ParamMaxTokens:         {},
	ParamTemperature:       {},
	ParamTopP:              {},
	ParamStop:              {},
	ParamPresencePenalty:   {},
	ParamFrequencyPenalty:  {},
	ParamN:                 {},
}

var profiles = map[string]struct{}{
	"openai.chat_completions.base":              {},
	"openai.chat_completions.tools":             {},
	"openai.chat_completions.streaming_usage":   {},
	"openai.chat_completions.structured_output": {},
	"openai.chat_completions.full":              {},
	"minimax.openai_chat.thinking":              {},
	"minimax.openai_chat.m3_m27":                {},
	"minimax.openai_chat.m2_m25_no_tools":       {},
	"minimax.openai_chat.response_extensions":   {},
	"openai.responses.base":                     {},
	"anthropic.messages.base":                   {},
	"anthropic.messages.tools":                  {},
	"gemini.generate_content.base":              {},
	"gemini.generate_content.tools":             {},
}

func IsFeature(s string) bool { _, ok := features[s]; return ok }
func IsParam(s string) bool   { _, ok := params[s]; return ok }
func IsProfile(s string) bool { _, ok := profiles[s]; return ok }

func RegisteredFeatures() []string { return sortedKeys(features) }
func RegisteredParams() []string   { return sortedKeys(params) }

func sortedKeys(values map[string]struct{}) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
