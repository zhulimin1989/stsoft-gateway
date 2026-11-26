package observe

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// redisFailOpenTotal tracks every fail-open event triggered by a
// Redis error in a callsite where degraded behaviour is preferable to
// hard failure (rate limits, idempotency, abuse counters).
//
// Labels:
//
//	purpose — short identifier for the guarded operation. Stable set:
//	          "rate_limit" / "tpm" / "concurrency" / "lease" /
//	          "idempotency" / "abuse" / "platform_rpm" / ...
//	error   — short error class. Stable set:
//	          "timeout" / "connection" / "other".
//
// Spec:
//
//	docs/2026-05-14-gateway-event-reliability-and-dr-design.md §4.3 / §6.6
//	docs/2026-05-14-gateway-enterprise-readiness-assessment.md §3⑤
var redisFailOpenTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_redis_fail_open_total",
	Help: "Count of fail-open events triggered by Redis errors. Each increment means a request was allowed through despite an error from a Redis-backed gate (rate limit / idempotency / abuse / etc).",
}, []string{"purpose", "error"})

// RecordRedisFailOpen increments the fail-open counter for `purpose`.
// Callers MUST follow this with their own log line / fallback action;
// this function only emits the metric.
func RecordRedisFailOpen(purpose, errClass string) {
	redisFailOpenTotal.WithLabelValues(purpose, errClass).Inc()
}

// ClassifyRedisError reduces an arbitrary Redis error to a stable
// label value for the metric. Keeps the cardinality bounded — full
// error messages would explode label combinations.
func ClassifyRedisError(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	switch {
	case containsAny(msg, "context deadline exceeded", "i/o timeout", "deadline"):
		return "timeout"
	case containsAny(msg, "connection refused", "broken pipe", "EOF", "no route to host"):
		return "connection"
	default:
		return "other"
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if indexOf(s, sub) >= 0 {
			return true
		}
	}
	return false
}

// indexOf — small inline strings.Contains to avoid importing strings
// here just for one call (the file is import-light by design).
func indexOf(s, sub string) int {
	if len(sub) == 0 {
		return 0
	}
	if len(sub) > len(s) {
		return -1
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
