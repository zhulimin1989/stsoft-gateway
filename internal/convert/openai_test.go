package convert

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestStandardToOpenAI_NilReturnsError(t *testing.T) {
	if _, err := StandardToOpenAI(nil, Options{}); err == nil {
		t.Fatal("expected error for nil StandardRequest")
	}
}

func TestStandardToOpenAI_ModelSubstitution(t *testing.T) {
	std := &model.StandardRequest{Model: "gpt-4o-logical"}
	body, err := StandardToOpenAI(std, Options{UpstreamModel: "gpt-4o-2024-08-06"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got["model"] != "gpt-4o-2024-08-06" {
		t.Errorf("expected upstream model substitution, got %v", got["model"])
	}
}

func TestStandardToOpenAI_RequestParamPolicy_OmitsKimiFixedSamplingDefaults(t *testing.T) {
	temperature := 0.7
	topP := 1.0
	presencePenalty := 0.3
	frequencyPenalty := 0.2
	std := &model.StandardRequest{
		Model:            "kimi-k2.6",
		Temperature:      &temperature,
		TopP:             &topP,
		PresencePenalty:  &presencePenalty,
		FrequencyPenalty: &frequencyPenalty,
		Messages:         []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}
	body, err := StandardToOpenAI(std, Options{
		UpstreamModel: "kimi-k2.6",
		RequestParamPolicy: map[string]capabilityprofile.RequestParamPolicy{
			"temperature":       fixedSamplingPolicy("1"),
			"top_p":             fixedSamplingPolicy("0.95"),
			"presence_penalty":  fixedSamplingPolicy("0"),
			"frequency_penalty": fixedSamplingPolicy("0"),
		},
	})
	if err != nil {
		t.Fatalf("StandardToOpenAI: %v", err)
	}
	s := string(body)
	for _, field := range []string{"temperature", "top_p", "presence_penalty", "frequency_penalty"} {
		if strings.Contains(s, `"`+field+`"`) {
			t.Fatalf("fixed sampling param %q should be omitted, body=%s", field, s)
		}
	}
}

func TestStandardToOpenAI_RequestParamPolicy_RejectsGenerationCountMismatch(t *testing.T) {
	n := 2
	_, err := StandardToOpenAI(&model.StandardRequest{Model: "kimi-k2.6", N: &n}, Options{
		UpstreamModel: "kimi-k2.6",
		RequestParamPolicy: map[string]capabilityprofile.RequestParamPolicy{
			"n": {
				Category:         capabilityprofile.ParamPolicyCategoryGenerationCount,
				UpstreamBehavior: capabilityprofile.ParamPolicyUpstreamFixed,
				FixedValue:       "1",
				OnEqual:          capabilityprofile.ParamPolicyActionOmit,
				OnMismatch:       capabilityprofile.ParamPolicyActionReject,
			},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "request_param_policy_reject") {
		t.Fatalf("expected request param policy reject, got %v", err)
	}
}

func TestStandardToOpenAI_RequestParamPolicy_CompatibilityModeDisabledRejectsWarningAction(t *testing.T) {
	temperature := 0.7
	disabled := false
	_, err := StandardToOpenAI(&model.StandardRequest{Model: "kimi-k2.6", Temperature: &temperature}, Options{
		UpstreamModel: "kimi-k2.6",
		CompatibilityMode: &capabilityprofile.CompatibilityMode{
			OpenAIClientDefaults: &disabled,
		},
		RequestParamPolicy: map[string]capabilityprofile.RequestParamPolicy{
			"temperature": fixedSamplingPolicy("1"),
		},
	})
	if err == nil || !strings.Contains(err.Error(), "request_param_policy_compatibility_disabled") {
		t.Fatalf("expected compatibility disabled reject, got %v", err)
	}
}

func TestStandardToOpenAI_RequestParamPolicy_CompatibilityModeDisabledAllowsExplicitOmit(t *testing.T) {
	temperature := 0.7
	disabled := false
	body, err := StandardToOpenAI(&model.StandardRequest{Model: "kimi-k2.6", Temperature: &temperature}, Options{
		UpstreamModel: "kimi-k2.6",
		CompatibilityMode: &capabilityprofile.CompatibilityMode{
			OpenAIClientDefaults: &disabled,
		},
		RequestParamPolicy: map[string]capabilityprofile.RequestParamPolicy{
			"temperature": {
				Category:         capabilityprofile.ParamPolicyCategorySampling,
				UpstreamBehavior: capabilityprofile.ParamPolicyUpstreamFixed,
				FixedValue:       "1",
				OnMismatch:       capabilityprofile.ParamPolicyActionOmit,
			},
		},
	})
	if err != nil {
		t.Fatalf("explicit omit should be allowed when compatibility mode is disabled: %v", err)
	}
	if strings.Contains(string(body), `"temperature"`) {
		t.Fatalf("temperature should be omitted, body=%s", body)
	}
}

func fixedSamplingPolicy(fixed string) capabilityprofile.RequestParamPolicy {
	return capabilityprofile.RequestParamPolicy{
		Category:         capabilityprofile.ParamPolicyCategorySampling,
		UpstreamBehavior: capabilityprofile.ParamPolicyUpstreamFixed,
		FixedValue:       fixed,
		OnEqual:          capabilityprofile.ParamPolicyActionOmit,
		OnMismatch:       capabilityprofile.ParamPolicyActionOmitWithWarning,
	}
}

func TestStandardToOpenAI_StripsInternalAndProviderSpecificFields(t *testing.T) {
	thinkingBudget := 1024
	topK := 40
	std := &model.StandardRequest{
		Model:          "gpt-4o",
		Metadata:       map[string]string{"foo": "bar"},
		Tags:           []string{"customer:x"},
		Thinking:       json.RawMessage(`{"type":"enabled"}`),
		ThinkingBudget: &thinkingBudget,
		TopK:           &topK,
		SafetySettings: json.RawMessage(`[]`),
	}
	body, err := StandardToOpenAI(std, Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)

	for _, banned := range []string{"metadata", "\"tags\"", "thinking", "top_k", "safety_settings"} {
		if strings.Contains(s, banned) {
			t.Errorf("expected %q to be stripped from upstream body, got: %s", banned, s)
		}
	}
}

// PR-22BB (Responses Emulated binding 设计 §3.5 决策): StandardToOpenAI 必须
// 把 Responses-only stateful 字段从输出 body 中清掉。否则会以下面任一方式漏给
// 下游 OpenAI Chat Completions:
//   - emulated 模式: 客户端发 /v1/responses 带 previous_response_id, planner
//     选了 emulated binding 翻给 Chat 上游。Chat 不认这字段, 轻则 silent ignore
//     重则 422 unknown_field。
//   - 历史 bug: standard.go:189-191 注释已声称 "silent-dropped for any other
//     upstream", 但实现里 out := *std 整段 copy 后没显式清这三字段, 注释跟实现
//     长期不一致。
//
// 修法是在 StandardToOpenAI 里跟 Thinking / TopK / SafetySettings 同等处理,
// 显式赋零值后再 Marshal。这条测试 lock 该行为。
func TestStandardToOpenAI_StripsResponsesStatefulFields(t *testing.T) {
	storeTrue := true
	std := &model.StandardRequest{
		Model:              "gpt-4o",
		PreviousResponseID: "resp_abc123",
		Store:              &storeTrue,
		Truncation:         "auto",
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
	body, err := StandardToOpenAI(std, Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(body)
	for _, banned := range []string{"previous_response_id", "\"store\"", "truncation"} {
		if strings.Contains(s, banned) {
			t.Errorf("expected %q to be stripped from upstream Chat body, got: %s", banned, s)
		}
	}
}

func TestStandardToOpenAI_PreservesMessages(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
	body, err := StandardToOpenAI(std, Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"role":"user"`) {
		t.Errorf("expected user message, got %s", body)
	}
	if !strings.Contains(string(body), `"hi"`) {
		t.Errorf("expected message content, got %s", body)
	}
}

// task #94: StandardToOpenAI 必须把内部 MaxTokens marshal 成 OpenAI 现代字段
// max_completion_tokens 而不是 max_tokens（max_tokens 在 o1/o3 系列已被忽略）。
func TestStandardToOpenAI_OutputsMaxCompletionTokens(t *testing.T) {
	std := &model.StandardRequest{
		Model:     "o3-mini",
		MaxTokens: 4096,
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
	body, err := StandardToOpenAI(std, Options{UpstreamModel: "o3-mini"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if v, ok := got["max_completion_tokens"]; !ok {
		t.Errorf("expected max_completion_tokens in output, got keys=%v", got)
	} else if int(v.(float64)) != 4096 {
		t.Errorf("expected max_completion_tokens=4096, got %v", v)
	}
	if _, ok := got["max_tokens"]; ok {
		t.Errorf("max_tokens must NOT appear in output (would be ignored on o1+); got %v", got["max_tokens"])
	}
}

// task #94: MaxTokens=0（未设置）时不输出 max_completion_tokens 字段（让上游用默认上限）
func TestStandardToOpenAI_ZeroMaxTokens_FieldOmitted(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
	body, err := StandardToOpenAI(std, Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["max_completion_tokens"]; ok {
		t.Errorf("max_completion_tokens should be omitted when MaxTokens=0")
	}
	if _, ok := got["max_tokens"]; ok {
		t.Errorf("max_tokens should be omitted when MaxTokens=0")
	}
}

func TestStandardToOpenAIResponses_EmitsResponsesInputAndInstructions(t *testing.T) {
	storeFalse := false
	std := &model.StandardRequest{
		Model:              "gpt-4o-alias",
		MaxTokens:          512,
		PreviousResponseID: "resp_prior",
		Store:              &storeFalse,
		Truncation:         "auto",
		Reasoning:          &model.Reasoning{Effort: "high"},
		Messages: []model.StandardMessage{
			{Role: "system", Content: json.RawMessage(`"Be concise."`)},
			{Role: "user", Content: json.RawMessage(`"hi"`)},
			{Role: "assistant", Content: json.RawMessage(`"hello"`)},
		},
	}

	body, err := StandardToOpenAIResponses(std, Options{UpstreamModel: "gpt-4o-real"})
	if err != nil {
		t.Fatalf("StandardToOpenAIResponses: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal body: %v body=%s", err, body)
	}

	if got["model"] != "gpt-4o-real" {
		t.Fatalf("model = %v, want gpt-4o-real body=%s", got["model"], body)
	}
	if got["instructions"] != "Be concise." {
		t.Fatalf("instructions = %v, want system text body=%s", got["instructions"], body)
	}
	input, ok := got["input"].([]any)
	if !ok || len(input) != 2 {
		t.Fatalf("input = %T %+v, want two message items body=%s", got["input"], got["input"], body)
	}
	first, ok := input[0].(map[string]any)
	if !ok {
		t.Fatalf("input[0] = %T %+v, want object body=%s", input[0], input[0], body)
	}
	if first["role"] != "user" || first["content"] != "hi" {
		t.Fatalf("input[0] = %+v, want user hi body=%s", first, body)
	}
	second, ok := input[1].(map[string]any)
	if !ok {
		t.Fatalf("input[1] = %T %+v, want object body=%s", input[1], input[1], body)
	}
	if second["role"] != "assistant" || second["content"] != "hello" {
		t.Fatalf("input[1] = %+v, want assistant hello body=%s", second, body)
	}
	maxOutput, ok := got["max_output_tokens"].(float64)
	if !ok || int(maxOutput) != 512 {
		t.Fatalf("max_output_tokens = %v, want 512 body=%s", got["max_output_tokens"], body)
	}
	if got["previous_response_id"] != "resp_prior" || got["store"] != false || got["truncation"] != "auto" {
		t.Fatalf("Responses state fields not preserved: %+v body=%s", got, body)
	}
	if _, ok := got["messages"]; ok {
		t.Fatalf("Responses upstream body must not contain messages: %s", body)
	}
	if _, ok := got["max_tokens"]; ok {
		t.Fatalf("Responses upstream body must not contain max_tokens: %s", body)
	}
	if _, ok := got["max_completion_tokens"]; ok {
		t.Fatalf("Responses upstream body must not contain max_completion_tokens: %s", body)
	}
}

func TestStandardToOpenAIResponses_AssistantHistoryUsesOutputText(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gpt-4o-alias",
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"hi"}]`)},
			{Role: "assistant", Content: json.RawMessage(`[{"type":"text","text":"hello"}]`)},
		},
	}

	body, err := StandardToOpenAIResponses(std, Options{UpstreamModel: "gpt-4o-real"})
	if err != nil {
		t.Fatalf("StandardToOpenAIResponses: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal body: %v body=%s", err, body)
	}
	input, ok := got["input"].([]any)
	if !ok || len(input) != 2 {
		t.Fatalf("input=%T %+v, want two message items body=%s", got["input"], got["input"], body)
	}
	user, ok := input[0].(map[string]any)
	if !ok {
		t.Fatalf("input[0]=%T %+v, want object body=%s", input[0], input[0], body)
	}
	userContent, ok := user["content"].([]any)
	if !ok || len(userContent) != 1 {
		t.Fatalf("input[0].content=%T %+v, want one part body=%s", user["content"], user["content"], body)
	}
	userPart, ok := userContent[0].(map[string]any)
	if !ok {
		t.Fatalf("input[0].content[0]=%T %+v, want object body=%s", userContent[0], userContent[0], body)
	}
	if user["role"] != "user" || userPart["type"] != "input_text" || userPart["text"] != "hi" {
		t.Fatalf("user item=%+v content=%+v, want input_text hi body=%s", user, userContent, body)
	}
	assistant, ok := input[1].(map[string]any)
	if !ok {
		t.Fatalf("input[1]=%T %+v, want object body=%s", input[1], input[1], body)
	}
	assistantContent, ok := assistant["content"].([]any)
	if !ok || len(assistantContent) != 1 {
		t.Fatalf("input[1].content=%T %+v, want one part body=%s", assistant["content"], assistant["content"], body)
	}
	assistantPart, ok := assistantContent[0].(map[string]any)
	if !ok {
		t.Fatalf("input[1].content[0]=%T %+v, want object body=%s", assistantContent[0], assistantContent[0], body)
	}
	if assistant["role"] != "assistant" || assistantPart["type"] != "output_text" || assistantPart["text"] != "hello" {
		t.Fatalf("assistant item=%+v content=%+v, want output_text hello body=%s", assistant, assistantContent, body)
	}
}

func TestStandardToOpenAIResponses_RejectsAnthropicSpecificBlocks(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{{
			Role:    "assistant",
			Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}]`),
		}},
	}

	_, err := StandardToOpenAIResponses(std, Options{UpstreamModel: "gpt-4o"})
	assertCrossProtocolAPIError(t, err, 400, "invalid_request_error", "cross_protocol_content_not_allowed")
}
