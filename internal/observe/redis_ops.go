package observe

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// redisOpsTotal counts Redis operations on the config / hot-path data
// plane, bucketed by purpose. Its primary job in the hot-path snapshot
// work is to PROVE that the snapshot/TTL optimizations actually cut
// background and fallback Redis traffic: in steady state the
// purpose="config_fallback" series must trend to ~0 once a domain's
// in-memory view is authoritative (no TTL expiry → no hot-path HGet
// miss-fallback), and purpose="config_revision" stays cheap relative to
// the eliminated full HGETALL.
//
// Labels:
//
//	purpose — short identifier for the Redis access reason. Stable set
//	          (extend as later phases instrument their callsites):
//	          "config_revision" — periodic domain revision GET.
//	          "config_fallback" — hot-path miss-fallback HGet/LoadAll
//	                              (catalog / provider) — should be ~0.
//	          future: "keymeta" / "balance" / "rate_limit" / "budget" /
//	                  "event_sink".
//
// MUST NOT carry any label derived from a plaintext upstream key —
// purpose is a fixed, low-cardinality enum.
//
// Design ref: docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md
// §13 Phase 2 (item 3) + Phase 1 observability gate (§7.4.4 指标门槛).
var redisOpsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_redis_ops_total",
	Help: "Redis operations on the config/hot-path data plane by purpose. config_fallback should trend to ~0 in steady state once in-memory views are authoritative.",
}, []string{"purpose"})

// Stable purpose label values. Use these constants instead of bare
// strings so the metric's cardinality stays a closed set.
const (
	RedisOpConfigRevision = "config_revision"
	RedisOpConfigFallback = "config_fallback"
)

// RecordRedisOp increments the Redis-op counter for `purpose`. Callers
// pass one of the RedisOp* constants; this function only emits the
// metric and does no Redis work itself.
func RecordRedisOp(purpose string) {
	redisOpsTotal.WithLabelValues(purpose).Inc()
}
