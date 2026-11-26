package ingress

import (
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/tokenplatform/gateway/internal/model"
)

// ConnectionMetrics exposes real-time connection counters.
// SSEActive is used by the graceful drain loop in main.go.
var ConnectionMetrics = &connMetrics{}

type connMetrics struct {
	ActiveRequests atomic.Int64 // in-flight requests (all types)
	SSEActive      atomic.Int64 // in-flight SSE streaming connections
}

func (m *connMetrics) ActiveRequestCount() int64 { return m.ActiveRequests.Load() }
func (m *connMetrics) SSEActiveCount() int64     { return m.SSEActive.Load() }

// ReadinessGate controls whether the server accepts new non-probe
// requests. Lifecycle:
//
//  1. Process startup: gate starts CLOSED (false). New pods don't enter
//     LB rotation until the runtime has loaded ModelCatalog and KeyPool
//     from Redis (or local snapshot fallback) — otherwise the pod would
//     accept traffic and immediately return MODEL_NOT_FOUND.
//
//  2. After mustLoadRuntimeConfig + non-empty config + emitter wired:
//     main.go calls MarkReady() to open the gate.
//
//  3. Graceful shutdown: main.go calls MarkDraining() before
//     httpSrv.Shutdown to stop the LB from sending new connections.
//
//  4. Runtime Redis/Kafka degradation does NOT close the gate. Already-
//     loaded config keeps serving via in-memory cache; readiness flip
//     would cause flapping during transient blips. The "I can serve
//     requests with my current config" predicate is monotonic per pod.
//
// Spec:
//
//	docs/2026-05-14-gateway-event-reliability-and-dr-design.md §4
//	docs/2026-05-14-gateway-enterprise-readiness-assessment.md §3③
var ReadinessGate atomic.Bool

var billingOutletRequired atomic.Bool
var billingOutletAvailable atomic.Bool

var billingOutletAvailableGauge = promauto.NewGauge(prometheus.GaugeOpts{
	Name: "gw_billing_outlet_available",
	Help: "Whether a billing_required Gateway currently has a durable UsageEvent outlet.",
})

var billingOutletDualFailureTotal = promauto.NewCounter(prometheus.CounterOpts{
	Name: "gw_billing_outlet_dual_failure_total",
	Help: "Transitions where both Kafka delivery and PostgreSQL outbox persistence failed for a UsageEvent.",
})

// ConfigureBillingOutlet sets the financial-fact availability predicate.
// best_effort deployments never gate traffic on this value. billing_required
// deployments expose it through readiness and the business-request middleware.
func ConfigureBillingOutlet(required, available bool) {
	billingOutletRequired.Store(required)
	billingOutletAvailable.Store(available)
	if !required || available {
		billingOutletAvailableGauge.Set(1)
	} else {
		billingOutletAvailableGauge.Set(0)
	}
}

func MarkBillingOutletAvailable() {
	billingOutletAvailable.Store(true)
	billingOutletAvailableGauge.Set(1)
}

func MarkBillingOutletUnavailable() {
	wasAvailable := billingOutletAvailable.Swap(false)
	if billingOutletRequired.Load() {
		billingOutletAvailableGauge.Set(0)
		if wasAvailable {
			billingOutletDualFailureTotal.Inc()
		}
	}
}

func IsBillingOutletAvailable() bool {
	return !billingOutletRequired.Load() || billingOutletAvailable.Load()
}

// MarkReady opens the readiness gate. Call once after the runtime has
// loaded a non-empty config snapshot and is prepared to serve traffic.
// Idempotent; safe to call multiple times.
func MarkReady() {
	ReadinessGate.Store(true)
	startupComplete.Store(true)
	model.MarkGatewayReady()
}

// MarkDraining closes the readiness gate so the LB stops sending new
// connections. Called from main.go's graceful-shutdown path.
func MarkDraining() {
	ReadinessGate.Store(false)
	model.MarkGatewayDraining()
}

// IsReady reports the current readiness state. Used by /ready handler
// and by the metrics layer.
func IsReady() bool {
	return ReadinessGate.Load() && IsBillingOutletAvailable()
}

// Note: no init() that sets the gate. The zero value (false) is the
// intended initial state — process startup must explicitly call
// MarkReady() once config is loaded.
