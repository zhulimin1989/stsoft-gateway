package chat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestTranslatedChatRequestBody_AnthropicToOpenAIChatBridgeUsesDedicatedTranslator(t *testing.T) {
	body, err := translatedChatRequestBody(model.AttemptPlan{
		UpstreamModel: "gpt-4o",
		OutboundSpec: &model.OutboundSpec{
			OutboundProtocol: bindingspec.OutboundOpenAI,
			TranslatorKey:    bindingspec.TranslatorStandardToOpenAI,
			Bridge:           bindingspec.BridgeAnthropicToOpenAIChat,
		},
	}, anthropicToolLoopStd(), bindingspec.TranslatorStandardToOpenAI)
	if err != nil {
		t.Fatalf("translatedChatRequestBody: %v", err)
	}
	if !strings.Contains(string(body), `"tool_calls"`) || !strings.Contains(string(body), `"role":"tool"`) {
		t.Fatalf("expected dedicated bridge to emit OpenAI tool loop, body=%s", body)
	}
}

func TestTranslatedChatRequestBody_AnthropicToOpenAIChatWithoutBridgeStillRejects(t *testing.T) {
	body, err := translatedChatRequestBody(model.AttemptPlan{
		UpstreamModel: "gpt-4o",
		OutboundSpec: &model.OutboundSpec{
			OutboundProtocol: bindingspec.OutboundOpenAI,
			TranslatorKey:    bindingspec.TranslatorStandardToOpenAI,
		},
	}, anthropicToolLoopStd(), bindingspec.TranslatorStandardToOpenAI)
	if err == nil {
		t.Fatalf("expected default converter rejection, got body=%s", body)
	}
	if !strings.Contains(err.Error(), "cross_protocol_content_not_allowed") {
		t.Fatalf("expected default cross-protocol rejection, got %v", err)
	}
}

func TestTranslatedChatRequestBody_ResponsesToChatUsesBridgeConverter(t *testing.T) {
	store := true
	body, err := translatedChatRequestBody(model.AttemptPlan{
		UpstreamModel: "glm-4.7",
		OutboundSpec: &model.OutboundSpec{
			OutboundProtocol: bindingspec.OutboundGLM,
			TranslatorKey:    bindingspec.TranslatorResponsesToChat,
			Bridge:           bindingspec.BridgeResponsesToChat,
		},
	}, &model.StandardRequest{
		Model:              "glm-4.7",
		MaxTokens:          256,
		Stream:             true,
		PreviousResponseID: "resp_previous",
		Store:              &store,
		Truncation:         "auto",
		Messages:           []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
	}, bindingspec.TranslatorStandardToOpenAI)
	if err != nil {
		t.Fatalf("translatedChatRequestBody: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal body: %v body=%s", err, body)
	}
	if got["max_tokens"] != float64(256) {
		t.Fatalf("max_tokens=%v want 256 body=%s", got["max_tokens"], body)
	}
	if _, ok := got["max_completion_tokens"]; ok {
		t.Fatalf("responses_to_chat must not emit max_completion_tokens: %s", body)
	}
	if _, ok := got["input"]; ok {
		t.Fatalf("responses_to_chat upstream body must be chat-shaped, got input in %s", body)
	}
	for _, field := range []string{"previous_response_id", "store", "truncation"} {
		if _, ok := got[field]; ok {
			t.Fatalf("%s must not be forwarded to chat upstream: %s", field, body)
		}
	}
}

func anthropicToolLoopStd() *model.StandardRequest {
	return &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{
			{
				Role:    "assistant",
				Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}]`),
			},
			{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]`),
			},
		},
	}
}
