package convert

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestStandardToOpenAI_CrossProtocolRejectIsAPIError400(t *testing.T) {
	cases := []struct {
		name    string
		role    string
		content json.RawMessage
	}{
		{
			name:    "anthropic tool_use",
			role:    "assistant",
			content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}]`),
		},
		{
			name:    "anthropic tool_result",
			role:    "user",
			content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]`),
		},
		{
			name:    "anthropic image source",
			role:    "user",
			content: json.RawMessage(`[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]`),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			std := &model.StandardRequest{
				Model: "gpt-4o",
				Messages: []model.StandardMessage{{
					Role:    tc.role,
					Content: tc.content,
				}},
			}

			_, err := StandardToOpenAI(std, Options{UpstreamModel: "gpt-4o"})
			assertCrossProtocolAPIError(t, err, 400, "invalid_request_error", "cross_protocol_content_not_allowed")
		})
	}
}

func TestStandardToOpenAI_AnthropicToolUseRejectedByDefault(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{{
			Role:    "assistant",
			Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"SF"}}]`),
		}},
	}

	body, err := StandardToOpenAI(std, Options{UpstreamModel: "gpt-4o"})
	if err == nil {
		t.Fatalf("expected cross-protocol content error, got body=%s", body)
	}
	if !strings.Contains(err.Error(), "cross_protocol_content_not_allowed") {
		t.Fatalf("expected cross_protocol_content_not_allowed, got %v", err)
	}
	if strings.Contains(string(body), "tool_calls") {
		t.Fatalf("must not convert Anthropic tool_use into assistant.tool_calls, body=%s", body)
	}
}

func TestStandardToOpenAI_AnthropicToolResultRejectedByDefault(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_1","content":"sunny"}]`),
		}},
	}

	body, err := StandardToOpenAI(std, Options{UpstreamModel: "gpt-4o"})
	if err == nil {
		t.Fatalf("expected cross-protocol content error, got body=%s", body)
	}
	if !strings.Contains(err.Error(), "cross_protocol_content_not_allowed") {
		t.Fatalf("expected cross_protocol_content_not_allowed, got %v", err)
	}
	if strings.Contains(string(body), `"role":"tool"`) {
		t.Fatalf("must not convert Anthropic tool_result into OpenAI role=tool, body=%s", body)
	}
}

func TestStandardToOpenAI_AnthropicImageSourceRejectedByDefault(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}]`),
		}},
	}

	body, err := StandardToOpenAI(std, Options{UpstreamModel: "gpt-4o"})
	if err == nil {
		t.Fatalf("expected cross-protocol content error, got body=%s", body)
	}
	if !strings.Contains(err.Error(), "cross_protocol_content_not_allowed") {
		t.Fatalf("expected cross_protocol_content_not_allowed, got %v", err)
	}
	if strings.Contains(string(body), "image_url") {
		t.Fatalf("must not convert Anthropic image source into OpenAI image_url, body=%s", body)
	}
}

func TestStandardToOpenAI_OpenAIContentPartsStillPass(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]`),
		}},
	}

	body, err := StandardToOpenAI(std, Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("StandardToOpenAI: %v", err)
	}
	if !strings.Contains(string(body), `"type":"image_url"`) {
		t.Fatalf("expected OpenAI image_url part preserved, body=%s", body)
	}
	if !strings.Contains(string(body), `"https://example.com/a.png"`) {
		t.Fatalf("expected OpenAI image URL preserved, body=%s", body)
	}
}

func TestStandardToOpenAI_PlainTextArrayNotRejected(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{{
			Role:    "user",
			Content: json.RawMessage(`[{"type":"text","text":"hello"}]`),
		}},
	}

	body, err := StandardToOpenAI(std, Options{UpstreamModel: "gpt-4o"})
	if err != nil {
		t.Fatalf("StandardToOpenAI: %v", err)
	}
	if !strings.Contains(string(body), `"text":"hello"`) {
		t.Fatalf("expected text part preserved, body=%s", body)
	}
}

func assertCrossProtocolAPIError(t *testing.T, err error, wantStatus int, wantType, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected cross-protocol API error")
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *model.APIError, got %T: %v", err, err)
	}
	if apiErr.HTTPStatus != wantStatus {
		t.Fatalf("HTTPStatus = %d, want %d", apiErr.HTTPStatus, wantStatus)
	}
	if apiErr.Type != wantType {
		t.Fatalf("Type = %q, want %q", apiErr.Type, wantType)
	}
	if apiErr.Code != wantCode {
		t.Fatalf("Code = %q, want %q", apiErr.Code, wantCode)
	}
	if !strings.Contains(apiErr.Message, wantCode) {
		t.Fatalf("Message = %q, want substring %q", apiErr.Message, wantCode)
	}
}
