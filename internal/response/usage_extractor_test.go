package response

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/tokencount"
)

func responseDispositionFor(rc *model.RequestContext, field string) *model.FieldDisposition {
	for i := range rc.FieldDispositions {
		if rc.FieldDispositions[i].Direction == model.FieldDirectionResponse &&
			rc.FieldDispositions[i].FieldPath == field {
			return &rc.FieldDispositions[i]
		}
	}
	return nil
}

// Design ref: 测试用例 5.1.1 非流式 usage
func TestExtractUsage_NonStreaming(t *testing.T) {
	body := []byte(`{"choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":5,"completion_tokens":10,"total_tokens":15}}`)
	rc := model.NewRequestContext(60000)

	ExtractUsage(body, rc)

	if rc.InputTokens != 5 {
		t.Errorf("expected input 5, got %d", rc.InputTokens)
	}
	if rc.OutputTokens != 10 {
		t.Errorf("expected output 10, got %d", rc.OutputTokens)
	}
	if rc.TotalTokens != 15 {
		t.Errorf("expected total 15, got %d", rc.TotalTokens)
	}
	if rc.TokenSource != "provider" || rc.InputTokenSource != "provider" || rc.OutputTokenSource != "provider" {
		t.Errorf("provider usage must stamp field sources: token=%q in=%q out=%q",
			rc.TokenSource, rc.InputTokenSource, rc.OutputTokenSource)
	}
}

func TestExtractUsage_RecordsUsageFieldDisposition(t *testing.T) {
	body := []byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":5,"completion_tokens":10,"total_tokens":15}}`)
	rc := model.NewRequestContext(60000)
	rc.InboundProtocol = "openai"
	rc.EndpointApiType = "openai"
	rc.ProviderID = "p"

	ExtractUsage(body, rc)

	if d := responseDispositionFor(rc, "$.usage"); d == nil || d.Action != model.FieldActionExtracted || d.Reason != "usage_extraction" {
		t.Fatalf("expected usage extraction disposition, got %+v", rc.FieldDispositions)
	} else if d.RawBodyKind != "upstream_response" {
		t.Fatalf("missing raw body correlation kind: %+v", d)
	}
	if d := responseDispositionFor(rc, "$.choices[0].finish_reason"); d == nil || d.Action != model.FieldActionExtracted {
		t.Fatalf("expected finish_reason extraction disposition, got %+v", rc.FieldDispositions)
	}
}

// Design ref: 测试用例 5.1.3 上游不返回 usage — fallback estimation
func TestExtractUsage_NoUsageField(t *testing.T) {
	body := []byte(`{"choices":[{"message":{"role":"assistant","content":"hi"}}]}`)
	rc := model.NewRequestContext(60000)
	rc.BodySize = 80 // simulate request body size set by ingress

	ExtractUsage(body, rc)

	// Fallback now prefers tokenizer; either source value is acceptable as
	// long as TotalTokens is non-zero (the silent-fail guard).
	if rc.TotalTokens <= 0 {
		t.Errorf("expected estimated TotalTokens > 0 when no usage, got %d", rc.TotalTokens)
	}
	if rc.TokenSource != "estimated" {
		t.Errorf("expected TokenSource=estimated, got %q", rc.TokenSource)
	}
	if rc.InputTokens < 1 {
		t.Errorf("expected InputTokens >= 1, got %d", rc.InputTokens)
	}
	if rc.OutputTokens < 1 {
		t.Errorf("expected OutputTokens >= 1, got %d", rc.OutputTokens)
	}
}

func TestExtractUsage_RecordsFallbackDisposition(t *testing.T) {
	body := []byte(`{"choices":[{"message":{"role":"assistant","content":"hi"}}]}`)
	rc := model.NewRequestContext(60000)
	rc.BodySize = 80

	ExtractUsage(body, rc)

	if d := responseDispositionFor(rc, "$.usage"); d == nil || d.Action != model.FieldActionSynthesized || d.Reason != "usage_fallback" {
		t.Fatalf("expected usage fallback disposition, got %+v", rc.FieldDispositions)
	} else if d.RawBodyKind != "upstream_response" {
		t.Fatalf("missing raw body correlation kind: %+v", d)
	}
}

func TestExtractUsage_InvalidJSON(t *testing.T) {
	body := []byte(`{invalid}`)
	rc := model.NewRequestContext(60000)

	ExtractUsage(body, rc) // should not panic
	if rc.TotalTokens != 0 {
		t.Error("expected 0 for invalid JSON")
	}
}

// Design ref: 测试用例 5.1.2 流式 usage
func TestExtractUsageFromSSELine(t *testing.T) {
	line := []byte(`data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)
	rc := model.NewRequestContext(60000)

	ExtractUsageFromSSELine(line, rc)

	if rc.TotalTokens != 30 {
		t.Errorf("expected 30, got %d", rc.TotalTokens)
	}
}

func TestExtractUsageFromSSELine_RecordsUsageDisposition(t *testing.T) {
	line := []byte(`data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)
	rc := model.NewRequestContext(60000)

	ExtractUsageFromSSELine(line, rc)

	if d := responseDispositionFor(rc, "$.usage"); d == nil || d.Action != model.FieldActionExtracted || d.Reason != "usage_extraction_sse" {
		t.Fatalf("expected SSE usage extraction disposition, got %+v", rc.FieldDispositions)
	}
}

func TestExtractUsageFromSSELine_NoUsage(t *testing.T) {
	line := []byte(`data: {"choices":[{"delta":{"content":"hi"}}]}`)
	rc := model.NewRequestContext(60000)

	ExtractUsageFromSSELine(line, rc)

	if rc.TotalTokens != 0 {
		t.Errorf("expected 0, got %d", rc.TotalTokens)
	}
}

func TestExtractUsageFromSSELine_Done(t *testing.T) {
	line := []byte(`data: [DONE]`)
	rc := model.NewRequestContext(60000)

	ExtractUsageFromSSELine(line, rc) // should not panic
	if rc.TotalTokens != 0 {
		t.Errorf("expected 0, got %d", rc.TotalTokens)
	}
}

// Task 5 tests — finish_reason extraction and TokenSource

func TestExtractUsage_SetsFinishReason_OpenAI(t *testing.T) {
	rc := &model.RequestContext{}
	body := []byte(`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)
	ExtractUsage(body, rc)
	if rc.FinishReason != "stop" {
		t.Errorf("expected FinishReason=stop, got %q", rc.FinishReason)
	}
}

func TestExtractUsage_SetsFinishReason_Length(t *testing.T) {
	rc := &model.RequestContext{}
	body := []byte(`{"choices":[{"finish_reason":"length"}],"usage":{"prompt_tokens":5,"completion_tokens":100,"total_tokens":105}}`)
	ExtractUsage(body, rc)
	if rc.FinishReason != "length" {
		t.Errorf("expected FinishReason=length, got %q", rc.FinishReason)
	}
}

func TestExtractUsage_SetsFinishReason_Anthropic_EndTurn(t *testing.T) {
	rc := &model.RequestContext{}
	body := []byte(`{"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":20}}`)
	ExtractUsage(body, rc)
	if rc.FinishReason != "stop" {
		t.Errorf("expected FinishReason=stop for Anthropic end_turn, got %q", rc.FinishReason)
	}
}

func TestExtractUsage_RecordsAnthropicFinishNormalizeDisposition(t *testing.T) {
	rc := &model.RequestContext{}
	body := []byte(`{"stop_reason":"max_tokens","usage":{"input_tokens":10,"output_tokens":20}}`)
	ExtractUsage(body, rc)
	if d := responseDispositionFor(rc, "$.stop_reason"); d == nil || d.Action != model.FieldActionNormalized || d.Reason != "finish_reason_normalize" {
		t.Fatalf("expected stop_reason normalize disposition, got %+v", rc.FieldDispositions)
	}
}

func TestExtractUsage_SetsFinishReason_Anthropic_MaxTokens(t *testing.T) {
	rc := &model.RequestContext{}
	body := []byte(`{"stop_reason":"max_tokens","usage":{"input_tokens":5,"output_tokens":100}}`)
	ExtractUsage(body, rc)
	if rc.FinishReason != "length" {
		t.Errorf("expected FinishReason=length for Anthropic max_tokens, got %q", rc.FinishReason)
	}
}

func TestExtractUsage_SetsTokenSource_Provider_WhenTotalTokens(t *testing.T) {
	rc := &model.RequestContext{}
	body := []byte(`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)
	ExtractUsage(body, rc)
	if rc.TokenSource != "provider" {
		t.Errorf("expected TokenSource=provider, got %q", rc.TokenSource)
	}
}

