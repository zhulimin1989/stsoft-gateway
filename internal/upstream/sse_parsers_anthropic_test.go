package upstream

import (
	"fmt"
	"math"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

func TestSelectStreamParser_AnthropicMessageDeltaUsesFinalInputTokens(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	parser := selectStreamParser(bindingspec.OutboundAnthropic)

	parser([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":0,"output_tokens":0}}
	}`), rc)
	parser([]byte(`{
		"type":"message_delta",
		"delta":{"stop_reason":"end_turn"},
		"usage":{"input_tokens":250,"cache_read_input_tokens":140352,"output_tokens":165}
	}`), rc)

	if rc.InputTokens != 140602 {
		t.Fatalf("InputTokens=%d, want 140602 (fresh 250 + cache read 140352)", rc.InputTokens)
	}
	if rc.OutputTokens != 165 {
		t.Fatalf("OutputTokens=%d, want 165", rc.OutputTokens)
	}
	if rc.TotalTokens != 140767 {
		t.Fatalf("TotalTokens=%d, want 140767", rc.TotalTokens)
	}
	if got := rc.TokenExtra("cache_read_input_tokens"); got != 140352 {
		t.Fatalf("cache_read_input_tokens=%d, want 140352", got)
	}
	if rc.TokenSource != "provider" {
		t.Fatalf("TokenSource=%q, want provider", rc.TokenSource)
	}
	if rc.ProviderUsage == nil || !rc.ProviderUsage.InputTokensReported || rc.ProviderUsage.InputTokens != 250 {
		t.Fatalf("provider terminal input presence/value lost: snapshot=%+v", rc.ProviderUsage)
	}

	event := observe.BuildUsageEvent(rc)
	if event.PromptTokens != 140602 || event.CompletionTokens != 165 || event.TotalTokens != 140767 {
		t.Fatalf("UsageEvent tokens=%d/%d/%d, want 140602/165/140767",
			event.PromptTokens, event.CompletionTokens, event.TotalTokens)
	}
}

func TestParseAnthropicStreamChunk_MessageStartCapturesResponseIDSeparately(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.UpstreamRequestID = "http-request-id"

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"id":"msg_provider_123","usage":{"input_tokens":10,"output_tokens":0}}
	}`), rc)

	if rc.ResponseID != "msg_provider_123" {
		t.Fatalf("ResponseID=%q, want message_start.message.id", rc.ResponseID)
	}
	if rc.UpstreamRequestID != "http-request-id" {
		t.Fatalf("UpstreamRequestID=%q, message.id must not overwrite the HTTP request id", rc.UpstreamRequestID)
	}
}

