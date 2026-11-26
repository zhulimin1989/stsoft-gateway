package model

import (
	"encoding/json"
	"testing"
)

func TestBuildRequestRequirement_ToolsAndToolChoice(t *testing.T) {
	choice := json.RawMessage(`"auto"`)
	parallel := false
	rc := &RequestContext{
		InboundProtocol:  "openai",
		RequestContract:  "chat_completions",
		ResponseContract: "chat_completions",
		Capability:       "chat",
		Std: &StandardRequest{
			Tools:             []StandardTool{{Type: "function"}},
			ToolChoice:        choice,
			ParallelToolCalls: &parallel,
		},
	}

	req := BuildRequestRequirement(rc)
	if !containsString(req.RequiredFeatures, RequestFeatureFunctionTools) {
		t.Fatalf("RequiredFeatures missing function_tools: %+v", req)
	}
	if !containsString(req.RequiredParams, RequestParamTools) || !containsString(req.RequiredParams, RequestParamToolChoice) {
		t.Fatalf("RequiredParams missing tools/tool_choice: %+v", req)
	}
	if got := req.ParamValues[RequestParamToolChoice]; got != "auto" {
		t.Fatalf("tool_choice value = %q, want auto", got)
	}
	if !containsString(req.RequiredParams, RequestParamParallelToolCalls) {
		t.Fatalf("RequiredParams missing parallel_tool_calls: %+v", req)
	}
	if got := req.ParamValues[RequestParamParallelToolCalls]; got != "false" {
		t.Fatalf("parallel_tool_calls value = %q, want false", got)
	}
}

func TestBuildRequestRequirement_NonFunctionToolsUseServerSideFeatures(t *testing.T) {
	rc := &RequestContext{
		RequestContract: "chat_completions",
		Std: &StandardRequest{
			Tools: []StandardTool{
				{Type: "web_search_preview", Raw: json.RawMessage(`{"type":"web_search_preview"}`)},
				{Type: "mcp", Raw: json.RawMessage(`{"type":"mcp","server_label":"docs"}`)},
				{Type: "file_search", Raw: json.RawMessage(`{"type":"file_search"}`)},
			},
		},
	}

	req := BuildRequestRequirement(rc)
	for _, feature := range []string{RequestFeatureWebSearch, RequestFeatureMCPTools, RequestFeatureServerSideTools} {
		if !containsString(req.RequiredFeatures, feature) {
			t.Fatalf("RequiredFeatures missing %s: %+v", feature, req)
		}
	}
	if containsString(req.RequiredFeatures, RequestFeatureFunctionTools) {
		t.Fatalf("non-function-only tools must not require function_tools: %+v", req)
	}
	if !containsString(req.RequiredParams, RequestParamTools) {
		t.Fatalf("RequiredParams missing tools: %+v", req)
	}
}

func TestBuildRequestRequirement_ObjectToolChoiceValue(t *testing.T) {
	rc := &RequestContext{
		Std: &StandardRequest{
			Tools:      []StandardTool{{Type: "function", Function: ToolFunction{Name: "lookup"}}},
			ToolChoice: json.RawMessage(`{"type":"required"}`),
		},
	}

	req := BuildRequestRequirement(rc)
	if got := req.ParamValues[RequestParamToolChoice]; got != "required" {
		t.Fatalf("tool_choice value = %q, want required", got)
	}
}

func TestBuildRequestRequirement_AnthropicNamedToolChoiceValue(t *testing.T) {
	rc := &RequestContext{
		Std: &StandardRequest{
			Tools:      []StandardTool{{Type: "function", Function: ToolFunction{Name: "lookup"}}},
			ToolChoice: json.RawMessage(`{"type":"tool","name":"lookup"}`),
		},
	}

	req := BuildRequestRequirement(rc)
	if got := req.ParamValues[RequestParamToolChoice]; got != "named_function" {
		t.Fatalf("tool_choice value = %q, want named_function", got)
	}
	if !containsString(req.RequiredFeatures, RequestFeatureFunctionTools) {
		t.Fatalf("RequiredFeatures missing function_tools: %+v", req)
	}
}

