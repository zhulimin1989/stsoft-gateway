package observe

import (
	"encoding/json"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/outbox"
)

// panicSkipped tracks events dropped because the inner sink panicked.
// Distinct from BufferedEmitter.dropped (ring-overflow drops) — operators
// need to alert on sink-panic-drops separately because they indicate a
// downstream-sink bug, not capacity. Exposed via PanicSkippedCount() to
// the Prometheus drop-counter wire layer (drop_metrics.go).
var panicSkipped atomic.Int64

// recoverDrainPanic is the panic guard for every BufferedEmitter drain
// worker. Without it, an inner-emitter panic (Kafka JSON marshal panic,
// Redis client panic, downstream-sink null deref) kills the drain
// goroutine without ever running its `defer wg.Done()` — and Close()
// then blocks forever on wg.Wait(). Under SIGTERM + any transient sink
// failure, the gateway wedges until k8s SIGKILLs it, losing every event
// queued in the primary ring + overflow rings.
//
// Each drain function calls `defer recoverDrainPanic("usage")` etc. so
// the recover scope is the SINGLE event being processed; the drain loop
// resumes on the next event, and Close() can complete its wg.Wait()
// because wg.Done() still runs via the outer defer.
//
// Every recovered panic increments the package-level panicSkipped
// counter so monitoring can fire on "we lost N events to sink panic"
// without grepping logs (audit [A][1] follow-up).
func recoverDrainPanic(kind string) {
	if r := recover(); r != nil {
		panicSkipped.Add(1)
		slog.Error("buffered emitter drain panic recovered",
			"kind", kind,
			"panic_value", r,
			"stack_trace", string(debug.Stack()),
		)
	}
}

// PanicSkippedCount returns the cumulative number of events dropped
// because the inner sink panicked during emit. Operators should alert
// on a sustained non-zero growth rate — every panic represents a lost
// observability/billing/audit fact.
func PanicSkippedCount() int64 {
	return panicSkipped.Load()
}

// EventEmitter sends events to the downstream pipeline.
//
// Audit Phase 7B (2026-05-24): collapsed to the 4-event target set —
// UsageEvent (billing fact), OpsEvent (platform fact), RequestEvent +
// RawBodyEvent ride optional sub-interfaces (RequestEventEmitter /
// RawBodyEventEmitter) declared in event_helpers.go. ErrorEvent /
// ProcessEvent retired entirely; their content is absorbed by
// RequestEvent.Error + Decision.Attempts/Steps[] and OpsEvent.
type EventEmitter interface {
	EmitUsage(event *model.UsageEvent)
	EmitOps(event *model.OpsEvent)
}

// LogEmitter writes events to structured log (v0.1 default, replaced by KafkaEmitter later).
type LogEmitter struct{}

func NewLogEmitter() *LogEmitter { return &LogEmitter{} }

func (e *LogEmitter) EmitUsage(event *model.UsageEvent) {
	data, _ := json.Marshal(event)
	slog.Info("usage_event", "event", string(data))
	notifyEmit(outbox.KindUsage, "log", event.RequestID, data, EmitResultOK, nil)
}

func (e *LogEmitter) EmitRequest(event *model.RequestEvent) {
	data, _ := json.Marshal(event)
	slog.Info("request_event", "event", string(data))
	notifyEmit(outbox.KindRequest, "log", event.RequestID, data, EmitResultOK, nil)
}

func (e *LogEmitter) EmitOps(event *model.OpsEvent) {
	data, _ := json.Marshal(event)
	slog.Info("ops_event", "event", string(data))
	notifyEmit(outbox.KindOps, "log", event.EventID, data, EmitResultOK, nil)
}

func (e *LogEmitter) EmitRawBody(event *model.RawBodyEvent) {
	data, _ := json.Marshal(event)
	slog.Info("raw_body_event", "event", string(data))
	notifyEmit(outbox.KindRawBody, "log", event.RequestID, data, EmitResultOK, nil)
}

