package model

import (
	"encoding/json"
	"strings"

	"github.com/tokenplatform/gateway/internal/capabilityspec"
)

const (
	RequestFeatureFunctionTools   = capabilityspec.FeatureFunctionTools
	RequestFeatureStreamingTools  = capabilityspec.FeatureStreamingTools
	RequestFeatureVision          = capabilityspec.FeatureVision
	RequestFeatureJSONMode        = capabilityspec.FeatureJSONMode
	RequestFeatureJSONSchema      = capabilityspec.FeatureJSONSchema
	RequestFeatureReasoning       = capabilityspec.FeatureReasoning
	RequestFeatureStreamingUsage  = capabilityspec.FeatureStreamingUsage
	RequestFeatureStateful        = capabilityspec.FeatureResponsesStateful
	RequestFeatureMCPTools        = capabilityspec.FeatureMCPTools
	RequestFeatureWebSearch       = capabilityspec.FeatureWebSearch
	RequestFeatureCodeInterpreter = capabilityspec.FeatureCodeInterpreter
	RequestFeatureServerSideTools = capabilityspec.FeatureServerSideTools
)

const (
	RequestParamTools             = capabilityspec.ParamTools
	RequestParamToolChoice        = capabilityspec.ParamToolChoice
	RequestParamResponseFormat    = capabilityspec.ParamResponseFormat
	RequestParamReasoningEffort   = capabilityspec.ParamReasoningEffort
	RequestParamThinking          = capabilityspec.ParamThinking
	RequestParamReasoningSplit    = capabilityspec.ParamReasoningSplit
	RequestParamStreamOptions     = capabilityspec.ParamStreamOptions
	RequestParamStream            = capabilityspec.ParamStream
	RequestParamMaxTokens         = capabilityspec.ParamMaxTokens
	RequestParamTemperature       = capabilityspec.ParamTemperature
	RequestParamTopP              = capabilityspec.ParamTopP
	RequestParamStop              = capabilityspec.ParamStop
	RequestParamPresencePenalty   = capabilityspec.ParamPresencePenalty
	RequestParamFrequencyPenalty  = capabilityspec.ParamFrequencyPenalty
	RequestParamSeed              = capabilityspec.ParamSeed
	RequestParamParallelToolCalls = capabilityspec.ParamParallelToolCalls
	RequestParamLogprobs          = capabilityspec.ParamLogprobs
	RequestParamTopLogprobs       = capabilityspec.ParamTopLogprobs
	RequestParamN                 = capabilityspec.ParamN
)

// RequestRequirement is the normalized, log-safe semantic contract a request
// asks the gateway to preserve. It intentionally stores only small facts, not
// raw request objects.
type RequestRequirement struct {
	Task               string            `json:"task,omitempty"`
	InboundProtocol    string            `json:"inbound_protocol,omitempty"`
	RequestContract    string            `json:"request_contract,omitempty"`
	OutputContract     string            `json:"output_contract,omitempty"`
	RequiredFeatures   []string          `json:"required_features,omitempty"`
	RequiredParams     []string          `json:"required_params,omitempty"`
	ParamValues        map[string]string `json:"param_values,omitempty"`
	FeatureConstraints map[string]string `json:"feature_constraints,omitempty"`
}

// BuildRequestRequirement derives a semantic requirement summary from the
// already decoded RequestContext. It is safe to call before routing and has no
// side effects.
func BuildRequestRequirement(rc *RequestContext) RequestRequirement {
	if rc == nil {
		return RequestRequirement{}
	}
	req := RequestRequirement{
		Task:            rc.Capability,
		InboundProtocol: rc.InboundProtocol,
		RequestContract: rc.RequestContract,
		OutputContract:  rc.ResponseContract,
	}
	if rc.Std == nil {
		return req
	}
	std := rc.Std
	req.setParamValue(RequestParamStream, boolParamValue(std.Stream))
	if std.MaxTokens > 0 {
		req.addParam(RequestParamMaxTokens)
	}
	if std.Temperature != nil {
		req.addParam(RequestParamTemperature)
	}
	if std.TopP != nil {
		req.addParam(RequestParamTopP)
	}
	if len(std.Stop) > 0 {
		req.addParam(RequestParamStop)
	}
	if std.PresencePenalty != nil {
		req.addParam(RequestParamPresencePenalty)
	}
	if std.FrequencyPenalty != nil {
		req.addParam(RequestParamFrequencyPenalty)
	}
	if std.Seed != nil {
		req.addParam(RequestParamSeed)
	}
	if std.Stream {
		req.addParam(RequestParamStream)
	}
	if len(std.StreamOptions) > 0 {
		req.addParam(RequestParamStreamOptions)
	}
	if std.ParallelToolCalls != nil {
		req.addParam(RequestParamParallelToolCalls)
		req.setParamValue(RequestParamParallelToolCalls, boolParamValue(*std.ParallelToolCalls))
	}
	if std.LogProbs != nil {
		req.addParam(RequestParamLogprobs)
		req.setParamValue(RequestParamLogprobs, boolParamValue(*std.LogProbs))
	}
	if std.TopLogProbs != nil {
		req.addParam(RequestParamTopLogprobs)
	}
	if std.N != nil {
		req.addParam(RequestParamN)
	}
	hasFunctionTools, serverToolFeatures := classifyToolFeatures(rc, std.Tools)
	if len(std.Tools) > 0 {
		for _, feature := range serverToolFeatures {
			req.addFeature(feature)
		}
		if hasFunctionTools {
			req.addFeature(RequestFeatureFunctionTools)
		}
		req.addParam(RequestParamTools)
	}
	if len(std.ToolChoice) > 0 {
		req.addParam(RequestParamToolChoice)
		if hasFunctionTools || toolChoiceSelectsFunction(std.ToolChoice) {
			req.addFeature(RequestFeatureFunctionTools)
		}
		if v := toolChoiceValue(std.ToolChoice); v != "" {
			req.setParamValue(RequestParamToolChoice, v)
		}
	}
	if std.Stream && len(std.Tools) > 0 {
		req.addFeature(RequestFeatureStreamingTools)
		req.setFeatureConstraint(RequestFeatureStreamingTools, "required")
	}
	if len(std.ResponseFormat) > 0 {
		req.addParam(RequestParamResponseFormat)
		switch responseFormatType(std.ResponseFormat) {
		case "json_schema":
			req.addFeature(RequestFeatureJSONSchema)
			req.setParamValue(RequestParamResponseFormat, "json_schema")
		case "json_object":
			req.addFeature(RequestFeatureJSONMode)
			req.setParamValue(RequestParamResponseFormat, "json_object")
		}
	}
	if std.ResolveReasoning() != nil {
		req.addFeature(RequestFeatureReasoning)
		if std.ReasoningEffort != nil && *std.ReasoningEffort != "" {
			req.addParam(RequestParamReasoningEffort)
			req.setParamValue(RequestParamReasoningEffort, *std.ReasoningEffort)
		}
	}
	if len(std.Thinking) > 0 {
		req.addFeature(RequestFeatureReasoning)
		req.addParam(RequestParamThinking)
		req.setParamValue(RequestParamThinking, "present")
	}
	if std.ReasoningSplit != nil {
		req.addFeature(capabilityspec.FeatureReasoningSplit)
		req.addParam(RequestParamReasoningSplit)
		req.setParamValue(RequestParamReasoningSplit, boolParamValue(*std.ReasoningSplit))
	}
	if rc.HasVision {
		req.addFeature(RequestFeatureVision)
	}
	if includeUsage, ok := rc.ModelParameters["stream_options.include_usage"].(bool); ok && includeUsage {
		req.addFeature(RequestFeatureStreamingUsage)
		req.addParam(RequestParamStreamOptions)
		req.setParamValue("stream_options.include_usage", "true")
	}
	return req
}