func TestExtractUsage_SetsTokenSource_Estimated_WhenNoUsage(t *testing.T) {
	rc := &model.RequestContext{}
	body := []byte(`{"choices":[{"finish_reason":"stop"}]}`) // no usage field
	ExtractUsage(body, rc)
	if rc.TokenSource != "estimated" {
		t.Errorf("expected TokenSource=estimated when no usage field, got %q", rc.TokenSource)
	}
}

func TestExtractUsage_NoUsage_DoesNotOverwrite_ExistingTotalTokens(t *testing.T) {
	rc := &model.RequestContext{}
	rc.TotalTokens = 42                                      // set by a prior path (e.g. SSE fallback before non-stream retry)
	body := []byte(`{"choices":[{"finish_reason":"stop"}]}`) // no usage field
	ExtractUsage(body, rc)
	if rc.TotalTokens != 42 {
		t.Errorf("expected TotalTokens unchanged at 42, got %d", rc.TotalTokens)
	}
}

// task #96: Gemini usageMetadata 解析（含 thoughtsTokenCount thinking token 计入）
func TestExtractUsage_Gemini_WithThoughts(t *testing.T) {
	rc := &model.RequestContext{}
	body := []byte(`{
		"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"hi"}]}}],
		"usageMetadata":{
			"promptTokenCount":12,
			"candidatesTokenCount":34,
			"thoughtsTokenCount":56,
			"totalTokenCount":102
		}
	}`)
	ExtractUsage(body, rc)
	if rc.InputTokens != 12 {
		t.Errorf("InputTokens=%d, want 12", rc.InputTokens)
	}
	// OutputTokens 应该等于 candidates + thoughts（对齐 OpenAI Reasoning 计费口径）
	if rc.OutputTokens != 90 {
		t.Errorf("OutputTokens=%d, want 90 (candidates 34 + thoughts 56)", rc.OutputTokens)
	}
	if rc.TokenExtra("thoughtsTokenCount") != 56 {
		t.Errorf("thoughtsTokenCount=%d, want 56", rc.TokenExtra("thoughtsTokenCount"))
	}
	if rc.TotalTokens != 102 {
		t.Errorf("TotalTokens=%d, want 102 (Gemini totalTokenCount 已含 thoughts)", rc.TotalTokens)
	}
	if rc.TokenSource != "provider" {
		t.Errorf("TokenSource=%q, want provider", rc.TokenSource)
	}
	if rc.FinishReason != "stop" {
		t.Errorf("FinishReason=%q, want stop (mapped from STOP)", rc.FinishReason)
	}
}

// task #96: Gemini 不启用 thinking 时 thoughtsTokenCount 缺失，行为退化为常规
func TestExtractUsage_Gemini_NoThoughts(t *testing.T) {
	rc := &model.RequestContext{}
	body := []byte(`{
		"candidates":[{"finishReason":"MAX_TOKENS"}],
		"usageMetadata":{
			"promptTokenCount":10,
			"candidatesTokenCount":20,
			"totalTokenCount":30
		}
	}`)
	ExtractUsage(body, rc)
	if rc.InputTokens != 10 || rc.OutputTokens != 20 || rc.TotalTokens != 30 {
		t.Errorf("expected 10/20/30, got %d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenExtra("thoughtsTokenCount") != 0 {
		t.Errorf("thoughtsTokenCount should be 0 when no thoughts, got %d", rc.TokenExtra("thoughtsTokenCount"))
	}
	if rc.FinishReason != "length" {
		t.Errorf("MAX_TOKENS should map to length, got %q", rc.FinishReason)
	}
}

// task #96: Gemini SAFETY / RECITATION 映射为 content_filter
func TestExtractUsage_Gemini_SafetyFinishReason(t *testing.T) {
	rc := &model.RequestContext{}
	body := []byte(`{"candidates":[{"finishReason":"SAFETY"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":0,"totalTokenCount":5}}`)
	ExtractUsage(body, rc)
	if rc.FinishReason != "content_filter" {
		t.Errorf("SAFETY should map to content_filter, got %q", rc.FinishReason)
	}
}

// task #96: Gemini 流式末 chunk 的 usageMetadata 也要识别
func TestExtractUsageFromSSELine_Gemini(t *testing.T) {
	rc := &model.RequestContext{}
	line := []byte(`data: {"candidates":[],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":13,"thoughtsTokenCount":3,"totalTokenCount":23}}`)
	ExtractUsageFromSSELine(line, rc)
	if rc.InputTokens != 7 {
		t.Errorf("InputTokens=%d, want 7", rc.InputTokens)
	}
	if rc.OutputTokens != 16 {
		t.Errorf("OutputTokens=%d, want 16 (13+3)", rc.OutputTokens)
	}
	if rc.TokenExtra("thoughtsTokenCount") != 3 {
		t.Errorf("thoughtsTokenCount=%d, want 3", rc.TokenExtra("thoughtsTokenCount"))
	}
	if rc.TotalTokens != 23 {
		t.Errorf("TotalTokens=%d, want 23", rc.TotalTokens)
	}
}

// backlog #1：上游 usage 字段在但全 0（OpenAI/Anthropic 形态）必须落到
// fallback。OpenAI body shape 能被解析出 choice 文本，所以走 tokenizer 路径。
func TestExtractUsage_OpenAI_ZeroUsage_FallsBackToEstimate(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.BodySize = 80
	rc.Model = "gpt-4o"
	body := []byte(`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"hi from upstream"}}],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)

	ExtractUsage(body, rc)

	if rc.TokenSource != "estimated" {
		t.Errorf("zero usage should fall back to estimated, got TokenSource=%q", rc.TokenSource)
	}
	if rc.TotalTokens <= 0 {
		t.Errorf("zero usage should not yield TotalTokens=0; got %d", rc.TotalTokens)
	}
	if rc.FinishReason != "stop" {
		t.Errorf("FinishReason should still be parsed, got %q", rc.FinishReason)
	}
}

// backlog #1：Gemini usageMetadata 全 0 同样要落 fallback. Gemini body 不
// 是 OpenAI shape，stdResp 解析为空，自动退到 byte/4。
func TestExtractUsage_Gemini_ZeroUsage_FallsBackToEstimate(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.BodySize = 80
	rc.Model = "gemini-1.5-pro"
	body := []byte(`{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":0,"candidatesTokenCount":0,"totalTokenCount":0}}`)

	ExtractUsage(body, rc)

	// Gemini shape doesn't deserialize into our OpenAI-shaped StandardResponse,
	// so concatResponseText returns empty → byte/4 from body size.
	if rc.TokenSource != "estimated" {
		t.Errorf("zero usageMetadata should fall back to estimated, got TokenSource=%q", rc.TokenSource)
	}
	if rc.TotalTokens <= 0 {
		t.Errorf("zero usageMetadata should not yield TotalTokens=0; got %d", rc.TotalTokens)
	}
	if rc.FinishReason != "stop" {
		t.Errorf("FinishReason should still be parsed from candidates, got %q", rc.FinishReason)
	}
}

// ApplyTokenizerFallback should produce non-zero byte/4 counts on a realistic
// stdResp + stdReq, with TokenSource=estimated.
func TestApplyTokenizerFallback_PopulatesFromStandardShape(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	stdReq := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: []byte(`"please summarise the project goals in one sentence"`)},
		},
	}
	stdResp := &model.StandardResponse{
		Choices: []model.StandardChoice{
			{Message: model.StandardMessage{Role: "assistant", Content: []byte(`"the project ships an enterprise gateway with strict billing controls"`)}},
		},
	}

	ApplyTokenizerFallback(rc, stdReq, stdResp, nil)

	if rc.TotalTokens <= 0 {
		t.Fatalf("expected non-zero TotalTokens, got %d", rc.TotalTokens)
	}
	if rc.InputTokens <= 0 || rc.OutputTokens <= 0 {
		t.Errorf("expected both sides > 0; got input=%d output=%d", rc.InputTokens, rc.OutputTokens)
	}
	if rc.TokenSource != "estimated" {
		t.Errorf("expected TokenSource=estimated, got %q", rc.TokenSource)
	}
}