func TestParseAnthropicStreamChunk_MessageDeltaUsesLargeFinalInputTokens(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":0,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"delta":{"stop_reason":"end_turn"},
		"usage":{"input_tokens":59195,"cache_read_input_tokens":17408,"output_tokens":62}
	}`), rc)

	if rc.InputTokens != 76603 {
		t.Fatalf("InputTokens=%d, want 76603 (fresh 59195 + cache read 17408)", rc.InputTokens)
	}
	if rc.TotalTokens != 76665 {
		t.Fatalf("TotalTokens=%d, want 76665", rc.TotalTokens)
	}
}

func TestParseAnthropicStreamChunk_ContextWindowExceededRetainsExplicitZeroOutput(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ExecutedOutboundProtocol = bindingspec.OutboundAnthropic

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":1362934,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"delta":{"stop_reason":"model_context_window_exceeded"},
		"usage":{"input_tokens":1362934}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{"type":"message_stop"}`), rc)
	applyStreamedTokenFallback(rc)

	if rc.InputTokens != 1362934 || rc.OutputTokens != 0 || rc.TotalTokens != 1362934 {
		t.Fatalf("tokens=%d/%d/%d, want provider usage 1362934/0/1362934",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "provider" {
		t.Fatalf("TokenSource=%q, want provider for context-window terminal zero output", rc.TokenSource)
	}
	if rc.ProviderUsage == nil || !rc.ProviderUsage.ProviderUsageComplete ||
		!rc.ProviderUsage.TerminalOutputTokensReported {
		t.Fatalf("provider snapshot=%+v, want complete context-window usage", rc.ProviderUsage)
	}
	if rc.FinishReason != "model_context_window_exceeded" || !rc.SSETerminalFrameSeen {
		t.Fatalf("finish=%q terminal=%v, want context-window terminal", rc.FinishReason, rc.SSETerminalFrameSeen)
	}

	event := observe.BuildUsageEvent(rc)
	if event.TokenSource != "provider" || event.PromptTokens != 1362934 ||
		event.CompletionTokens != 0 || event.TotalTokens != 1362934 {
		t.Fatalf("UsageEvent=%+v, want exact provider input-only usage", event)
	}
	if event.UsageEvidence == nil ||
		event.UsageEvidence.Source != model.UsageEvidenceSourceProviderTerminal ||
		event.UsageEvidence.Status != model.UsageEvidenceStatusPartial ||
		!event.UsageEvidence.TerminalFrameSeen ||
		event.ProviderReconciliationRequired == nil || !*event.ProviderReconciliationRequired {
		t.Fatalf("UsageEvent evidence=%+v reconciliation=%v, want terminal partial/open",
			event.UsageEvidence, event.ProviderReconciliationRequired)
	}
}

func TestParseAnthropicStreamChunk_ContextWindowZeroOutputPromotionStaysNarrow(t *testing.T) {
	tests := []struct {
		name       string
		startUsage string
		stopReason string
		outputText string
	}{
		{
			name:       "ordinary stop",
			startUsage: `"input_tokens":25,"output_tokens":0`,
			stopReason: "end_turn",
		},
		{
			name:       "output never reported",
			startUsage: `"input_tokens":25`,
			stopReason: "model_context_window_exceeded",
		},
		{
			name:       "output content was observed",
			startUsage: `"input_tokens":25,"output_tokens":0`,
			stopReason: "model_context_window_exceeded",
			outputText: "unexpected",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := model.NewRequestContext(60_000)
			t.Cleanup(func() { model.ReleaseRequestContext(rc) })
			rc.ExecutedOutboundProtocol = bindingspec.OutboundAnthropic

			parseAnthropicStreamChunk([]byte(fmt.Sprintf(
				`{"type":"message_start","message":{"usage":{%s}}}`,
				tt.startUsage,
			)), rc)
			if tt.outputText != "" {
				rc.SSEOutputChars = len(tt.outputText)
			}
			parseAnthropicStreamChunk([]byte(fmt.Sprintf(
				`{"type":"message_delta","delta":{"stop_reason":%q},"usage":{"input_tokens":25}}`,
				tt.stopReason,
			)), rc)
			parseAnthropicStreamChunk([]byte(`{"type":"message_stop"}`), rc)
			applyStreamedTokenFallback(rc)

			if rc.TokenSource != "estimated" {
				t.Fatalf("TokenSource=%q, want estimated", rc.TokenSource)
			}
			if rc.ProviderUsage == nil || rc.ProviderUsage.ProviderUsageComplete {
				t.Fatalf("provider snapshot=%+v, unsafe zero-output promotion", rc.ProviderUsage)
			}
		})
	}
}

func TestParseAnthropicStreamChunk_MessageDeltaPreservesAbsentInputAndCache(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{
			"input_tokens":25,
			"cache_creation_input_tokens":4,
			"cache_read_input_tokens":6,
			"output_tokens":0
		}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"delta":{"stop_reason":"end_turn"},
		"usage":{"output_tokens":40}
	}`), rc)

	if rc.InputTokens != 35 {
		t.Fatalf("InputTokens=%d, want 35 when terminal input/cache fields are absent", rc.InputTokens)
	}
	if rc.OutputTokens != 40 || rc.TotalTokens != 75 {
		t.Fatalf("tokens=%d/%d/%d, want 35/40/75", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if got := rc.TokenExtra("cache_creation_input_tokens"); got != 4 {
		t.Fatalf("cache_creation_input_tokens=%d, want preserved 4", got)
	}
	if got := rc.TokenExtra("cache_read_input_tokens"); got != 6 {
		t.Fatalf("cache_read_input_tokens=%d, want preserved 6", got)
	}
}

func TestParseAnthropicStreamChunk_RequestSnapshotMergesStartAndDeltaPresence(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{
			"input_tokens":25,
			"cache_creation_input_tokens":4
		}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"delta":{"stop_reason":"end_turn"},
		"usage":{"output_tokens":40,"cache_read_input_tokens":6}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{"type":"message_stop"}`), rc)

	if rc.ProviderUsage == nil || rc.SSETerminalUsage != rc.ProviderUsage {
		t.Fatalf("request provider snapshot not retained consistently: provider=%+v terminal=%+v", rc.ProviderUsage, rc.SSETerminalUsage)
	}
	want := []string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"}
	if got := rc.ProviderUsage.DimensionsPresent(); !equalDimensionList(got, want) {
		t.Fatalf("dimensions=%v, want merged start+delta dimensions %v", got, want)
	}
	if !rc.ProviderUsage.ProviderUsageComplete || rc.ProviderUsage.PromptTokens != 35 || rc.ProviderUsage.TotalTokens != 75 {
		t.Fatalf("provider snapshot=%+v, want complete 35/75", rc.ProviderUsage)
	}
}

