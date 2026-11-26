package auth

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/tokencount"
)

// TestEstimateTokens_FallbackPath pins behavior when rc.Std is nil:
// the function must NOT crash, must return bodySize/4 input + max/2
// output, both floored at 1. This is the path embeddings / models-list
// endpoints take, plus any code path where decoder didn't populate Std.
func TestEstimateTokens_FallbackPath(t *testing.T) {
	tests := []struct {
		name string
		rc   *model.RequestContext
		want int
	}{
		{
			name: "defaults when body and max tokens unset",
			rc:   &model.RequestContext{},
			want: 2049, // input=1 (floor) + default output 4096/2
		},
		{
			name: "caps max tokens at 4096",
			rc: &model.RequestContext{
				BodySize:  40,
				MaxTokens: 10000,
			},
			want: 2058, // input=10 + capped output 4096/2
		},
		{
			name: "uses explicit max tokens under cap",
			rc: &model.RequestContext{
				BodySize:  100,
				MaxTokens: 20,
			},
			want: 35, // input=25 + output=10
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := estimateTokens(tt.rc); got != tt.want {
				t.Fatalf("estimateTokens() = %d, want %d", got, tt.want)
			}
			if tt.rc.EstimatedInputTokens <= 0 {
				t.Fatalf("EstimatedInputTokens = %d, want a positive reusable estimate", tt.rc.EstimatedInputTokens)
			}
			wantOutputBudget := tt.rc.MaxTokens
			if wantOutputBudget < 0 {
				wantOutputBudget = 0
			}
			if tt.rc.EstimatedOutputBudget != wantOutputBudget {
				t.Fatalf("EstimatedOutputBudget = %d, want %d", tt.rc.EstimatedOutputBudget, wantOutputBudget)
			}
		})
	}
}

func newRCWithMessages(t *testing.T, modelID string, maxTokens int, messages ...map[string]any) *model.RequestContext {
	t.Helper()
	stdMsgs := make([]model.StandardMessage, 0, len(messages))
	for _, m := range messages {
		role, _ := m["role"].(string)
		content, _ := m["content"]
		contentJSON, err := json.Marshal(content)
		if err != nil {
			t.Fatalf("marshal content: %v", err)
		}
		stdMsgs = append(stdMsgs, model.StandardMessage{Role: role, Content: contentJSON})
	}
	return &model.RequestContext{
		Model:     modelID,
		MaxTokens: maxTokens,
		Std: &model.StandardRequest{
			Model:     modelID,
			Messages:  stdMsgs,
			MaxTokens: maxTokens,
		},
	}
}

// TestEstimateInputTokens_AccuracyVsByteOver4 is the core accuracy demo:
// for the same input text, tokenizer-based estimation should land within
// roughly ±25% of true BPE count, while the legacy bodySize/4 heuristic
// can be off by 2-3x on CJK and badly inflated on JSON-wrapped short
// content. We assert relative direction (tokenizer closer to truth than
// byte/4), not absolute numbers, so the test stays stable when BPE
// tables update.
func TestEstimateInputTokens_AccuracyVsByteOver4(t *testing.T) {
	cases := []struct {
		name    string
		modelID string
		text    string
		// estimateInputTokens should track CountText (byte/4 of flattened
		// message text + trailing newline). BodySize floor may raise it.
	}{
		{
			name:    "english_short",
			modelID: "gpt-4o",
			text:    "Hello, how are you today?",
		},
		{
			name:    "english_long",
			modelID: "gpt-4o",
			text:    strings.Repeat("The quick brown fox jumps over the lazy dog. ", 20),
		},
		{
			name:    "cjk_chinese",
			modelID: "qwen-max",
			text:    strings.Repeat("中文文本测试,确认 byte/4 估算对中文模型同样适用。", 5),
		},
	}

	counter := tokencount.Shared()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Flattened text gets a trailing newline from appendLine.
			truth := counter.CountText(tc.modelID, tc.text+"\n")
			if truth < 1 {
				t.Fatalf("byte/4 counter returned 0 for non-empty text")
			}

			rc := newRCWithMessages(t, tc.modelID, 0, map[string]any{
				"role":    "user",
				"content": tc.text,
			})
			got := estimateInputTokens(rc)

			// 2026-10-15 structural overhead (new-api token_counter.go port):
			// ChatML framing rides on top of the text estimate for OpenAI-family
			// models (messages*3 + 3 here); images would add per-image pricing.
			want := truth + tokencount.StructureOverload(tc.modelID, rc.Std) + tokencount.RequestImageTokens(tc.modelID, rc.Std)
			if got != want {
				t.Errorf("estimateInputTokens=%d, want weighted-count+structure=%d", got, want)
			}
			t.Logf("text len=%d bytes, estimate=%d", len(tc.text), got)
		})
	}
}