// new-api port (2026-10-15): the non-stream fallback adds structural
// overhead on both sides — request-side ChatML framing + per-image pricing,
// response-side 7 tokens per tool call in the message.
func TestApplyTokenizerFallback_StructuralOverheadIncluded(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	stdReq := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: []byte(`[{"type":"text","text":"describe"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo"}}]`)},
		},
	}
	stdResp := &model.StandardResponse{
		Choices: []model.StandardChoice{
			{Message: model.StandardMessage{
				Role: "assistant",
				Content: []byte(`"ok"`),
				ToolCalls: []model.ToolCall{
					{ID: "call_1", Type: "function", Function: model.FunctionCall{Name: "get_weather"}},
					{ID: "call_2", Type: "function", Function: model.FunctionCall{Name: "search"}},
				},
			}},
		},
	}

	ApplyTokenizerFallback(rc, stdReq, stdResp, nil)

	wantImage := tokencount.ImageTokens("gpt-4o", tokencount.Image{})
	wantIn := tokencount.Estimate("gpt-4o", "describe\n") + tokencount.StructureOverload("gpt-4o", stdReq) + wantImage
	wantOut := tokencount.Estimate("gpt-4o", "ok\n") + 2*7
	if rc.InputTokens != wantIn {
		t.Errorf("InputTokens=%d, want text+framing+image=%d", rc.InputTokens, wantIn)
	}
	if rc.OutputTokens != wantOut {
		t.Errorf("OutputTokens=%d, want text+2 tool calls × 7=%d", rc.OutputTokens, wantOut)
	}
}

func TestApplyTokenizerFallback_AnthropicAgenticBlocksIncluded(t *testing.T) {
	stdReq := &model.StandardRequest{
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
	text := concatRequestText(stdReq)
	for _, want := range []string{"Need current weather", "get_weather", "San Francisco", "foggy"} {
		if !strings.Contains(text, want) {
			t.Fatalf("fallback request text missing %q: %q", want, text)
		}
	}

	rc := model.NewRequestContext(60000)
	rc.Model = stdReq.Model
	stdResp := &model.StandardResponse{
		Choices: []model.StandardChoice{
			{Message: model.StandardMessage{Role: "assistant", Content: json.RawMessage(`"Weather noted."`)}},
		},
	}
	ApplyTokenizerFallback(rc, stdReq, stdResp, nil)

	truth := tokencount.Shared().CountText(stdReq.Model, text)
	if truth <= 0 {
		t.Fatalf("byte/4 counter returned %d for non-empty text", truth)
	}
	if rc.InputTokens <= 1 {
		t.Fatalf("InputTokens=%d; want Anthropic agentic request text counted", rc.InputTokens)
	}
	if rc.InputTokens != truth {
		t.Fatalf("InputTokens=%d, want byte/4=%d, text=%q", rc.InputTokens, truth, text)
	}
}

// M-57 (probe-101, 2026-05-23): when the client requests n>1 (multiple
// choice generations) AND the upstream omits the `usage` block (e.g.
// mockllm default scenarios, some OpenAI-compatible upstreams),
// gateway falls through to ApplyTokenizerFallback. The risk probe-101
// flagged: if the estimator only counts choice[0]'s text, billing
// undercounts by (n-1)/n — at n=4 that's 75% undercharged output.
//
// concatResponseText iterates over ALL choices (usage_extractor.go:633),
// so the SUM is what gets tokenized — verify it actually scales. This
// test locks the contract so a future refactor that "optimises" the
// loop to single-shot can't silently regress the billing path.
func TestApplyTokenizerFallback_SumsAcrossChoices_NEqualsN(t *testing.T) {
	mkResp := func(n int, perChoiceText string) *model.StandardResponse {
		choices := make([]model.StandardChoice, n)
		body, _ := json.Marshal(perChoiceText)
		for i := range n {
			choices[i] = model.StandardChoice{
				Index: i,
				Message: model.StandardMessage{
					Role:    "assistant",
					Content: body,
				},
			}
		}
		return &model.StandardResponse{Choices: choices}
	}

	stdReq := &model.StandardRequest{
		Model: "gpt-4o",
		Messages: []model.StandardMessage{
			{Role: "user", Content: []byte(`"summarise the document please"`)},
		},
	}

	perChoiceText := "the document covers enterprise gateway design and billing semantics"

	rc1 := model.NewRequestContext(60000)
	rc1.Model = "gpt-4o"
	ApplyTokenizerFallback(rc1, stdReq, mkResp(1, perChoiceText), nil)
	if rc1.OutputTokens <= 0 {
		t.Fatalf("n=1 baseline must have OutputTokens > 0, got %d", rc1.OutputTokens)
	}

	rc4 := model.NewRequestContext(60000)
	rc4.Model = "gpt-4o"
	ApplyTokenizerFallback(rc4, stdReq, mkResp(4, perChoiceText), nil)
	if rc4.OutputTokens <= 0 {
		t.Fatalf("n=4 must have OutputTokens > 0, got %d", rc4.OutputTokens)
	}

	// n=4 should produce ~4× the output tokens of n=1 (linear scaling).
	// Allow 10% slack for tokenizer quirks (BPE merges across newlines etc.).
	minExpected := rc1.OutputTokens*4 - rc1.OutputTokens/3 // ≥ 3.66×
	if rc4.OutputTokens < minExpected {
		t.Errorf("n=4 OutputTokens=%d, expected ≥%d (≈4× n=1's %d); "+
			"estimator likely only tokenized choice[0] — billing would undercount by 75%%",
			rc4.OutputTokens, minExpected, rc1.OutputTokens)
	}

	// Input shouldn't change with n — same prompt was sent.
	if rc4.InputTokens != rc1.InputTokens {
		t.Errorf("InputTokens must not depend on n: n=1 input=%d n=4 input=%d",
			rc1.InputTokens, rc4.InputTokens)
	}
}

func TestApplyTokenizerFallbackWithOptions_LargeTextIsBoundedAndConservative(t *testing.T) {
	requestText := strings.Repeat("a", 100_000)
	responseText := strings.Repeat("b", 80_000)
	reqBody, _ := json.Marshal(requestText)
	respBody, _ := json.Marshal(responseText)
	stdReq := &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: reqBody}},
	}
	stdResp := &model.StandardResponse{
		Choices: []model.StandardChoice{
			{Message: model.StandardMessage{Role: "assistant", Content: respBody}},
		},
	}
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	rc.BodySize = len(requestText)
	rc.ResponseSizeBytes = len(responseText)

	ApplyTokenizerFallbackWithOptions(context.Background(), rc, stdReq, stdResp, nil, tokencount.BoundedOptions{
		MaxBytes:   1024,
		ChunkBytes: 128,
	})

	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated", rc.TokenSource)
	}
	if rc.InputTokens < len(requestText)/4 {
		t.Fatalf("InputTokens=%d below byte/4 floor=%d", rc.InputTokens, len(requestText)/4)
	}
	if rc.OutputTokens < len(responseText)/4 {
		t.Fatalf("OutputTokens=%d below byte/4 floor=%d", rc.OutputTokens, len(responseText)/4)
	}
}

