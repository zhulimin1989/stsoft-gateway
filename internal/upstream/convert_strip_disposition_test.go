package upstream

import (
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/model"
)

// §3.1: convert-path strips/drops of protocol-foreign or policy-blocked
// fields must leave FieldDisposition evidence, and must NOT fabricate evidence
// when the selected translator preserves the field.
func planWithOutbound(proto string) model.AttemptPlan {
	return model.AttemptPlan{
		ProviderID:   "p",
		OutboundSpec: &model.OutboundSpec{OutboundProtocol: proto, BindingName: "b"},
	}
}

func dispositionFor(rc *model.RequestContext, field string) *model.FieldDisposition {
	for i := range rc.FieldDispositions {
		if rc.FieldDispositions[i].FieldPath == field {
			return &rc.FieldDispositions[i]
		}
	}
	return nil
}

func TestRecordConvertStripDispositions_ThinkingStrippedForOpenAIWhenNotDeclared(t *testing.T) {
	rc := &model.RequestContext{
		InboundProtocol: "anthropic",
		Std:             &model.StandardRequest{Thinking: json.RawMessage(`{"type":"enabled"}`)},
	}
	recordConvertStripDispositions(rc, planWithOutbound(bindingspec.OutboundOpenAI))
	d := dispositionFor(rc, "$.thinking")
	if d == nil {
		t.Fatalf("expected a thinking strip disposition, got %+v", rc.FieldDispositions)
	}
	if d.Action != model.FieldActionStripped || d.Reason != "protocol_foreign" || d.ProtocolTo != bindingspec.OutboundOpenAI {
		t.Fatalf("unexpected disposition: %+v", d)
	}
}

func TestRecordConvertStripDispositions_ThinkingKeptForAnthropic(t *testing.T) {
	rc := &model.RequestContext{
		InboundProtocol: "anthropic",
		Std:             &model.StandardRequest{Thinking: json.RawMessage(`{"type":"enabled"}`)},
	}
	recordConvertStripDispositions(rc, planWithOutbound(bindingspec.OutboundAnthropic))
	if d := dispositionFor(rc, "$.thinking"); d != nil {
		t.Fatalf("anthropic outbound is native to thinking; must NOT record a strip, got %+v", d)
	}
}

func TestRecordConvertStripDispositions_ThinkingKeptForOpenAIExtensionProfile(t *testing.T) {
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		Std:             &model.StandardRequest{Thinking: json.RawMessage(`{"type":"adaptive"}`)},
	}
	plan := planWithOutbound(bindingspec.OutboundOpenAI)
	plan.OutboundSpec.RequestFieldDisposition = map[string]string{"thinking": capabilityprofile.FieldActionPreserve}
	recordConvertStripDispositions(rc, plan)
	if d := dispositionFor(rc, "$.thinking"); d != nil {
		t.Fatalf("binding-declared OpenAI extension must preserve thinking; got %+v", d)
	}
}

func TestRecordConvertStripDispositions_AnthropicToOpenAIChatBridgeCacheControlStripped(t *testing.T) {
	raw := `{
		"model":"claude-3-5-sonnet",
		"max_tokens":128,
		"system":[{"type":"text","text":"system","cache_control":{"type":"ephemeral"}}],
		"tools":[{"name":"lookup","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}],
		"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]
	}`
	rc := &model.RequestContext{
		InboundProtocol: "anthropic",
		RawBody:         []byte(raw),
		Std:             &model.StandardRequest{Model: "claude-3-5-sonnet"},
	}
	plan := planWithOutbound(bindingspec.OutboundOpenAI)
	plan.OutboundSpec.Bridge = bindingspec.BridgeAnthropicToOpenAIChat

	recordConvertStripDispositions(rc, plan)
	for _, field := range []string{
		"$.system[0].cache_control",
		"$.messages[0].content[0].cache_control",
		"$.tools[0].cache_control",
	} {
		d := dispositionFor(rc, field)
		if d == nil {
			t.Fatalf("expected cache_control disposition for %s, got %+v", field, rc.FieldDispositions)
		}
		if d.Action != model.FieldActionStripped || d.Reason != "cache_control_hint_not_forwarded" || d.ProtocolTo != bindingspec.OutboundOpenAI {
			t.Fatalf("unexpected disposition for %s: %+v", field, d)
		}
	}
}

