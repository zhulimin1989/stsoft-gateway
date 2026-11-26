package ingress

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestDecodeAnthropicRequest_Valid(t *testing.T) {
	body := `{
		"model": "claude-3-5-sonnet-20241022",
		"max_tokens": 1024,
		"messages": [{"role": "user", "content": "hello"}]
	}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeAnthropicRequest(r)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if rc.Model != "claude-3-5-sonnet-20241022" {
		t.Errorf("expected model=claude-3-5-sonnet-20241022, got %s", rc.Model)
	}
	if rc.InboundProtocol != "anthropic" {
		t.Errorf("expected InboundProtocol=anthropic, got %s", rc.InboundProtocol)
	}
	if rc.MaxTokens != 1024 {
		t.Errorf("expected MaxTokens=1024, got %d", rc.MaxTokens)
	}
}

func TestDecodeAnthropicRequest_WithSystem(t *testing.T) {
	body := `{
		"model": "claude-3-5-sonnet-20241022",
		"max_tokens": 100,
		"system": "You are a helpful assistant.",
		"messages": [{"role": "user", "content": "hello"}]
	}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeAnthropicRequest(r)
	if err != nil {
		t.Fatal(err)
	}

	// System should be first message
	if len(rc.Std.Messages) != 2 {
		t.Fatalf("expected 2 messages (system + user), got %d", len(rc.Std.Messages))
	}
	if rc.Std.Messages[0].Role != "system" {
		t.Errorf("expected first message role=system, got %s", rc.Std.Messages[0].Role)
	}
}

func TestDecodeAnthropicRequest_Stream(t *testing.T) {
	body := `{
		"model": "claude-3-5-sonnet-20241022",
		"max_tokens": 100,
		"messages": [{"role": "user", "content": "hello"}],
		"stream": true
	}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeAnthropicRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if !rc.Stream {
		t.Error("expected stream=true")
	}
}

func TestDecodeAnthropicRequest_StreamOptionsRejected(t *testing.T) {
	body := `{
		"model": "claude-3-5-sonnet-20241022",
		"max_tokens": 100,
		"messages": [{"role": "user", "content": "hello"}],
		"stream": true,
		"stream_options": {"include_usage": true}
	}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	_, err := DecodeAnthropicRequest(r)
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *model.APIError, got %T: %v", err, err)
	}
	if apiErr.HTTPStatus != 400 || apiErr.Type != "invalid_request_error" || apiErr.Code != "unsupported_anthropic_bridge_field" || apiErr.Param != "stream_options" {
		t.Fatalf("unexpected API error: %+v", apiErr)
	}
}

func TestDecodeAnthropicRequest_KnownFieldsStillPass(t *testing.T) {
	body := `{
		"model": "claude-3-5-sonnet-20241022",
		"max_tokens": 100,
		"system": "You are helpful.",
		"messages": [{"role": "user", "content": "hello"}],
		"thinking": {"type": "enabled", "budget_tokens": 1024},
		"tools": [{
			"name": "lookup",
			"description": "Lookup a value",
			"input_schema": {"type": "object", "properties": {"q": {"type": "string"}}}
		}],
		"metadata": {"user_id": "anth-user-1"}
	}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeAnthropicRequest(r)
	if err != nil {
		t.Fatalf("DecodeAnthropicRequest: %v", err)
	}
	if len(rc.Std.Messages) != 2 || rc.Std.Messages[0].Role != "system" {
		t.Fatalf("system/message fields not preserved: %+v", rc.Std.Messages)
	}
	if len(rc.Std.Thinking) == 0 {
		t.Fatal("thinking should remain modeled for bridge-level policy")
	}
	if len(rc.Std.Tools) != 1 || rc.Std.Tools[0].Function.Name != "lookup" {
		t.Fatalf("tools not decoded: %+v", rc.Std.Tools)
	}
	if rc.Std.User != "anth-user-1" || rc.EndUser != "anth-user-1" {
		t.Fatalf("metadata user_id not propagated: Std.User=%q EndUser=%q", rc.Std.User, rc.EndUser)
	}
}

func TestDecodeAnthropicRequest_InvalidToolsFailClosed(t *testing.T) {
	cases := []struct {
		name      string
		tools     string
		wantParam string
	}{
		{
			name:      "function wrapper missing name",
			tools:     `[{"type":"function","function":{"description":"Lookup"}}]`,
			wantParam: "tools[0].function.name",
		},
		{
			name:      "classic tool missing name",
			tools:     `[{"description":"Lookup","input_schema":{"type":"object"}}]`,
			wantParam: "tools[0].name",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{
				"model": "claude-3-5-sonnet-20241022",
				"max_tokens": 100,
				"messages": [{"role": "user", "content": "hello"}],
				"tools": ` + tc.tools + `
			}`
			r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")

			_, err := DecodeAnthropicRequest(r)
			var apiErr *model.APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("expected *model.APIError, got %T: %v", err, err)
			}
			if apiErr.HTTPStatus != 400 || apiErr.Type != "invalid_request_error" || apiErr.Code != "invalid_param" || apiErr.Param != tc.wantParam {
				t.Fatalf("unexpected API error: %+v", apiErr)
			}
		})
	}
}

