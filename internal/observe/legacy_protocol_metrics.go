package observe

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// legacyVendorProtocolNormalized counts binding-load normalizations of
// legacy vendor protocol values (glm / glm_coding / doubao_ark /
// azure_openai) to their pure wire dialect via
// bindingspec.CanonicalProtocol. The value label is bounded by that table
// (plus "unknown" for defensive empty input).
//
// G4 D2 lifecycle (design/G4-wire-purity-migration.md): Phase 1 wires the
// recording at BuildBindingIndex/configsync load — non-zero counts prove the
// alias window is doing work; Phase 2's republish drives it to zero; a
// sustained zero (≥2 weeks in prod) is the Phase 3 gate for deleting the
// vendor enum values. NOT WIRED YET — registered ahead of Phase 1 so
// dashboards/alerts can be prepared before the behavior change ships.
var legacyVendorProtocolNormalized = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_legacy_vendor_protocol_normalized_total",
	Help: "Legacy vendor protocol values normalized to a pure dialect at binding load (G4 D2); zero for two weeks in prod is the Phase 3 enum-deletion gate.",
}, []string{"value"})

// RecordLegacyVendorProtocolNormalized increments the G4 D2 normalization
// counter. Callers pass the ORIGINAL legacy value (e.g. "glm_coding"), not
// the canonical result — the metric answers "which legacy shapes are still
// arriving from redis".
func RecordLegacyVendorProtocolNormalized(value string) {
	legacyVendorProtocolNormalized.WithLabelValues(unknownIfEmpty(value)).Inc()
}
