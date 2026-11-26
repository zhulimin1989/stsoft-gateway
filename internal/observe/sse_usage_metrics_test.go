package observe

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestRecordSSEUsageMergeAnomaly_RecordsMetricAndRequestAlert(t *testing.T) {
	sseUsageMergeAnomalies.Reset()
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ProviderID = "zhipu-anthropic-line"
	rc.ExecutedOutboundProtocol = "anthropic"

	RecordSSEUsageMergeAnomaly(rc, "input_tokens", "merge_mismatch", 0, 250, 0)

	expected := strings.TrimSpace(`
# HELP gw_sse_usage_merge_anomaly_total SSE cumulative usage merge anomalies by provider, outbound protocol, field, and reason.
# TYPE gw_sse_usage_merge_anomaly_total counter
gw_sse_usage_merge_anomaly_total{field="input_tokens",outbound_protocol="anthropic",provider_id="zhipu-anthropic-line",reason="merge_mismatch"} 1
`)
	if err := testutil.CollectAndCompare(sseUsageMergeAnomalies, strings.NewReader(expected+"\n")); err != nil {
		t.Fatalf("metric mismatch: %v", err)
	}
	if len(rc.EventAlerts) != 1 {
		t.Fatalf("EventAlerts=%d, want 1", len(rc.EventAlerts))
	}
	alert := rc.EventAlerts[0]
	if alert.Stage != "upstream_response" || alert.Type != "usage_merge" ||
		alert.Code != "merge_mismatch" || alert.Severity != "critical" {
		t.Fatalf("alert=%+v, want critical upstream_response usage_merge/merge_mismatch", alert)
	}
	if got := alert.Attributes["reported_value"]; got != 250 {
		t.Fatalf("reported_value=%v, want 250", got)
	}
}

func TestRecordSSEUsageMergeAnomaly_BoundsUntrustedLabels(t *testing.T) {
	sseUsageMergeAnomalies.Reset()

	RecordSSEUsageMergeAnomaly(nil, "request-id-shaped-field", "payload-shaped-reason", 0, 0, 0)

	expected := strings.TrimSpace(`
# HELP gw_sse_usage_merge_anomaly_total SSE cumulative usage merge anomalies by provider, outbound protocol, field, and reason.
# TYPE gw_sse_usage_merge_anomaly_total counter
gw_sse_usage_merge_anomaly_total{field="unknown",outbound_protocol="unknown",provider_id="unknown",reason="unknown"} 1
`)
	if err := testutil.CollectAndCompare(sseUsageMergeAnomalies, strings.NewReader(expected+"\n")); err != nil {
		t.Fatalf("metric mismatch: %v", err)
	}
}

func TestRecordSSEUsageMergeAnomaly_UsesTerminalProtocolFallback(t *testing.T) {
	sseUsageMergeAnomalies.Reset()
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ProviderID = "zhipu-anthropic-line"
	rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
		OutboundProtocol:    "anthropic",
		InputTokensReported: true,
	}

	RecordSSEUsageMergeAnomaly(rc, "input_tokens", "merge_mismatch", 0, 250, 0)

	expected := strings.TrimSpace(`
# HELP gw_sse_usage_merge_anomaly_total SSE cumulative usage merge anomalies by provider, outbound protocol, field, and reason.
# TYPE gw_sse_usage_merge_anomaly_total counter
gw_sse_usage_merge_anomaly_total{field="input_tokens",outbound_protocol="anthropic",provider_id="zhipu-anthropic-line",reason="merge_mismatch"} 1
`)
	if err := testutil.CollectAndCompare(sseUsageMergeAnomalies, strings.NewReader(expected+"\n")); err != nil {
		t.Fatalf("metric mismatch: %v", err)
	}
	if got := rc.EventAlerts[0].Attributes["terminal_field_reported"]; got != true {
		t.Fatalf("terminal_field_reported=%v, want true", got)
	}
}