func TestDecodeAnthropicRequest_HighRiskNativeFieldsDoNotFailDecoder(t *testing.T) {
	cases := map[string]string{
		"mcp_servers":        `[{"type":"url","url":"https://mcp.example.test"}]`,
		"service_tier":       `"auto"`,
		"container":          `{"id":"container_123"}`,
		"context_management": `{"edits":[{"type":"clear_tool_uses_20250919"}]}`,
	}
	for field, value := range cases {
		t.Run(field, func(t *testing.T) {
			body := `{
				"model": "claude-3-5-sonnet-20241022",
				"max_tokens": 100,
				"messages": [{"role": "user", "content": "hello"}],
				"` + field + `": ` + value + `
			}`
			r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")

			rc, err := DecodeAnthropicRequest(r)
			if err != nil {
				t.Fatalf("DecodeAnthropicRequest should leave native policy to routing/bridge layers: %v", err)
			}
			if len(rc.Std.AnthropicRawTopLevelFields[field]) == 0 {
				t.Fatalf("raw top-level field %q not retained for bridge audit: %+v", field, rc.Std.AnthropicRawTopLevelFields)
			}
		})
	}
}

func TestDecodeAnthropicRequest_MetadataUserID(t *testing.T) {
	body := `{
		"model": "claude-3-5-sonnet-20241022",
		"max_tokens": 100,
		"messages": [{"role": "user", "content": "hello"}],
		"metadata": {"user_id": "anth-user-1"}
	}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeAnthropicRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if rc.Std.User != "anth-user-1" {
		t.Fatalf("Std.User=%q, want anthropic metadata.user_id", rc.Std.User)
	}
	if rc.EndUser != "anth-user-1" {
		t.Fatalf("EndUser=%q, want anthropic metadata.user_id", rc.EndUser)
	}
}

func TestDecodeAnthropicRequest_PreservesNativeServerToolRaw(t *testing.T) {
	body := `{
		"model": "claude-3-5-sonnet-20241022",
		"max_tokens": 100,
		"messages": [{"role": "user", "content": "hello"}],
		"tools": [{"type":"web_search_20250305","name":"web_search","max_uses":2}]
	}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeAnthropicRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Std.Tools) != 1 {
		t.Fatalf("tools len = %d, want 1", len(rc.Std.Tools))
	}
	tool := rc.Std.Tools[0]
	if tool.Type != "web_search_20250305" || tool.IsFunction() || len(tool.Raw) == 0 {
		t.Fatalf("native server tool not preserved as Raw: %+v", tool)
	}
	if got := rc.Hints.BuiltinTools; len(got) != 1 || got[0] != "web_search_20250305" {
		t.Fatalf("BuiltinTools = %v, want [web_search_20250305]", got)
	}
}

func TestDecodeAnthropicRequest_PreservesNativeImageCacheControl(t *testing.T) {
	body := `{
		"model": "claude-3-5-sonnet-20241022",
		"max_tokens": 100,
		"messages": [{
			"role": "user",
			"content": [
				{"type": "text", "text": "inspect"},
				{
					"type": "image",
					"source": {"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="},
					"cache_control": {"type": "ephemeral"}
				}
			]
		}]
	}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeAnthropicRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Std.Messages) != 1 {
		t.Fatalf("messages len = %d, want 1", len(rc.Std.Messages))
	}
	var content []map[string]any
	if err := json.Unmarshal(rc.Std.Messages[0].Content, &content); err != nil {
		t.Fatalf("decode std content: %v", err)
	}
	if content[1]["type"] != "image" {
		t.Fatalf("native image block rewritten: %+v", content[1])
	}
	if _, ok := content[1]["image_url"]; ok {
		t.Fatalf("native image block must not be rewritten to image_url: %+v", content[1])
	}
	if cc, _ := content[1]["cache_control"].(map[string]any); cc["type"] != "ephemeral" {
		t.Fatalf("cache_control not preserved: %+v", content[1])
	}
}

func TestDecodeAnthropicRequest_MissingModel(t *testing.T) {
	body := `{"max_tokens": 100, "messages": [{"role": "user", "content": "hi"}]}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	_, err := DecodeAnthropicRequest(r)
	if err == nil {
		t.Error("expected error for missing model")
	}
}

