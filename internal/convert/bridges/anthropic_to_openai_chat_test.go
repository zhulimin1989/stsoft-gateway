package bridges

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestAnthropicToOpenAIChatBridge_TextOnly(t *testing.T) {
	body := bridgeOK(t, &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"text","text":"hi"}]`),
		}},
	}, AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})

	msg := bodyMessages(t, body)[0]
	if msg["role"] != "user" || msg["content"] != "hi" {
		t.Fatalf("message=%+v, want user text content", msg)
	}
}

func TestAnthropicToOpenAIChatBridge_HighRiskRawTopLevelFieldsRejected(t *testing.T) {
	cases := map[string]json.RawMessage{
		"mcp_servers":        json.RawMessage(`[{"type":"url","url":"https://mcp.example.test"}]`),
		"service_tier":       json.RawMessage(`"auto"`),
		"container":          json.RawMessage(`{"id":"container_123"}`),
		"context_management": json.RawMessage(`{"edits":[{"type":"clear_tool_uses_20250919"}]}`),
	}
	for field, raw := range cases {
		t.Run(field, func(t *testing.T) {
			err := bridgeErr(&model.StandardRequest{
				Model: "claude-3-5-sonnet",
				Messages: []model.StandardMessage{{
					Role:    "user",
					Content: json.RawMessage(`"hi"`),
				}},
				AnthropicRawTopLevelFields: map[string]json.RawMessage{field: raw},
			})
			assertBridgeAPIErrorWithParam(t, err, model.CodeCrossProtocolContentNotAllowed, field)
		})
	}
}

func TestAnthropicToOpenAIChatBridge_SystemPreserved(t *testing.T) {
	body := bridgeOK(t, &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{
			{Role: "system", Content: json.RawMessage(`"You are helpful"`)},
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}, AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})

	msgs := bodyMessages(t, body)
	if msgs[0]["role"] != "system" || msgs[0]["content"] != "You are helpful" {
		t.Fatalf("system message=%+v", msgs[0])
	}
	if msgs[1]["role"] != "user" || msgs[1]["content"] != "hi" {
		t.Fatalf("user message=%+v", msgs[1])
	}
}

func TestAnthropicToOpenAIChatBridge_AssistantTextPreserved(t *testing.T) {
	body := bridgeOK(t, &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "assistant",
			Content: json.RawMessage(`[{"type":"text","text":"hello"}]`),
		}},
	}, AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})

	msg := bodyMessages(t, body)[0]
	if msg["role"] != "assistant" || msg["content"] != "hello" {
		t.Fatalf("assistant message=%+v", msg)
	}
}

func TestAnthropicToOpenAIChatBridge_ToolUseAndToolResultLoop(t *testing.T) {
	body := bridgeOK(t, &model.StandardRequest{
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
	}, AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})

	msgs := bodyMessages(t, body)
	if len(msgs) != 2 {
		t.Fatalf("messages len=%d, want 2: %+v", len(msgs), msgs)
	}
	assistant := msgs[0]
	if assistant["role"] != "assistant" || assistant["content"] != nil {
		t.Fatalf("assistant message=%+v", assistant)
	}
	toolCalls := asSlice(t, assistant["tool_calls"], "assistant.tool_calls")
	call := asMap(t, toolCalls[0], "assistant.tool_calls[0]")
	fn := asMap(t, call["function"], "assistant.tool_calls[0].function")
	if call["id"] != "toolu_1" || call["type"] != "function" || fn["name"] != "get_weather" || fn["arguments"] != `{"city":"SF"}` {
		t.Fatalf("tool_call=%+v", call)
	}
	tool := msgs[1]
	if tool["role"] != "tool" || tool["tool_call_id"] != "toolu_1" || tool["content"] != "sunny" {
		t.Fatalf("tool result message=%+v", tool)
	}
}

func TestAnthropicToOpenAIChatBridge_PendingToolUseBeforeUserTextRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{
			{
				Role:    "assistant",
				Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}]`),
			},
			{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"text","text":"hi"}]`),
			},
			{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]`),
			},
		},
	})
	assertBridgeAPIError(t, err, codeAnthropicBridgeToolLoopInterrupted)
}

