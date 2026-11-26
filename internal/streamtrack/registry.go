// Package streamtrack tracks in-flight SSE upstream streams so operators
// can observe them (gw_inflight_streams) and emergency-drain them by
// upstream key (key leak / upstream ban / mis-route → fast bleed-stop).
//
// Phase 4.5 of docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md
// (§11 / §13 Phase 4.5). The registry is a process-global singleton because
// in-flight streams are inherently per-process; this keeps the transport
// and admin surfaces from threading a dependency through every constructor.
package streamtrack

import (
	"context"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// inflightStreams gauges currently-open upstream SSE streams by provider
// and upstream key id. Labels are safe internal identifiers only — never a
// plaintext key (design §11 / §7.4.4 红线). upstream_key_id is the PoolKey
// internal UUID; provider_id is the routing target.
var inflightStreams = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Name: "gw_inflight_streams",
	Help: "Currently-open upstream SSE streams by provider and upstream_key_id. Used to observe long-stream holding and to scope emergency drains.",
}, []string{"provider_id", "upstream_key_id"})

// entry is the bookkeeping for one in-flight stream.
type entry struct {
	providerID    string
	upstreamKeyID string
	cancel        context.CancelFunc
}

// Registry maps request_id → in-flight stream entry. Concurrency-safe.
type Registry struct {
	mu      sync.Mutex
	streams map[string]entry
}

// NewRegistry returns an empty registry. Most callers use Default().
func NewRegistry() *Registry {
	return &Registry{streams: make(map[string]entry)}
}

var defaultRegistry = NewRegistry()

// Default is the process-global registry used by the transport and admin
// drain endpoint.
func Default() *Registry { return defaultRegistry }

// Register records an in-flight stream and bumps the gauge. cancel is the
// stream's context cancel func — Drain invokes it to tear the stream down.
// A nil receiver is a no-op so test harnesses that don't wire a registry
// still run. requestID is the unique key; re-registering the same id
// overwrites (the prior gauge sample is corrected by the Dec on the first
// Unregister only if labels match — callers always pair Register/Unregister
// per request, so this is safe in practice).
func (r *Registry) Register(requestID, providerID, upstreamKeyID string, cancel context.CancelFunc) {
	if r == nil || requestID == "" {
		return
	}
	r.mu.Lock()
	r.streams[requestID] = entry{providerID: providerID, upstreamKeyID: upstreamKeyID, cancel: cancel}
	r.mu.Unlock()
	inflightStreams.WithLabelValues(providerID, upstreamKeyID).Inc()
}

// Unregister removes a stream and decrements the gauge. Safe to call once
// per registered request (idempotent: a second call is a no-op).
func (r *Registry) Unregister(requestID string) {
	if r == nil || requestID == "" {
		return
	}
	r.mu.Lock()
	e, ok := r.streams[requestID]
	if ok {
		delete(r.streams, requestID)
	}
	r.mu.Unlock()
	if ok {
		inflightStreams.WithLabelValues(e.providerID, e.upstreamKeyID).Dec()
	}
}

// Drain cancels every in-flight stream bound to upstreamKeyID and returns
// how many were signalled. It does NOT delete entries — each stream's own
// defer Unregister cleans up as it exits via the cancelled context, so the
// gauge converges naturally and we never double-decrement.
func (r *Registry) Drain(upstreamKeyID string) int {
	if r == nil || upstreamKeyID == "" {
		return 0
	}
	r.mu.Lock()
	cancels := make([]context.CancelFunc, 0)
	for _, e := range r.streams {
		if e.upstreamKeyID == upstreamKeyID && e.cancel != nil {
			cancels = append(cancels, e.cancel)
		}
	}
	r.mu.Unlock()
	for _, c := range cancels {
		c()
	}
	return len(cancels)
}

// Count returns the number of in-flight streams currently registered.
func (r *Registry) Count() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.streams)
}
