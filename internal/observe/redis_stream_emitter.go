package observe

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// RedisStreamXAdder is the minimum surface the emitter needs from the
// underlying Redis client. Narrowing here (vs taking the full
// infra.RedisClient) lets test fakes stub just XAdd without having to
// implement the 20+ unrelated RedisClient methods. Production wires
// *infra.GoRedisClient which satisfies this trivially.
type RedisStreamXAdder interface {
	XAdd(ctx context.Context, stream string, maxLen int64, fields map[string]string) (string, error)
}

// RedisStreamEmitter publishes all four gateway event kinds (Usage /
// Request / Ops / RawBody) to per-kind Redis Streams via XADD.
//
// This is the "no-Kafka" production-grade transport restored after
// audit Phase 7B (2026-05-24) retired the original RedisStreamEmitter
// alongside ErrorEvent / ProcessEvent. The decision was reverted
// 2026-05-26: Redis Streams is now a first-class peer of Kafka — not a
// dev-only escape hatch — so customers who already run a Redis cluster
// don't need to provision Kafka just for event ingest.
//
// # Wire shape
//
// Each XADD entry uses a single `body` field carrying the JSON-marshalled
// event. This matches the consumer-side payloadBytes lookup in
// rawbody-consumer/internal/rawbody/source/redisstream/source.go which
// probes `body` first. Headers (Kafka min-supported-version semantics)
// have no Redis Stream analogue; consumer-side schema-version probing
// reads `version` from the JSON payload itself.
//
// # MAXLEN trimming
//
// Every XADD applies `MAXLEN ~ streamsMaxLen` (approximate trim, O(1)
// per write). Default 10000 from events.streams_max_len yaml; operators
// raise per-stream by running `XADD ... MAXLEN ~ NEW_LIMIT` manually if
// the consumer is lagging.
//
// # Concurrency
//
// All emit methods are safe for concurrent use — the underlying
// go-redis client serialises XADDs through its connection pool. No
// internal queuing here; BufferedEmitter (which wraps this) provides
// the channel + drain pool that absorbs per-request burst.
//
// # Partitioning
//
// Redis Streams have no partition concept (single Stream = single
// ordered log). The Kafka-side per-tenant partition key (Labels[...])
// is irrelevant here; per-tenant ordering is preserved by the
// single-stream linearizability instead.
type RedisStreamEmitter struct {
	client RedisStreamXAdder

	usageStream   string
	requestStream string
	opsStream     string
	rawBodyStream string

	// streamsMaxLen is the approximate MAXLEN bound. <= 0 disables trim
	// (unbounded growth — only sensible for short-lived dev runs).
	streamsMaxLen int64

	// xaddTimeout caps each XADD call so a degraded Redis doesn't block
	// the BufferedEmitter drain goroutine. Default 1s.
	xaddTimeout time.Duration

	// partitionAttr exists for API parity with KafkaEmitter (the
	// gateway side calls SetPartitionAttr on whichever emitter is
	// wired). Stream backend ignores it — kept for interface
	// completeness only.
	partitionAttr atomic.Value // string
}

// RedisStreamEmitterConfig bundles construction knobs.
type RedisStreamEmitterConfig struct {
	Client RedisStreamXAdder

	UsageStream   string
	RequestStream string
	OpsStream     string
	RawBodyStream string

	StreamsMaxLen int64
	XAddTimeout   time.Duration
}

