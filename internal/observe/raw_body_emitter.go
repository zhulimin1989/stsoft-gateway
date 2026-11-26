package observe

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/smithy-go"

	"github.com/tokenplatform/gateway/internal/model"
)

// RawBodyEmitter is the standalone subsystem that turns request-handler-side
// rawBodyPending captures into wire-format RawBodyEvents and forwards them to
// the inner sink (KafkaEmitter / LogEmitter / test recorder).
//
// # Why a separate subsystem
//
// Raw body capture has a fundamentally different load profile from
// UsageEvent / RequestEvent / OpsEvent — by master design §9.6.6 a single
// SSE stream produces hundreds-to-thousands of capture events while
// producing exactly one UsageEvent + one RequestEvent. Sharing the
// BufferedEmitter channel capacity and drain workers means raw body
// saturation cascade-evicts billing/audit events first (ring full → §9.6.5
// priority drop), which is exactly the opposite of what operators want.
//
// Separating raw body into its own subsystem isolates failure domains:
//
//   - raw body queue saturated → drops are raw-body-only; billing/audit
//     continues unaffected
//   - billing sink slowed → raw body throughput unaffected
//   - upstream upload (S3) misbehaving → bounded to upload pool; ingest
//     pool keeps draining and forwards non-external (inline) events
//
// # Two-stage worker model
//
//	ingestCh ──► processPool (N workers)
//	                │
//	                ├── inline payload: build event → forward sink
//	                └── external payload: uploadCh ──► uploadPool (M workers)
//	                                                       │
//	                                                       └── S3 PUT → fill URI → forward sink
//
// processPool does scrub / sha256 / base64. uploadPool does S3 only.
// Two pools because S3 latency (50-200ms) is two orders of magnitude
// higher than scrub+sha256 (~30μs); sharing one pool would let slow S3
// calls block fast inline work.
//
// # Producer SLO
//
// Capture(p) is non-blocking — select with default. Overflow drops with
// per-kind metric increment, never back-pressures the request handler.
// Hot-path latency is dominated by the byte-slice copy already performed
// in raw_body_capture.go; this struct contributes only a channel send
// (sub-microsecond on contended channels).
type RawBodyEmitter struct {
	inner EventEmitter
	store RawBodyStore

	ingestCh chan *rawBodyPending
	uploadCh chan *model.RawBodyEvent

	processWG sync.WaitGroup
	uploadWG  sync.WaitGroup

	closed atomic.Bool

	// Drop counters. Total counter feeds the Prometheus gw_*_dropped_total
	// gauge that the existing RegisterDroppedCounter helper scrapes.
	// Per-kind detail goes through the existing per-kind counter
	// infrastructure (raw_body_drop_metric.go, added in PR-4) — left
	// pluggable here as a function pointer so this file has no
	// Prometheus import.
	dropped       atomic.Int64
	onDrop        func(kind model.RawBodyCaptureKind, reason string)
	approachLogTs atomic.Int64

	putCtx func() (context.Context, context.CancelFunc)
}

// RawBodyEmitterConfig bundles construction knobs. All fields optional —
// zero values fall back to defaults documented inline.
type RawBodyEmitterConfig struct {
	// Inner is the downstream sink that receives the built RawBodyEvent.
	// Typically a *KafkaEmitter in production or *LogEmitter in dev.
	// Must implement RawBodyEventEmitter for the forward to land; if it
	// doesn't, processed events are silently discarded (with metric).
	Inner EventEmitter

	// Store is the external (S3 / local file) backing for payloads
	// larger than RawBodyInlineThresholdBytes. nil → external payloads
	// get PayloadURI="failed:external_storage_unwired" and forward
	// anyway, matching prior BufferedEmitter behaviour.
	Store RawBodyStore

	// IngestCapacity sizes the request-handler → process-pool channel.
	// 0 → 200_000 (raw body is the highest-volume event class; needs
	// far more headroom than UsageEvent's 10_000 default to absorb
	// SSE bursts).
	IngestCapacity int

	// ProcessWorkers is the count of scrub / sha256 / base64 worker
	// goroutines. 0 → 16. CPU-bound; size for available cores.
	ProcessWorkers int

	// UploadCapacity sizes the process-pool → upload-pool channel.
	// 0 → IngestCapacity / 4. Headroom for S3 latency bursts.
	UploadCapacity int

	// UploadWorkers is the S3 PUT worker count. 0 → 32. I/O-bound;
	// size for S3 concurrency budget, not cores.
	UploadWorkers int

	// PutTimeout bounds individual S3 PUT calls. 0 → no per-call
	// bound (uses Background context).
	PutTimeout time.Duration

	// OnDrop is invoked once per dropped pending struct with the
	// capture kind and a stable reason ("queue_full", "closed").
	// Left as a callback so this package doesn't import prometheus;
	// PR-4 wires the real per-kind counter.
	OnDrop func(kind model.RawBodyCaptureKind, reason string)
}