func TestRecordConvertStripDispositions_ThinkingBudgetTranslatedForAnthropicButStrippedForOpenAI(t *testing.T) {
	budget := 1024
	rc := &model.RequestContext{
		InboundProtocol: "gemini",
		Std:             &model.StandardRequest{ThinkingBudget: &budget},
	}
	recordConvertStripDispositions(rc, planWithOutbound(bindingspec.OutboundOpenAI))
	if d := dispositionFor(rc, "$.thinking_budget"); d == nil || d.Action != model.FieldActionTranslated || d.UpstreamValue != "$.reasoning_effort" {
		t.Fatalf("expected thinking_budget translation to reasoning_effort, got %+v", rc.FieldDispositions)
	}

	rc2 := &model.RequestContext{Std: &model.StandardRequest{ThinkingBudget: &budget}}
	recordConvertStripDispositions(rc2, planWithOutbound(bindingspec.OutboundAnthropic))
	if d := dispositionFor(rc2, "$.thinking_budget"); d == nil || d.Action != model.FieldActionTranslated || d.UpstreamValue != "$.thinking" {
		t.Fatalf("anthropic converter must record thinking_budget translation into thinking, got %+v", rc2.FieldDispositions)
	}

	rc3 := &model.RequestContext{Std: &model.StandardRequest{ThinkingBudget: &budget}}
	recordConvertStripDispositions(rc3, planWithOutbound(bindingspec.OutboundGemini))
	if d := dispositionFor(rc3, "$.thinking_budget"); d == nil || d.Action != model.FieldActionTranslated || d.UpstreamValue != "$.generationConfig.thinkingConfig.thinkingBudget" {
		t.Fatalf("gemini converter must record thinking_budget translation into thinkingConfig, got %+v", rc3.FieldDispositions)
	}
}

func TestRecordConvertStripDispositions_TranslatedHighRiskFields(t *testing.T) {
	choice := json.RawMessage(`{"type":"function","function":{"name":"lookup"}}`)
	format := json.RawMessage(`{"type":"json_schema","json_schema":{"name":"x","schema":{"type":"object"}}}`)
	effort := "medium"
	parallel := false
	rc := &model.RequestContext{Std: &model.StandardRequest{
		ToolChoice:        choice,
		ResponseFormat:    format,
		ReasoningEffort:   &effort,
		ParallelToolCalls: &parallel,
	}}
	recordConvertStripDispositions(rc, planWithOutbound(bindingspec.OutboundAnthropic))
	for _, field := range []string{"$.tool_choice", "$.response_format", "$.reasoning_effort", "$.parallel_tool_calls"} {
		if d := dispositionFor(rc, field); d == nil || d.Action != model.FieldActionTranslated {
			t.Fatalf("expected translated evidence for %s, got %+v", field, rc.FieldDispositions)
		}
	}

	rc2 := &model.RequestContext{Std: &model.StandardRequest{
		ToolChoice:     choice,
		ResponseFormat: format,
		MaxTokens:      128,
	}}
	recordConvertStripDispositions(rc2, planWithOutbound(bindingspec.OutboundGemini))
	for _, field := range []string{"$.tool_choice", "$.response_format", "$.max_tokens"} {
		if d := dispositionFor(rc2, field); d == nil || d.Action != model.FieldActionTranslated {
			t.Fatalf("expected translated evidence for %s, got %+v", field, rc2.FieldDispositions)
		}
	}
}

func TestRecordConvertStripDispositions_AnthropicMetadataUserIDEvidence(t *testing.T) {
	rc := &model.RequestContext{Std: &model.StandardRequest{
		User:     "user-123",
		Metadata: map[string]string{"trace": "drop-me", "user_id": "fallback"},
	}}
	recordConvertStripDispositions(rc, planWithOutbound(bindingspec.OutboundAnthropic))
	if d := dispositionFor(rc, "$.user"); d == nil || d.Action != model.FieldActionTranslated || d.UpstreamValue != "$.metadata.user_id" {
		t.Fatalf("expected user->metadata.user_id evidence, got %+v", rc.FieldDispositions)
	}
	if d := dispositionFor(rc, "$.metadata"); d == nil || d.Action != model.FieldActionDropped || d.Reason != "forwarding_policy" {
		t.Fatalf("expected metadata drop evidence for non-official keys/fallback, got %+v", rc.FieldDispositions)
	}

	rc2 := &model.RequestContext{Std: &model.StandardRequest{
		Metadata: map[string]string{"user_id": "user-456"},
	}}
	recordConvertStripDispositions(rc2, planWithOutbound(bindingspec.OutboundAnthropic))
	if d := dispositionFor(rc2, "$.metadata.user_id"); d == nil || d.Action != model.FieldActionTranslated || d.UpstreamValue != "$.metadata.user_id" {
		t.Fatalf("expected metadata.user_id translation evidence, got %+v", rc2.FieldDispositions)
	}
	if d := dispositionFor(rc2, "$.metadata"); d != nil {
		t.Fatalf("official-only metadata.user_id must not record whole-metadata drop, got %+v", rc2.FieldDispositions)
	}
}

