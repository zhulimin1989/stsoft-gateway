package observe

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var streamUsageDrainTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_stream_usage_drain_total",
	Help: "Short-tail SSE usage drain attempts by provider and result.",
}, []string{"provider_id", "result"})

var streamBodyExhaustedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_stream_body_exhausted_total",
	Help: "Streams whose upstream body already hit EOF so short-tail drain was not attempted.",
}, []string{"provider_id"})

var streamOptionsRejectTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_stream_options_reject_total",
	Help: "Upstream 4xx responses whose body mentions stream_options or include_usage after injection.",
}, []string{"provider_id"})

// RecordStreamUsageDrain increments the short-tail drain counter.
// result is a bounded label (recovered / recovered_unconfirmed / missed /
// skipped_* / rejected_invalid). skipped_exhausted is no longer recorded
// here — use RecordStreamBodyExhausted so recovery-rate denominators stay clean.
func RecordStreamUsageDrain(providerID, result string) {
	providerID = unknownIfEmpty(providerID)
	switch result {
	case "recovered", "recovered_unconfirmed", "missed", "skipped_busy", "skipped_disabled",
		"skipped_unneeded", "skipped_parked", "rejected_invalid":
	default:
		result = "other"
	}
	streamUsageDrainTotal.WithLabelValues(providerID, result).Inc()
}

// RecordStreamBodyExhausted counts clean upstream EOFs that skipped drain.
func RecordStreamBodyExhausted(providerID string) {
	streamBodyExhaustedTotal.WithLabelValues(unknownIfEmpty(providerID)).Inc()
}

// RecordStreamOptionsReject counts 4xx bodies that look like a stream_options reject.
func RecordStreamOptionsReject(providerID string) {
	streamOptionsRejectTotal.WithLabelValues(unknownIfEmpty(providerID)).Inc()
}