// BufferedEmitter wraps an emitter with a channel buffer for usage / request /
// ops events (billing + audit + alerts).
//
// Raw body capture lives in its own independent RawBodyEmitter subsystem
// (raw_body_emitter.go) — it has a fundamentally different load profile
// (per-SSE-frame, hundreds-to-thousands per request) and sharing buffer
// capacity with billing/audit events cascade-evicted those critical events
// under raw body saturation. The two subsystems are composed at wire time
// via composeRawBody / CompositeEmitter; tests use them independently.
type BufferedEmitter struct {
	inner            EventEmitter
	synchronousUsage bool
	usageCh          chan *model.UsageEvent
	requestCh        chan *model.RequestEvent
	opsCh            chan *model.OpsEvent
	// Secondary overflow queues for billing/audit/alert-critical event kinds.
	// Primary ring full => enqueue here so request handlers can return
	// without synchronously paying Kafka retry / PG outbox latency.
	//
	// OpsEvent has its own overflow queue (added 2026-05-24) because it
	// carries alert-grade signals: operation_mode_change (degraded/disaster),
	// upstream_key_auth_degraded / upstream_key_recovered, kms_decrypt_retry.
	// Without the secondary queue, primary-ring saturation under burst load
	// silently dropped those events and the alert pipeline missed the
	// underlying state transition entirely.
	usageOverflowCh   chan *model.UsageEvent
	requestOverflowCh chan *model.RequestEvent
	opsOverflowCh     chan *model.OpsEvent
	wg                sync.WaitGroup
	dropped           atomic.Int64 // cumulative overflow count (drop or overflow reroute)
	// Throttle timestamps (unix millis) for "approaching capacity" warnings,
	// one per kind. Without throttling, sustained overload turns the warning
	// itself into a hot-loop log storm that further aggravates the situation.
	approachUsageTs   atomic.Int64
	approachRequestTs atomic.Int64
	approachOpsTs     atomic.Int64
}

func nowUnixMillis() int64 {
	return time.Now().UnixMilli()
}

func (b *BufferedEmitter) approachLogTs(kind string) int64 {
	switch kind {
	case "usage":
		return b.approachUsageTs.Load()
	case "request":
		return b.approachRequestTs.Load()
	case "ops":
		return b.approachOpsTs.Load()
	}
	return 0
}

func (b *BufferedEmitter) setApproachLogTs(kind string, ts int64) {
	switch kind {
	case "usage":
		b.approachUsageTs.Store(ts)
	case "request":
		b.approachRequestTs.Store(ts)
	case "ops":
		b.approachOpsTs.Store(ts)
	}
}

// NewBufferedEmitter creates a buffered emitter with the given capacity.
func NewBufferedEmitter(inner EventEmitter, capacity int) *BufferedEmitter {
	return NewBufferedEmitterFull(BufferedEmitterConfig{
		Inner:    inner,
		Capacity: capacity,
	})
}

// BufferedEmitterConfig bundles all construction knobs. Raw body capture
// is no longer part of BufferedEmitter — see RawBodyEmitterConfig for the
// independent subsystem.
type BufferedEmitterConfig struct {
	Inner            EventEmitter
	Capacity         int
	SynchronousUsage bool
}

func NewBufferedEmitterFull(cfg BufferedEmitterConfig) *BufferedEmitter {
	capacity := cfg.Capacity
	if capacity <= 0 {
		capacity = 1
	}
	overflowCapacity := capacity * 2
	if overflowCapacity <= 0 {
		overflowCapacity = 1
	}
	b := &BufferedEmitter{
		inner:             cfg.Inner,
		synchronousUsage:  cfg.SynchronousUsage,
		usageCh:           make(chan *model.UsageEvent, capacity),
		requestCh:         make(chan *model.RequestEvent, capacity),
		opsCh:             make(chan *model.OpsEvent, capacity),
		usageOverflowCh:   make(chan *model.UsageEvent, overflowCapacity),
		requestOverflowCh: make(chan *model.RequestEvent, overflowCapacity),
		opsOverflowCh:     make(chan *model.OpsEvent, overflowCapacity),
	}
	// 6 fixed workers: usage / request / ops + their overflow drains.
	// Phase 7B (2026-05-24): error/process channels + drains retired.
	// 2026-05-25: raw body extracted to standalone RawBodyEmitter.
	b.wg.Add(6)
	go b.drainUsage()
	go b.drainRequests()
	go b.drainOps()
	go b.drainUsageOverflow()
	go b.drainRequestOverflow()
	go b.drainOpsOverflow()
	return b
}

func (b *BufferedEmitter) EmitUsage(event *model.UsageEvent) {
	if event == nil {
		return
	}
	if b.synchronousUsage {
		b.inner.EmitUsage(event)
		return
	}
	select {
	case b.usageCh <- event:
		// Warn when buffer reaches 80% capacity — time to scale or investigate.
		// Throttled so an overloaded sink doesn't itself become a log storm.
		if used := len(b.usageCh); used*10 >= cap(b.usageCh)*8 {
			b.warnApproaching("usage", used, cap(b.usageCh), "")
		}
	default:
		// Usage events feed billing ledgers — losing one means losing a
		// settled-cost record. Primary ring full => reroute to a second-tier
		// async queue so the request handler doesn't synchronously inherit the
		// downstream Kafka / outbox latency. Only if BOTH queues saturate do
		// we fall back to the old synchronous path.
		n := b.dropped.Add(1)
		if n == 1 || n%1000 == 0 {
			slog.Warn("usage event buffer overflow, rerouting asynchronously",
				"request_id", event.RequestID,
				"key_id", event.KeyID,
				"total_overflow", n)
		}
		b.enqueueUsageOverflow(event)
	}
}

