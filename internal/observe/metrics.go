package observe

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// MetricsRecorder abstracts all gateway metric operations.
// Implementations: PrometheusRecorder (production), NoopRecorder (tests).
type MetricsRecorder interface {
	// RecordRequest increments the request counter and records duration.
	RecordRequest(path, statusClass string, durationSeconds float64)
	// IncInflight increments the in-flight request gauge.
	IncInflight()
	// DecInflight decrements the in-flight request gauge.
	DecInflight()
	// IncSSEActive increments the active SSE connections gauge.
	IncSSEActive()
	// DecSSEActive decrements the active SSE connections gauge.
	DecSSEActive()

	// RecordProviderRequest records a single upstream attempt (success or failure).
	RecordProviderRequest(provider, statusClass string, latencySeconds float64)
	// RecordTokenUsage records token consumption after a request completes.
	RecordTokenUsage(provider string, inputTokens, outputTokens int)
	// SetCircuitBreakerState updates the circuit breaker gauge: 0=closed 1=half-open 2=open.
	SetCircuitBreakerState(provider string, state int)

	// RecordSSEDisconnect (P0-3, 2026-05-25) increments the SSE disconnect
	// counter labelled by stage and reason. Stage values are the canonical
	// DisconnectStage strings: "before_upstream" / "stream_start" /
	// "stream_mid". Empty string normalizes to "unknown" so the metric
	// remains queryable for pre-upstream rejects that don't populate stage.
	// Reason mirrors rc.FailureReason at request end (e.g.
	// "first_token_timeout", "sse_write_failed", "sse_read_error",
	// "sse_context_cancelled").
	//
	// Enables fast SRE alerting on streaming truncation without depending
	// on a Kafka event consumer (RequestEvent.usage.disconnect_stage still
	// flows as the canonical fact for downstream analysis).
	RecordSSEDisconnect(stage, reason string)
}

// PrometheusRecorder implements MetricsRecorder using Prometheus.
type PrometheusRecorder struct {
	requestsTotal          *prometheus.CounterVec
	requestDurationSeconds *prometheus.HistogramVec
	inflightRequests       prometheus.Gauge
	sseActiveConnections   prometheus.Gauge
	// per-provider metrics
	providerRequestsTotal *prometheus.CounterVec
	providerLatency       *prometheus.HistogramVec
	providerTokensTotal   *prometheus.CounterVec
	circuitBreakerState   *prometheus.GaugeVec
	// streaming disconnects (P0-3, 2026-05-25)
	sseDisconnectTotal *prometheus.CounterVec
}

// NewPrometheusRecorder creates a PrometheusRecorder registered against the default registry.
func NewPrometheusRecorder() *PrometheusRecorder {
	return &PrometheusRecorder{
		requestsTotal: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_requests_total",
			Help: "Total HTTP requests by path and status class.",
		}, []string{"path", "status_class"}),
		requestDurationSeconds: promauto.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gw_request_duration_seconds",
			Help:    "End-to-end HTTP request duration in seconds.",
			Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60},
		}, []string{"path"}),
		inflightRequests: promauto.NewGauge(prometheus.GaugeOpts{
			Name: "gw_inflight_requests",
			Help: "Current number of in-flight HTTP requests.",
		}),
		sseActiveConnections: promauto.NewGauge(prometheus.GaugeOpts{
			Name: "gw_sse_active_connections",
			Help: "Current number of active SSE streaming connections.",
		}),
		providerRequestsTotal: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_provider_requests_total",
			Help: "Upstream provider requests by provider and HTTP status class.",
		}, []string{"provider", "status_class"}),
		providerLatency: promauto.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gw_provider_latency_seconds",
			Help:    "Round-trip latency to upstream provider.",
			Buckets: []float64{.05, .1, .25, .5, 1, 2, 5, 10, 30, 60},
		}, []string{"provider"}),
		providerTokensTotal: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_provider_tokens_total",
			Help: "Tokens consumed by upstream provider.",
		}, []string{"provider", "type"}),
		circuitBreakerState: promauto.NewGaugeVec(prometheus.GaugeOpts{
			Name: "gw_circuit_breaker_state",
			Help: "Circuit breaker state: 0=closed 1=half-open 2=open.",
		}, []string{"provider"}),
		sseDisconnectTotal: promauto.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_sse_disconnect_total",
			Help: "SSE stream disconnects by stage (before_upstream / stream_start / stream_mid / unknown) and reason (first_token_timeout / sse_read_error / sse_context_cancelled / sse_write_failed / etc).",
		}, []string{"stage", "reason"}),
	}
}