func TestAnthropicToOpenAIChatBridge_PendingToolUseBeforeAssistantRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{
			{
				Role:    "assistant",
				Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}]`),
			},
			{
				Role:    "assistant",
				Content: json.RawMessage(`[{"type":"text","text":"another assistant msg"}]`),
			},
			{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]`),
			},
		},
	})
	assertBridgeAPIError(t, err, codeAnthropicBridgeToolLoopInterrupted)
}

func TestAnthropicToOpenAIChatBridge_PendingToolUseBeforeSystemRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{
			{
				Role:    "assistant",
				Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}]`),
			},
			{
				Role:    "system",
				Content: json.RawMessage(`"system text"`),
			},
			{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]`),
			},
		},
	})
	assertBridgeAPIError(t, err, codeAnthropicBridgeToolLoopInterrupted)
}

func TestAnthropicToOpenAIChatBridge_ToolResultThenTextAllowed(t *testing.T) {
	body := bridgeOK(t, &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{
			{
				Role:    "assistant",
				Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}]`),
			},
			{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"},{"type":"text","text":"换个城市查"}]`),
			},
		},
	}, AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})

	msgs := bodyMessages(t, body)
	if len(msgs) != 3 {
		t.Fatalf("messages len=%d, want assistant + tool + user: %+v", len(msgs), msgs)
	}
	if msgs[0]["role"] != "assistant" {
		t.Fatalf("assistant message=%+v", msgs[0])
	}
	if msgs[1]["role"] != "tool" || msgs[1]["tool_call_id"] != "toolu_1" || msgs[1]["content"] != "sunny" {
		t.Fatalf("tool result message=%+v", msgs[1])
	}
	if msgs[2]["role"] != "user" || msgs[2]["content"] != "换个城市查" {
		t.Fatalf("tail user message=%+v", msgs[2])
	}
}

func TestAnthropicToOpenAIChatBridge_ToolResultThenImageInterjectionAllowed(t *testing.T) {
	body := bridgeOK(t, &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{
			{
				Role:    "assistant",
				Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}]`),
			},
			{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"},{"type":"image","source":{"type":"url","url":"https://example.com/next-city.png"}}]`),
			},
		},
	}, AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})

	msgs := bodyMessages(t, body)
	if len(msgs) != 3 {
		t.Fatalf("messages len=%d, want assistant + tool + user: %+v", len(msgs), msgs)
	}
	if msgs[1]["role"] != "tool" || msgs[1]["tool_call_id"] != "toolu_1" {
		t.Fatalf("tool result message=%+v", msgs[1])
	}
	if msgs[2]["role"] != "user" {
		t.Fatalf("tail user message=%+v", msgs[2])
	}
	parts := asSlice(t, msgs[2]["content"], "messages[2].content")
	image := asMap(t, asMap(t, parts[0], "messages[2].content[0]")["image_url"], "messages[2].content[0].image_url")
	if image["url"] != "https://example.com/next-city.png" {
		t.Fatalf("image_url=%+v", image)
	}
}

func TestAnthropicToOpenAIChatBridge_ToolResultAfterTextStillRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{
			{
				Role:    "assistant",
				Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}]`),
			},
			{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"text","text":"hi"},{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]`),
			},
		},
	})
	assertBridgeAPIError(t, err, codeAnthropicBridgeToolLoopInterrupted)
}

func TestAnthropicToOpenAIChatBridge_PartialToolResultWithTextStillRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{
			{
				Role:    "assistant",
				Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}},{"type":"tool_use","id":"toolu_2","name":"get_time","input":{"tz":"UTC"}}]`),
			},
			{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"},{"type":"text","text":"extra"}]`),
			},
		},
	})
	assertBridgeAPIError(t, err, codeAnthropicBridgeToolLoopInterrupted)
}