// NewRawBodyEmitter constructs and starts the worker pools. Caller MUST call
// Close() during graceful shutdown so in-flight pending captures finish
// before process exit — otherwise pending raw body bytes are dropped.
func NewRawBodyEmitter(cfg RawBodyEmitterConfig) *RawBodyEmitter {
	ingestCap := cfg.IngestCapacity
	if ingestCap <= 0 {
		ingestCap = 200_000
	}
	processWorkers := cfg.ProcessWorkers
	if processWorkers <= 0 {
		processWorkers = 16
	}
	uploadCap := cfg.UploadCapacity
	if uploadCap <= 0 {
		uploadCap = ingestCap / 4
		if uploadCap < 1 {
			uploadCap = 1
		}
	}
	uploadWorkers := cfg.UploadWorkers
	if uploadWorkers <= 0 {
		uploadWorkers = 32
	}

	r := &RawBodyEmitter{
		inner:    cfg.Inner,
		store:    cfg.Store,
		ingestCh: make(chan *rawBodyPending, ingestCap),
		uploadCh: make(chan *model.RawBodyEvent, uploadCap),
		onDrop:   cfg.OnDrop,
	}
	if cfg.PutTimeout > 0 {
		timeout := cfg.PutTimeout
		r.putCtx = func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), timeout)
		}
	}
	for i := 0; i < processWorkers; i++ {
		r.processWG.Add(1)
		go r.drainIngest()
	}
	for i := 0; i < uploadWorkers; i++ {
		r.uploadWG.Add(1)
		go r.drainUpload()
	}
	return r
}

// Capture is the hot-path producer entry point. Non-blocking — overflow
// drops with metric and returns immediately so the request handler never
// inherits sink latency.
func (r *RawBodyEmitter) Capture(p *rawBodyPending) {
	if r == nil || p == nil || r.closed.Load() {
		return
	}
	select {
	case r.ingestCh <- p:
		recordRawBodyEnqueued(p.CaptureKind)
		// Warn at 80% capacity, throttled so an overloaded queue
		// doesn't make the warn log itself amplify the problem.
		if used := len(r.ingestCh); used*10 >= cap(r.ingestCh)*8 {
			r.warnApproachingCapacity(used, cap(r.ingestCh))
		}
	default:
		if p.GuaranteedCapture {
			go r.processOneGuaranteed(p)
			return
		}
		r.recordDrop(p.CaptureKind, "queue_full")
	}
}

// DroppedCount returns the cumulative number of captures dropped due to
// queue saturation or post-close calls. Used by the Prometheus drop-counter
// wire (RegisterDroppedCounter consumes this via the dropCounterSource
// interface).
func (r *RawBodyEmitter) DroppedCount() int64 {
	if r == nil {
		return 0
	}
	return r.dropped.Load()
}

// Close drains both pools and waits for in-flight processing to finish.
// Order matters:
//  1. set closed flag so new Capture calls drop instead of pushing to a
//     channel about to close
//  2. close ingestCh → process workers exit after draining
//  3. wait process workers — guarantees no further uploadCh sends
//  4. close uploadCh → upload workers exit after draining
//  5. wait upload workers
//
// Returns nil currently; signature reserved for future flush-error
// surfacing.
func (r *RawBodyEmitter) Close() error {
	if r == nil {
		return nil
	}
	if !r.closed.CompareAndSwap(false, true) {
		return nil
	}
	close(r.ingestCh)
	r.processWG.Wait()
	close(r.uploadCh)
	r.uploadWG.Wait()
	return nil
}

func (r *RawBodyEmitter) recordDrop(kind model.RawBodyCaptureKind, reason string) {
	r.dropped.Add(1)
	recordRawBodyDropped(kind, reason)
	if r.onDrop != nil {
		r.onDrop(kind, reason)
	}
}