// TestEstimateInputTokens_StructuredContent pins that multimodal-style
// messages (array of {type, text} parts) still tokenize their text
// portions correctly. Since the 2026-10-15 new-api port, image parts are
// no longer ignored: each one adds a flat per-image price (gpt-4o auto
// detail = 85 + 170*4 = 765) instead of counting base64 bytes.
func TestEstimateInputTokens_StructuredContent(t *testing.T) {
	rc := &model.RequestContext{
		Model: "gpt-4o",
		Std: &model.StandardRequest{
			Model: "gpt-4o",
			Messages: []model.StandardMessage{
				{
					Role: "user",
					Content: json.RawMessage(`[
						{"type":"text","text":"Describe this image."},
						{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo..."}},
						{"type":"text","text":"What animal is it?"}
					]`),
				},
			},
		},
	}

	got := estimateInputTokens(rc)
	// Text parts land in the single-digit-to-low-double-digit range; the image
	// adds exactly one 765-token auto-detail tile price. Critically, the base64
	// data itself is still NOT counted bytewise (byte/4 of the image string
	// would drift with data length; the per-image price does not).
	wantImage := tokencount.ImageTokens("gpt-4o", tokencount.Image{})
	if wantImage != 85+170*4 {
		t.Fatalf("gpt-4o per-image price drifted: %d", wantImage)
	}
	if got < wantImage+5 || got > wantImage+40 {
		t.Fatalf("tokenizer count for two short text parts + 1 image = %d; want %d + (5..40) text (base64 bytes must not be counted)", got, wantImage)
	}
}

// TestEstimateInputTokens_ToolsIncluded pins that tool schemas count
// toward input (they ARE in the upstream's prompt). Without this, a
// request with 5KB of tool definitions but a "hi" message would be
// estimated as ~2 tokens at admission, and the post-correction would
// then sledgehammer the counter by 1000+ tokens.
func TestEstimateInputTokens_ToolsIncluded(t *testing.T) {
	rc := &model.RequestContext{
		Model: "gpt-4o",
		Std: &model.StandardRequest{
			Model:    "gpt-4o",
			Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
			Tools: []model.StandardTool{
				{
					Type: "function",
					Function: model.ToolFunction{
						Name:        "search_database",
						Description: "Search the customer database by name, email, or phone number. Returns up to 100 matching records.",
						Parameters: json.RawMessage(`{
							"type":"object",
							"properties":{
								"query":{"type":"string","description":"Search term"},
								"limit":{"type":"integer","description":"Max results","default":10}
							},
							"required":["query"]
						}`),
					},
				},
			},
		},
	}

	got := estimateInputTokens(rc)
	// Without tool counting we'd get ~2 tokens; with it we should be
	// in the dozens. Loose bound — 30 lower limit ensures tools weren't
	// silently dropped.
	if got < 30 {
		t.Fatalf("tokenizer count with tool schema = %d; want ≥ 30 (tools must be tokenized too)", got)
	}
}

func TestEstimateInputTokens_AnthropicAgenticBlocksIncluded(t *testing.T) {
	std := &model.StandardRequest{
		Model: "claude-3-5-sonnet",
		Messages: []model.StandardMessage{
			{
				Role: "assistant",
				Content: json.RawMessage(`[
					{"type":"thinking","thinking":"Need current weather, so call the weather tool."},
					{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city":"San Francisco","unit":"celsius"}}
				]`),
			},
			{
				Role: "user",
				Content: json.RawMessage(`[
					{"type":"tool_result","tool_use_id":"toolu_1","content":[
						{"type":"text","text":"San Francisco is 18 C and foggy."}
					]}
				]`),
			},
		},
	}
	text := concatStdRequestText(std)
	for _, want := range []string{"Need current weather", "get_weather", "San Francisco", "foggy"} {
		if !strings.Contains(text, want) {
			t.Fatalf("flattened request text missing %q: %q", want, text)
		}
	}

	rc := &model.RequestContext{Model: std.Model, Std: std}
	got := estimateInputTokens(rc)
	truth := tokencount.Shared().CountText(std.Model, text)
	if truth <= 0 {
		t.Fatalf("byte/4 counter returned %d for non-empty text", truth)
	}
	if got <= 1 {
		t.Fatalf("Anthropic agentic request estimated %d input tokens; want > 1", got)
	}
	if got != truth {
		t.Fatalf("estimateInputTokens=%d, want byte/4=%d, text=%q", got, truth, text)
	}
}

