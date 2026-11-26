package observe_test

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/tokenplatform/gateway/internal/observe"
)

func TestPrometheusRecorder_ImplementsInterface(t *testing.T) {
	var _ observe.MetricsRecorder = observe.NewPrometheusRecorder()
}

func TestNoopRecorder_ImplementsInterface(t *testing.T) {
	var _ observe.MetricsRecorder = observe.NewNoopRecorder()
}

// F2 (audit): NoopRecorder no-panic tests removed — trivially pass (calls
// on empty methods never panic), no value. Interface conformance is
// already covered by TestNoopRecorder_ImplementsInterface above.

// F1 (audit): TestPrometheusRecorder_NewMethods_NoPanic was a fake test —
// invoked three new methods but never asserted that the prometheus
// registry actually recorded anything. Renamed + assertions added.
func TestPrometheusRecorder_NewMethods_RecordsToRegistry(t *testing.T) {
	reg := prometheus.NewRegistry()
	r := observe.NewPrometheusRecorderWithRegistry(reg)
	r.RecordProviderRequest("openai", "2xx", 0.05)
	r.RecordTokenUsage("openai", 50, 75)
	r.SetCircuitBreakerState("openai", 0)

	if got := getCounterValue(reg, "gw_provider_requests_total",
		map[string]string{"provider": "openai", "status_class": "2xx"}); got != 1 {
		t.Errorf("provider_requests_total: want 1, got %v", got)
	}
	if got := getCounterValue(reg, "gw_provider_tokens_total",
		map[string]string{"provider": "openai", "type": "input"}); got != 50 {
		t.Errorf("tokens_total input: want 50, got %v", got)
	}
	if got := getCounterValue(reg, "gw_provider_tokens_total",
		map[string]string{"provider": "openai", "type": "output"}); got != 75 {
		t.Errorf("tokens_total output: want 75, got %v", got)
	}
	if got := getGaugeValue(reg, "gw_circuit_breaker_state",
		map[string]string{"provider": "openai"}); got != 0 {
		t.Errorf("circuit_breaker_state: want 0, got %v", got)
	}
}

func getCounterValue(reg *prometheus.Registry, metricName string, labels map[string]string) float64 {
	metrics, err := reg.Gather()
	if err != nil {
		return -1
	}
	for _, mf := range metrics {
		if mf.GetName() == metricName {
			for _, m := range mf.GetMetric() {
				match := true
				for labelName, labelValue := range labels {
					found := false
					for _, label := range m.GetLabel() {
						if label.GetName() == labelName && label.GetValue() == labelValue {
							found = true
							break
						}
					}
					if !found {
						match = false
						break
					}
				}
				if match {
					return m.GetCounter().GetValue()
				}
			}
		}
	}
	return -1
}

func getGaugeValue(reg *prometheus.Registry, metricName string, labels map[string]string) float64 {
	metrics, err := reg.Gather()
	if err != nil {
		return -1
	}
	for _, mf := range metrics {
		if mf.GetName() == metricName {
			for _, m := range mf.GetMetric() {
				match := true
				for labelName, labelValue := range labels {
					found := false
					for _, label := range m.GetLabel() {
						if label.GetName() == labelName && label.GetValue() == labelValue {
							found = true
							break
						}
					}
					if !found {
						match = false
						break
					}
				}
				if match {
					return m.GetGauge().GetValue()
				}
			}
		}
	}
	return -1
}

func TestPrometheusRecorder_RecordProviderRequest_IncrementsCounter(t *testing.T) {
	reg := prometheus.NewRegistry()
	r := observe.NewPrometheusRecorderWithRegistry(reg)

	r.RecordProviderRequest("openai", "2xx", 0.1)
	r.RecordProviderRequest("openai", "2xx", 0.2)
	r.RecordProviderRequest("openai", "4xx", 0.05)

	got2xx := getCounterValue(reg, "gw_provider_requests_total", map[string]string{"provider": "openai", "status_class": "2xx"})
	if got2xx != 2 {
		t.Errorf("expected 2 for 2xx counter, got %v", got2xx)
	}
	got4xx := getCounterValue(reg, "gw_provider_requests_total", map[string]string{"provider": "openai", "status_class": "4xx"})
	if got4xx != 1 {
		t.Errorf("expected 1 for 4xx counter, got %v", got4xx)
	}
}

func TestPrometheusRecorder_SetCircuitBreakerState_SetsGauge(t *testing.T) {
	reg := prometheus.NewRegistry()
	r := observe.NewPrometheusRecorderWithRegistry(reg)

	r.SetCircuitBreakerState("anthropic", 2) // open
	got := getGaugeValue(reg, "gw_circuit_breaker_state", map[string]string{"provider": "anthropic"})
	if got != 2 {
		t.Errorf("expected gauge=2 (open), got %v", got)
	}

	r.SetCircuitBreakerState("anthropic", 0) // closed
	got = getGaugeValue(reg, "gw_circuit_breaker_state", map[string]string{"provider": "anthropic"})
	if got != 0 {
		t.Errorf("expected gauge=0 (closed), got %v", got)
	}
}

// Tenant metrics (gw_tenant_store_lookup_total / gw_tenant_bucket_decisions_total)
// retired with TenantStore + TenantBucketChecker (publisher V2 spec §23.1).

// P0-3 (2026-05-25): gw_sse_disconnect_total enables fast SRE alerting on
// streaming truncation without depending on a Kafka event consumer. The
// stage label distinguishes "headers received but no body" (stream_start —
// usually upstream timeout / refusal) from "partial body received then cut"
// (stream_mid — usually ALB idle or client disconnect). The reason label
// pins which classification site fired (first_token_timeout / sse_read_error
// / sse_context_cancelled / sse_write_failed / ...).

func TestPrometheusRecorder_RecordSSEDisconnect_IncrementsCounter(t *testing.T) {
	reg := prometheus.NewRegistry()
	r := observe.NewPrometheusRecorderWithRegistry(reg)

	r.RecordSSEDisconnect("stream_mid", "sse_write_failed")
	r.RecordSSEDisconnect("stream_mid", "sse_write_failed")
	r.RecordSSEDisconnect("stream_start", "first_token_timeout")

	gotMid := getCounterValue(reg, "gw_sse_disconnect_total",
		map[string]string{"stage": "stream_mid", "reason": "sse_write_failed"})
	if gotMid != 2 {
		t.Errorf("expected 2 stream_mid/sse_write_failed events, got %v", gotMid)
	}
	gotStart := getCounterValue(reg, "gw_sse_disconnect_total",
		map[string]string{"stage": "stream_start", "reason": "first_token_timeout"})
	if gotStart != 1 {
		t.Errorf("expected 1 stream_start/first_token_timeout event, got %v", gotStart)
	}
}

func TestPrometheusRecorder_RecordSSEDisconnect_EmptyStageNormalized(t *testing.T) {
	// Some failure paths set FailureReason without setting DisconnectStage
	// (pre-upstream rejects, before applyStreamedTokenFallback fires).
	// Recording with empty stage MUST still emit a row so SREs don't lose
	// observability on those paths — label it "unknown" to keep the
	// label-value cardinality bounded.
	reg := prometheus.NewRegistry()
	r := observe.NewPrometheusRecorderWithRegistry(reg)

	r.RecordSSEDisconnect("", "policy_reject")

	got := getCounterValue(reg, "gw_sse_disconnect_total",
		map[string]string{"stage": "unknown", "reason": "policy_reject"})
	if got != 1 {
		t.Errorf("expected stage normalized to 'unknown', got value=%v", got)
	}
}