func classifyToolFeatures(rc *RequestContext, tools []StandardTool) (bool, []string) {
	if len(tools) == 0 {
		return false, nil
	}
	hasFunctionTools := false
	var features []string
	seen := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		if tool.IsFunction() {
			hasFunctionTools = true
			continue
		}
		feature := requestFeatureForToolType(tool.Type)
		if feature == "" {
			continue
		}
		// /v1/responses has mode-aware builtin-tool enforcement later:
		// Native passthrough must be allowed, Compatible mode returns the
		// Responses-specific 400 in dispatch.
		if rc != nil && rc.RequestContract == "responses" {
			continue
		}
		if _, ok := seen[feature]; ok {
			continue
		}
		seen[feature] = struct{}{}
		features = append(features, feature)
	}
	return hasFunctionTools, features
}

func requestFeatureForToolType(toolType string) string {
	switch strings.ToLower(strings.TrimSpace(toolType)) {
	case "web_search", "web_search_preview", "web_search_20250305":
		return RequestFeatureWebSearch
	case "mcp":
		return RequestFeatureMCPTools
	case "code_interpreter", "code_execution", "code_execution_20250522", "bash_20250124":
		return RequestFeatureCodeInterpreter
	case "file_search", "image_generation",
		"computer_use", "computer_use_preview",
		"custom",
		"text_editor_20250124", "text_editor_20250429",
		"computer_20241022", "computer_20250124":
		return RequestFeatureServerSideTools
	default:
		return RequestFeatureServerSideTools
	}
}

func toolChoiceSelectsFunction(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var obj struct {
		Type string `json:"type"`
		Name string `json:"name,omitempty"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(obj.Type)) {
	case "function":
		return true
	case "tool":
		return strings.TrimSpace(obj.Name) != ""
	default:
		return false
	}
}

func boolParamValue(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func (r *RequestRequirement) addFeature(feature string) {
	if feature == "" || containsString(r.RequiredFeatures, feature) {
		return
	}
	r.RequiredFeatures = append(r.RequiredFeatures, feature)
}

func (r *RequestRequirement) addParam(param string) {
	if param == "" || containsString(r.RequiredParams, param) {
		return
	}
	r.RequiredParams = append(r.RequiredParams, param)
}

func (r *RequestRequirement) setParamValue(param, value string) {
	if param == "" || value == "" {
		return
	}
	if r.ParamValues == nil {
		r.ParamValues = make(map[string]string, 4)
	}
	r.ParamValues[param] = value
}

func (r *RequestRequirement) setFeatureConstraint(feature, value string) {
	if feature == "" || value == "" {
		return
	}
	if r.FeatureConstraints == nil {
		r.FeatureConstraints = make(map[string]string, 2)
	}
	r.FeatureConstraints[feature] = value
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

func toolChoiceValue(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var obj struct {
		Type     string `json:"type"`
		Name     string `json:"name,omitempty"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		switch v := strings.ToLower(strings.TrimSpace(obj.Type)); v {
		case "function":
			if obj.Function.Name != "" {
				return "named_function"
			}
		case "tool":
			if strings.TrimSpace(obj.Name) != "" {
				return "named_function"
			}
			return v
		case "auto", "none", "required", "any":
			return v
		}
	}
	return ""
}

func responseFormatType(raw json.RawMessage) string {
	var obj struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return ""
	}
	return strings.TrimSpace(obj.Type)
}
