package conformance

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/convert/bridges"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/streamsession"
)

func TestAnthropicToOpenAIChatBridgeRequestFixtures(t *testing.T) {
	paths := []string{
		"testdata/anthropic_to_openai_chat_text_allowed.json",
		"testdata/anthropic_to_openai_chat_tool_loop_allowed.json",
		"testdata/anthropic_to_openai_chat_tool_result_then_text_allowed.json",
		"testdata/anthropic_to_openai_chat_orphan_tool_result_rejected.json",
		"testdata/anthropic_to_openai_chat_interrupted_tool_loop_rejected.json",
		"testdata/anthropic_to_openai_chat_real_claude_code_shape_allowed.json",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			fixture := loadFixtureForTest(t, path)
			rc := decodeAnthropicFixtureRequest(t, fixture)
			body, err := bridges.AnthropicToOpenAIChat(rc.Std, bridges.AnthropicToOpenAIChatOptions{UpstreamModel: fixture.Model})
			switch fixture.Scenario {
			case "anthropic_to_openai_chat_orphan_tool_result_rejected":
				assertFixtureBridgeAPIError(t, err, "anthropic_bridge_tool_result_orphan")
				return
			case "anthropic_to_openai_chat_interrupted_tool_loop_rejected":
				assertFixtureBridgeAPIError(t, err, "anthropic_bridge_tool_loop_interrupted")
				return
			case "anthropic_to_openai_chat_text_allowed", "anthropic_to_openai_chat_tool_loop_allowed", "anthropic_to_openai_chat_tool_result_then_text_allowed", "anthropic_to_openai_chat_real_claude_code_shape_allowed":
				if err != nil {
					t.Fatalf("AnthropicToOpenAIChat: %v", err)
				}
			default:
				t.Fatalf("unexpected scenario %q", fixture.Scenario)
			}
			assertAnthropicBridgeFixtureBody(t, fixture.Scenario, body)
		})
	}
}

func TestAnthropicToOpenAIChatBridgeStreamFixtures(t *testing.T) {
	paths := []string{
		"testdata/anthropic_to_openai_chat_streaming_text_allowed.json",
		"testdata/anthropic_to_openai_chat_streaming_tool_use_allowed.json",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			fixture := loadFixtureForTest(t, path)
			body := renderAnthropicBridgeStreamFixture(t, fixture)
			if strings.Contains(body, `"choices"`) || strings.Contains(body, "chat.completion.chunk") {
				t.Fatalf("Anthropic bridge stream leaked OpenAI markers: %s", body)
			}
			switch fixture.Scenario {
			case "anthropic_to_openai_chat_streaming_text_allowed":
				for _, want := range []string{"event: message_start", "event: content_block_start", `"type":"text_delta"`, "event: message_stop"} {
					if !strings.Contains(body, want) {
						t.Fatalf("stream missing %q: %s", want, body)
					}
				}
			case "anthropic_to_openai_chat_streaming_tool_use_allowed":
				for _, want := range []string{"event: content_block_start", `"type":"tool_use"`, `"name":"lookup"`, `"partial_json":"{\"q\":\"weather\"}"`, "event: message_stop"} {
					if !strings.Contains(body, want) {
						t.Fatalf("tool stream missing %q: %s", want, body)
					}
				}
			default:
				t.Fatalf("unexpected scenario %q", fixture.Scenario)
			}
		})
	}
}

func decodeAnthropicFixtureRequest(t *testing.T, fixture Fixture) *model.RequestContext {
	t.Helper()
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(string(fixture.Request.ClientBody)))
	req.Header.Set("Content-Type", "application/json")
	rc, err := ingress.DecodeAnthropicRequest(req)
	if err != nil {
		t.Fatalf("DecodeAnthropicRequest: %v", err)
	}
	return rc
}

func assertAnthropicBridgeFixtureBody(t *testing.T, scenario string, body []byte) {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal bridge body: %v body=%s", err, body)
	}
	msgs := fixtureSlice(t, got["messages"], "messages")
	switch scenario {
	case "anthropic_to_openai_chat_text_allowed":
		msg := fixtureMap(t, msgs[0], "messages[0]")
		if msg["role"] != "user" || msg["content"] != "hi" {
			t.Fatalf("text fixture message=%+v", msg)
		}
	case "anthropic_to_openai_chat_tool_loop_allowed":
		if len(msgs) != 2 {
			t.Fatalf("tool loop messages=%+v", msgs)
		}
		assistant := fixtureMap(t, msgs[0], "messages[0]")
		if _, ok := assistant["tool_calls"].([]any); !ok {
			t.Fatalf("assistant.tool_calls missing: %+v", assistant)
		}
		tool := fixtureMap(t, msgs[1], "messages[1]")
		if tool["role"] != "tool" || tool["tool_call_id"] != "toolu_1" {
			t.Fatalf("tool message=%+v", tool)
		}
	case "anthropic_to_openai_chat_tool_result_then_text_allowed":
		if len(msgs) != 3 {
			t.Fatalf("tool result then text messages=%+v", msgs)
		}
		tool := fixtureMap(t, msgs[1], "messages[1]")
		if tool["role"] != "tool" || tool["tool_call_id"] != "toolu_1" {
			t.Fatalf("tool message=%+v", tool)
		}
		user := fixtureMap(t, msgs[2], "messages[2]")
		if user["role"] != "user" || user["content"] != "换个城市查" {
			t.Fatalf("tail user message=%+v", user)
		}
	case "anthropic_to_openai_chat_real_claude_code_shape_allowed":
		bodyText := string(body)
		if strings.Contains(bodyText, "cache_control") {
			t.Fatalf("cache_control leaked to bridge upstream body: %s", bodyText)
		}
		if got["user"] != "claude-code-user" {
			t.Fatalf("metadata.user_id did not map to OpenAI user: %+v", got)
		}
	}
}

func fixtureSlice(t *testing.T, value any, label string) []any {
	t.Helper()
	out, ok := value.([]any)
	if !ok {
		t.Fatalf("%s has type %T: %+v", label, value, value)
	}
	return out
}

func fixtureMap(t *testing.T, value any, label string) map[string]any {
	t.Helper()
	out, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s has type %T: %+v", label, value, value)
	}
	return out
}

func renderAnthropicBridgeStreamFixture(t *testing.T, fixture Fixture) string {
	t.Helper()
	converter := response.NewSSEConverterFromSession(
		streamsession.NewOpenAIChatSSESession(),
		response.NewAnthropicFormatter(),
		response.SSEUsageBaseline{},
	)
	state := converter.InitState()
	var out strings.Builder
	for _, raw := range fixture.Stream.RawEvents {
		events, err := converter.Convert([]byte(raw), &state)
		if err != nil {
			t.Fatalf("Convert(%q): %v", raw, err)
		}
		for _, event := range events {
			formatted, err := converter.Formatter().FormatEvent(event)
			if err != nil {
				t.Fatalf("FormatEvent: %v", err)
			}
			out.Write(formatted)
		}
	}
	return out.String()
}

func assertFixtureBridgeAPIError(t *testing.T, err error, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected bridge API error")
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *model.APIError, got %T: %v", err, err)
	}
	if apiErr.Code != wantCode {
		t.Fatalf("error code=%q, want %q: %+v", apiErr.Code, wantCode, apiErr)
	}
}
