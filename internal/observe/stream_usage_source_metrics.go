package observe

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

var streamUsageSourceTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_stream_usage_source_total",
	Help: "Completed upstream streams by provider, protocol, token source, and bounded stream end reason.",
}, []string{"provider_id", "outbound_protocol", "token_source", "stream_end_reason"})

// RecordStreamUsageSource is called once when HTTPTransport.Stream returns.
// Besides the low-cardinality counter, a normally terminated OpenAI-wire
// stream that still relied on estimation gets a request-scoped alert so it is
// visible immediately in RequestEvent without waiting for spreadsheet
// reconciliation.
func RecordStreamUsageSource(rc *model.RequestContext, providerID, outboundProtocol string) {
	if rc == nil || !rc.Stream || rc.TokenSource == "" {
		return
	}
	providerID = unknownIfEmpty(providerID)
	outboundProtocol = unknownIfEmpty(outboundProtocol)
	tokenSource := boundedStreamTokenSource(rc.TokenSource)
	endReason := boundedStreamEndReason(rc.StreamEndReason)
	streamUsageSourceTotal.WithLabelValues(providerID, outboundProtocol, tokenSource, endReason).Inc()

	if bindingspec.WireProfileForProtocol(outboundProtocol) == bindingspec.OutboundOpenAI &&
		endReason == model.StreamEndNormal && tokenSource != "provider" {
		RecordAlert(rc, "upstream_response", "stream_usage", "normal_stream_estimated", "warning",
			"normally completed OpenAI-compatible stream used estimated token counts",
			map[string]any{
				"provider_id":       providerID,
				"outbound_protocol": outboundProtocol,
				"token_source":      tokenSource,
				"stream_end_reason": endReason,
			})
	}
}

func boundedStreamTokenSource(source string) string {
	switch source {
	case "provider", "estimated", "estimated_tokenizer":
		return source
	default:
		return "other"
	}
}

func boundedStreamEndReason(reason string) string {
	switch reason {
	case model.StreamEndNormal,
		model.StreamEndTruncated,
		model.StreamEndClientDisconnect,
		model.StreamEndProviderError,
		model.StreamEndFirstTokenTimeout,
		model.StreamEndIdleTimeout,
		model.StreamEndHardTimeout,
		model.StreamEndParkedAfterFinish,
		model.StreamEndTransformError,
		model.StreamEndServerShutdown:
		return reason
	default:
		return "unknown"
	}
}