func TestParseAnthropicStreamChunk_ExplicitAllZeroTerminalUsageIsProviderNoCharge(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ExecutedOutboundProtocol = "anthropic"
	rc.BodySize = 80
	rc.SSEOutputChars = 20

	parseAnthropicStreamChunk([]byte(`{"type":"message_start","message":{"id":"msg-zero","usage":{"input_tokens":0,"output_tokens":0}}}`), rc)
	parseAnthropicStreamChunk([]byte(`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":0}}`), rc)
	parseAnthropicStreamChunk([]byte(`{"type":"message_stop"}`), rc)
	// The transport invokes fallback on every streamed return path. A complete
	// explicit zero must survive that call instead of being replaced by a
	// tokenizer estimate merely because TotalTokens is zero.
	applyStreamedTokenFallback(rc)

	if rc.ProviderUsage == nil || !rc.ProviderUsage.ProviderUsageComplete ||
		!rc.ProviderUsage.InputTokensReported || !rc.ProviderUsage.OutputTokensReported ||
		!rc.ProviderUsage.CacheReadInputTokensReported || !rc.ProviderUsage.CacheCreationInputTokensReported {
		t.Fatalf("provider snapshot=%+v, want authoritative four-dimensional zero", rc.ProviderUsage)
	}
	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 || rc.TokenSource != "provider" {
		t.Fatalf("tokens=%d/%d/%d source=%q, want provider NO_CHARGE",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens, rc.TokenSource)
	}
	if !rc.SSETerminalFrameSeen {
		t.Fatal("message_stop terminal frame was not retained")
	}
}

func TestParseAnthropicStreamChunk_CacheOnlyTerminalCannotReplaceMissingInput(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.BodySize = 40
	rc.SSEOutputChars = 20

	parseAnthropicStreamChunk([]byte(`{"type":"message_start","message":{"usage":{"output_tokens":0}}}`), rc)
	parseAnthropicStreamChunk([]byte(`{"type":"message_delta","usage":{"output_tokens":5,"cache_read_input_tokens":100,"cache_creation_input_tokens":0}}`), rc)

	if rc.ProviderUsage == nil || rc.ProviderUsage.ProviderUsageComplete || rc.ProviderUsage.InputTokensReported {
		t.Fatalf("provider snapshot=%+v, missing input must remain numerically incomplete", rc.ProviderUsage)
	}
	applyStreamedTokenFallback(rc)
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated when request-level input presence is missing", rc.TokenSource)
	}
}