func TestAnthropicToOpenAIChatBridge_DuplicateToolUseIDAcrossConversationRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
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
			{
				Role:    "assistant",
				Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"NYC"}}]`),
			},
			{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"rain"}]`),
			},
		},
	})
	assertBridgeAPIError(t, err, codeUnsupportedAnthropicBridgeField)
}

func TestAnthropicToOpenAIChatBridge_MultipleToolUsesAllResultsImmediatelyAllowed(t *testing.T) {
	body := bridgeOK(t, &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{
			{
				Role:    "assistant",
				Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}},{"type":"tool_use","id":"toolu_2","name":"get_time","input":{"tz":"UTC"}}]`),
			},
			{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"},{"type":"tool_result","tool_use_id":"toolu_2","content":"12:00"}]`),
			},
		},
	}, AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})

	msgs := bodyMessages(t, body)
	if len(msgs) != 3 {
		t.Fatalf("messages len=%d, want assistant + two tool messages: %+v", len(msgs), msgs)
	}
	toolCalls := asSlice(t, msgs[0]["tool_calls"], "messages[0].tool_calls")
	if len(toolCalls) != 2 {
		t.Fatalf("tool_calls len=%d, want 2: %+v", len(toolCalls), toolCalls)
	}
	if msgs[1]["role"] != "tool" || msgs[1]["tool_call_id"] != "toolu_1" {
		t.Fatalf("first tool result message=%+v", msgs[1])
	}
	if msgs[2]["role"] != "tool" || msgs[2]["tool_call_id"] != "toolu_2" {
		t.Fatalf("second tool result message=%+v", msgs[2])
	}
}

func TestAnthropicToOpenAIChatBridge_OrphanToolResultRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]`),
		}},
	})
	assertBridgeAPIError(t, err, "anthropic_bridge_tool_result_orphan")
}

func TestAnthropicToOpenAIChatBridge_DuplicateToolResultRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{
			{
				Role:    "assistant",
				Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}]`),
			},
			{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"},{"type":"tool_result","tool_use_id":"toolu_1","content":"again"}]`),
			},
		},
	})
	assertBridgeAPIError(t, err, "anthropic_bridge_tool_result_orphan")
}

func TestAnthropicToOpenAIChatBridge_MissingToolUseIDRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "assistant",
			Content: json.RawMessage(`[{"type":"tool_use","name":"get_weather","input":{"city":"SF"}}]`),
		}},
	})
	assertBridgeAPIError(t, err, "unsupported_anthropic_bridge_field")
}

func TestAnthropicToOpenAIChatBridge_MissingToolUseNameRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "assistant",
			Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","input":{"city":"SF"}}]`),
		}},
	})
	assertBridgeAPIError(t, err, "unsupported_anthropic_bridge_field")
}

func TestAnthropicToOpenAIChatBridge_ToolUseInputStringRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "assistant",
			Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":"raw string"}]`),
		}},
	})
	assertBridgeAPIError(t, err, codeUnsupportedAnthropicBridgeField)
}

func TestAnthropicToOpenAIChatBridge_ObjectContentRejected(t *testing.T) {
	cases := []struct {
		name      string
		messages  []model.StandardMessage
		wantParam string
	}{
		{
			name: "system object content",
			messages: []model.StandardMessage{{
				Role:    "system",
				Content: json.RawMessage(`{"type":"text","text":"system"}`),
			}},
			wantParam: "messages[0].content",
		},
		{
			name: "user object content",
			messages: []model.StandardMessage{{
				Role:    "user",
				Content: json.RawMessage(`{"type":"text","text":"hello"}`),
			}},
			wantParam: "messages[0].content",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := bridgeErr(&model.StandardRequest{
				Model:    "claude-3-5-sonnet",
				Messages: tc.messages,
			})
			assertBridgeAPIErrorWithParam(t, err, codeUnsupportedAnthropicBridgeField, tc.wantParam)
		})
	}
}