func TestRecordSSEUsageMergeAnomaly_DeduplicatesRequestAlerts(t *testing.T) {
	sseUsageMergeAnomalies.Reset()
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ProviderID = "zhipu-anthropic-line"
	rc.ExecutedOutboundProtocol = "anthropic"

	counter := sseUsageMergeAnomalies.WithLabelValues(
		"zhipu-anthropic-line", "anthropic", "input_tokens", "non_monotonic")
	before := testutil.ToFloat64(counter)
	for i := 0; i < 100; i++ {
		RecordSSEUsageMergeAnomaly(rc, "input_tokens", "non_monotonic", 25, 0, 0)
	}
	after := testutil.ToFloat64(counter)

	if after-before != 100 {
		t.Fatalf("metric delta=%v, want every anomaly counted (100)", after-before)
	}
	if len(rc.EventAlerts) != 1 {
		t.Fatalf("EventAlerts=%d, want one request-scoped alert per field/reason", len(rc.EventAlerts))
	}
	if rc.EventAlerts[0].Severity != "critical" {
		t.Fatalf("non_monotonic severity=%q, want critical", rc.EventAlerts[0].Severity)
	}
}

func TestRecordSSEUsageMergeAnomaly_DisconnectIsWarning(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })

	RecordSSEUsageMergeAnomaly(rc, "total_tokens", "terminal_usage_disconnected", 0, 0, 0)

	if len(rc.EventAlerts) != 1 || rc.EventAlerts[0].Severity != "warning" {
		t.Fatalf("EventAlerts=%+v, want one warning for disconnected estimated usage", rc.EventAlerts)
	}
}