func TestBuildRequestRequirement_ResponsesBuiltinToolsDeferToResponsesContract(t *testing.T) {
	rc := &RequestContext{
		RequestContract: "responses",
		Std: &StandardRequest{
			Tools: []StandardTool{{Type: "web_search", Raw: json.RawMessage(`{"type":"web_search"}`)}},
		},
	}

	req := BuildRequestRequirement(rc)
	if containsString(req.RequiredFeatures, RequestFeatureWebSearch) {
		t.Fatalf("Responses builtin tools should defer to Responses mode enforcement: %+v", req)
	}
	if !containsString(req.RequiredParams, RequestParamTools) {
		t.Fatalf("RequiredParams missing tools: %+v", req)
	}
}

func TestBuildRequestRequirement_StreamTools(t *testing.T) {
	rc := &RequestContext{
		Capability: "chat",
		Std: &StandardRequest{
			Stream: true,
			Tools:  []StandardTool{{Type: "function"}},
		},
	}

	req := BuildRequestRequirement(rc)
	if !containsString(req.RequiredFeatures, RequestFeatureStreamingTools) {
		t.Fatalf("RequiredFeatures missing streaming_tools: %+v", req)
	}
	if got := req.FeatureConstraints[RequestFeatureStreamingTools]; got != "required" {
		t.Fatalf("streaming_tools constraint = %q, want required", got)
	}
	if got := req.ParamValues[RequestParamStream]; got != "true" {
		t.Fatalf("stream value = %q, want true", got)
	}
}

func TestBuildRequestRequirement_JSONReasoningAndStreamUsage(t *testing.T) {
	effort := "medium"
	rc := &RequestContext{
		Capability: "chat",
		Std: &StandardRequest{
			ResponseFormat:  json.RawMessage(`{"type":"json_schema","json_schema":{"name":"x"}}`),
			ReasoningEffort: &effort,
			StreamOptions:   json.RawMessage(`{"include_usage":true}`),
		},
		ModelParameters: map[string]any{"stream_options.include_usage": true},
	}

	req := BuildRequestRequirement(rc)
	for _, feature := range []string{RequestFeatureJSONSchema, RequestFeatureReasoning, RequestFeatureStreamingUsage} {
		if !containsString(req.RequiredFeatures, feature) {
			t.Fatalf("RequiredFeatures missing %s: %+v", feature, req)
		}
	}
	if got := req.ParamValues[RequestParamResponseFormat]; got != "json_schema" {
		t.Fatalf("response_format value = %q, want json_schema", got)
	}
	if got := req.ParamValues[RequestParamReasoningEffort]; got != "medium" {
		t.Fatalf("reasoning_effort value = %q, want medium", got)
	}
	if got := req.ParamValues["stream_options.include_usage"]; got != "true" {
		t.Fatalf("include_usage value = %q, want true", got)
	}
	if got := req.ParamValues[RequestParamStream]; got != "false" {
		t.Fatalf("stream value = %q, want false", got)
	}
}

func TestBuildRequestRequirement_ThinkingPresenceForCombinationConstraints(t *testing.T) {
	reasoningSplit := true
	rc := &RequestContext{
		Capability: "chat",
		Std: &StandardRequest{
			Thinking:       json.RawMessage(`{"type":"adaptive"}`),
			ReasoningSplit: &reasoningSplit,
		},
	}

	req := BuildRequestRequirement(rc)
	if got := req.ParamValues[RequestParamThinking]; got != "present" {
		t.Fatalf("thinking presence = %q, want present", got)
	}
	if got := req.ParamValues[RequestParamReasoningSplit]; got != "true" {
		t.Fatalf("reasoning_split value = %q, want true", got)
	}
}