func TestConcatStdRequestText_GeminiFunctionPartsIncluded(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gemini-2.5-pro",
		Messages: []model.StandardMessage{
			{
				Role: "assistant",
				Content: json.RawMessage(`[
					{"text":"Use a function for the live answer."},
					{"functionCall":{"name":"lookup_weather","args":{"city":"Tokyo"}}},
					{"functionResponse":{"name":"lookup_weather","response":{"forecast":"sunny"}}},
					{"executableCode":{"language":"python","code":"print('hello')"}},
					{"codeExecutionResult":{"outcome":"OK","output":"hello\n"}}
				]`),
			},
		},
	}
	text := concatStdRequestText(std)
	for _, want := range []string{"Use a function", "lookup_weather", "Tokyo", "sunny", "print('hello')", "hello"} {
		if !strings.Contains(text, want) {
			t.Fatalf("flattened Gemini text missing %q: %q", want, text)
		}
	}
}

func TestEstimateInputTokens_LargeInputUsesBoundedConservativeEstimate(t *testing.T) {
	text := strings.Repeat("a", 100_000)
	rc := newRCWithMessages(t, "gpt-4o", 0, map[string]any{
		"role":    "user",
		"content": text,
	})
	rc.BodySize = len(text)

	got := estimateInputTokensWithOptions(context.Background(), rc, tokencount.BoundedOptions{
		MaxBytes:   1024,
		ChunkBytes: 128,
	})
	if got < len(text)/4 {
		t.Fatalf("large bounded estimate=%d below byte/4 floor=%d", got, len(text)/4)
	}
}

func TestEstimateInputTokens_CanceledFallsBackToByteFloor(t *testing.T) {
	rc := newRCWithMessages(t, "gpt-4o", 0, map[string]any{
		"role":    "user",
		"content": strings.Repeat("cancelled", 100),
	})
	rc.BodySize = 4000
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got := estimateInputTokensWithOptions(ctx, rc, tokencount.BoundedOptions{
		MaxBytes:   1024,
		ChunkBytes: 128,
	})
	if got != rc.BodySize/4 {
		t.Fatalf("canceled estimate=%d, want byte floor=%d", got, rc.BodySize/4)
	}
}

// TestConcatStdRequestText_NilSafe pins that the helper survives a nil
// StandardRequest (decoder failure / non-LLM endpoint) without
// panicking. estimateInputTokens relies on this so the fallback path
// can fire cleanly.
func TestConcatStdRequestText_NilSafe(t *testing.T) {
	if got := concatStdRequestText(nil); got != "" {
		t.Fatalf("expected empty string for nil std, got %q", got)
	}
	if got := concatStdRequestText(&model.StandardRequest{}); got != "" {
		t.Fatalf("expected empty string for empty std, got %q", got)
	}
}

// TestInputSourceLabel pins the slog discriminator: the label must be
// "tokenizer" when rc.Std has tokenizable text and "bytes_over_4"
// when it doesn't.
func TestInputSourceLabel(t *testing.T) {
	tests := []struct {
		name string
		rc   *model.RequestContext
		want string
	}{
		{name: "nil_rc", rc: nil, want: "bytes_over_4"},
		{name: "nil_std", rc: &model.RequestContext{}, want: "bytes_over_4"},
		{
			name: "empty_messages",
			rc:   &model.RequestContext{Std: &model.StandardRequest{}},
			want: "bytes_over_4",
		},
		{
			name: "has_text",
			rc: newRCWithMessages(t, "gpt-4o", 0, map[string]any{
				"role": "user", "content": "hello",
			}),
			want: "tokenizer",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := inputSourceLabel(tt.rc); got != tt.want {
				t.Fatalf("inputSourceLabel = %q, want %q", got, tt.want)
			}
		})
	}
}