func TestParseAnthropicStreamChunk_CumulativeReplayIsIdempotentAndNotAdditive(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	start := []byte(`{"type":"message_start","message":{"usage":{"input_tokens":10,"cache_creation_input_tokens":2,"cache_read_input_tokens":3,"output_tokens":0}}}`)
	delta := []byte(`{"type":"message_delta","usage":{"input_tokens":11,"cache_creation_input_tokens":2,"cache_read_input_tokens":3,"output_tokens":7}}`)
	parseAnthropicStreamChunk(start, rc)
	parseAnthropicStreamChunk(delta, rc)
	firstHash := rc.ProviderUsage.Hash()
	parseAnthropicStreamChunk(delta, rc)

	if rc.InputTokens != 16 || rc.OutputTokens != 7 || rc.TotalTokens != 23 {
		t.Fatalf("cumulative frames were added instead of overwritten: %d/%d/%d", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.ProviderUsage.Hash() != firstHash {
		t.Fatalf("duplicate cumulative frame changed evidence hash: before=%q after=%q", firstHash, rc.ProviderUsage.Hash())
	}
}

func TestParseAnthropicStreamChunk_FramesAfterStopCannotMutateSnapshot(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	parseAnthropicStreamChunk([]byte(`{"type":"message_start","message":{"usage":{"input_tokens":10,"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"output_tokens":0}}}`), rc)
	parseAnthropicStreamChunk([]byte(`{"type":"message_delta","usage":{"output_tokens":7}}`), rc)
	parseAnthropicStreamChunk([]byte(`{"type":"message_stop"}`), rc)
	sealedHash := rc.ProviderUsage.Hash()

	parseAnthropicStreamChunk([]byte(`{"type":"message_delta","usage":{"input_tokens":999,"output_tokens":999,"cache_creation_input_tokens":999,"cache_read_input_tokens":999}}`), rc)
	if rc.ProviderUsage.Hash() != sealedHash || rc.InputTokens != 10 || rc.OutputTokens != 7 {
		t.Fatalf("post-terminal frame mutated sealed evidence: snapshot=%+v tokens=%d/%d", rc.ProviderUsage, rc.InputTokens, rc.OutputTokens)
	}
}

func equalDimensionList(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestParseAnthropicStreamChunk_MessageDeltaPreservesExplicitZeroForFullyCachedInput(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":0,"cache_read_input_tokens":100,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"delta":{"stop_reason":"end_turn"},
		"usage":{"input_tokens":0,"cache_read_input_tokens":100,"output_tokens":8}
	}`), rc)

	if rc.InputTokens != 100 || rc.OutputTokens != 8 || rc.TotalTokens != 108 {
		t.Fatalf("tokens=%d/%d/%d, want 100/8/108", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if got := rc.InputTokens - int(rc.TokenExtra("cache_read_input_tokens")); got != 0 {
		t.Fatalf("regular input=%d, want explicit zero for fully cached request", got)
	}
	if len(rc.EventAlerts) != 0 {
		t.Fatalf("EventAlerts=%+v, fully cached terminal snapshot must not alert", rc.EventAlerts)
	}
}

func TestParseAnthropicStreamChunk_MessageDeltaDoesNotReduceGrossInput(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":25,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":0,"output_tokens":5}
	}`), rc)

	if rc.InputTokens != 25 || rc.OutputTokens != 5 || rc.TotalTokens != 30 {
		t.Fatalf("tokens=%d/%d/%d, want previous input preserved as 25/5/30",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if len(rc.EventAlerts) != 1 {
		t.Fatalf("EventAlerts=%+v, want one non_monotonic alert", rc.EventAlerts)
	}
	if rc.EventAlerts[0].Code != "non_monotonic" || rc.EventAlerts[0].Attributes["field"] != "prompt_tokens" {
		t.Fatalf("alert=%+v, want prompt_tokens/non_monotonic", rc.EventAlerts[0])
	}
	if rc.TokenSource != "provider" {
		t.Fatalf("TokenSource=%q, want provider after preserving the last safe cumulative snapshot", rc.TokenSource)
	}
}

func TestParseAnthropicStreamChunk_NonMonotonicClampRequiresReconciliation(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ExecutedOutboundProtocol = "anthropic"
	rc.StreamEndReason = model.StreamEndNormal

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":25,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":0,"output_tokens":5}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{"type":"message_stop"}`), rc)

	if rc.InputTokens != 25 || rc.OutputTokens != 5 || rc.TotalTokens != 30 {
		t.Fatalf("tokens=%d/%d/%d, want conservative clamped 25/5/30",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	event := observe.BuildUsageEvent(rc)
	if event.UsageEvidence == nil || event.UsageEvidence.Status != model.UsageEvidenceStatusInvalid {
		t.Fatalf("UsageEvidence=%+v, clamped provider usage must be invalid evidence", event.UsageEvidence)
	}
	if event.ProviderReconciliationRequired == nil || !*event.ProviderReconciliationRequired {
		t.Fatalf("ProviderReconciliationRequired=%v, want true for clamped usage",
			event.ProviderReconciliationRequired)
	}
}

func TestParseAnthropicStreamChunk_MessageDeltaAllowsInputCacheReclassification(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":25,"cache_read_input_tokens":0,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":0,"cache_read_input_tokens":25,"output_tokens":5}
	}`), rc)

	if rc.InputTokens != 25 || rc.OutputTokens != 5 || rc.TotalTokens != 30 {
		t.Fatalf("tokens=%d/%d/%d, want equal gross input reclassified as cache",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if got := rc.TokenExtra("cache_read_input_tokens"); got != 25 {
		t.Fatalf("cache_read_input_tokens=%d, want 25", got)
	}
	if len(rc.EventAlerts) != 0 {
		t.Fatalf("EventAlerts=%+v, equal gross-input reclassification must not alert", rc.EventAlerts)
	}
}

func TestParseAnthropicStreamChunk_MessageDeltaAccumulatesOutputPresenceAcrossTerminalFrames(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":0,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"output_tokens":165}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":250}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"cache_read_input_tokens":140352}
	}`), rc)

	if rc.InputTokens != 140602 || rc.OutputTokens != 165 || rc.TotalTokens != 140767 {
		t.Fatalf("tokens=%d/%d/%d, want cumulative terminal snapshot 140602/165/140767",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.SSETerminalUsage == nil || !rc.SSETerminalUsage.ProviderUsageComplete {
		t.Fatalf("SSETerminalUsage=%+v, output presence from an earlier message_delta must remain valid", rc.SSETerminalUsage)
	}
	if rc.TokenSource != "provider" {
		t.Fatalf("TokenSource=%q, want provider for complete cumulative usage", rc.TokenSource)
	}
}

func TestParseAnthropicStreamChunk_MessageDeltaDoesNotReduceOutput(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":10,"output_tokens":8}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"output_tokens":3}
	}`), rc)

	if rc.InputTokens != 10 || rc.OutputTokens != 8 || rc.TotalTokens != 18 {
		t.Fatalf("tokens=%d/%d/%d, want previous output preserved as 10/8/18",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if !hasSSEUsageAlert(rc, "output_tokens", "non_monotonic") {
		t.Fatalf("EventAlerts=%+v, want output_tokens/non_monotonic", rc.EventAlerts)
	}
}

func TestParseAnthropicStreamChunk_MessageStopAlertsWhenTerminalUsageMissing(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":25,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{"type":"message_stop"}`), rc)

	if !hasSSEUsageAlert(rc, "total_tokens", "terminal_usage_missing") {
		t.Fatalf("EventAlerts=%+v, want total_tokens/terminal_usage_missing", rc.EventAlerts)
	}
}

func TestParseAnthropicStreamChunk_MessageStopAlertsWhenTerminalUsagePartial(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":0,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"output_tokens":7}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{"type":"message_stop"}`), rc)

	if !hasSSEUsageAlert(rc, "total_tokens", "terminal_usage_partial") {
		t.Fatalf("EventAlerts=%+v, want total_tokens/terminal_usage_partial", rc.EventAlerts)
	}
}

func TestApplyStreamedTokenFallback_AnthropicDisconnectAlertsMissingTerminalFrame(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ExecutedOutboundProtocol = bindingspec.OutboundAnthropic
	rc.BodySize = 40
	rc.SSEOutputChars = 8

	applyStreamedTokenFallback(rc)

	if !hasSSEUsageAlert(rc, "total_tokens", "terminal_usage_disconnected") {
		t.Fatalf("EventAlerts=%+v, want total_tokens/terminal_usage_disconnected", rc.EventAlerts)
	}
}

func TestParseAnthropicStreamChunk_MessageDeltaRejectsNegativeUsage(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":25,"cache_read_input_tokens":5,"output_tokens":2}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":-1,"cache_read_input_tokens":5,"output_tokens":3}
	}`), rc)

	if rc.InputTokens != 30 || rc.OutputTokens != 3 || rc.TotalTokens != 0 {
		t.Fatalf("tokens=%d/%d/%d, want safe projection 30/3 with incomplete total 0 before fallback",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.SSETerminalUsage == nil || rc.SSETerminalUsage.ProviderUsageComplete {
		t.Fatalf("SSETerminalUsage=%+v, invalid input must prevent provider-complete attribution", rc.SSETerminalUsage)
	}
	if !hasSSEUsageAlert(rc, "input_tokens", "invalid_value") {
		t.Fatalf("EventAlerts=%+v, want input_tokens/invalid_value", rc.EventAlerts)
	}

	applyStreamedTokenFallback(rc)
	if rc.InputTokens != 30 || rc.OutputTokens != 3 || rc.TotalTokens != 33 {
		t.Fatalf("fallback tokens=%d/%d/%d, want conservative 30/3/33",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated after invalid provider usage", rc.TokenSource)
	}
}

func TestParseAnthropicStreamChunk_MessageDeltaRejectsTokenOverflow(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":10,"output_tokens":2}}
	}`), rc)
	overflowFrame := []byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":` + formatTestInt(math.MaxInt) + `,"cache_read_input_tokens":1,"output_tokens":3}
	}`)
	parseAnthropicStreamChunk(overflowFrame, rc)
	applyStreamedTokenFallback(rc)

	if rc.InputTokens != 10 || rc.OutputTokens != 2 || rc.TotalTokens != 12 {
		t.Fatalf("tokens=%d/%d/%d, want overflow snapshot rejected and prior state 10/2/12",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated after overflow fallback", rc.TokenSource)
	}
	if !hasSSEUsageAlert(rc, "total_tokens", "invalid_value") {
		t.Fatalf("EventAlerts=%+v, want total_tokens/invalid_value", rc.EventAlerts)
	}
}

func TestParseAnthropicStreamChunk_MessageDeltaRejectsTotalOnlyOverflow(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":10,"output_tokens":2}}
	}`), rc)
	overflowFrame := []byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":` + formatTestInt(math.MaxInt) + `,"output_tokens":3}
	}`)
	parseAnthropicStreamChunk(overflowFrame, rc)
	applyStreamedTokenFallback(rc)

	if rc.InputTokens != 10 || rc.OutputTokens != 2 || rc.TotalTokens != 12 {
		t.Fatalf("tokens=%d/%d/%d, want total-overflow snapshot rejected and prior state 10/2/12",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated after invalid provider total", rc.TokenSource)
	}
	if !hasSSEUsageAlert(rc, "total_tokens", "invalid_value") {
		t.Fatalf("EventAlerts=%+v, want total_tokens/invalid_value", rc.EventAlerts)
	}
}

func TestParseAnthropicStreamChunk_OverflowPoisonPersistsAcrossOmittedPromptFields(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":10,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":`+formatTestInt(math.MaxInt)+`,"cache_read_input_tokens":1,"output_tokens":5}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"output_tokens":6}
	}`), rc)
	applyStreamedTokenFallback(rc)

	if rc.InputTokens != 10 || rc.OutputTokens != 6 || rc.TotalTokens != 16 {
		t.Fatalf("tokens=%d/%d/%d, want safe prior input plus latest output 10/6/16",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, omitted prompt fields must not clear aggregate overflow", rc.TokenSource)
	}
	if rc.SSETerminalUsage == nil || rc.SSETerminalUsage.ProviderUsageComplete {
		t.Fatalf("SSETerminalUsage=%+v, aggregate overflow must remain incomplete", rc.SSETerminalUsage)
	}
}

