package observe

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// sseUsageMergeAnomalies counts cumulative usage snapshots that could not be
// merged safely. field and reason are normalized to closed enums below so an
// upstream payload can never introduce unbounded metric labels.
var sseUsageMergeAnomalies = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_sse_usage_merge_anomaly_total",
	Help: "SSE cumulative usage merge anomalies by provider, outbound protocol, field, and reason.",
}, []string{"provider_id", "outbound_protocol", "field", "reason"})

// RecordSSEUsageMergeAnomaly increments the immediate Prometheus signal and
// appends the request-scoped forensic record that will be copied into the
// RequestEvent. Token values stay out of metric labels to keep cardinality
// bounded; they are safe as structured alert attributes.
func RecordSSEUsageMergeAnomaly(
	rc *model.RequestContext,
	field, reason string,
	expected, reported, merged int,
) {
	field = boundedSSEUsageField(field)
	reason = boundedSSEUsageReason(reason)

	providerID := "unknown"
	outboundProtocol := "unknown"
	if rc != nil {
		providerID = unknownIfEmpty(rc.ProviderID)
		outboundProtocol = rc.ExecutedOutboundProtocol
		if outboundProtocol == "" {
			outboundProtocol = rc.UpstreamProtocol
		}
		if outboundProtocol == "" && rc.SSETerminalUsage != nil {
			outboundProtocol = rc.SSETerminalUsage.OutboundProtocol
		}
		outboundProtocol = unknownIfEmpty(outboundProtocol)
	}
	sseUsageMergeAnomalies.WithLabelValues(providerID, outboundProtocol, field, reason).Inc()

	severity := "warning"
	if reason == "merge_mismatch" || reason == "invalid_value" || reason == "non_monotonic" ||
		reason == "terminal_usage_missing" || reason == "terminal_usage_partial" {
		severity = "critical"
	}
	attrs := map[string]any{
		"field":             field,
		"expected_value":    expected,
		"reported_value":    reported,
		"merged_value":      merged,
		"outbound_protocol": outboundProtocol,
	}
	if rc != nil && rc.SSETerminalUsage != nil {
		if present, ok := terminalUsageFieldPresence(rc.SSETerminalUsage, field); ok {
			attrs["terminal_field_reported"] = present
		}
	}
	if !hasSSEUsageAlert(rc, field, reason) {
		RecordAlert(rc, "upstream_response", "usage_merge", reason, severity,
			"SSE cumulative usage merge anomaly", attrs)
	}
}

// validateSSETerminalUsageEvent compares the independent provider terminal
// snapshot captured by the SSE parser with the concrete UsageEvent projection
// that is about to be emitted. It intentionally runs in a different phase from
// parsing so a dropped terminal input value is observable rather than becoming
// a self-consistent but wrong prompt/cache split.
func validateSSETerminalUsageEvent(rc *model.RequestContext, event *model.UsageEvent) {
	if rc == nil || event == nil || rc.SSETerminalUsage == nil {
		return
	}
	snapshot := rc.SSETerminalUsage
	cacheRead := projectedCacheReadTokens(event)
	cacheCreate := int(event.TokenExtras["cache_creation_input_tokens"])

	// A positive provider-derived prompt count is independently
	// actionable evidence. Alert even when output/cache presence is incomplete;
	// gating this on ProviderUsageComplete would reproduce the GLM-5.2 blind
	// spot whenever the final delta omitted another usage dimension.
	inputCheckedBeforeCompleteGate := snapshot.InputTokensReported && snapshot.PromptTokens > 0
	if inputCheckedBeforeCompleteGate && event.PromptTokens != snapshot.PromptTokens {
		RecordSSEUsageMergeAnomaly(rc, "input_tokens", "merge_mismatch",
			snapshot.PromptTokens, snapshot.PromptTokens, event.PromptTokens)
	}
	if !snapshot.ProviderUsageComplete {
		return
	}
	// Complete snapshots also validate explicit zero and legacy snapshots that
	// predate field-presence flags. Skip only the comparison already performed
	// above so the metric cannot be counted twice.
	if !inputCheckedBeforeCompleteGate && event.PromptTokens != snapshot.PromptTokens {
		RecordSSEUsageMergeAnomaly(rc, "input_tokens", "merge_mismatch",
			snapshot.PromptTokens, snapshot.PromptTokens, event.PromptTokens)
	}
	if snapshot.CacheReadInputTokensReported && cacheRead != snapshot.CacheReadInputTokens {
		RecordSSEUsageMergeAnomaly(rc, "cache_read_input_tokens", "merge_mismatch",
			snapshot.CacheReadInputTokens, snapshot.CacheReadInputTokens, cacheRead)
	}
	if snapshot.CacheCreationInputTokensReported && cacheCreate != snapshot.CacheCreationInputTokens {
		RecordSSEUsageMergeAnomaly(rc, "cache_creation_input_tokens", "merge_mismatch",
			snapshot.CacheCreationInputTokens, snapshot.CacheCreationInputTokens, cacheCreate)
	}
	if event.CompletionTokens != snapshot.OutputTokens {
		RecordSSEUsageMergeAnomaly(rc, "output_tokens", "merge_mismatch",
			snapshot.OutputTokens, snapshot.OutputTokens, event.CompletionTokens)
	}
	if !providerUsageRequiredDimensionsPresent(snapshot) {
		// Do not derive a complete aggregate from an omitted protocol-required
		// bucket. Explicitly reported fields above remain independently checked.
		return
	}
	if event.TotalTokens != snapshot.TotalTokens {
		RecordSSEUsageMergeAnomaly(rc, "total_tokens", "merge_mismatch",
			snapshot.TotalTokens, snapshot.TotalTokens, event.TotalTokens)
	}
}