func (r *RawBodyEmitter) warnApproachingCapacity(used, capacity int) {
	now := nowUnixMillis()
	prev := r.approachLogTs.Load()
	if now-prev < 1000 {
		return
	}
	r.approachLogTs.Store(now)
	slog.Warn("raw body ingest queue approaching capacity",
		"used", used, "capacity", capacity)
}

func (r *RawBodyEmitter) drainIngest() {
	defer r.processWG.Done()
	for pending := range r.ingestCh {
		r.processOne(pending)
	}
}

func (r *RawBodyEmitter) processOne(pending *rawBodyPending) {
	r.processOneWithDepth(pending, true)
}

func (r *RawBodyEmitter) processOneGuaranteed(pending *rawBodyPending) {
	r.processOneWithDepth(pending, false)
}

func (r *RawBodyEmitter) processOneWithDepth(pending *rawBodyPending, queued bool) {
	defer recoverDrainPanic("raw_body_process")
	if pending == nil {
		return
	}
	if queued {
		decRawBodyQueueDepth()
	}
	event := r.buildEventFromPending(pending)
	if event == nil {
		return
	}
	if event.PayloadStorage != model.RawBodyStorageExternal {
		r.forward(event)
		return
	}
	// External: hand off to upload pool. If upload pool is also saturated
	// (uploadCh full), fall back to synchronous upload on this worker —
	// preferable to dropping the event entirely, since by this point we
	// have already paid scrub + sha256 cost and only the S3 PUT remains.
	select {
	case r.uploadCh <- event:
		incRawBodyUploadDepth()
	default:
		r.uploadAndForward(event)
	}
}

func (r *RawBodyEmitter) drainUpload() {
	defer r.uploadWG.Done()
	for event := range r.uploadCh {
		decRawBodyUploadDepth()
		r.uploadAndForward(event)
	}
}

func (r *RawBodyEmitter) uploadAndForward(event *model.RawBodyEvent) {
	defer recoverDrainPanic("raw_body_upload")
	r.finalizeExternalPayload(event)
	r.forward(event)
}

func (r *RawBodyEmitter) forward(event *model.RawBodyEvent) {
	defer recoverDrainPanic("raw_body_forward")
	if event == nil {
		return
	}
	EmitRawBodyEvent(r.inner, event)
}

// buildEventFromPending performs all CPU-bound transformation in one place,
// so the worker is the single owner of "raw bytes → wire event" mapping.
// Sequence matters:
//
//  1. scrub first — every downstream metric / hash / serialization MUST
//     operate on the redacted bytes so a request payload that leaked a
//     bearer token doesn't leave the process via base64-inline OR via
//     a SHA256 that someone could rainbow-table back to the secret
//  2. truncate after scrub — same reason: never SHA256 / encode the
//     full unscrubbed bytes
//  3. sha256(scrubbed)
//  4. inline vs external decision driven by the threshold captured at
//     Capture time (preserves "what threshold did THIS request see" if
//     config hot-reload changes it mid-flight)
func (r *RawBodyEmitter) buildEventFromPending(p *rawBodyPending) *model.RawBodyEvent {
	// PR-2 SSE Hybrid frame_ref short-circuit: this pending carries
	// no payload (the aggregate event already shipped the bytes).
	// Skip scrub / sha256 / upload — frame_ref is metadata-only.
	if p.IsSSEFrameRef {
		return buildSSEFrameRefEvent(p)
	}
	scrubbed, scrubSummary := scrubRawBody(p.Payload)
	truncated := false
	if len(scrubbed) > rawBodyExternalCapBytes {
		scrubbed = scrubbed[:rawBodyExternalCapBytes]
		truncated = true
	}
	if p.Truncated {
		// PR-2 SSE Hybrid: SSECapture already capped the buffer at
		// MaxBytes; mark the event so consumers know payload is a
		// prefix even when scrub-side truncation didn't fire.
		truncated = true
	}
	sum := sha256.Sum256(scrubbed)

	mediaKind := p.MediaKind
	if mediaKind == "" {
		mediaKind = "text"
	}

	event := &model.RawBodyEvent{
		Version:          model.RawBodyEventVersion,
		EventType:        model.RawBodyEventType,
		EventID:          p.EventID,
		RequestID:        p.RequestID,
		ClientRequestID:  p.ClientRequestID,
		CapturedAt:       p.CapturedAtMicros,
		AttemptIndex:     p.AttemptIndex,
		CaptureKind:      p.CaptureKind,
		PayloadSizeBytes: int64(len(p.Payload)),
		PayloadSHA256:    hex.EncodeToString(sum[:]),
		ScrubSummary:     scrubSummary,
		Truncated:        truncated,
		FrameSeq:         p.FrameSeq,
		IsFinal:          p.IsFinal,
		StreamEndReason:  p.StreamEndReason,
		Method:           p.Method,
		Path:             p.Path,
		URL:              p.URL,
		StatusCode:       p.StatusCode,
		ProviderID:       p.ProviderID,
		UpstreamModel:    p.UpstreamModel,
		ResolvedAPIType:  p.ResolvedAPIType,
		ContentType:      p.ContentType,
		ContentEncoding:  p.ContentEncoding,
		Headers:          p.Headers,
		MediaKind:        mediaKind,
		KeyID:            p.KeyID,
		Labels:           p.Labels,
		FrameCount:       p.FrameCount,
	}

	threshold := p.InlineThreshold
	if threshold <= 0 {
		threshold = currentInlineThreshold()
	}
	if len(scrubbed) <= threshold {
		event.PayloadStorage = model.RawBodyStorageInline
		event.PayloadInline = base64.StdEncoding.EncodeToString(scrubbed)
		recordRawBodyPayload(p.CaptureKind, model.RawBodyStorageInline, len(scrubbed))
		return event
	}
	event.PayloadStorage = model.RawBodyStorageExternal
	event.PendingPayload = scrubbed
	recordRawBodyPayload(p.CaptureKind, model.RawBodyStorageExternal, len(scrubbed))
	return event
}