func TestAnthropicToOpenAIChatBridge_ImageSourceURL(t *testing.T) {
	body := bridgeOK(t, &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"image","source":{"type":"url","url":"https://example.com/cat.png"}},{"type":"text","text":"describe"}]`),
		}},
	}, AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})

	parts := asSlice(t, bodyMessages(t, body)[0]["content"], "messages[0].content")
	image := asMap(t, asMap(t, parts[0], "messages[0].content[0]")["image_url"], "messages[0].content[0].image_url")
	if image["url"] != "https://example.com/cat.png" {
		t.Fatalf("image_url=%+v", image)
	}
}

func TestAnthropicToOpenAIChatBridge_ImageSourceBase64(t *testing.T) {
	body := bridgeOK(t, &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]`),
		}},
	}, AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})

	parts := asSlice(t, bodyMessages(t, body)[0]["content"], "messages[0].content")
	image := asMap(t, asMap(t, parts[0], "messages[0].content[0]")["image_url"], "messages[0].content[0].image_url")
	if image["url"] != "data:image/png;base64,iVBORw0KGgo=" {
		t.Fatalf("image_url=%+v", image)
	}
}

func TestAnthropicToOpenAIChatBridge_UnsupportedImageSourceRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"image","source":{"type":"file","file_id":"file_1"}}]`),
		}},
	})
	assertBridgeAPIError(t, err, "unsupported_anthropic_bridge_field")
}

func TestAnthropicToOpenAIChatBridge_FunctionToolsMapped(t *testing.T) {
	body := bridgeOK(t, &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`"weather?"`),
		}},
		Tools: []model.StandardTool{{
			Type: "function",
			Function: model.ToolFunction{
				Name:        "get_weather",
				Description: "Get weather",
				Parameters:  json.RawMessage(`{"type":"object"}`),
			},
		}},
	}, AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})

	tools := asSlice(t, body["tools"], "tools")
	tool := asMap(t, tools[0], "tools[0]")
	fn := asMap(t, tool["function"], "tools[0].function")
	if tool["type"] != "function" || fn["name"] != "get_weather" {
		t.Fatalf("tool=%+v", tool)
	}
	if _, ok := fn["parameters"].(map[string]any); !ok {
		t.Fatalf("function parameters missing: %+v", fn)
	}
}

func TestAnthropicToOpenAIChatBridge_NonFunctionToolsRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`"hi"`),
		}},
		Tools: []model.StandardTool{{
			Type: "web_search",
			Raw:  json.RawMessage(`{"type":"web_search","name":"search"}`),
		}},
	})
	assertBridgeAPIError(t, err, "unsupported_anthropic_bridge_field")
}

func TestAnthropicToOpenAIChatBridge_ToolChoiceAutoMapped(t *testing.T) {
	body := bridgeOK(t, bridgeToolChoiceRequest(json.RawMessage(`{"type":"auto"}`)), AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})
	if body["tool_choice"] != "auto" {
		t.Fatalf("tool_choice=%+v", body["tool_choice"])
	}
}

func TestAnthropicToOpenAIChatBridge_ToolChoiceAnyMapped(t *testing.T) {
	body := bridgeOK(t, bridgeToolChoiceRequest(json.RawMessage(`{"type":"any"}`)), AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})
	if body["tool_choice"] != "required" {
		t.Fatalf("tool_choice=%+v", body["tool_choice"])
	}
}

func TestAnthropicToOpenAIChatBridge_ToolChoiceNoneMapped(t *testing.T) {
	body := bridgeOK(t, bridgeToolChoiceRequest(json.RawMessage(`{"type":"none"}`)), AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})
	if body["tool_choice"] != "none" {
		t.Fatalf("tool_choice=%+v", body["tool_choice"])
	}
}

func TestAnthropicToOpenAIChatBridge_ToolChoiceNamedMapped(t *testing.T) {
	body := bridgeOK(t, bridgeToolChoiceRequest(json.RawMessage(`{"type":"tool","name":"get_weather"}`)), AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})
	choice := asMap(t, body["tool_choice"], "tool_choice")
	fn := asMap(t, choice["function"], "tool_choice.function")
	if choice["type"] != "function" || fn["name"] != "get_weather" {
		t.Fatalf("tool_choice=%+v", choice)
	}
}

func TestAnthropicToOpenAIChatBridge_UnsupportedThinkingRejectedIfNotModeled(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`"hi"`),
		}},
		Thinking: json.RawMessage(`{"type":"enabled","budget_tokens":1024}`),
	})
	assertBridgeAPIError(t, err, "unsupported_anthropic_bridge_field")
}

func TestAnthropicToOpenAIChatBridge_StreamOptionsRejected(t *testing.T) {
	err := bridgeErr(&model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`"hi"`),
		}},
		Stream:        true,
		StreamOptions: json.RawMessage(`{"include_usage":true}`),
	})
	assertBridgeAPIError(t, err, codeUnsupportedAnthropicBridgeField)
}

func TestAnthropicToOpenAIChatBridge_CacheControlStrippedWithDisposition(t *testing.T) {
	std := &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{
			{
				Role:    "system",
				Content: json.RawMessage(`[{"type":"text","text":"system","cache_control":{"type":"ephemeral"}}]`),
			},
			{
				Role:    "user",
				Content: json.RawMessage(`[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]`),
			},
		},
		Tools: []model.StandardTool{{
			Type:                  "function",
			Function:              model.ToolFunction{Name: "lookup", Parameters: json.RawMessage(`{"type":"object"}`)},
			AnthropicCacheControl: json.RawMessage(`{"type":"ephemeral"}`),
		}},
	}

	bodyBytes := bridgeRawOK(t, std, AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})
	if strings.Contains(string(bodyBytes), "cache_control") {
		t.Fatalf("cache_control leaked to OpenAI Chat body: %s", bodyBytes)
	}
	paths := AnthropicToOpenAIChatCacheControlFieldPaths(nil, std)
	assertStringSetContains(t, paths,
		"$.messages[0].content[0].cache_control",
		"$.messages[1].content[0].cache_control",
		"$.tools[0].cache_control",
	)
}

func TestAnthropicToOpenAIChatBridge_RealClaudeCodeShapeFixture(t *testing.T) {
	raw := `{
		"model":"claude-3-5-sonnet",
		"max_tokens":128,
		"metadata":{"user_id":"claude-code-user"},
		"system":[
			{"type":"text","text":"You are Claude Code.","cache_control":{"type":"ephemeral"}}
		],
		"tools":[
			{"name":"get_weather","description":"Get weather","input_schema":{"type":"object","properties":{"city":{"type":"string"}}},"cache_control":{"type":"ephemeral"}}
		],
		"messages":[
			{"role":"user","content":[{"type":"text","text":"weather in SF?"}]},
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_weather","name":"get_weather","input":{"city":"SF"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_weather","content":"sunny"}]},
			{"role":"user","content":[{"type":"text","text":"thanks","cache_control":{"type":"ephemeral"}}]}
		]
	}`
	std := &model.StandardRequest{
		Model:     "claude-3-5-sonnet",
		MaxTokens: 128,
		Metadata:  map[string]string{"user_id": "claude-code-user"},
		Messages: []model.StandardMessage{
			{Role: "system", Content: json.RawMessage(`[{"type":"text","text":"You are Claude Code.","cache_control":{"type":"ephemeral"}}]`)},
			{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"weather in SF?"}]`)},
			{Role: "assistant", Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_weather","name":"get_weather","input":{"city":"SF"}}]`)},
			{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_weather","content":"sunny"}]`)},
			{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"thanks","cache_control":{"type":"ephemeral"}}]`)},
		},
		Tools: []model.StandardTool{{
			Type:                  "function",
			Function:              model.ToolFunction{Name: "get_weather", Description: "Get weather", Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`)},
			AnthropicCacheControl: json.RawMessage(`{"type":"ephemeral"}`),
		}},
	}

	bodyBytes := bridgeRawOK(t, std, AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})
	if strings.Contains(string(bodyBytes), "cache_control") {
		t.Fatalf("cache_control leaked to OpenAI Chat body: %s", bodyBytes)
	}
	var body map[string]any
	if err := json.Unmarshal(bodyBytes, &body); err != nil {
		t.Fatalf("unmarshal body: %v body=%s", err, bodyBytes)
	}
	if body["user"] != "claude-code-user" {
		t.Fatalf("metadata.user_id was not preserved as OpenAI user: %+v", body)
	}
	msgs := bodyMessages(t, body)
	if len(msgs) != 5 {
		t.Fatalf("messages len=%d, want system + user + assistant + tool + tail user: %+v", len(msgs), msgs)
	}
	if msgs[3]["role"] != "tool" || msgs[3]["tool_call_id"] != "toolu_weather" {
		t.Fatalf("tool_result did not become adjacent OpenAI tool message: %+v", msgs)
	}
	paths := AnthropicToOpenAIChatCacheControlFieldPaths([]byte(raw), std)
	assertStringSetContains(t, paths,
		"$.system[0].cache_control",
		"$.messages[3].content[0].cache_control",
		"$.tools[0].cache_control",
	)
}