// Guard semantics: when a previous path already populated TotalTokens we must
// not overwrite. Same invariant as the byte fallback.
func TestApplyTokenizerFallback_RespectsExistingTotalTokens(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.TotalTokens = 42
	rc.InputTokens = 10
	rc.OutputTokens = 32
	rc.TokenSource = "provider"

	ApplyTokenizerFallback(rc, nil, nil, nil)

	if rc.TotalTokens != 42 || rc.TokenSource != "provider" {
		t.Errorf("fallback overwrote pre-set tokens: total=%d source=%q", rc.TotalTokens, rc.TokenSource)
	}
}

func TestApplyTokenizerFallback_PreservesExistingProviderInput(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.InputTokens = 88
	rc.InputTokenSource = "provider"
	rc.BodySize = 400
	stdResp := &model.StandardResponse{
		Choices: []model.StandardChoice{
			{Message: model.StandardMessage{Content: json.RawMessage(`"hello world"`)}},
		},
	}

	ApplyTokenizerFallback(rc, nil, stdResp, []byte(`{"choices":[{"message":{"content":"hello world"}}]}`))

	if rc.InputTokens != 88 || rc.InputTokenSource != "provider" {
		t.Fatalf("fallback overwrote provider input: tokens=%d source=%q", rc.InputTokens, rc.InputTokenSource)
	}
	if rc.OutputTokens <= 0 || rc.OutputTokenSource == "provider" {
		t.Fatalf("output must be locally estimated: tokens=%d source=%q", rc.OutputTokens, rc.OutputTokenSource)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("mixed provenance must stay estimated: %q", rc.TokenSource)
	}
	if rc.TotalTokens != rc.InputTokens+rc.OutputTokens {
		t.Fatalf("total=%d want %d+%d", rc.TotalTokens, rc.InputTokens, rc.OutputTokens)
	}
}

// BUG-11 (2026-05-21): Fast path / passthrough use ExtractUsage; before this
// fix the usageData struct only carried prompt/completion/total 3 fields, so
// UsageEvent dropped cache_hit / cache_write / cache_miss / reasoning even
// though both rc and the event schema support them. Adapter path
// (responder.go applyUsageToRequestContext) already populates these — the
// gap was only in the ExtractUsage extractor used by fast path / passthrough.
// These tests pin the OpenAI / Anthropic / DeepSeek wire shapes the SDK
// docs publish.

// OpenAI o-series + cache:
//
//	usage.prompt_tokens_details.cached_tokens  → rc.TokenExtra("cached_tokens")
//	usage.completion_tokens_details.reasoning_tokens → rc.TokenExtra("reasoning_tokens")
//
// Pass-through (2026-05-21): vendor wire field names land in token_extras AS-IS.
func TestExtractUsage_OpenAI_PopulatesCacheAndReasoning(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{
		"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}],
		"usage":{
			"prompt_tokens":100,
			"completion_tokens":50,
			"total_tokens":150,
			"prompt_tokens_details":{"cached_tokens":40},
			"completion_tokens_details":{"reasoning_tokens":10}
		}
	}`)
	ExtractUsage(body, rc)

	if rc.TokenExtra("cached_tokens") != 40 {
		t.Errorf("cached_tokens=%d, want 40 (from prompt_tokens_details.cached_tokens)", rc.TokenExtra("cached_tokens"))
	}
	if rc.TokenExtra("reasoning_tokens") != 10 {
		t.Errorf("reasoning_tokens=%d, want 10 (from completion_tokens_details.reasoning_tokens)", rc.TokenExtra("reasoning_tokens"))
	}
	if rc.InputTokens != 100 || rc.OutputTokens != 50 || rc.TotalTokens != 150 {
		t.Errorf("base counts misaligned: input=%d output=%d total=%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "provider" {
		t.Errorf("TokenSource=%q, want provider", rc.TokenSource)
	}
}

// Anthropic Messages API:
//
//	usage.cache_read_input_tokens  → rc.TokenExtra("cache_read_input_tokens")  (0.1× tier)
//	usage.cache_creation_input_tokens → rc.TokenExtra("cache_creation_input_tokens") (1.25× tier)
//
// Pass-through (2026-05-21): vendor wire field name preserved AS-IS.
// PromptTokens semantic mirrors adapter path (anthropic.go:108): SUM of
// fresh input + cache_creation + cache_read.
func TestExtractUsage_Anthropic_PopulatesCacheReadAndWrite(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{
		"id":"msg_xyz","type":"message","role":"assistant","model":"claude-3-5-sonnet",
		"stop_reason":"end_turn",
		"content":[{"type":"text","text":"hi"}],
		"usage":{
			"input_tokens":50,
			"output_tokens":20,
			"cache_creation_input_tokens":100,
			"cache_read_input_tokens":200
		}
	}`)
	ExtractUsage(body, rc)

	if rc.TokenExtra("cache_read_input_tokens") != 200 {
		t.Errorf("cache_read_input_tokens=%d, want 200", rc.TokenExtra("cache_read_input_tokens"))
	}
	if rc.TokenExtra("cache_creation_input_tokens") != 100 {
		t.Errorf("cache_creation_input_tokens=%d, want 100", rc.TokenExtra("cache_creation_input_tokens"))
	}
	// PromptTokens = fresh 50 + cache_create 100 + cache_read 200 = 350
	if rc.InputTokens != 350 {
		t.Errorf("InputTokens=%d, want 350 (50 + 100 + 200, per anthropic.go semantics)", rc.InputTokens)
	}
	if rc.OutputTokens != 20 {
		t.Errorf("OutputTokens=%d, want 20", rc.OutputTokens)
	}
	if rc.TotalTokens != 370 {
		t.Errorf("TotalTokens=%d, want 370 (350+20)", rc.TotalTokens)
	}
	if rc.FinishReason != "stop" {
		t.Errorf("FinishReason=%q, want stop (mapped from end_turn)", rc.FinishReason)
	}
	if rc.TokenSource != "provider" {
		t.Errorf("TokenSource=%q, want provider", rc.TokenSource)
	}
}