// ReconcileSSETerminalUsageForSettlement runs before quota settlement. It
// compares the independent provider terminal snapshot with the mutable
// RequestContext projection, records any mismatch, and then restores the
// provider snapshot so later code cannot silently settle a smaller value.
// Exact replacement requires protocol-complete presence; partial/estimated
// streams retain their existing numeric projection and internal reconciliation
// flag so an omitted cache bucket is never silently confirmed as authoritative
// zero. Evidence incompleteness does not invalidate the numeric projection or
// decide customer settlement.
func ReconcileSSETerminalUsageForSettlement(rc *model.RequestContext) {
	if rc == nil || rc.SSETerminalUsage == nil {
		return
	}
	snapshot := rc.SSETerminalUsage
	validateSSETerminalUsageEvent(rc, BuildUsageEvent(rc))
	if !snapshot.IsCompleteAndValid() || !providerUsageRequiredDimensionsPresent(snapshot) {
		// Preserve the already projected numeric values, but never overwrite
		// them from an absent cache/input dimension whose Go zero is not
		// authoritative. UsageEvent will retain partial/invalid evidence for
		// internal provider reconciliation without turning that audit state into
		// a customer-settlement verdict.
		return
	}

	// Provider decoders own wire-family semantics and publish the validated
	// settlement projection on the snapshot. Reconciliation restores that
	// projection without changing the stream authority selected by transport
	// finalization (for example, an OpenAI usage frame followed by truncated EOF
	// remains estimated).
	rc.InputTokens = snapshot.PromptTokens
	rc.OutputTokens = snapshot.OutputTokens
	rc.TotalTokens = snapshot.TotalTokens

	// Anthropic's cache keys are the canonical wire fields, so a complete
	// independent snapshot can repair a lost or corrupted projection exactly.
	// OpenAI-compatible cache spellings remain parser-owned aliases and must not
	// be manufactured here.
	if snapshot.OutboundProtocol == bindingspec.OutboundAnthropic {
		rc.SetTokenExtra("cache_read_input_tokens", int64(snapshot.CacheReadInputTokens))
		rc.SetTokenExtra("cache_creation_input_tokens", int64(snapshot.CacheCreationInputTokens))
	}
}

func projectedCacheReadTokens(event *model.UsageEvent) int {
	if event == nil {
		return 0
	}
	for _, key := range []string{
		"cache_read_input_tokens",
		"cached_tokens",
		"prompt_cache_hit_tokens",
	} {
		if value, present := event.TokenExtras[key]; present {
			return int(value)
		}
	}
	return 0
}

func boundedSSEUsageField(field string) string {
	switch field {
	case "input_tokens", "prompt_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens", "total_tokens",
		"ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens", "web_search_requests", "container_use_input_tokens":
		return field
	default:
		return "unknown"
	}
}

func hasSSEUsageAlert(rc *model.RequestContext, field, reason string) bool {
	if rc == nil {
		return false
	}
	for _, alert := range rc.EventAlerts {
		if alert.Type == "usage_merge" && alert.Code == reason && alert.Attributes["field"] == field {
			return true
		}
	}
	return false
}

func terminalUsageFieldPresence(snapshot *model.SSETerminalUsageSnapshot, field string) (bool, bool) {
	if snapshot == nil {
		return false, false
	}
	switch field {
	case "input_tokens":
		return snapshot.InputTokensReported, true
	case "output_tokens":
		return snapshot.OutputTokensReported, true
	case "cache_read_input_tokens":
		return snapshot.CacheReadInputTokensReported, true
	case "cache_creation_input_tokens":
		return snapshot.CacheCreationInputTokensReported, true
	case "total_tokens":
		return snapshot.ProviderUsageComplete, true
	default:
		return false, false
	}
}

func boundedSSEUsageReason(reason string) string {
	switch reason {
	case "merge_mismatch", "non_monotonic", "invalid_value", "terminal_usage_missing",
		"terminal_usage_partial", "terminal_usage_disconnected":
		return reason
	default:
		return "unknown"
	}
}
