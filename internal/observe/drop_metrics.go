package observe

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// DroppedSource exposes a single int64 cumulative drop counter, updated
// in the hot path via atomic.Int64 and read by Prometheus on scrape.
//
// Implemented by:
//   - *observe.BufferedEmitter   (dropped events from observability pipeline)
//   - *dispatch.PostProcessPool  (dropped post-process tasks)
//
// Rather than calling a recorder method on every drop (which would add a
// lock-contended Prometheus update to the hot path), we use NewCounterFunc
// to lazily evaluate the counter at /metrics scrape time.
type DroppedSource interface {
	DroppedCount() int64
}

// RegisterDroppedCounter registers a Prometheus counter that exposes
// src.DroppedCount() at scrape time. Counter is registered against the
// default registry via promauto; in tests use
// RegisterDroppedCounterWithRegistry to keep test registries isolated.
//
// `name` should be a Prometheus metric name (snake_case, _total suffix).
// `kind` becomes a const label so multiple sources of the same shape can
// share a single metric name (e.g. several BufferedEmitter instances).
func RegisterDroppedCounter(name, help, kind string, src DroppedSource) {
	if src == nil {
		return
	}
	promauto.NewCounterFunc(prometheus.CounterOpts{
		Name:        name,
		Help:        help,
		ConstLabels: prometheus.Labels{"kind": kind},
	}, func() float64 {
		return float64(src.DroppedCount())
	})
}

// RegisterDroppedCounterWithRegistry is the testing variant — same
// behavior but registers against a caller-supplied registry instead of
// the default one. Tests that spin up multiple gateway instances or
// repeatedly call this code path should use this to avoid
// "duplicate metrics collector registration" panics.
func RegisterDroppedCounterWithRegistry(reg *prometheus.Registry, name, help, kind string, src DroppedSource) {
	if src == nil || reg == nil {
		return
	}
	f := promauto.With(reg)
	f.NewCounterFunc(prometheus.CounterOpts{
		Name:        name,
		Help:        help,
		ConstLabels: prometheus.Labels{"kind": kind},
	}, func() float64 {
		return float64(src.DroppedCount())
	})
}