// Anthropic Claude 4+ vendor extras land on the non-streaming fast-path /
// passthrough route via ExtractUsage. SSE parser (sse_parsers.go
// anthropicChunkUsage) and adapter ParseResponse (chat/anthropic.go) already
// carry these — the gap was only ExtractUsage's usageData lacked the fields.
// Mirrors the same wire-key convention (anthropic_ephemeral_*, anthropic_
// web_search_requests, anthropic_container_use_input_tokens, service_tier).
func TestExtractUsage_Anthropic_Claude4VendorExtras(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{
		"id":"msg_c4","type":"message","role":"assistant","model":"claude-4",
		"stop_reason":"end_turn",
		"content":[{"type":"text","text":"hi"}],
		"usage":{
			"input_tokens":100,
			"output_tokens":50,
			"cache_creation_input_tokens":30,
			"cache_read_input_tokens":20,
			"cache_creation":{
				"ephemeral_5m_input_tokens":25,
				"ephemeral_1h_input_tokens":5
			},
			"server_tool_use":{"web_search_requests":3},
			"container_use_input_tokens":10,
			"service_tier":"priority"
		}
	}`)
	ExtractUsage(body, rc)

	// Core counts: Anthropic semantics sum fresh + cache_creation + cache_read.
	if rc.InputTokens != 150 {
		t.Errorf("InputTokens=%d, want 150 (100+30+20)", rc.InputTokens)
	}
	if rc.OutputTokens != 50 {
		t.Errorf("OutputTokens=%d, want 50", rc.OutputTokens)
	}
	if rc.TotalTokens != 200 {
		t.Errorf("TotalTokens=%d, want 200", rc.TotalTokens)
	}
	// Existing cache fields (regression guard).
	if rc.TokenExtra("cache_creation_input_tokens") != 30 {
		t.Errorf("cache_creation_input_tokens=%d, want 30", rc.TokenExtra("cache_creation_input_tokens"))
	}
	if rc.TokenExtra("cache_read_input_tokens") != 20 {
		t.Errorf("cache_read_input_tokens=%d, want 20", rc.TokenExtra("cache_read_input_tokens"))
	}
	// New Claude 4+ extras.
	if rc.TokenExtra("anthropic_ephemeral_5m_input_tokens") != 25 {
		t.Errorf("anthropic_ephemeral_5m_input_tokens=%d, want 25", rc.TokenExtra("anthropic_ephemeral_5m_input_tokens"))
	}
	if rc.TokenExtra("anthropic_ephemeral_1h_input_tokens") != 5 {
		t.Errorf("anthropic_ephemeral_1h_input_tokens=%d, want 5", rc.TokenExtra("anthropic_ephemeral_1h_input_tokens"))
	}
	if rc.TokenExtra("anthropic_web_search_requests") != 3 {
		t.Errorf("anthropic_web_search_requests=%d, want 3", rc.TokenExtra("anthropic_web_search_requests"))
	}
	if rc.TokenExtra("anthropic_container_use_input_tokens") != 10 {
		t.Errorf("anthropic_container_use_input_tokens=%d, want 10", rc.TokenExtra("anthropic_container_use_input_tokens"))
	}
	if got := rc.VendorExtras["service_tier"]; got != "priority" {
		t.Errorf("VendorExtras[service_tier]=%q, want priority", got)
	}
	if rc.TokenSource != "provider" {
		t.Errorf("TokenSource=%q, want provider", rc.TokenSource)
	}
	if rc.FinishReason != "stop" {
		t.Errorf("FinishReason=%q, want stop (mapped from end_turn)", rc.FinishReason)
	}
}

// DeepSeek OpenAI-compat returns prompt_cache_hit_tokens / prompt_cache_miss_tokens
// at top level of usage (not nested under details). Pass-through (2026-05-21).
func TestExtractUsage_DeepSeek_PopulatesCacheHitMiss(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{
		"choices":[{"finish_reason":"stop"}],
		"usage":{
			"prompt_tokens":100,
			"completion_tokens":30,
			"total_tokens":130,
			"prompt_cache_hit_tokens":70,
			"prompt_cache_miss_tokens":30
		}
	}`)
	ExtractUsage(body, rc)

	if rc.TokenExtra("prompt_cache_hit_tokens") != 70 {
		t.Errorf("prompt_cache_hit_tokens=%d, want 70", rc.TokenExtra("prompt_cache_hit_tokens"))
	}
	if rc.TokenExtra("prompt_cache_miss_tokens") != 30 {
		t.Errorf("prompt_cache_miss_tokens=%d, want 30", rc.TokenExtra("prompt_cache_miss_tokens"))
	}
}

// SSE final chunk (OpenAI stream_options.include_usage=true) carries the
// same detail fields. Same coverage as non-streaming path.
func TestExtractUsageFromSSELine_PopulatesCacheAndReasoning(t *testing.T) {
	rc := model.NewRequestContext(60000)
	line := []byte(`data: {"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150,"prompt_tokens_details":{"cached_tokens":40},"completion_tokens_details":{"reasoning_tokens":10}}}`)
	ExtractUsageFromSSELine(line, rc)

	if rc.TokenExtra("cached_tokens") != 40 {
		t.Errorf("cached_tokens=%d, want 40", rc.TokenExtra("cached_tokens"))
	}
	if rc.TokenExtra("reasoning_tokens") != 10 {
		t.Errorf("reasoning_tokens=%d, want 10", rc.TokenExtra("reasoning_tokens"))
	}
	if rc.TotalTokens != 150 {
		t.Errorf("TotalTokens=%d, want 150", rc.TotalTokens)
	}
}