// finalizeExternalPayload performs the deferred S3 PUT for events flagged
// PayloadStorage=external. Synchronous to this upload-worker — pool size
// controls overall S3 concurrency budget. The request handler never sees
// this work.
func (r *RawBodyEmitter) finalizeExternalPayload(event *model.RawBodyEvent) {
	if event == nil || event.PayloadStorage != model.RawBodyStorageExternal || len(event.PendingPayload) == 0 {
		return
	}
	defer func() { event.PendingPayload = nil }()
	if r.store == nil {
		event.PayloadURI = "failed:external_storage_unwired"
		recordRawBodyExternalUpload("unwired", "external_storage_unwired")
		return
	}
	ctx := context.Background()
	var cancel context.CancelFunc
	if r.putCtx != nil {
		ctx, cancel = r.putCtx()
		defer cancel()
	}
	uri, err := r.store.PutRawBody(ctx, event, event.PendingPayload)
	if err != nil {
		reason := classifyS3UploadError(err)
		event.PayloadURI = "failed:" + reason
		recordRawBodyExternalUpload(backendLabelForStore(r.store), reason)
		slog.Warn("raw body external upload failed",
			"event_id", event.EventID,
			"request_id", event.RequestID,
			"client_request_id", event.ClientRequestID,
			"key_id", event.KeyID,
			"capture_kind", event.CaptureKind,
			"payload_size", len(event.PendingPayload),
			"reason", reason,
			"error", err,
		)
		return
	}
	event.PayloadURI = uri
	recordRawBodyExternalUpload(backendLabelForStore(r.store), "ok")
}

// classifyS3UploadError maps a PutObject error into a small, stable, low-
// cardinality reason that is safe to put on the wire (PayloadURI + metric
// labels). Order matters: deadline/cancel beats string match because both
// can look like opaque "context deadline exceeded" strings in tests but
// errors.Is is the unambiguous truth.
func classifyS3UploadError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "s3_put_timeout"
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "BadDigest", "InvalidDigest", "XAmzContentSHA256Mismatch":
			return "upload_checksum_mismatch"
		case "AccessDenied", "Forbidden", "AllAccessDisabled":
			return "s3_access_denied"
		}
	}
	// Fallback substring match — covers wrapped err.Error() text in unit tests
	// and real-world cases where SDK doesn't return a typed APIError (e.g.
	// dial errors, proxy 403s). Lower-case to avoid case sensitivity.
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "checksum") || strings.Contains(lower, "baddigest") || strings.Contains(lower, "bad digest"):
		return "upload_checksum_mismatch"
	case strings.Contains(lower, "accessdenied") || strings.Contains(lower, "access denied") || strings.Contains(lower, "forbidden"):
		return "s3_access_denied"
	}
	return "s3_put_failed"
}
