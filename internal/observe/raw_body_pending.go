package observe

import "github.com/tokenplatform/gateway/internal/model"

// rawBodyPending is the hot-path -> worker handoff struct for raw body
// capture. The request-handler goroutine fills this with raw payload bytes
// (defensive copy) plus metadata it already has in hand, then enqueues to
// RawBodyEmitter. All heavy work — scrub regex, SHA256, base64 / S3 upload,
// final RawBodyEvent construction, Kafka send — runs on the RawBodyEmitter
// worker pool, NOT on the request handler.
//
// SLO for the producer side (Capture call): well under 1ms p99 — primarily
// a byte-slice copy + uuid v7 + channel send. The producer never touches a
// regex, never computes a hash, never base64-encodes, never talks to S3.
//
// Compared to the prior `buildRawBodyEvent → EmitRawBody → drainRawBody`
// pipeline where scrub+sha256+base64 ran inline on the request goroutine,
// the new flow trades a one-time payload bytes copy on the hot path for
// removing every CPU-bound step.
type rawBodyPending struct {
	// Identity — generated hot path so RequestEvent.raw_body_refs can
	// correlate before the worker has finished building the event.
	EventID string

	RequestID       string
	ClientRequestID string

	CaptureKind     model.RawBodyCaptureKind
	AttemptIndex    int
	FrameSeq        int64
	IsFinal         bool
	StreamEndReason string

	// Payload is the request-handler-owned defensive copy. After
	// Capture() returns, the producer's original payload may be freed /
	// reused (notably the SSE frame buffer). Worker reads from this copy
	// only.
	Payload []byte

	// HTTP / wire metadata — known hot path.
	Headers         map[string]string
	Method          string
	Path            string
	URL             string
	StatusCode      int
	ContentType     string
	ContentEncoding string

	// Routing / provider context — known hot path from rc.
	ProviderID      string
	UpstreamModel   string
	ResolvedAPIType string

	// Identity / business context — copied from rc at Capture time so
	// downstream consumers can answer "by key" / "by tenant" queries
	// without joining RequestEvent (which arrives on a separate Kafka
	// topic with independent delay; race conditions make join-based
	// GDPR deletes unsafe).
	//
	// KeyID is the gateway-internal UUID of the user API key (never the
	// raw `tk-...` value). Labels mirrors rc.ScopeAttrs verbatim —
	// gateway never reads a specific dimension name (tenant_id /
	// workspace_id / org_id are all consumer-side conventions; see
	// memory feedback_gateway_opaque_business_attrs).
	KeyID             string
	Labels            map[string]string
	CapturePolicyID   string
	RetentionClass    string
	TenantHash        string
	GuaranteedCapture bool

	// CapturedAtMicros stamped at the request-handler boundary, NOT in
	// the worker. This preserves "when was this captured" wall-clock
	// even if the worker queue lags.
	CapturedAtMicros int64

	// MediaKind passed through (currently always "text"; reserved for
	// future binary / multipart distinguishing).
	MediaKind string

	// InlineThreshold captures the value at Capture time so a hot
	// config reload mid-request doesn't yield ambiguous storage class.
	InlineThreshold int

	// PR-2 SSE Hybrid fields (2026-05-25). Aggregate events carry
	// FrameCount + Truncated; frame_ref events carry IsSSEFrameRef
	// + AggregateEventID + PayloadByteOffset + PayloadByteLength
	// and no payload bytes. The worker uses IsSSEFrameRef to
	// short-circuit scrub/sha256/upload (frame_ref has no payload
	// to process — Storage = external_ref, all data is metadata).
	FrameCount        int
	Truncated         bool
	IsSSEFrameRef     bool
	AggregateEventID  string
	PayloadByteOffset int64
	PayloadByteLength int64
}

// RawBodyCapturer is the gateway-internal contract a raw-body-capable sink
// implements. Production wiring constructs a *RawBodyEmitter and lets the
// public observe.Emit*RawBody helpers route through it when present.
//
// Capture must be non-blocking — overflow drops, not back-pressures. Close
// completes after every in-flight pending struct has been processed (or
// upload-attempted) and forwarded to the inner sink.
type RawBodyCapturer interface {
	Capture(p *rawBodyPending)
	Close() error
}
