package observe

import (
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// OperationMode is the gateway's declared operating mode. Used by SRE
// dashboards / alerting to distinguish "everything fine" from "service
// degraded" from "service running but losing observability".
//
// State machine:
//
//	NORMAL    → all dependencies healthy
//	DEGRADED  → some dependency degraded but no calling-side impact
//	            (e.g. Redis stale, fallback to memory cache; Kafka
//	            slow, events going to outbox)
//	DISASTER  → both event-tier dependencies down (Kafka + outbox);
//	            calling-side still served but billing /audit lag is
//	            unbounded. PAGE-worthy.
//	DOWN      → critical hard failure where requests cannot be served.
//	            Reserved for future use; currently the process exits
//	            instead.
//
// Spec:
//
//	docs/2026-05-14-gateway-event-reliability-and-dr-design.md §5
type OperationMode int32

const (
	OperationModeNormal OperationMode = iota
	OperationModeDegraded
	OperationModeDisaster
	OperationModeDown
)

func (m OperationMode) String() string {
	switch m {
	case OperationModeNormal:
		return "normal"
	case OperationModeDegraded:
		return "degraded"
	case OperationModeDisaster:
		return "disaster"
	case OperationModeDown:
		return "down"
	default:
		return "unknown"
	}
}

// currentMode holds the live mode. atomic.Int32 because reads happen
// on every request and we want no lock contention; writes are rare.
var currentMode atomic.Int32

// operationModeGauge: Prometheus gauge mirrors currentMode for scraping.
// Encoded as the OperationMode int value so PromQL queries can compare:
//
//	gw_operation_mode == 0   # normal
//	gw_operation_mode >= 2   # disaster or worse
var operationModeGauge = promauto.NewGauge(prometheus.GaugeOpts{
	Name: "gw_operation_mode",
	Help: "Current gateway operation mode (0=normal, 1=degraded, 2=disaster, 3=down). Set via observe.SetOperationMode.",
})

// modeTransitionsTotal counts mode transitions for alert routing on
// "we entered disaster N times in the last hour".
var modeTransitionsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_operation_mode_transitions_total",
	Help: "Number of operation-mode transitions, labelled by from/to.",
}, []string{"from", "to"})

// SetOperationMode flips the live mode. Idempotent for same-mode
// writes (no metric churn, no log). Emits a slog warn / error on a
// transition into a worse state and a slog info on recovery.
//
// Callers: this is meant to be set by a single goroutine that owns the
// "what mode are we in" judgement — typically a periodic health-check
// loop reading event-tier counters. Don't call from request hot path.
func SetOperationMode(next OperationMode) {
	prev := OperationMode(currentMode.Swap(int32(next)))
	if prev == next {
		return
	}
	operationModeGauge.Set(float64(next))
	modeTransitionsTotal.WithLabelValues(prev.String(), next.String()).Inc()

	logArgs := []any{
		"event", "operation_mode_change",
		"from", prev.String(),
		"to", next.String(),
		"ts", time.Now().UTC().Format(time.RFC3339Nano),
	}
	switch {
	case next > prev:
		// Escalation — degraded → disaster, etc.
		slog.Warn("gateway operation mode escalated", logArgs...)
	case next < prev:
		// Recovery
		slog.Info("gateway operation mode recovered", logArgs...)
	}
}

// GetOperationMode returns the live mode. Cheap; safe for hot-path
// reads (used by §5 DISASTER short-circuit logic in future tasks).
func GetOperationMode() OperationMode {
	return OperationMode(currentMode.Load())
}

func init() {
	// Gauge starts at 0 (normal). Real state is established by the
	// health-check loop once dependencies are wired.
	operationModeGauge.Set(float64(OperationModeNormal))
}