// Kimi/Moonshot reports cached_tokens at TOP LEVEL of usage (not nested in
// prompt_tokens_details). Pass-through (2026-05-21): key matches the wire
// field name `cached_tokens` — same key OpenAI's nested cached_tokens uses,
// since both denote cache hit and a single key keeps billing simple.
func TestExtractUsage_Kimi_TopLevelCachedTokensPopulatesCacheHit(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{
		"choices":[{"finish_reason":"stop"}],
		"usage":{
			"prompt_tokens":100,
			"completion_tokens":50,
			"total_tokens":150,
			"cached_tokens":40
		}
	}`)
	ExtractUsage(body, rc)

	if rc.TokenExtra("cached_tokens") != 40 {
		t.Errorf("cached_tokens=%d, want 40 (Kimi top-level)", rc.TokenExtra("cached_tokens"))
	}
	if rc.InputTokens != 100 {
		t.Errorf("InputTokens=%d, want 100 (base extraction)", rc.InputTokens)
	}
}

// Same Kimi cached_tokens via SSE final chunk.
func TestExtractUsageFromSSELine_Kimi_TopLevelCachedTokens(t *testing.T) {
	rc := model.NewRequestContext(60000)
	line := []byte(`data: {"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150,"cached_tokens":40}}`)
	ExtractUsageFromSSELine(line, rc)

	if rc.TokenExtra("cached_tokens") != 40 {
		t.Errorf("cached_tokens=%d, want 40 (Kimi SSE top-level)", rc.TokenExtra("cached_tokens"))
	}
}

// Combined capabilities — pins that cache_hit + cache_write + cache_miss +
// reasoning all flow through together when a single upstream returns all
// four (DeepSeek-V3.x reasoning tier or any future "o-series + cache"
// stack). The point of this test is to lock the "independent if branches,
// not else-if chains" contract — adding else-if between non-aliased
// fields would silently regress this.
func TestExtractUsage_OpenAI_AllCapabilitiesCoexist(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{
		"choices":[{"finish_reason":"stop"}],
		"usage":{
			"prompt_tokens":100,
			"completion_tokens":80,
			"total_tokens":180,
			"prompt_tokens_details":{"cached_tokens":40},
			"completion_tokens_details":{"reasoning_tokens":30},
			"prompt_cache_miss_tokens":60
		}
	}`)
	ExtractUsage(body, rc)

	if rc.TokenExtra("cached_tokens") != 40 {
		t.Errorf("cached_tokens=%d, want 40", rc.TokenExtra("cached_tokens"))
	}
	if rc.TokenExtra("prompt_cache_miss_tokens") != 60 {
		t.Errorf("prompt_cache_miss_tokens=%d, want 60 (must coexist)", rc.TokenExtra("prompt_cache_miss_tokens"))
	}
	if rc.TokenExtra("reasoning_tokens") != 30 {
		t.Errorf("reasoning_tokens=%d, want 30 (must coexist with cache fields)", rc.TokenExtra("reasoning_tokens"))
	}
	if rc.InputTokens != 100 || rc.OutputTokens != 80 || rc.TotalTokens != 180 {
		t.Errorf("base counts wrong: input=%d output=%d total=%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

// OpenAI Predicted Outputs (gpt-4o predict-feature) reports
// accepted_prediction_tokens / rejected_prediction_tokens nested under
// completion_tokens_details. SSE parser (sse_parsers.go
// openAIStreamChunkUsage) already covered these — the gap was non-streaming
// fast-path / passthrough's usageData missing the fields.
func TestExtractUsage_OpenAI_PopulatesPredictedOutputs(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{
		"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}],
		"usage":{
			"prompt_tokens":100,
			"completion_tokens":50,
			"total_tokens":150,
			"completion_tokens_details":{
				"accepted_prediction_tokens":30,
				"rejected_prediction_tokens":5,
				"reasoning_tokens":8
			}
		}
	}`)
	ExtractUsage(body, rc)

	if rc.TokenExtra("openai_accepted_prediction_tokens") != 30 {
		t.Errorf("openai_accepted_prediction_tokens=%d, want 30", rc.TokenExtra("openai_accepted_prediction_tokens"))
	}
	if rc.TokenExtra("openai_rejected_prediction_tokens") != 5 {
		t.Errorf("openai_rejected_prediction_tokens=%d, want 5", rc.TokenExtra("openai_rejected_prediction_tokens"))
	}
	// reasoning_tokens regression guard — must still coexist with the new keys.
	if rc.TokenExtra("reasoning_tokens") != 8 {
		t.Errorf("reasoning_tokens=%d, want 8 (must coexist with predicted-outputs fields)", rc.TokenExtra("reasoning_tokens"))
	}
	if rc.InputTokens != 100 || rc.OutputTokens != 50 || rc.TotalTokens != 150 {
		t.Errorf("base counts regressed: in=%d out=%d total=%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

// BUG-12 (2026-05-21): Audio tokens (OpenAI multimodal in/out audio) and
// Gemini cachedContentTokenCount were dropped — StandardUsage has the audio
// fields on the input/output details structs but rc/UsageEvent never carried
// them, and Gemini context cache had no parser. These tests pin the wire
// shape → rc → UsageEvent mapping for both gaps.

// OpenAI: prompt_tokens_details.audio_tokens (input audio,
// e.g. realtime/gpt-4o-audio whisper-in) + completion_tokens_details.audio_tokens
// (output TTS audio). Independent of cache/reasoning capability.
func TestExtractUsage_OpenAI_PopulatesAudioTokens(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{
		"choices":[{"finish_reason":"stop"}],
		"usage":{
			"prompt_tokens":1000,
			"completion_tokens":500,
			"total_tokens":1500,
			"prompt_tokens_details":{"cached_tokens":200,"audio_tokens":300},
			"completion_tokens_details":{"reasoning_tokens":100,"audio_tokens":150}
		}
	}`)
	ExtractUsage(body, rc)

	if rc.TokenExtra("prompt_audio_tokens") != 300 {
		t.Errorf("prompt_audio_tokens=%d, want 300", rc.TokenExtra("prompt_audio_tokens"))
	}
	if rc.TokenExtra("completion_audio_tokens") != 150 {
		t.Errorf("completion_audio_tokens=%d, want 150", rc.TokenExtra("completion_audio_tokens"))
	}
	// Other capabilities must still coexist (regression check).
	if rc.TokenExtra("cached_tokens") != 200 || rc.TokenExtra("reasoning_tokens") != 100 {
		t.Errorf("cache/reasoning regressed: cached_tokens=%d reasoning=%d", rc.TokenExtra("cached_tokens"), rc.TokenExtra("reasoning_tokens"))
	}
}

// Gemini context cache: cachedContentTokenCount preserved AS-IS on the wire
// (camelCase, matching the Gemini API field name). Billing is responsible
// for mapping Gemini's cache dimension to its tariff.
func TestExtractUsage_Gemini_PopulatesCacheHitFromCachedContentTokenCount(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{
		"candidates":[{"finishReason":"STOP"}],
		"usageMetadata":{
			"promptTokenCount":1000,
			"candidatesTokenCount":200,
			"cachedContentTokenCount":750,
			"totalTokenCount":1200
		}
	}`)
	ExtractUsage(body, rc)

	if rc.TokenExtra("cachedContentTokenCount") != 750 {
		t.Errorf("cachedContentTokenCount=%d, want 750", rc.TokenExtra("cachedContentTokenCount"))
	}
	if rc.InputTokens != 1000 || rc.OutputTokens != 200 || rc.TotalTokens != 1200 {
		t.Errorf("base counts regressed: in=%d out=%d total=%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

// Gemini SSE final chunk also carries cachedContentTokenCount.
func TestExtractUsageFromSSELine_Gemini_PopulatesCacheHit(t *testing.T) {
	rc := model.NewRequestContext(60000)
	line := []byte(`data: {"candidates":[],"usageMetadata":{"promptTokenCount":50,"candidatesTokenCount":30,"cachedContentTokenCount":40,"totalTokenCount":80}}`)
	ExtractUsageFromSSELine(line, rc)

	if rc.TokenExtra("cachedContentTokenCount") != 40 {
		t.Errorf("cachedContentTokenCount=%d, want 40 (Gemini SSE pass-through)", rc.TokenExtra("cachedContentTokenCount"))
	}
}

// SSE final chunk Anthropic-style message_delta event with cache usage.
func TestExtractUsageFromSSELine_Anthropic_PopulatesCache(t *testing.T) {
	rc := model.NewRequestContext(60000)
	line := []byte(`data: {"usage":{"input_tokens":50,"output_tokens":20,"cache_creation_input_tokens":100,"cache_read_input_tokens":200}}`)
	ExtractUsageFromSSELine(line, rc)

	if rc.TokenExtra("cache_read_input_tokens") != 200 {
		t.Errorf("cache_read_input_tokens=%d, want 200", rc.TokenExtra("cache_read_input_tokens"))
	}
	if rc.TokenExtra("cache_creation_input_tokens") != 100 {
		t.Errorf("cache_creation_input_tokens=%d, want 100", rc.TokenExtra("cache_creation_input_tokens"))
	}
	if rc.InputTokens != 350 {
		t.Errorf("InputTokens=%d, want 350 (Anthropic sum: 50+100+200)", rc.InputTokens)
	}
}

// P0 #86 (2026-05-21): Gemini modality breakdown + toolUsePromptTokenCount
// + modelVersion 全部进 rc.TokenExtras / VendorExtras 作为 vendor-raw key.
// promptTokensDetails / candidatesTokensDetails 是 array of {modality,
// tokenCount},gateway flatten 成 gemini_modality_text_tokens 等扁平 key.
func TestExtractUsage_Gemini_P0_ModalityToolModelVersion(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{
		"candidates":[{"finishReason":"STOP"}],
		"modelVersion":"gemini-2.5-pro-001",
		"usageMetadata":{
			"promptTokenCount":2152,
			"candidatesTokenCount":710,
			"totalTokenCount":3342,
			"thoughtsTokenCount":200,
			"cachedContentTokenCount":800,
			"toolUsePromptTokenCount":280,
			"promptTokensDetails":[
				{"modality":"TEXT","tokenCount":1200},
				{"modality":"IMAGE","tokenCount":472}
			],
			"candidatesTokensDetails":[
				{"modality":"TEXT","tokenCount":710}
			]
		}
	}`)
	ExtractUsage(body, rc)

	if got := rc.TokenExtras["gemini_modality_text_tokens"]; got != 1200 {
		t.Errorf("modality_text=%d, want 1200", got)
	}
	if got := rc.TokenExtras["gemini_modality_image_tokens"]; got != 472 {
		t.Errorf("modality_image=%d, want 472", got)
	}
	if got := rc.TokenExtras["gemini_candidate_modality_text_tokens"]; got != 710 {
		t.Errorf("candidate_modality_text=%d, want 710", got)
	}
	if got := rc.TokenExtras["gemini_tool_use_prompt_token_count"]; got != 280 {
		t.Errorf("tool_use_prompt_token_count=%d, want 280", got)
	}
	if got := rc.TokenExtras["toolUsePromptTokenCount"]; got != 280 {
		t.Errorf("toolUsePromptTokenCount=%d, want 280", got)
	}
	// new-api settlement: prompt includes toolUse; completion includes thoughts.
	if rc.InputTokens != 2152+280 {
		t.Errorf("InputTokens=%d, want %d (prompt+toolUse)", rc.InputTokens, 2152+280)
	}
	if rc.OutputTokens != 710+200 {
		t.Errorf("OutputTokens=%d, want %d (candidates+thoughts)", rc.OutputTokens, 710+200)
	}
	if rc.TotalTokens != 3342 {
		t.Errorf("TotalTokens=%d, want 3342", rc.TotalTokens)
	}
	if rc.InputTokens+rc.OutputTokens != rc.TotalTokens {
		t.Errorf("prompt+completion (%d) != total (%d)", rc.InputTokens+rc.OutputTokens, rc.TotalTokens)
	}
	if got := responseDispositionFor(rc, "$.usageMetadata.toolUsePromptTokenCount"); got == nil ||
		got.Action != model.FieldActionPreserved ||
		got.Feature != "vendor_extra" ||
		got.Param != "gemini_tool_use_prompt_token_count" {
		t.Fatalf("missing vendor extra disposition for toolUsePromptTokenCount: %+v", rc.FieldDispositions)
	}
	if got := rc.VendorExtras["model_version"]; got != "gemini-2.5-pro-001" {
		t.Errorf("VendorExtras[model_version]=%q, want gemini-2.5-pro-001", got)
	}
	if got := responseDispositionFor(rc, "$.modelVersion"); got == nil ||
		got.Action != model.FieldActionPreserved ||
		got.Feature != "vendor_extra" ||
		got.Reason != "usage_vendor_extra_preserve" ||
		got.Param != "model_version" {
		t.Fatalf("missing vendor extra disposition for modelVersion: %+v", rc.FieldDispositions)
	}
	// 验 base 字段没 regress(pass-through: Gemini wire 字段名原样保留)
	if rc.TokenExtra("cachedContentTokenCount") != 800 {
		t.Errorf("cachedContentTokenCount=%d, want 800", rc.TokenExtra("cachedContentTokenCount"))
	}
	if rc.TokenExtra("thoughtsTokenCount") != 200 {
		t.Errorf("thoughtsTokenCount=%d, want 200", rc.TokenExtra("thoughtsTokenCount"))
	}
}

// P1 (2026-05-22): forward-compat unknown-key passthrough on apply().
// Before this fix usage_extractor.go::apply() was a strict whitelist —
// new vendor fields (Anthropic adding new_cache_layer_input_tokens etc.)
// would silently drop until we updated apply() manually. With P1, any
// numeric key not in knownUsageKeys lands in rc.TokenExtras under its
// vendor-original name, any string key lands in rc.VendorExtras. Same
// "vendor wire key preserved AS-IS" convention BUG-16 already established
// for known fields.

// Baseline: only basic 3 fields → no extras. Pins that the unknown-key
// passthrough doesn't fabricate entries when upstream sent nothing extra.
func TestExtractUsage_UnknownPassthrough_BasicOnly_NoExtras(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)
	ExtractUsage(body, rc)

	if len(rc.TokenExtras) != 0 {
		t.Errorf("expected zero extras for basic-only usage, got %+v", rc.TokenExtras)
	}
	if len(rc.VendorExtras) != 0 {
		t.Errorf("expected zero vendor_extras for basic-only usage, got %+v", rc.VendorExtras)
	}
}

// Core scenario: unknown numeric field → TokenExtras with original key.
func TestExtractUsage_UnknownPassthrough_NumericFieldGoesToTokenExtras(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30,"mystery_field":42,"another_new_count":7}}`)
	ExtractUsage(body, rc)

	if got := rc.TokenExtra("mystery_field"); got != 42 {
		t.Errorf("mystery_field=%d, want 42", got)
	}
	if got := rc.TokenExtra("another_new_count"); got != 7 {
		t.Errorf("another_new_count=%d, want 7", got)
	}
	if got := responseDispositionFor(rc, "$.usage.mystery_field"); got == nil ||
		got.Action != model.FieldActionPreserved ||
		got.Feature != "vendor_extra" ||
		got.Reason != "usage_vendor_extra_preserve" ||
		got.Param != "mystery_field" {
		t.Fatalf("missing vendor extra disposition for mystery_field: %+v", rc.FieldDispositions)
	}
}

// Unknown string field → VendorExtras.
func TestExtractUsage_UnknownPassthrough_StringFieldGoesToVendorExtras(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30,"experiment_id":"exp-42","tier_label":"priority-plus"}}`)
	ExtractUsage(body, rc)

	if got := rc.VendorExtras["experiment_id"]; got != "exp-42" {
		t.Errorf("experiment_id=%q, want exp-42", got)
	}
	if got := rc.VendorExtras["tier_label"]; got != "priority-plus" {
		t.Errorf("tier_label=%q, want priority-plus", got)
	}
	if got := responseDispositionFor(rc, "$.usage.experiment_id"); got == nil ||
		got.Action != model.FieldActionPreserved ||
		got.Feature != "vendor_extra" ||
		got.Reason != "usage_vendor_extra_preserve" ||
		got.Param != "experiment_id" {
		t.Fatalf("missing vendor extra disposition for experiment_id: %+v", rc.FieldDispositions)
	}
}

// Zero / negative / null / empty string are all skipped — no entry created.
func TestExtractUsage_UnknownPassthrough_ZeroAndNegativeAndNullSkipped(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30,"zero_field":0,"negative_field":-5,"null_field":null,"empty_string":""}}`)
	ExtractUsage(body, rc)

	for _, k := range []string{"zero_field", "negative_field", "null_field"} {
		if _, exists := rc.TokenExtras[k]; exists {
			t.Errorf("TokenExtras should not contain %q, got %v", k, rc.TokenExtras[k])
		}
	}
	if _, exists := rc.VendorExtras["empty_string"]; exists {
		t.Errorf("VendorExtras should not contain empty_string, got %q", rc.VendorExtras["empty_string"])
	}
	if got := responseDispositionFor(rc, "$.usage.zero_field"); got == nil || got.Action != model.FieldActionIgnored || got.Reason != "usage_vendor_extra_non_positive" {
		t.Fatalf("missing ignored disposition for zero_field: %+v", rc.FieldDispositions)
	}
	if got := responseDispositionFor(rc, "$.usage.null_field"); got == nil || got.Action != model.FieldActionUnknownUnmapped || got.Reason != "usage_vendor_extra_null" {
		t.Fatalf("missing unknown_unmapped disposition for null_field: %+v", rc.FieldDispositions)
	}
	if got := responseDispositionFor(rc, "$.usage.empty_string"); got == nil || got.Action != model.FieldActionIgnored || got.Reason != "usage_vendor_extra_empty_string" {
		t.Fatalf("missing ignored disposition for empty_string: %+v", rc.FieldDispositions)
	}
}

// Unknown nested object / array → skipped (don't recurse).
func TestExtractUsage_UnknownPassthrough_NestedObjectAndArraySkipped(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30,"nested_obj":{"inner":42},"array_field":[1,2,3]}}`)
	ExtractUsage(body, rc)

	if _, exists := rc.TokenExtras["nested_obj"]; exists {
		t.Errorf("nested object should not land in TokenExtras")
	}
	if _, exists := rc.TokenExtras["inner"]; exists {
		t.Errorf("inner field of nested object must not be flattened into TokenExtras")
	}
	if _, exists := rc.TokenExtras["array_field"]; exists {
		t.Errorf("array field should not land in TokenExtras")
	}
	if got := responseDispositionFor(rc, "$.usage.nested_obj"); got == nil || got.Action != model.FieldActionUnknownUnmapped || got.Reason != "usage_vendor_extra_object" {
		t.Fatalf("missing object disposition for nested_obj: %+v", rc.FieldDispositions)
	}
	if got := responseDispositionFor(rc, "$.usage.array_field"); got == nil || got.Action != model.FieldActionUnknownUnmapped || got.Reason != "usage_vendor_extra_array" {
		t.Fatalf("missing array disposition for array_field: %+v", rc.FieldDispositions)
	}
}

// Known whitelist field (e.g. cached_tokens) must NOT be double-pushed by
// the unknown-key fallback. The explicit handler already wrote it; the
// generic loop must skip.
func TestExtractUsage_UnknownPassthrough_KnownFieldsNotDoublePushed(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150,"cached_tokens":40}}`)
	ExtractUsage(body, rc)

	// Known field already handled by explicit branch — unknown-pass must
	// not duplicate or override (the value should stay 40, not double).
	if got := rc.TokenExtra("cached_tokens"); got != 40 {
		t.Errorf("cached_tokens=%d, want 40 (must not double-push via unknown fallback)", got)
	}
	// Only one known extra → TokenExtras has exactly 1 entry.
	if len(rc.TokenExtras) != 1 {
		t.Errorf("expected exactly 1 entry in TokenExtras, got %d: %+v", len(rc.TokenExtras), rc.TokenExtras)
	}
}