func TestRecordConvertStripDispositions_MetadataTagsAndBuiltinToolsDropped(t *testing.T) {
	rc := &model.RequestContext{Std: &model.StandardRequest{
		Metadata: map[string]string{"trace": "client"},
		Tags:     []string{"customer:x"},
		Tools: []model.StandardTool{
			{Type: "function", Function: model.ToolFunction{Name: "ok"}},
			{Type: "web_search", Raw: json.RawMessage(`{"type":"web_search"}`)},
			{Type: "namespace", Raw: json.RawMessage(`{"type":"namespace","name":"multi_agent_v1"}`)},
		},
	}}
	recordConvertStripDispositions(rc, planWithOutbound(bindingspec.OutboundOpenAI))
	for _, field := range []string{"$.metadata", "$.tags", "$.tools"} {
		if d := dispositionFor(rc, field); d == nil || d.Action != model.FieldActionDropped {
			t.Fatalf("expected dropped disposition for %s, got %+v", field, rc.FieldDispositions)
		}
	}
	if d := dispositionFor(rc, "$.tools"); d == nil || d.Reason != "builtin_tools_dropped" {
		t.Fatalf("expected builtin_tools_dropped disposition, got %+v", rc.FieldDispositions)
	}
	wantDropped := []string{"web_search", "namespace"}
	if len(rc.Hints.DroppedBuiltinTools) != len(wantDropped) {
		t.Fatalf("DroppedBuiltinTools=%v, want %v", rc.Hints.DroppedBuiltinTools, wantDropped)
	}
	for i := range wantDropped {
		if rc.Hints.DroppedBuiltinTools[i] != wantDropped[i] {
			t.Fatalf("DroppedBuiltinTools=%v, want %v", rc.Hints.DroppedBuiltinTools, wantDropped)
		}
	}
}

func TestRecordConvertStripDispositions_ResponseStateDroppedOnChatConvert(t *testing.T) {
	store := true
	rc := &model.RequestContext{Std: &model.StandardRequest{
		PreviousResponseID: "resp_123",
		Store:              &store,
		Truncation:         "auto",
	}}
	recordConvertStripDispositions(rc, planWithOutbound(bindingspec.OutboundOpenAI))
	want := map[string]string{
		"$.previous_response_id": "responses_state_not_supported_on_chat",
		"$.store":                "store_dropped",
		"$.truncation":           "responses_state_not_supported_on_chat",
	}
	for field, reason := range want {
		if d := dispositionFor(rc, field); d == nil || d.Reason != reason {
			t.Fatalf("expected %s disposition for %s, got %+v", reason, field, rc.FieldDispositions)
		}
	}
}

func TestRecordConvertStripDispositions_UnmodeledRawFieldsDroppedOnConvertPath(t *testing.T) {
	rc := &model.RequestContext{
		RawBody: []byte(`{"model":"gpt-4o","messages":[],"vendor_private_knob":true}`),
		Std:     &model.StandardRequest{Model: "gpt-4o"},
	}
	recordConvertStripDispositions(rc, planWithOutbound(bindingspec.OutboundOpenAI))
	d := dispositionFor(rc, "$.vendor_private_knob")
	if d == nil {
		t.Fatalf("expected unmodeled field disposition, got %+v", rc.FieldDispositions)
	}
	if d.Action != model.FieldActionDropped || d.Reason != "unmodeled_request_field" {
		t.Fatalf("unexpected unmodeled field disposition: %+v", d)
	}
}

func TestRecordConvertStripDispositions_NoForeignFields_NoEvidence(t *testing.T) {
	rc := &model.RequestContext{Std: &model.StandardRequest{Model: "gpt-4o"}}
	recordConvertStripDispositions(rc, planWithOutbound(bindingspec.OutboundOpenAI))
	if len(rc.FieldDispositions) != 0 {
		t.Fatalf("plain request must record no strip evidence, got %+v", rc.FieldDispositions)
	}
}