func TestReconcileSSETerminalUsageForSettlement_RepairsMeteringProjection(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.InputTokens = 140352
	rc.OutputTokens = 165
	rc.TotalTokens = 140517
	rc.TokenSource = "provider"
	rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
		OutboundProtocol:                 "anthropic",
		ProviderUsageComplete:            true,
		InputTokens:                      250,
		OutputTokens:                     165,
		CacheReadInputTokens:             140352,
		CacheCreationInputTokens:         10,
		PromptTokens:                     140612,
		TotalTokens:                      140777,
		InputTokensReported:              true,
		OutputTokensReported:             true,
		CacheReadInputTokensReported:     true,
		CacheCreationInputTokensReported: true,
	}

	ReconcileSSETerminalUsageForSettlement(rc)

	if rc.InputTokens != 140612 || rc.OutputTokens != 165 || rc.TotalTokens != 140777 {
		t.Fatalf("tokens=%d/%d/%d, want reconciled 140612/165/140777",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenExtra("cache_read_input_tokens") != 140352 ||
		rc.TokenExtra("cache_creation_input_tokens") != 10 {
		t.Fatalf("Anthropic cache extras=%+v, want restored wire values", rc.TokenExtras)
	}
	if !hasSSEUsageAlert(rc, "input_tokens", "merge_mismatch") ||
		!hasSSEUsageAlert(rc, "cache_read_input_tokens", "merge_mismatch") ||
		!hasSSEUsageAlert(rc, "cache_creation_input_tokens", "merge_mismatch") ||
		!hasSSEUsageAlert(rc, "total_tokens", "merge_mismatch") {
		t.Fatalf("EventAlerts=%+v, want token/cache merge_mismatch evidence", rc.EventAlerts)
	}
}

func TestReconcileSSETerminalUsageForSettlement_OpenAICacheIsPromptSubset(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ExecutedOutboundProtocol = "openai"
	rc.InputTokens = 100
	rc.OutputTokens = 20
	rc.TotalTokens = 120
	rc.SetTokenExtra("cached_tokens", 40)
	rc.TokenSource = "provider"
	rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
		OutboundProtocol:             "openai",
		ProviderUsageComplete:        true,
		InputTokens:                  100,
		OutputTokens:                 20,
		CacheReadInputTokens:         40,
		PromptTokens:                 100,
		TotalTokens:                  120,
		TotalTokensReported:          true,
		InputTokensReported:          true,
		OutputTokensReported:         true,
		CacheReadInputTokensReported: true,
	}

	ReconcileSSETerminalUsageForSettlement(rc)

	if rc.InputTokens != 100 || rc.OutputTokens != 20 || rc.TotalTokens != 120 {
		t.Fatalf("tokens=%d/%d/%d, OpenAI cached tokens were double-counted",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenExtra("cached_tokens") != 40 || rc.TokenExtra("cache_read_input_tokens") != 0 {
		t.Fatalf("OpenAI cache extras=%+v, want vendor-original cached_tokens=40 only", rc.TokenExtras)
	}
	event := BuildUsageEvent(rc)
	if event.PromptTokens != 100 || event.CompletionTokens != 20 || event.TotalTokens != 120 ||
		event.TokenExtras["cached_tokens"] != 40 {
		t.Fatalf("UsageEvent tokens=%d/%d/%d extras=%+v, want gross prompt 100 with cache subset 40",
			event.PromptTokens, event.CompletionTokens, event.TotalTokens, event.TokenExtras)
	}
	if hasSSEUsageAlert(rc, "input_tokens", "merge_mismatch") ||
		hasSSEUsageAlert(rc, "total_tokens", "merge_mismatch") {
		t.Fatalf("valid OpenAI gross usage emitted merge alerts: %+v", rc.EventAlerts)
	}
}

func TestReconcileSSETerminalUsageForSettlement_DoesNotInventOpenAICacheAlias(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ExecutedOutboundProtocol = "openai"
	rc.InputTokens = 80
	rc.OutputTokens = 20
	rc.TotalTokens = 100
	rc.TokenSource = "provider"
	rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
		OutboundProtocol:             "openai",
		ProviderUsageComplete:        true,
		InputTokens:                  100,
		OutputTokens:                 20,
		CacheReadInputTokens:         40,
		PromptTokens:                 100,
		TotalTokens:                  120,
		TotalTokensReported:          true,
		InputTokensReported:          true,
		OutputTokensReported:         true,
		CacheReadInputTokensReported: true,
	}

	ReconcileSSETerminalUsageForSettlement(rc)

	if rc.InputTokens != 100 || rc.OutputTokens != 20 || rc.TotalTokens != 120 {
		t.Fatalf("tokens=%d/%d/%d, want validated snapshot projection 100/20/120",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	for _, key := range []string{"cache_read_input_tokens", "cached_tokens", "prompt_cache_hit_tokens"} {
		if _, invented := rc.TokenExtras[key]; invented {
			t.Fatalf("reconciliation invented cache alias %q: %+v", key, rc.TokenExtras)
		}
	}
}

func TestReconcileSSETerminalUsageForSettlement_PartialCacheAuthorityPreservesProjection(t *testing.T) {
	rc := model.NewRequestContext(60_000)
	t.Cleanup(func() { model.ReleaseRequestContext(rc) })
	rc.ExecutedOutboundProtocol = "anthropic"
	rc.InputTokens = 140612
	rc.OutputTokens = 165
	rc.TotalTokens = 140777
	rc.SetTokenExtra("cache_read_input_tokens", 140352)
	rc.SetTokenExtra("cache_creation_input_tokens", 10)
	rc.TokenSource = "provider"
	rc.SSETerminalUsage = &model.SSETerminalUsageSnapshot{
		OutboundProtocol:             "anthropic",
		ProviderUsageComplete:        true,
		InputTokens:                  250,
		OutputTokens:                 165,
		CacheReadInputTokens:         140352,
		PromptTokens:                 140602,
		TotalTokens:                  140767,
		InputTokensReported:          true,
		OutputTokensReported:         true,
		CacheReadInputTokensReported: true,
		// cache_creation_input_tokens is absent, so zero is not authoritative.
	}

	ReconcileSSETerminalUsageForSettlement(rc)

	if rc.InputTokens != 140612 || rc.OutputTokens != 165 || rc.TotalTokens != 140777 ||
		rc.TokenExtra("cache_creation_input_tokens") != 10 {
		t.Fatalf("partial reconciliation overwrote projection: tokens=%d/%d/%d extras=%+v",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens, rc.TokenExtras)
	}
	event := BuildUsageEvent(rc)
	if event.UsageEvidence == nil || event.UsageEvidence.Status != model.UsageEvidenceStatusPartial ||
		event.ProviderReconciliationRequired == nil || !*event.ProviderReconciliationRequired {
		t.Fatalf("partial evidence=%+v reconciliation=%v, want partial/true",
			event.UsageEvidence, event.ProviderReconciliationRequired)
	}
}