// Excessively long key names (> 50 chars) skipped to prevent upstream
// from polluting the event with arbitrary identifiers (debug ids etc.).
func TestExtractUsage_UnknownPassthrough_LongKeyNameSkipped(t *testing.T) {
	rc := model.NewRequestContext(60000)
	longKey := "this_is_an_excessively_long_field_name_far_beyond_normal_vendor_convention"
	body := []byte(`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30,"` + longKey + `":42}}`)
	ExtractUsage(body, rc)

	if _, exists := rc.TokenExtras[longKey]; exists {
		t.Errorf("key longer than 50 chars must be skipped, got entry: %d", rc.TokenExtras[longKey])
	}
	if got := responseDispositionFor(rc, "$.usage.<oversized_key>"); got == nil || got.Action != model.FieldActionUnknownUnmapped || got.Reason != "usage_vendor_extra_key_oversized" {
		t.Fatalf("missing oversized-key disposition: %+v", rc.FieldDispositions)
	}
}

// SSE final-chunk path same coverage — ExtractUsageFromSSELine must also
// capture unknown vendor fields so streaming responses don't lose them.
func TestExtractUsageFromSSELine_UnknownPassthrough_CapturesNewFields(t *testing.T) {
	rc := model.NewRequestContext(60000)
	line := []byte(`data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30,"mystery_field":42,"experiment_id":"sse-exp"}}`)
	ExtractUsageFromSSELine(line, rc)

	if got := rc.TokenExtra("mystery_field"); got != 42 {
		t.Errorf("SSE: mystery_field=%d, want 42", got)
	}
	if got := rc.VendorExtras["experiment_id"]; got != "sse-exp" {
		t.Errorf("SSE: experiment_id=%q, want sse-exp", got)
	}
}