func TestDecodeAnthropicRequest_MissingMessages(t *testing.T) {
	body := `{"model": "claude-3-5-sonnet", "max_tokens": 100}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	_, err := DecodeAnthropicRequest(r)
	if err == nil {
		t.Error("expected error for missing messages")
	}
}

func TestDecodeAnthropicRequest_MissingMaxTokens(t *testing.T) {
	body := `{"model": "claude-3-5-sonnet", "messages": [{"role": "user", "content": "hi"}]}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	_, err := DecodeAnthropicRequest(r)
	if err == nil {
		t.Fatal("expected error for missing max_tokens (required for Anthropic)")
	}
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError, got %T", err)
	}
	// Regression guard: previously WithParam("max_tokens") was applied to
	// ErrMissingModel, so message and param disagreed.
	if apiErr.Param != "max_tokens" {
		t.Errorf("Param = %q, want max_tokens", apiErr.Param)
	}
	if !strings.Contains(apiErr.Message, "max_tokens") {
		t.Errorf("Message %q must mention max_tokens, not the wrong field", apiErr.Message)
	}
}

func TestDecodeAnthropicRequest_InvalidJSON(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader("{invalid"))
	r.Header.Set("Content-Type", "application/json")

	_, err := DecodeAnthropicRequest(r)
	if err == nil {
		t.Error("expected error for invalid JSON")
	}
}

func TestDecodeAnthropicRequest_WithParams(t *testing.T) {
	body := `{
		"model": "claude-3-5-sonnet-20241022",
		"max_tokens": 200,
		"messages": [{"role": "user", "content": "hello"}],
		"temperature": 0.7,
		"top_p": 0.9,
		"stop_sequences": ["END"]
	}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeAnthropicRequest(r)
	if err != nil {
		t.Fatal(err)
	}

	if rc.Std.Temperature == nil || *rc.Std.Temperature != 0.7 {
		t.Errorf("expected temperature=0.7")
	}
	if rc.Std.TopP == nil || *rc.Std.TopP != 0.9 {
		t.Errorf("expected top_p=0.9")
	}
	if len(rc.Std.Stop) != 1 || rc.Std.Stop[0] != "END" {
		t.Errorf("expected stop=[END], got %v", rc.Std.Stop)
	}
}

func TestDecodeAnthropicRequest_PreservesNativeImageBlocks(t *testing.T) {
	body := `{
		"model": "claude-3-5-sonnet-20241022",
		"max_tokens": 128,
		"messages": [{
			"role": "user",
			"content": [
				{"type":"text","text":"describe this"},
				{"type":"image","source":{"type":"base64","media_type":"image/png","data":"abc123"}}
			]
		}]
	}`
	r := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeAnthropicRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Std.Messages) != 1 {
		t.Fatalf("expected 1 message, got %d", len(rc.Std.Messages))
	}

	var parts []map[string]any
	if err := json.Unmarshal(rc.Std.Messages[0].Content, &parts); err != nil {
		t.Fatalf("expected array content, got %s: %v", rc.Std.Messages[0].Content, err)
	}
	if len(parts) != 2 {
		t.Fatalf("expected 2 parts, got %d", len(parts))
	}
	if parts[0]["type"] != "text" || parts[0]["text"] != "describe this" {
		t.Fatalf("unexpected text part: %+v", parts[0])
	}
	if parts[1]["type"] != "image" {
		t.Fatalf("unexpected image part: %+v", parts[1])
	}
	if _, ok := parts[1]["image_url"]; ok {
		t.Fatalf("native image block must not be rewritten to image_url: %+v", parts[1])
	}
	source, _ := parts[1]["source"].(map[string]any)
	if source["type"] != "base64" || source["media_type"] != "image/png" || source["data"] != "abc123" {
		t.Fatalf("unexpected image source: %+v", source)
	}
}