func (b *BufferedEmitter) EmitRequest(event *model.RequestEvent) {
	if event == nil {
		return
	}
	select {
	case b.requestCh <- event:
		if used := len(b.requestCh); used*10 >= cap(b.requestCh)*8 {
			b.warnApproaching("request", used, cap(b.requestCh), "")
		}
	default:
		// RequestEvent is audit/debug observability, not the billing
		// authority. Billing consumes UsageEvent v2 from gateway.usage_events.
		// Primary ring full => reroute to the async overflow queue so handler
		// latency doesn't collapse when Kafka is slow or unavailable. Only
		// double saturation falls back to sync.
		n := b.dropped.Add(1)
		if n == 1 || n%1000 == 0 {
			slog.Warn("request event buffer overflow, rerouting asynchronously",
				"request_id", event.RequestID,
				"client_request_id", event.Base.ClientRequestID,
				"key_id", event.Base.KeyID,
				"total_overflow", n)
		}
		b.enqueueRequestOverflow(event)
	}
}

func (b *BufferedEmitter) EmitOps(event *model.OpsEvent) {
	if event == nil {
		return
	}
	select {
	case b.opsCh <- event:
		if used := len(b.opsCh); used*10 >= cap(b.opsCh)*8 {
			b.warnApproaching("ops", used, cap(b.opsCh), "")
		}
	default:
		// OpsEvent carries alert-grade signals (operation_mode_change,
		// upstream_key_auth_degraded, kms_decrypt_retry). Dropping silently
		// means the on-call dashboard misses a real state transition.
		// Mirror the usage/error/request overflow strategy: reroute to a
		// second-tier async queue first; only on double-saturation does
		// the producer pay synchronous latency. 2026-05-24 fix.
		n := b.dropped.Add(1)
		if n == 1 || n%1000 == 0 {
			slog.Warn("ops event buffer overflow, rerouting asynchronously",
				"event_id", event.EventID,
				"total_overflow", n)
		}
		b.enqueueOpsOverflow(event)
	}
}

// warnApproaching throttles the "buffer approaching capacity" warnings to
// at most ~1 per second per kind. Without throttling, sustained overload
// turns the warning itself into a hot-loop log storm that further aggravates
// the situation.
func (b *BufferedEmitter) warnApproaching(kind string, used, capacity int, eventType string) {
	now := nowUnixMillis()
	prev := b.approachLogTs(kind)
	if now-prev < 1000 {
		return
	}
	b.setApproachLogTs(kind, now)
	if eventType == "" {
		slog.Warn(kind+" event buffer approaching capacity",
			"used", used, "capacity", capacity)
	} else {
		slog.Warn(kind+" event buffer approaching capacity",
			"used", used, "capacity", capacity, "event_type", eventType)
	}
}

// DroppedCount returns the total number of events that overflowed the primary
// ring. For process/ops that still means drops; for usage/error/request it now
// also includes async overflow reroutes into the second-tier queue.
func (b *BufferedEmitter) DroppedCount() int64 {
	return b.dropped.Load()
}

// Close closes channels and waits for goroutines to finish draining.
// Must be called during graceful shutdown.
func (b *BufferedEmitter) Close() {
	close(b.usageCh)
	close(b.requestCh)
	close(b.opsCh)
	close(b.usageOverflowCh)
	close(b.requestOverflowCh)
	close(b.opsOverflowCh)
	b.wg.Wait()
}

// Each drain function wraps the inner.EmitXxx call in a per-event
// closure so the recover scope is one event, not the whole loop. A
// panic on event N is logged and skipped; event N+1 is still processed,
// and Close()'s wg.Wait() can complete because wg.Done runs via the
// outer defer. See recoverDrainPanic comment for the incident-class
// this guards against.

func (b *BufferedEmitter) drainUsage() {
	defer b.wg.Done()
	for event := range b.usageCh {
		func() {
			defer recoverDrainPanic("usage")
			b.inner.EmitUsage(event)
		}()
	}
}

func (b *BufferedEmitter) drainUsageOverflow() {
	defer b.wg.Done()
	for event := range b.usageOverflowCh {
		func() {
			defer recoverDrainPanic("usage_overflow")
			b.emitUsageOverflow(event)
		}()
	}
}

