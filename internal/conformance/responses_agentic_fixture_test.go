package conformance

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/convert"
	"github.com/tokenplatform/gateway/internal/ingress"
)

func TestResponsesToChatAgenticFixtures(t *testing.T) {
	tests := []struct {
		path   string
		assert func(*testing.T, []byte)
	}{
		{
			path:   "testdata/responses_to_chat_tool_loop_allowed.json",
			assert: assertResponsesToChatToolLoopBody,
		},
		{
			path:   "testdata/responses_to_chat_parallel_tool_loop_allowed.json",
			assert: assertResponsesToChatParallelToolLoopBody,
		},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			fixture := loadFixtureForTest(t, tt.path)
			req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(string(fixture.Request.ClientBody)))
			req.Header.Set("Content-Type", "application/json")
			rc, err := ingress.DecodeResponsesRequest(req)
			if err != nil {
				t.Fatalf("DecodeResponsesRequest: %v", err)
			}
			upstreamBody, err := convert.ResponsesToOpenAIChat(rc.Std, convert.Options{UpstreamModel: fixture.Model})
			if err != nil {
				t.Fatalf("ResponsesToOpenAIChat: %v", err)
			}
			tt.assert(t, upstreamBody)
		})
	}
}

func assertResponsesToChatToolLoopBody(t *testing.T, body []byte) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal upstream body: %v body=%s", err, body)
	}
	msgs := fixtureSlice(t, got["messages"], "messages")
	if _, ok := got["store"]; ok {
		t.Fatalf("store must remain gateway-only for responses_to_chat: %s", body)
	}
	if _, ok := got["input"]; ok {
		t.Fatalf("responses_to_chat upstream body must be chat-shaped: %s", body)
	}
	if got["max_tokens"] != float64(256) {
		t.Fatalf("max_output_tokens must become chat max_tokens=256, got %+v body=%s", got["max_tokens"], body)
	}
	if _, ok := got["max_completion_tokens"]; ok {
		t.Fatalf("responses_to_chat must not emit max_completion_tokens: %s", body)
	}
	streamOptions := fixtureMap(t, got["stream_options"], "stream_options")
	if includeUsage, ok := streamOptions["include_usage"].(bool); !ok || !includeUsage {
		t.Fatalf("stream_options.include_usage=true required for responses_to_chat streaming, got %+v", streamOptions)
	}
	if len(msgs) != 4 {
		t.Fatalf("messages len=%d, want 4: %+v", len(msgs), msgs)
	}
	assistant := fixtureMap(t, msgs[1], "messages[1]")
	toolCalls := fixtureSlice(t, assistant["tool_calls"], "messages[1].tool_calls")
	toolCall := fixtureMap(t, toolCalls[0], "messages[1].tool_calls[0]")
	if assistant["role"] != "assistant" || toolCall["id"] != "call_1" {
		t.Fatalf("assistant tool call message malformed: %+v", assistant)
	}
	tool := fixtureMap(t, msgs[2], "messages[2]")
	if tool["role"] != "tool" || tool["tool_call_id"] != "call_1" || tool["content"] != "sunny" {
		t.Fatalf("tool result message malformed: %+v", tool)
	}
	user := fixtureMap(t, msgs[3], "messages[3]")
	if user["role"] != "user" || user["content"] != "now NYC" {
		t.Fatalf("tail user message malformed: %+v", user)
	}
}

func assertResponsesToChatParallelToolLoopBody(t *testing.T, body []byte) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal upstream body: %v body=%s", err, body)
	}
	msgs := fixtureSlice(t, got["messages"], "messages")
	if len(msgs) != 4 {
		t.Fatalf("messages len=%d, want 4: %+v", len(msgs), msgs)
	}
	assistant := fixtureMap(t, msgs[1], "messages[1]")
	toolCalls := fixtureSlice(t, assistant["tool_calls"], "messages[1].tool_calls")
	if assistant["role"] != "assistant" || len(toolCalls) != 2 {
		t.Fatalf("assistant tool call message malformed: %+v", assistant)
	}
	for i, wantID := range []string{"call_1", "call_2"} {
		toolCall := fixtureMap(t, toolCalls[i], "messages[1].tool_calls")
		if toolCall["id"] != wantID {
			t.Fatalf("tool_call[%d]=%+v, want id=%s", i, toolCall, wantID)
		}
	}
	for i, wantID := range []string{"call_1", "call_2"} {
		tool := fixtureMap(t, msgs[i+2], "messages")
		if tool["role"] != "tool" || tool["tool_call_id"] != wantID {
			t.Fatalf("messages[%d]=%+v, want tool result for %s", i+2, tool, wantID)
		}
	}
}
