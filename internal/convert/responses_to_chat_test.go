package convert

import (
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestResponsesToOpenAIChat_MapsResponsesOnlyFieldsForChatEmulation(t *testing.T) {
	store := true
	parallel := false
	std := &model.StandardRequest{
		Model:              "glm-4.7",
		Messages:           []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:             true,
		MaxTokens:          512,
		ToolChoice:         json.RawMessage(`{"type":"tool","name":"lookup"}`),
		ParallelToolCalls:  &parallel,
		ResponseFormat:     json.RawMessage(`{"type":"json_object"}`),
		Reasoning:          &model.Reasoning{Effort: "high"},
		PreviousResponseID: "resp_previous",
		Store:              &store,
		Truncation:         "auto",
	}

	body, err := ResponsesToOpenAIChat(std, Options{UpstreamModel: "glm-4.7"})
	if err != nil {
		t.Fatalf("ResponsesToOpenAIChat: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal upstream body: %v body=%s", err, body)
	}

	if got["max_tokens"] != float64(512) {
		t.Fatalf("max_output_tokens must become chat max_tokens=512, got %+v body=%s", got["max_tokens"], body)
	}
	if _, ok := got["max_completion_tokens"]; ok {
		t.Fatalf("responses_to_chat must not emit max_completion_tokens: %s", body)
	}
	for _, field := range []string{"previous_response_id", "store", "truncation"} {
		if _, ok := got[field]; ok {
			t.Fatalf("%s must stay gateway-only for responses_to_chat: %s", field, body)
		}
	}
	streamOptions, ok := got["stream_options"].(map[string]any)
	if !ok || streamOptions["include_usage"] != true {
		t.Fatalf("stream_options.include_usage=true required for Responses completed usage, got %+v body=%s", got["stream_options"], body)
	}
	if got["reasoning_effort"] != "high" {
		t.Fatalf("reasoning.effort must map to reasoning_effort, got %+v body=%s", got["reasoning_effort"], body)
	}
	if got["parallel_tool_calls"] != false {
		t.Fatalf("parallel_tool_calls=false not preserved, got %+v body=%s", got["parallel_tool_calls"], body)
	}
}
