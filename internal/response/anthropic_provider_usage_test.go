package response

import (
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

type providerUsageTerminalCapture struct {
	usage []*model.UsageEvent
}

func (c *providerUsageTerminalCapture) EmitUsage(event *model.UsageEvent) {
	c.usage = append(c.usage, event)
}
func (*providerUsageTerminalCapture) EmitOps(*model.OpsEvent)         {}
func (*providerUsageTerminalCapture) EmitRequest(*model.RequestEvent) {}

func TestExtractUsage_AnthropicPresenceAwareComplete(t *testing.T) {
	rc := model.NewRequestContext(1_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ExecutedOutboundProtocol = "anthropic"

	ExtractUsage([]byte(`{
		"id":"msg-1",
		"content":[{"type":"text","text":"ok"}],
		"usage":{"input_tokens":250,"output_tokens":165,"cache_read_input_tokens":140352,"cache_creation_input_tokens":0}
	}`), rc)

	if rc.ProviderUsage == nil || !rc.ProviderUsage.ProviderUsageComplete {
		t.Fatalf("provider usage=%+v, want complete", rc.ProviderUsage)
	}
	if rc.InputTokens != 140602 || rc.OutputTokens != 165 || rc.TotalTokens != 140767 || rc.TokenSource != "provider" {
		t.Fatalf("tokens=%d/%d/%d source=%q", rc.InputTokens, rc.OutputTokens, rc.TotalTokens, rc.TokenSource)
	}
}

func TestExtractUsage_AnthropicMissingInputFallsBackButRetainsPartialEvidence(t *testing.T) {
	rc := model.NewRequestContext(1_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ExecutedOutboundProtocol = "anthropic"
	rc.BodySize = 80

	ExtractUsage([]byte(`{
		"id":"msg-1",
		"content":[{"type":"text","text":"ok"}],
		"usage":{"output_tokens":10,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}
	}`), rc)

	if rc.ProviderUsage == nil || rc.ProviderUsage.ProviderUsageComplete || rc.ProviderUsage.InputTokensReported {
		t.Fatalf("provider usage=%+v, want partial with missing input", rc.ProviderUsage)
	}
	if rc.TokenSource == "provider" {
		t.Fatalf("partial usage was marked provider: tokens=%d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

func TestApplyUsageToRequestContext_CopiesAdapterProviderSnapshot(t *testing.T) {
	rc := model.NewRequestContext(1_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	snapshot := &model.ProviderUsageSnapshot{
		OutboundProtocol:                 "anthropic",
		Source:                           model.UsageEvidenceSourceProviderResponse,
		ProviderUsageComplete:            true,
		InputTokens:                      3,
		OutputTokens:                     2,
		CacheReadInputTokens:             5,
		CacheCreationInputTokens:         0,
		PromptTokens:                     8,
		TotalTokens:                      10,
		InputTokensReported:              true,
		OutputTokensReported:             true,
		CacheReadInputTokensReported:     true,
		CacheCreationInputTokensReported: true,
	}
	usage := model.StandardUsage{
		PromptTokens: 8, CompletionTokens: 2, TotalTokens: 10,
		ProviderUsage: snapshot,
	}

	applyUsageToRequestContext(rc, usage)
	if rc.TokenSource != "provider" || rc.InputTokenSource != "provider" || rc.OutputTokenSource != "provider" {
		t.Fatalf("provider usage must stamp field sources: token=%q in=%q out=%q",
			rc.TokenSource, rc.InputTokenSource, rc.OutputTokenSource)
	}
	if rc.ProviderUsage == nil || rc.ProviderUsage == snapshot {
		t.Fatalf("provider snapshot must be copied independently: got=%p source=%p", rc.ProviderUsage, snapshot)
	}
	if rc.ProviderUsage.Hash() != snapshot.Hash() {
		t.Fatalf("copied snapshot differs: got=%+v want=%+v", rc.ProviderUsage, snapshot)
	}
}

func TestAnthropicExplicitAllZeroUsageFastAndAdapterPathsAgreeOnProviderNoCharge(t *testing.T) {
	raw := []byte(`{
		"id":"msg-zero",
		"type":"message",
		"content":[],
		"stop_reason":"end_turn",
		"usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}
	}`)

	fastRC := model.NewRequestContext(1_000)
	t.Cleanup(func() { model.ReleaseRequestContext(fastRC) })
	fastRC.ExecutedOutboundProtocol = "anthropic"
	ExtractUsage(raw, fastRC)

	stdResp, err := chat.NewAnthropic().ParseResponse(raw)
	if err != nil {
		t.Fatalf("adapter ParseResponse: %v", err)
	}
	adapterRC := model.NewRequestContext(1_000)
	t.Cleanup(func() { model.ReleaseRequestContext(adapterRC) })
	applyUsageToRequestContext(adapterRC, stdResp.Usage)

	for name, rc := range map[string]*model.RequestContext{"fast": fastRC, "adapter": adapterRC} {
		if rc.ProviderUsage == nil || !rc.ProviderUsage.ProviderUsageComplete ||
			!rc.ProviderUsage.InputTokensReported || !rc.ProviderUsage.OutputTokensReported ||
			!rc.ProviderUsage.CacheReadInputTokensReported || !rc.ProviderUsage.CacheCreationInputTokensReported {
			t.Fatalf("%s provider snapshot=%+v, want authoritative four-dimensional zero", name, rc.ProviderUsage)
		}
		if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 || rc.TokenSource != "provider" {
			t.Fatalf("%s tokens=%d/%d/%d source=%q, want provider NO_CHARGE", name,
				rc.InputTokens, rc.OutputTokens, rc.TotalTokens, rc.TokenSource)
		}
	}
	if fastRC.ProviderUsage.Hash() != adapterRC.ProviderUsage.Hash() {
		t.Fatalf("fast/adapter provider fingerprints differ: %q vs %q",
			fastRC.ProviderUsage.Hash(), adapterRC.ProviderUsage.Hash())
	}
}

func TestAnthropicMissingInputAllZeroStillEmitsPartialEvidenceFastAndAdapter(t *testing.T) {
	raw := []byte(`{
		"id":"msg-partial-zero",
		"type":"message",
		"content":[],
		"stop_reason":"end_turn",
		"usage":{"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}
	}`)

	fastRC := model.NewRequestContext(1_000)
	t.Cleanup(func() { model.ReleaseRequestContext(fastRC) })
	fastRC.ExecutedOutboundProtocol = "anthropic"
	ExtractUsage(raw, fastRC)

	stdResp, err := chat.NewAnthropic().ParseResponse(raw)
	if err != nil {
		t.Fatalf("adapter ParseResponse: %v", err)
	}
	adapterRC := model.NewRequestContext(1_000)
	t.Cleanup(func() { model.ReleaseRequestContext(adapterRC) })
	adapterRC.ExecutedOutboundProtocol = "anthropic"
	applyUsageToRequestContext(adapterRC, stdResp.Usage)

	wantDimensions := []string{"output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"}
	for name, rc := range map[string]*model.RequestContext{"fast": fastRC, "adapter": adapterRC} {
		rc.RequestID = "req-" + name + "-partial-zero"
		rc.StartTime = time.Now()
		rc.StatusCode = 200
		emitter := &providerUsageTerminalCapture{}
		observe.EmitTerminalFacts(emitter, rc, "settled")
		if len(emitter.usage) != 1 {
			t.Fatalf("%s partial provider presence emitted %d UsageEvents, want 1", name, len(emitter.usage))
		}
		event := emitter.usage[0]
		if event.UsageEvidence == nil || event.UsageEvidence.Status != model.UsageEvidenceStatusPartial ||
			!equalResponseStrings(event.UsageEvidence.DimensionsPresent, wantDimensions) ||
			event.ProviderReconciliationRequired == nil || !*event.ProviderReconciliationRequired {
			t.Fatalf("%s partial-zero evidence=%+v reconciliation=%v", name,
				event.UsageEvidence, event.ProviderReconciliationRequired)
		}
		if event.PromptTokens != 0 || event.CompletionTokens != 0 || event.TotalTokens != 0 {
			t.Fatalf("%s partial-zero core=%d/%d/%d", name,
				event.PromptTokens, event.CompletionTokens, event.TotalTokens)
		}
	}
}

func equalResponseStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}