func bridgeToolChoiceRequest(raw json.RawMessage) *model.StandardRequest {
	return &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`"weather?"`),
		}},
		Tools: []model.StandardTool{{
			Type:     "function",
			Function: model.ToolFunction{Name: "get_weather", Parameters: json.RawMessage(`{"type":"object"}`)},
		}},
		ToolChoice: raw,
	}
}

func bridgeOK(t *testing.T, std *model.StandardRequest, opts AnthropicToOpenAIChatOptions) map[string]any {
	t.Helper()
	body := bridgeRawOK(t, std, opts)
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("unmarshal body: %v body=%s", err, body)
	}
	return out
}

func bridgeRawOK(t *testing.T, std *model.StandardRequest, opts AnthropicToOpenAIChatOptions) []byte {
	t.Helper()
	body, err := AnthropicToOpenAIChat(std, opts)
	if err != nil {
		t.Fatalf("AnthropicToOpenAIChat: %v", err)
	}
	return body
}

func bridgeErr(std *model.StandardRequest) error {
	_, err := AnthropicToOpenAIChat(std, AnthropicToOpenAIChatOptions{UpstreamModel: "gpt-4o"})
	return err
}

func bodyMessages(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	raw := asSlice(t, body["messages"], "messages")
	if len(raw) == 0 {
		t.Fatalf("messages missing in body %+v", body)
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		out = append(out, asMap(t, item, "message item"))
	}
	return out
}