func TestParseAnthropicStreamChunk_PartialCorrectionDoesNotRecoverAfterOverflow(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":10,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":`+formatTestInt(math.MaxInt)+`,"cache_read_input_tokens":1,"output_tokens":5}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":20,"output_tokens":6}
	}`), rc)
	applyStreamedTokenFallback(rc)

	if rc.InputTokens != 20 || rc.OutputTokens != 6 || rc.TotalTokens != 26 {
		t.Fatalf("tokens=%d/%d/%d, want conservative fallback projection 20/6/26",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.SSETerminalUsage == nil || rc.SSETerminalUsage.ProviderUsageComplete {
		t.Fatalf("SSETerminalUsage=%+v, omitted cache dimensions must keep aggregate overflow poisoned", rc.SSETerminalUsage)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated until every core dimension is explicitly corrected", rc.TokenSource)
	}
}

func TestParseAnthropicStreamChunk_ExplicitFullSnapshotRecoversAfterOverflow(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":10,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":`+formatTestInt(math.MaxInt)+`,"cache_read_input_tokens":1,"output_tokens":5}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":20,"cache_read_input_tokens":1,"cache_creation_input_tokens":0,"output_tokens":6}
	}`), rc)

	if rc.InputTokens != 21 || rc.OutputTokens != 6 || rc.TotalTokens != 27 {
		t.Fatalf("tokens=%d/%d/%d, want corrected full cumulative usage 21/6/27",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.SSETerminalUsage == nil || !rc.SSETerminalUsage.ProviderUsageComplete {
		t.Fatalf("SSETerminalUsage=%+v, explicit full snapshot should clear aggregate overflow", rc.SSETerminalUsage)
	}
	if rc.TokenSource != "provider" {
		t.Fatalf("TokenSource=%q, want provider after explicit full correction", rc.TokenSource)
	}
}

func TestParseAnthropicStreamChunk_MonotonicPreservationCannotOverflowFallbackTotal(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":`+formatTestInt(math.MaxInt-5)+`,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":0,"output_tokens":10}
	}`), rc)
	applyStreamedTokenFallback(rc)

	if rc.InputTokens != 1 || rc.OutputTokens != 10 || rc.TotalTokens != 11 {
		t.Fatalf("tokens=%d/%d/%d, unsafe provider integer must use bounded fallback 1/10/11",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated for unusable aggregate", rc.TokenSource)
	}
	if !hasSSEUsageAlert(rc, "total_tokens", "invalid_value") {
		t.Fatalf("EventAlerts=%+v, want total_tokens/invalid_value", rc.EventAlerts)
	}
	if rc.SSETerminalUsage == nil || rc.SSETerminalUsage.ProviderUsageComplete {
		t.Fatalf("SSETerminalUsage=%+v, recompute overflow must poison provider completeness", rc.SSETerminalUsage)
	}
}

func TestParseAnthropicStreamChunk_MessageDeltaNullPreservesPreviousValues(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":10,"cache_read_input_tokens":6,"output_tokens":4}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":null,"cache_read_input_tokens":null,"output_tokens":null}
	}`), rc)
	applyStreamedTokenFallback(rc)

	if rc.InputTokens != 16 || rc.OutputTokens != 4 || rc.TotalTokens != 20 {
		t.Fatalf("tokens=%d/%d/%d, want null fields to preserve 16/4/20", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated when terminal output was not reported", rc.TokenSource)
	}
}

