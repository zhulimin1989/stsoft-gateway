package observe

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/tokenplatform/gateway/internal/model"
)

var providerReconciliationAnchorTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_provider_reconciliation_anchor_total",
	Help: "Upstream-written requests that ended without authoritative provider usage and require statement reconciliation.",
}, []string{"provider_id", "outbound_protocol", "stream_end_reason", "correlation_mode"})

func recordProviderReconciliationAnchor(rc *model.RequestContext) {
	if rc == nil {
		return
	}
	providerID := unknownIfEmpty(rc.ProviderID)
	protocol := rc.ExecutedOutboundProtocol
	if protocol == "" {
		protocol = rc.UpstreamProtocol
	}
	protocol = unknownIfEmpty(protocol)
	endReason := boundedStreamEndReason(rc.StreamEndReason)
	correlationMode := boundedRequestCorrelationMode(rc.UpstreamCorrelationMode)
	providerReconciliationAnchorTotal.WithLabelValues(providerID, protocol, endReason, correlationMode).Inc()

	RecordAlert(rc, "upstream_response", "provider_reconciliation", "provider_reconciliation_anchor", "critical",
		"upstream request was written but authoritative provider usage was not observed",
		map[string]any{
			"provider_id":         providerID,
			"outbound_protocol":   protocol,
			"stream_end_reason":   endReason,
			"correlation_mode":    correlationMode,
			"correlation_present": rc.UpstreamCorrelationID != "",
			"upstream_started":    rc.UpstreamStarted,
			"response_started":    rc.ResponseStarted,
		})
}

func boundedRequestCorrelationMode(mode string) string {
	switch mode {
	case model.RequestCorrelationGatewayHeader,
		model.RequestCorrelationUserAgent,
		model.RequestCorrelationGatewayHeaderAndUserAgent:
		return mode
	case "", model.RequestCorrelationNone:
		return "none"
	default:
		return "unknown"
	}
}