// NewRedisStreamEmitter builds the emitter. Stream names default to the
// same values KafkaEmitter uses for topic names — operators get the same
// label namespace regardless of transport.
func NewRedisStreamEmitter(cfg RedisStreamEmitterConfig) *RedisStreamEmitter {
	if cfg.UsageStream == "" {
		cfg.UsageStream = "gateway.usage_events"
	}
	if cfg.RequestStream == "" {
		cfg.RequestStream = "gateway.request_events"
	}
	if cfg.OpsStream == "" {
		cfg.OpsStream = "gateway.ops_events"
	}
	if cfg.RawBodyStream == "" {
		cfg.RawBodyStream = "gw.raw_body"
	}
	if cfg.XAddTimeout <= 0 {
		cfg.XAddTimeout = time.Second
	}
	e := &RedisStreamEmitter{
		client:        cfg.Client,
		usageStream:   cfg.UsageStream,
		requestStream: cfg.RequestStream,
		opsStream:     cfg.OpsStream,
		rawBodyStream: cfg.RawBodyStream,
		streamsMaxLen: cfg.StreamsMaxLen,
		xaddTimeout:   cfg.XAddTimeout,
	}
	e.partitionAttr.Store("tenant_id")
	return e
}

// SetPartitionAttr is a no-op for Redis Streams (no partition concept).
// Implemented for interface parity with KafkaEmitter so the wire-time
// kafkaEmitterPartitionApplier callback works the same regardless of
// backend.
func (e *RedisStreamEmitter) SetPartitionAttr(attr string) {
	if e == nil {
		return
	}
	if attr == "" {
		attr = "tenant_id"
	}
	e.partitionAttr.Store(attr)
}

func (e *RedisStreamEmitter) EmitUsage(event *model.UsageEvent) {
	if event == nil {
		return
	}
	data, err := json.Marshal(event)
	if err != nil {
		slog.Error("redis_streams: marshal usage event",
			"error", err, "request_id", event.RequestID, "key_id", event.KeyID)
		return
	}
	e.xadd(e.usageStream, data, "usage", event.RequestID)
}

func (e *RedisStreamEmitter) EmitRequest(event *model.RequestEvent) {
	if event == nil {
		return
	}
	data, err := json.Marshal(event)
	if err != nil {
		slog.Error("redis_streams: marshal request event",
			"error", err, "request_id", event.RequestID,
			"client_request_id", event.Base.ClientRequestID,
			"key_id", event.Base.KeyID)
		return
	}
	e.xadd(e.requestStream, data, "request", event.RequestID)
}

func (e *RedisStreamEmitter) EmitOps(event *model.OpsEvent) {
	if event == nil {
		return
	}
	data, err := json.Marshal(event)
	if err != nil {
		slog.Error("redis_streams: marshal ops event",
			"error", err, "event_id", event.EventID)
		return
	}
	e.xadd(e.opsStream, data, "ops", event.EventID)
}

func (e *RedisStreamEmitter) EmitRawBody(event *model.RawBodyEvent) {
	if event == nil {
		return
	}
	// PendingPayload is a transient field for the BufferedEmitter→S3
	// upload handoff; consumer never sees it (json:"-"). Mirror the
	// Kafka path which json.Marshal's the same struct.
	data, err := json.Marshal(event)
	if err != nil {
		slog.Error("redis_streams: marshal raw body event",
			"error", err, "event_id", event.EventID, "request_id", event.RequestID, "key_id", event.KeyID)
		return
	}
	e.xadd(e.rawBodyStream, data, "raw_body", event.EventID)
}

// xadd is the shared write path. Builds a single-field XADD entry
// matching the consumer's `body` field expectation, applies the
// approximate MAXLEN trim, and bounds the call by xaddTimeout.
//
// On error the event is dropped with a WARN — Redis Streams has no
// outbox equivalent of Kafka's L2 fallback (the BufferedEmitter ring
// already provides one tier of buffering; doubling up here adds
// complexity without a clear benefit, since a Redis cluster outage
// usually means the entire deployment is degraded and L2 wouldn't
// drain anyway).
func (e *RedisStreamEmitter) xadd(stream string, data []byte, kind, refID string) {
	if e == nil || e.client == nil || stream == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), e.xaddTimeout)
	defer cancel()
	fields := map[string]string{"body": string(data)}
	if _, err := e.client.XAdd(ctx, stream, e.streamsMaxLen, fields); err != nil {
		slog.Warn("redis_streams: XADD failed",
			"stream", stream, "kind", kind, "ref_id", refID, "error", err)
		return
	}
}
