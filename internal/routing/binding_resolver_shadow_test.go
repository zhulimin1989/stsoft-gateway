package routing

import (
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestRecordBindingResolverShadow_SelectedTrace(t *testing.T) {
	rc := model.NewRequestContext(1000)
	defer model.ReleaseRequestContext(rc)
	resolved := ResolvedBinding{Binding: validProtocolBinding(), MultipleMatched: true, RejectReasons: map[string]string{"other": "binding_not_matched"}}
	input := BindingResolveInput{InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", LogicalModel: "glm-4"}

	RecordBindingResolverShadow(rc, "zhipu", input, resolved, nil)
	if len(rc.EventDecisionSteps) != 1 {
		t.Fatalf("expected one decision step, got %d", len(rc.EventDecisionSteps))
	}
	step := rc.EventDecisionSteps[0]
	if step.Component != "binding_resolver_shadow" || step.Result != "selected" || step.Detail != "binding_selected" {
		t.Fatalf("unexpected step: %+v", step)
	}
	if step.Attributes["selected_binding"] != "openai-chat-to-glm" || step.Attributes["selected_provider"] != "zhipu" {
		t.Fatalf("missing selected attrs: %#v", step.Attributes)
	}
	if step.Attributes["outbound_protocol"] != "glm" || step.Attributes["resolved_api_type"] != "glm" {
		t.Fatalf("missing protocol attrs: %#v", step.Attributes)
	}
}

func TestRecordBindingResolverShadow_RejectTraceUsesBoundedReason(t *testing.T) {
	rc := model.NewRequestContext(1000)
	defer model.ReleaseRequestContext(rc)
	resolved := ResolvedBinding{RejectReasons: map[string]string{"candidate": "protocol_denied"}}
	input := BindingResolveInput{InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", LogicalModel: "glm-4"}

	RecordBindingResolverShadow(rc, "zhipu", input, resolved, errors.New("ambiguous_binding"))
	if len(rc.EventDecisionSteps) != 1 {
		t.Fatalf("expected one decision step, got %d", len(rc.EventDecisionSteps))
	}
	step := rc.EventDecisionSteps[0]
	if step.Result != "reject" || step.Detail != "ambiguous_binding" {
		t.Fatalf("unexpected reject step: %+v", step)
	}
	rejects, ok := step.Attributes["reject_reasons"].(map[string]string)
	if !ok || rejects["candidate"] != "protocol_denied" {
		t.Fatalf("missing reject reasons: %#v", step.Attributes["reject_reasons"])
	}
}

func TestBindingIndexResolveShadow_ReturnsResultAndRecordsTrace(t *testing.T) {
	idx, err := BuildBindingIndex([]ProtocolBinding{validProtocolBinding()})
	if err != nil {
		t.Fatalf("BuildBindingIndex: %v", err)
	}
	rc := model.NewRequestContext(1000)
	defer model.ReleaseRequestContext(rc)
	input := BindingResolveInput{InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions", LogicalModel: "glm-4"}

	resolved, err := idx.ResolveShadow(rc, "zhipu", input)
	if err != nil {
		t.Fatalf("ResolveShadow: %v", err)
	}
	if resolved.Binding.Name != "openai-chat-to-glm" {
		t.Fatalf("unexpected binding: %+v", resolved.Binding)
	}
	if len(rc.EventDecisionSteps) != 1 || rc.EventDecisionSteps[0].Component != "binding_resolver_shadow" {
		t.Fatalf("shadow trace not recorded: %+v", rc.EventDecisionSteps)
	}
}