// Gemini usageMetadata path: same forward-compat for Gemini-shaped events.
// Gemini's known fields are different from OpenAI's so this lives on its
// own known set internally.
func TestExtractUsage_Gemini_UnknownPassthrough_UsageMetadata(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`{
		"candidates":[{"finishReason":"STOP"}],
		"usageMetadata":{
			"promptTokenCount":100,
			"candidatesTokenCount":50,
			"totalTokenCount":150,
			"newGeminiField":99,
			"experimentLabel":"alpha-2"
		}
	}`)
	ExtractUsage(body, rc)

	if got := rc.TokenExtra("newGeminiField"); got != 99 {
		t.Errorf("Gemini: newGeminiField=%d, want 99", got)
	}
	if got := rc.VendorExtras["experimentLabel"]; got != "alpha-2" {
		t.Errorf("Gemini: experimentLabel=%q, want alpha-2", got)
	}
}

// ADR-0013: image generation responses bill per produced image (data[] length),
// NOT per token. The image branch in ExtractUsage must write the count into
// rc.TokenExtras["image_count"], set TokenSource="image_count", and never let
// the body fall into the token byte/4 estimator that would invent fake tokens.

func TestExtractUsage_Image_CountsDataArrayLength(t *testing.T) {
	rc := &model.RequestContext{
		RequestedImageSize:    "1024x1024",
		RequestedImageQuality: "high",
	}
	rc.Capability = model.CapabilityImageGeneration
	body := []byte(`{"created":1700000000,"data":[{"b64_json":"x","size":"1024x1024"},{"b64_json":"y","size":"1024x1024"}]}`)

	ExtractUsage(body, rc)

	if got := rc.TokenExtra("image_count"); got != 2 {
		t.Fatalf("image_count=%d, want 2", got)
	}
	if rc.TokenSource != "image_count" {
		t.Errorf("TokenSource=%q, want image_count", rc.TokenSource)
	}
	if got := rc.VendorExtras["requested_size"]; got != "1024x1024" {
		t.Errorf("requested_size=%q, want 1024x1024", got)
	}
	if got := rc.VendorExtras["requested_quality"]; got != "high" {
		t.Errorf("requested_quality=%q, want high", got)
	}
	if got := rc.VendorExtras["effective_size"]; got != "1024x1024" {
		t.Errorf("effective_size=%q, want 1024x1024", got)
	}
	// Token counters must NOT be polluted by the image branch.
	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 {
		t.Errorf("token counters polluted: in=%d out=%d total=%d, want all 0",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

func TestExtractUsage_Image_URLVariantCounted(t *testing.T) {
	rc := &model.RequestContext{}
	rc.Capability = model.CapabilityImageGeneration
	body := []byte(`{"created":1700000000,"data":[{"url":"https://a"},{"url":"https://b"},{"url":"https://c"}]}`)

	ExtractUsage(body, rc)

	if got := rc.TokenExtra("image_count"); got != 3 {
		t.Fatalf("image_count=%d, want 3", got)
	}
	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 {
		t.Errorf("token counters polluted: in=%d out=%d total=%d, want all 0",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

func TestExtractUsage_Image_DoesNotFabricateEffectiveSize(t *testing.T) {
	rc := &model.RequestContext{
		Capability:            model.CapabilityImageGeneration,
		RequestedImageSize:    "1024x1024",
		RequestedImageQuality: "standard",
	}
	body := []byte(`{"created":1700000000,"data":[{"b64_json":"x"}]}`)

	ExtractUsage(body, rc)

	if got := rc.VendorExtras["requested_size"]; got != "1024x1024" {
		t.Errorf("requested_size=%q, want 1024x1024", got)
	}
	if got := rc.VendorExtras["requested_quality"]; got != "standard" {
		t.Errorf("requested_quality=%q, want standard", got)
	}
	if _, ok := rc.VendorExtras["effective_size"]; ok {
		t.Errorf("effective_size must be absent when upstream data[] omits size: %#v", rc.VendorExtras)
	}
}

func TestExtractUsage_Image_NoDataFallsBackToOne(t *testing.T) {
	rc := &model.RequestContext{}
	rc.Capability = model.CapabilityImageGeneration
	body := []byte(`{"created":1700000000}`) // no data[]

	ExtractUsage(body, rc)

	if got := rc.TokenExtra("image_count"); got != 1 {
		t.Fatalf("image_count=%d, want fallback 1", got)
	}
	if rc.TokenSource != "image_count" {
		t.Errorf("TokenSource=%q, want image_count", rc.TokenSource)
	}
	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 {
		t.Errorf("token counters polluted: in=%d out=%d total=%d, want all 0",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

func TestExtractUsage_Image_EmptyDataFallsBackToOne(t *testing.T) {
	rc := &model.RequestContext{}
	rc.Capability = model.CapabilityImageGeneration
	body := []byte(`{"created":1700000000,"data":[]}`)

	ExtractUsage(body, rc)

	if got := rc.TokenExtra("image_count"); got != 1 {
		t.Fatalf("image_count=%d, want fallback 1 for empty data", got)
	}
}

func TestExtractUsage_Image_UnparseableBodyDoesNotPanicAndFallsBack(t *testing.T) {
	rc := &model.RequestContext{}
	rc.Capability = model.CapabilityImageGeneration
	body := []byte(`not json at all {{{`)

	ExtractUsage(body, rc) // must not panic

	if got := rc.TokenExtra("image_count"); got != 1 {
		t.Fatalf("image_count=%d, want fallback 1 on unparseable body", got)
	}
	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 {
		t.Errorf("token counters polluted on bad body: in=%d out=%d total=%d, want all 0",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

// Regression: non-image (chat) responses are untouched by the image branch.
func TestExtractUsage_NonImage_ChatUnaffectedByImageBranch(t *testing.T) {
	rc := &model.RequestContext{}
	// Capability deliberately not image_generation.
	rc.Capability = "chat"
	body := []byte(`{"choices":[{"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":5,"completion_tokens":10,"total_tokens":15}}`)

	ExtractUsage(body, rc)

	if rc.InputTokens != 5 || rc.OutputTokens != 10 || rc.TotalTokens != 15 {
		t.Errorf("chat usage broken: in=%d out=%d total=%d, want 5/10/15",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "provider" {
		t.Errorf("chat TokenSource=%q, want provider", rc.TokenSource)
	}
	if got := rc.TokenExtra("image_count"); got != 0 {
		t.Errorf("chat response should not set image_count, got %d", got)
	}
}