func TestParseAnthropicStreamChunk_MessageDeltaExplicitZeroCannotReduceCumulativeUsage(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":10,"cache_read_input_tokens":6,"output_tokens":4}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":10,"cache_read_input_tokens":0,"output_tokens":0}
	}`), rc)

	if rc.InputTokens != 16 || rc.OutputTokens != 4 || rc.TotalTokens != 20 {
		t.Fatalf("tokens=%d/%d/%d, want previous cumulative usage preserved as 16/4/20",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if got := rc.TokenExtra("cache_read_input_tokens"); got != 6 {
		t.Fatalf("cache_read_input_tokens=%d, want previous 6 preserved", got)
	}
	if !hasSSEUsageAlert(rc, "prompt_tokens", "non_monotonic") ||
		!hasSSEUsageAlert(rc, "output_tokens", "non_monotonic") {
		t.Fatalf("EventAlerts=%+v, want prompt/output non_monotonic alerts", rc.EventAlerts)
	}
}

func TestParseAnthropicStreamChunk_MessageDeltaCumulativeSnapshotsReplaceInsteadOfAdd(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":10,"cache_read_input_tokens":2,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":20,"cache_read_input_tokens":3,"output_tokens":4}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":25,"output_tokens":6}
	}`), rc)

	if rc.InputTokens != 28 || rc.OutputTokens != 6 || rc.TotalTokens != 34 {
		t.Fatalf("tokens=%d/%d/%d, want latest cumulative snapshot 28/6/34", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

func TestParseAnthropicStreamChunk_MessageDeltaExplicitZeroClearsVendorExtras(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{
			"input_tokens":1,
			"output_tokens":0,
			"cache_creation":{"ephemeral_5m_input_tokens":7,"ephemeral_1h_input_tokens":8},
			"server_tool_use":{"web_search_requests":3},
			"container_use_input_tokens":9,
			"service_tier":"priority"
		}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{
			"output_tokens":1,
			"cache_creation":{"ephemeral_5m_input_tokens":0},
			"server_tool_use":{"web_search_requests":0},
			"container_use_input_tokens":0,
			"service_tier":""
		}
	}`), rc)

	if got := rc.TokenExtra("anthropic_ephemeral_5m_input_tokens"); got != 0 {
		t.Fatalf("ephemeral_5m_input_tokens=%d, want cleared", got)
	}
	if got := rc.TokenExtra("anthropic_ephemeral_1h_input_tokens"); got != 8 {
		t.Fatalf("ephemeral_1h_input_tokens=%d, want absent field preserved as 8", got)
	}
	if got := rc.TokenExtra("anthropic_web_search_requests"); got != 0 {
		t.Fatalf("web_search_requests=%d, want cleared", got)
	}
	if got := rc.TokenExtra("anthropic_container_use_input_tokens"); got != 0 {
		t.Fatalf("container_use_input_tokens=%d, want cleared", got)
	}
	if got := rc.VendorExtras["service_tier"]; got != "" {
		t.Fatalf("service_tier=%q, want cleared", got)
	}
}

func TestParseAnthropicStreamChunk_EmptyTerminalUsageFallsBackAsEstimated(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.BodySize = 40
	rc.SSEOutputChars = 8

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":0,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{}
	}`), rc)
	applyStreamedTokenFallback(rc)

	if rc.InputTokens != 10 || rc.OutputTokens != 2 || rc.TotalTokens != 12 {
		t.Fatalf("tokens=%d/%d/%d, want fallback estimate 10/2/12", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated for empty terminal usage", rc.TokenSource)
	}
}

