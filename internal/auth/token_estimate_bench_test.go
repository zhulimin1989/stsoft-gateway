package auth

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/tokencount"
)

// BenchmarkEstimateTokens_TokenizerPath measures the hot-path cost of
// the BPE-tokenizer admission estimate so any future regression that
// re-enters the encoder per call (vs the cached singleton) shows up.
//
// Reference order of magnitude on a developer laptop (intel i7-ish):
//
//	small_chat   : ~5-15µs/op
//	medium_chat  : ~30-80µs/op
//	tools_heavy  : ~100-200µs/op
//	cjk_long     : ~50-150µs/op
//
// All under the per-request 1ms budget the rate-limit path implicitly
// has (LLM RTT is hundreds of ms). The encoder cache means we pay BPE
// table load once per process; per-call cost is just text segmentation.
func BenchmarkEstimateTokens_TokenizerPath(b *testing.B) {
	cases := []struct {
		name string
		rc   *model.RequestContext
	}{
		{
			name: "small_chat",
			rc:   bRC("gpt-4o", "Hello, how are you?"),
		},
		{
			name: "medium_chat",
			rc:   bRC("gpt-4o", strings.Repeat("The quick brown fox jumps over the lazy dog. ", 20)),
		},
		{
			name: "tools_heavy",
			rc:   bRCWithTools("gpt-4o", "search for me", bToolsFixture()),
		},
		{
			name: "cjk_long",
			rc:   bRC("gpt-4o", strings.Repeat("中文长文本基准测试输入。", 30)),
		},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = estimateTokens(c.rc)
			}
		})
	}
}

// BenchmarkEstimateTokens_FallbackPath measures the pre-tokenizer
// (byte/4) cost — establishes the baseline the tokenizer is paying
// over. Used to verify the delta is in the µs range, not ms.
func BenchmarkEstimateTokens_FallbackPath(b *testing.B) {
	rc := &model.RequestContext{
		BodySize:  1024,
		MaxTokens: 4096,
	}
	b.ReportAllocs()
	for b.Loop() {
		_ = estimateTokens(rc)
	}
}

func BenchmarkEstimateInputTokens_BoundedAdversarial(b *testing.B) {
	opts := tokencount.BoundedOptions{
		MaxBytes:   64 * 1024,
		ChunkBytes: 4 * 1024,
	}
	cases := []struct {
		name string
		text string
	}{
		{name: "ascii_1MiB", text: strings.Repeat("a", 1<<20)},
		{name: "ascii_10MiB", text: strings.Repeat("a", 10<<20)},
		{name: "cjk_1MiB", text: strings.Repeat("中文", (1<<20)/len("中文"))},
	}
	for _, c := range cases {
		rc := bRC("gpt-4o", c.text)
		rc.BodySize = len(c.text)
		b.Run(c.name, func(b *testing.B) {
			_ = estimateInputTokensWithOptions(context.Background(), rc, opts)
			b.SetBytes(int64(len(c.text)))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				_ = estimateInputTokensWithOptions(context.Background(), rc, opts)
			}
		})
	}
}

func bRC(modelID, text string) *model.RequestContext {
	contentJSON, _ := json.Marshal(text)
	return &model.RequestContext{
		Model: modelID,
		Std: &model.StandardRequest{
			Model:    modelID,
			Messages: []model.StandardMessage{{Role: "user", Content: contentJSON}},
		},
	}
}

func bRCWithTools(modelID, text string, tools []model.StandardTool) *model.RequestContext {
	rc := bRC(modelID, text)
	rc.Std.Tools = tools
	return rc
}

func bToolsFixture() []model.StandardTool {
	return []model.StandardTool{
		{
			Type: "function",
			Function: model.ToolFunction{
				Name:        "search_database",
				Description: "Search the customer database by name, email, or phone number.",
				Parameters: json.RawMessage(`{
					"type":"object",
					"properties":{
						"query":{"type":"string","description":"Search term"},
						"limit":{"type":"integer","default":10}
					},
					"required":["query"]
				}`),
			},
		},
		{
			Type: "function",
			Function: model.ToolFunction{
				Name:        "send_email",
				Description: "Send an email to a customer with optional attachments.",
				Parameters: json.RawMessage(`{
					"type":"object",
					"properties":{
						"to":{"type":"string","format":"email"},
						"subject":{"type":"string"},
						"body":{"type":"string"},
						"attachments":{"type":"array","items":{"type":"string"}}
					},
					"required":["to","subject","body"]
				}`),
			},
		},
	}
}
