package observe

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// scopedCBTransitions counts every state transition recorded by the
// scoped circuit breaker. Labels are bounded:
//
//	scope — "kr" / "am" / "pm" / "pe" (4 values)
//	from  — "closed" / "open" / "half_open"
//	to    — "closed" / "open" / "half_open"
//
// 4 × 3 × 3 = 36 series maximum; safe to scrape.
//
// Operational use:
//
//	rate(gw_scoped_cb_transitions_total{scope="pe",to="open"}[5m])
//	  → provider-endpoint just got force-opened (entire upstream down).
//	  PAGE-worthy.
//
//	increase(gw_scoped_cb_transitions_total{scope="pm",to="open"}[1h])
//	  → how many provider-model circuits opened in the last hour;
//	  spike = fallback storm guard activated, investigate upstream.
//
// Spec:
//
//	docs/2026-05-14-gateway-event-reliability-and-dr-design.md §6
//	docs/2026-05-14-gateway-enterprise-readiness-assessment.md 盲点 3
var scopedCBTransitions = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_scoped_cb_transitions_total",
	Help: "Scoped circuit-breaker state transitions, by scope (kr/am/pm/pe) and from/to state.",
}, []string{"scope", "from", "to"})

// RecordScopedCBTransition increments the counter for one transition.
// scope is the 2-letter tracker tag; old/new are the lowercased state
// strings ("closed" / "open" / "half_open").
func RecordScopedCBTransition(scope, oldState, newState string) {
	if scope == "" || oldState == "" || newState == "" {
		return
	}
	if oldState == newState {
		return
	}
	scopedCBTransitions.WithLabelValues(scope, oldState, newState).Inc()
}