func TestParseAnthropicStreamChunk_InvalidTerminalUsageFallsBackAsEstimated(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.BodySize = 40
	rc.SSEOutputChars = 8

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":0,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":-1,"output_tokens":-1}
	}`), rc)
	applyStreamedTokenFallback(rc)

	if rc.InputTokens != 10 || rc.OutputTokens != 2 || rc.TotalTokens != 12 {
		t.Fatalf("tokens=%d/%d/%d, want fallback estimate 10/2/12", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated for invalid terminal usage", rc.TokenSource)
	}
	if !hasSSEUsageAlert(rc, "input_tokens", "invalid_value") ||
		!hasSSEUsageAlert(rc, "output_tokens", "invalid_value") {
		t.Fatalf("EventAlerts=%+v, want invalid input/output alerts", rc.EventAlerts)
	}
}

func TestParseAnthropicStreamChunk_AnyInvalidTerminalFieldPreventsProviderComplete(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.SSEOutputChars = 20

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":10,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":-1,"output_tokens":5}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"cache_read_input_tokens":5}
	}`), rc)
	applyStreamedTokenFallback(rc)

	if rc.InputTokens != 15 || rc.OutputTokens != 5 || rc.TotalTokens != 20 {
		t.Fatalf("tokens=%d/%d/%d, want safe prior input plus cache/output 15/5/20",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, any invalid terminal field must prevent provider-complete attribution", rc.TokenSource)
	}
	if rc.SSETerminalUsage == nil || rc.SSETerminalUsage.ProviderUsageComplete {
		t.Fatalf("SSETerminalUsage=%+v, invalid terminal input must remain incomplete", rc.SSETerminalUsage)
	}
	if !hasSSEUsageAlert(rc, "input_tokens", "invalid_value") {
		t.Fatalf("EventAlerts=%+v, want input_tokens/invalid_value", rc.EventAlerts)
	}
}