func (b *BufferedEmitter) drainOpsOverflow() {
	defer b.wg.Done()
	for event := range b.opsOverflowCh {
		func() {
			defer recoverDrainPanic("ops_overflow")
			b.emitOpsOverflow(event)
		}()
	}
}

func (b *BufferedEmitter) drainRequests() {
	defer b.wg.Done()
	target, ok := b.inner.(RequestEventEmitter)
	if !ok {
		for range b.requestCh {
		}
		return
	}
	for event := range b.requestCh {
		func() {
			defer recoverDrainPanic("request")
			target.EmitRequest(event)
		}()
	}
}

func (b *BufferedEmitter) drainRequestOverflow() {
	defer b.wg.Done()
	for event := range b.requestOverflowCh {
		func() {
			defer recoverDrainPanic("request_overflow")
			b.emitRequestOverflow(event)
		}()
	}
}

func (b *BufferedEmitter) drainOps() {
	defer b.wg.Done()
	target, ok := b.inner.(OpsEventEmitter)
	if !ok {
		for range b.opsCh {
		}
		return
	}
	for event := range b.opsCh {
		func() {
			defer recoverDrainPanic("ops")
			target.EmitOps(event)
		}()
	}
}

type criticalOverflowEmitter interface {
	EmitUsageOverflow(event *model.UsageEvent)
	EmitRequestOverflow(event *model.RequestEvent)
}

// opsOverflowEmitter is the OpsEvent counterpart, kept as a separate
// optional interface so a sink can opt into ops-overflow handling
// independently of the billing-critical trio. Sinks that don't implement
// it fall back to plain inner.EmitOps in the secondary path, which is
// still strictly better than the previous behaviour (silent drop).
type opsOverflowEmitter interface {
	EmitOpsOverflow(event *model.OpsEvent)
}

// Each sync-fallback path is wrapped in recoverDrainPanic so an inner-
// emitter panic during double-saturation does NOT propagate up into the
// request-handler goroutine. Without this, a saturated Kafka sink that
// panicked during JSON marshal would crash the producer (typically the
// EmitTerminalFacts call from dispatch.postProcess) — and while the
// dispatcher has its own recover, defensive coverage here keeps the
// blast radius local to the overflow path. 2026-05-24 audit [A][1]
// follow-up.

func (b *BufferedEmitter) enqueueUsageOverflow(event *model.UsageEvent) {
	select {
	case b.usageOverflowCh <- event:
	default:
		slog.Warn("usage overflow secondary buffer full, writing synchronously",
			"request_id", event.RequestID, "key_id", event.KeyID)
		func() {
			defer recoverDrainPanic("usage_overflow_sync")
			b.emitUsageOverflow(event)
		}()
	}
}

func (b *BufferedEmitter) enqueueRequestOverflow(event *model.RequestEvent) {
	select {
	case b.requestOverflowCh <- event:
	default:
		slog.Warn("request overflow secondary buffer full, writing synchronously",
			"request_id", event.RequestID,
			"client_request_id", event.Base.ClientRequestID,
			"key_id", event.Base.KeyID)
		func() {
			defer recoverDrainPanic("request_overflow_sync")
			b.emitRequestOverflow(event)
		}()
	}
}

func (b *BufferedEmitter) enqueueOpsOverflow(event *model.OpsEvent) {
	select {
	case b.opsOverflowCh <- event:
	default:
		// Double saturation: secondary ring also full. Last resort is sync
		// write so the alert-grade signal still reaches the sink, at the
		// cost of producer latency. Triggers only when the entire telemetry
		// pipeline is saturated — by which point producer latency is the
		// least of the operator's worries.
		slog.Warn("ops overflow secondary buffer full, writing synchronously",
			"event_id", event.EventID)
		func() {
			defer recoverDrainPanic("ops_overflow_sync")
			b.emitOpsOverflow(event)
		}()
	}
}

func (b *BufferedEmitter) emitUsageOverflow(event *model.UsageEvent) {
	if target, ok := b.inner.(criticalOverflowEmitter); ok {
		target.EmitUsageOverflow(event)
		return
	}
	b.inner.EmitUsage(event)
}

func (b *BufferedEmitter) emitRequestOverflow(event *model.RequestEvent) {
	if target, ok := b.inner.(criticalOverflowEmitter); ok {
		target.EmitRequestOverflow(event)
		return
	}
	if target, ok := b.inner.(RequestEventEmitter); ok {
		target.EmitRequest(event)
	}
}

func (b *BufferedEmitter) emitOpsOverflow(event *model.OpsEvent) {
	if target, ok := b.inner.(opsOverflowEmitter); ok {
		target.EmitOpsOverflow(event)
		return
	}
	if target, ok := b.inner.(OpsEventEmitter); ok {
		target.EmitOps(event)
	}
}