// NewPrometheusRecorderWithRegistry creates a PrometheusRecorder registered against
// the provided registry. Intended for tests that need an isolated registry.
func NewPrometheusRecorderWithRegistry(reg *prometheus.Registry) *PrometheusRecorder {
	f := promauto.With(reg)
	return &PrometheusRecorder{
		requestsTotal: f.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_requests_total",
			Help: "Total HTTP requests by path and status class.",
		}, []string{"path", "status_class"}),
		requestDurationSeconds: f.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gw_request_duration_seconds",
			Help:    "End-to-end HTTP request duration in seconds.",
			Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60},
		}, []string{"path"}),
		inflightRequests: f.NewGauge(prometheus.GaugeOpts{
			Name: "gw_inflight_requests",
			Help: "Current number of in-flight HTTP requests.",
		}),
		sseActiveConnections: f.NewGauge(prometheus.GaugeOpts{
			Name: "gw_sse_active_connections",
			Help: "Current number of active SSE streaming connections.",
		}),
		providerRequestsTotal: f.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_provider_requests_total",
			Help: "Upstream provider requests by provider and HTTP status class.",
		}, []string{"provider", "status_class"}),
		providerLatency: f.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gw_provider_latency_seconds",
			Help:    "Round-trip latency to upstream provider.",
			Buckets: []float64{.05, .1, .25, .5, 1, 2, 5, 10, 30, 60},
		}, []string{"provider"}),
		providerTokensTotal: f.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_provider_tokens_total",
			Help: "Tokens consumed by upstream provider.",
		}, []string{"provider", "type"}),
		circuitBreakerState: f.NewGaugeVec(prometheus.GaugeOpts{
			Name: "gw_circuit_breaker_state",
			Help: "Circuit breaker state: 0=closed 1=half-open 2=open.",
		}, []string{"provider"}),
		sseDisconnectTotal: f.NewCounterVec(prometheus.CounterOpts{
			Name: "gw_sse_disconnect_total",
			Help: "SSE stream disconnects by stage (before_upstream / stream_start / stream_mid / unknown) and reason (first_token_timeout / sse_read_error / sse_context_cancelled / sse_write_failed / etc).",
		}, []string{"stage", "reason"}),
	}
}

func (r *PrometheusRecorder) RecordRequest(path, statusClass string, durationSeconds float64) {
	r.requestsTotal.WithLabelValues(path, statusClass).Inc()
	r.requestDurationSeconds.WithLabelValues(path).Observe(durationSeconds)
}
func (r *PrometheusRecorder) IncInflight()  { r.inflightRequests.Inc() }
func (r *PrometheusRecorder) DecInflight()  { r.inflightRequests.Dec() }
func (r *PrometheusRecorder) IncSSEActive() { r.sseActiveConnections.Inc() }
func (r *PrometheusRecorder) DecSSEActive() { r.sseActiveConnections.Dec() }

func (r *PrometheusRecorder) RecordProviderRequest(provider, statusClass string, latencySeconds float64) {
	r.providerRequestsTotal.WithLabelValues(provider, statusClass).Inc()
	r.providerLatency.WithLabelValues(provider).Observe(latencySeconds)
}

func (r *PrometheusRecorder) RecordTokenUsage(provider string, inputTokens, outputTokens int) {
	r.providerTokensTotal.WithLabelValues(provider, "input").Add(float64(inputTokens))
	r.providerTokensTotal.WithLabelValues(provider, "output").Add(float64(outputTokens))
}

func (r *PrometheusRecorder) SetCircuitBreakerState(provider string, state int) {
	r.circuitBreakerState.WithLabelValues(provider).Set(float64(state))
}

func (r *PrometheusRecorder) RecordSSEDisconnect(stage, reason string) {
	if stage == "" {
		// Bound label cardinality — empty stage normalizes to a stable
		// value rather than an empty-string row that fragments queries.
		stage = "unknown"
	}
	if reason == "" {
		reason = "unknown"
	}
	r.sseDisconnectTotal.WithLabelValues(stage, reason).Inc()
}

// NoopRecorder is a no-op implementation for testing.
type NoopRecorder struct{}

func NewNoopRecorder() *NoopRecorder { return &NoopRecorder{} }

func (r *NoopRecorder) RecordRequest(_, _ string, _ float64)         {}
func (r *NoopRecorder) IncInflight()                                 {}
func (r *NoopRecorder) DecInflight()                                 {}
func (r *NoopRecorder) IncSSEActive()                                {}
func (r *NoopRecorder) DecSSEActive()                                {}
func (r *NoopRecorder) RecordProviderRequest(_, _ string, _ float64) {}
func (r *NoopRecorder) RecordTokenUsage(_ string, _, _ int)          {}
func (r *NoopRecorder) SetCircuitBreakerState(_ string, _ int)       {}
func (r *NoopRecorder) RecordSSEDisconnect(_, _ string)              {}