func TestParseAnthropicStreamChunk_ExplicitValidFieldRecoversAfterInvalidTerminalValue(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":10,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":-1,"output_tokens":5}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":20}
	}`), rc)

	if rc.InputTokens != 20 || rc.OutputTokens != 5 || rc.TotalTokens != 25 {
		t.Fatalf("tokens=%d/%d/%d, want corrected cumulative provider usage 20/5/25",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.SSETerminalUsage == nil || !rc.SSETerminalUsage.ProviderUsageComplete {
		t.Fatalf("SSETerminalUsage=%+v, explicit later valid input should clear invalid state", rc.SSETerminalUsage)
	}
	if rc.TokenSource != "provider" {
		t.Fatalf("TokenSource=%q, want provider after explicit valid correction", rc.TokenSource)
	}
}

func TestParseAnthropicStreamChunk_InvalidStartFieldPersistsUntilExplicitlyCorrected(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.BodySize = 40
	rc.SSEOutputChars = 20

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":-1,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"cache_read_input_tokens":10,"output_tokens":5}
	}`), rc)
	applyStreamedTokenFallback(rc)

	if rc.SSETerminalUsage == nil || rc.SSETerminalUsage.ProviderUsageComplete {
		t.Fatalf("SSETerminalUsage=%+v, invalid start input omitted later must remain incomplete", rc.SSETerminalUsage)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated until input is explicitly corrected", rc.TokenSource)
	}
}

func TestParseAnthropicStreamChunk_PartialTerminalUsagePreservesProviderOutputDuringFallback(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.BodySize = 40
	rc.SSEOutputChars = 80

	parseAnthropicStreamChunk([]byte(`{
		"type":"message_start",
		"message":{"usage":{"input_tokens":0,"output_tokens":0}}
	}`), rc)
	parseAnthropicStreamChunk([]byte(`{
		"type":"message_delta",
		"usage":{"input_tokens":0,"output_tokens":7}
	}`), rc)
	applyStreamedTokenFallback(rc)

	if rc.InputTokens != 10 || rc.OutputTokens != 7 || rc.TotalTokens != 17 {
		t.Fatalf("tokens=%d/%d/%d, want estimated input 10 plus provider output 7",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "estimated" {
		t.Fatalf("TokenSource=%q, want estimated when only output is provider-reported", rc.TokenSource)
	}
	if !hasSSEUsageAlert(rc, "total_tokens", "terminal_usage_disconnected") {
		t.Fatalf("EventAlerts=%+v, EOF without message_stop must be classified as disconnected", rc.EventAlerts)
	}
	if hasSSEUsageAlert(rc, "total_tokens", "terminal_usage_partial") {
		t.Fatalf("EventAlerts=%+v, disconnected streams must not be classified as normal-stop partial usage", rc.EventAlerts)
	}
}

func hasSSEUsageAlert(rc *model.RequestContext, field, reason string) bool {
	for _, alert := range rc.EventAlerts {
		if alert.Type == "usage_merge" && alert.Code == reason && alert.Attributes["field"] == field {
			return true
		}
	}
	return false
}

func formatTestInt(value int) string {
	return fmt.Sprintf("%d", value)
}