func asSlice(t *testing.T, value any, label string) []any {
	t.Helper()
	out, ok := value.([]any)
	if !ok {
		t.Fatalf("%s has type %T: %+v", label, value, value)
	}
	return out
}

func asMap(t *testing.T, value any, label string) map[string]any {
	t.Helper()
	out, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("%s has type %T: %+v", label, value, value)
	}
	return out
}

func assertStringSetContains(t *testing.T, got []string, want ...string) {
	t.Helper()
	seen := map[string]struct{}{}
	for _, value := range got {
		seen[value] = struct{}{}
	}
	for _, value := range want {
		if _, ok := seen[value]; !ok {
			t.Fatalf("missing %q in %+v", value, got)
		}
	}
}

func assertBridgeAPIError(t *testing.T, err error, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected bridge API error")
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *model.APIError, got %T: %v", err, err)
	}
	if apiErr.HTTPStatus != 400 || apiErr.Type != "invalid_request_error" || apiErr.Code != wantCode {
		t.Fatalf("API error status/type/code=(%d,%q,%q), want (400, invalid_request_error, %q): %+v", apiErr.HTTPStatus, apiErr.Type, apiErr.Code, wantCode, apiErr)
	}
}

func assertBridgeAPIErrorWithParam(t *testing.T, err error, wantCode, wantParam string) {
	t.Helper()
	assertBridgeAPIError(t, err, wantCode)
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *model.APIError, got %T: %v", err, err)
	}
	if apiErr.Param != wantParam {
		t.Fatalf("API error param=%q, want %q: %+v", apiErr.Param, wantParam, apiErr)
	}
}
