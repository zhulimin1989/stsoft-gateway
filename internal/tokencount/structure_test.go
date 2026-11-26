package tokencount

import (
	"encoding/json"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func msgContent(t *testing.T, raw string) json.RawMessage {
	t.Helper()
	return json.RawMessage(raw)
}

// StructureOverload mirrors new-api CountRequestToken's ChatML framing for
// the OpenAI family only; other families carry no calibrated framing yet.
func TestStructureOverload(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: msgContent(t, `"hi"`)},
			{Role: "user", Name: "alice", Content: msgContent(t, `"hi"`)},
		},
		Tools: []model.StandardTool{{}, {}},
	}
	// 2 tools * 8 + 2 messages * 3 + 1 named * 3 + 3
	if got := StructureOverload("gpt-4o", std); got != 2*8+2*3+3+3 {
		t.Errorf("StructureOverload(openai) = %d, want %d", got, 2*8+2*3+3+3)
	}
	if got := StructureOverload("claude-sonnet-5", std); got != 0 {
		t.Errorf("StructureOverload(claude) = %d, want 0 (no calibrated framing)", got)
	}
	if got := StructureOverload("gpt-4o", nil); got != 0 {
		t.Errorf("StructureOverload(nil std) = %d, want 0", got)
	}
}

// RequestImageTokens prices every image part across wire dialects; unknown
// sizes assume 1024x1024 per ImageTokens.
func TestRequestImageTokens(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: msgContent(t, `[
				{"type":"text","text":"describe"},
				{"type":"image_url","image_url":{"url":"https://example/cat.png","detail":"low"}},
				{"type":"image_url","image_url":{"url":"https://example/dog.png"}}
			]`)},
			// Anthropic dialect: image source block, no detail.
			{Role: "user", Content: msgContent(t, `[
				{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0KGgo="}}
			]`)},
			// Gemini dialect: both spellings, nested inside a tool_result.
			{Role: "tool", Content: msgContent(t, `[
				{"type":"tool_result","content":[
					{"type":"text","text":"result"},
					{"inlineData":{"mimeType":"image/jpeg","data":"/9j/4AAQ"}},
					{"inline_data":{"mimeType":"image/jpeg","data":"/9j/4AAQ"}}
				]}
			]`)},
		},
	}
	// All five image parts price under the target model's family rules:
	// gpt-4o auto detail = 85+170*4 tiles, low = 85. 1024x1024 assumed.
	// (Anthropic/Gemini dialect parts are recognized and priced like any
	// other image — the family rule is the model's, not the part's.)
	wantOpenAI := 85 + 4*(85+170*4)
	if got := RequestImageTokens("gpt-4o", std); got != wantOpenAI {
		t.Errorf("RequestImageTokens(gpt-4o) = %d, want %d", got, wantOpenAI)
	}
	// Claude 4.7+ high-res tier 1024x1024: 37*37+3 per image.
	if got := RequestImageTokens("claude-sonnet-5", std); got != 5*(37*37+3) {
		t.Errorf("RequestImageTokens(claude) = %d, want %d", got, 5*(37*37+3))
	}
	if got := RequestImageTokens("gpt-4o", nil); got != 0 {
		t.Errorf("RequestImageTokens(nil std) = %d, want 0", got)
	}
}

// Plain string content and text-only parts carry no image cost.
func TestRequestImageTokensTextOnly(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: msgContent(t, `"plain"`)},
			{Role: "user", Content: msgContent(t, `[{"type":"text","text":"hi"}]`)},
		},
	}
	if got := RequestImageTokens("gpt-4o", std); got != 0 {
		t.Errorf("RequestImageTokens(text-only) = %d, want 0", got)
	}
}

func TestToolCallOverhead(t *testing.T) {
	if got := ToolCallOverhead(0); got != 0 {
		t.Errorf("ToolCallOverhead(0) = %d, want 0", got)
	}
	if got := ToolCallOverhead(-1); got != 0 {
		t.Errorf("ToolCallOverhead(-1) = %d, want 0", got)
	}
	if got := ToolCallOverhead(3); got != 21 {
		t.Errorf("ToolCallOverhead(3) = %d, want 21", got)
	}
}
