package upstream

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestRecoverOpenAIUsageFromSecondLastFrame(t *testing.T) {
	rc := model.NewRequestContext(60000)
	prev := []byte(`{"choices":[{"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150}}`)
	last := []byte(`{"choices":[{"delta":{}}]}`)

	ok := recoverOpenAIUsageFromSecondLastFrame(rc, string(bindingspec.OutboundOpenAI), last, prev)
	if !ok {
		t.Fatal("expected second-last recovery")
	}
	if rc.TokenSource != "provider" {
		t.Fatalf("TokenSource=%q, want provider", rc.TokenSource)
	}
	if rc.InputTokens != 100 || rc.OutputTokens != 50 || rc.TotalTokens != 150 {
		t.Fatalf("tokens=%d/%d/%d, want 100/50/150", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

func TestRecoverOpenAIUsageFromSecondLastFrame_SkipsWhenLastSettleable(t *testing.T) {
	rc := model.NewRequestContext(60000)
	prev := []byte(`{"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}`)
	last := []byte(`{"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150}}`)
	parseOpenAIStreamChunk(last, rc)

	ok := recoverOpenAIUsageFromSecondLastFrame(rc, string(bindingspec.OutboundOpenAI), last, prev)
	if ok {
		t.Fatal("must not recover when last frame is already settleable")
	}
	if rc.InputTokens != 100 {
		t.Fatalf("InputTokens=%d, want 100 from last frame", rc.InputTokens)
	}
}

func TestOpenAIDataHasSettleableUsage(t *testing.T) {
	if openAIDataHasSettleableUsage([]byte(`[DONE]`)) {
		t.Fatal("[DONE] must not be settleable")
	}
	if openAIDataHasSettleableUsage([]byte(`{"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`)) {
		t.Fatal("all-zero usage must not be settleable")
	}
	if !openAIDataHasSettleableUsage([]byte(`{"usage":{"prompt_tokens":1,"total_tokens":1}}`)) {
		t.Fatal("prompt+total should be settleable")
	}
}
