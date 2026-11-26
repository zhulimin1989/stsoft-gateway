package model

const (
	RawBodyEventType    = "raw_body"
	RawBodyEventVersion = "v1"

	// MinSupportedVersion floor for the Kafka header — see
	// EventMinSupportedVersionHeader doc in events.go for semantics.
	RawBodyEventMinSupportedVersion = RawBodyEventVersion
)

type RawBodyCaptureKind string

const (
	RawBodyCaptureClientRequest    RawBodyCaptureKind = "client_request"
	RawBodyCaptureUpstreamRequest  RawBodyCaptureKind = "upstream_request"
	RawBodyCaptureUpstreamResponse RawBodyCaptureKind = "upstream_response"
	RawBodyCaptureClientResponse   RawBodyCaptureKind = "client_response"
)

type RawBodyStorage string

const (
	RawBodyStorageInline   RawBodyStorage = "inline"
	RawBodyStorageExternal RawBodyStorage = "external"
	RawBodyStorageDropped  RawBodyStorage = "dropped"
	// RawBodyStorageExternalRef is the PR-2 SSE Hybrid frame_ref shape:
	// the event itself carries no payload bytes — it references a
	// (PayloadURI, PayloadByteOffset, PayloadByteLength) slice into an
	// aggregate event's payload. Consumer fetches the aggregate's S3
	// object once + Range-gets per-frame slices. Kafka carries only
	// ~200B metadata per frame_ref event, vs ~5KB per per-frame
	// payload — 25× message-size reduction for failure-mode streams.
	RawBodyStorageExternalRef RawBodyStorage = "external_ref"
)

type RawBodyEvent struct {
	Version          string             `json:"version"`
	EventType        string             `json:"event_type"`
	EventID          string             `json:"event_id"`
	RequestID        string             `json:"request_id"`
	ClientRequestID  string             `json:"client_request_id,omitempty"`
	CapturedAt       int64              `json:"captured_at"`
	AttemptIndex     int                `json:"attempt_index,omitempty"`
	CaptureKind      RawBodyCaptureKind `json:"capture_kind"`
	PayloadStorage   RawBodyStorage     `json:"payload_storage"`
	PayloadInline    string             `json:"payload_inline,omitempty"`
	PayloadURI       string             `json:"payload_uri,omitempty"`
	PayloadSizeBytes int64              `json:"payload_size_bytes,omitempty"`
	PayloadSHA256    string             `json:"payload_sha256,omitempty"`
	Truncated        bool               `json:"truncated,omitempty"`
	Headers          map[string]string  `json:"headers,omitempty"`
	ScrubSummary     map[string]int     `json:"scrub_summary"`
	FrameSeq         int64              `json:"frame_seq,omitempty"`
	IsFinal          bool               `json:"is_final,omitempty"`
	StreamEndReason  string             `json:"stream_end_reason,omitempty"`
	Method           string             `json:"method,omitempty"`
	Path             string             `json:"path,omitempty"`
	URL              string             `json:"url,omitempty"`
	StatusCode       int                `json:"status_code,omitempty"`
	ProviderID       string             `json:"provider_id,omitempty"`
	UpstreamModel    string             `json:"upstream_model,omitempty"`
	ResolvedAPIType  string             `json:"resolved_api_type,omitempty"`
	ContentType      string             `json:"content_type,omitempty"`
	ContentEncoding  string             `json:"content_encoding,omitempty"`
	MediaKind        string             `json:"media_kind,omitempty"`
	CapturePolicyID  string             `json:"capture_policy_id,omitempty"`
	RetentionClass   string             `json:"retention_class,omitempty"`
	TenantHash       string             `json:"tenant_hash,omitempty"`
	// Identity / business attribution — 2026-05-25 schema RFC.
	//
	// KeyID is the gateway-internal UUID of the user API key (rc.KeyID).
	// Never the raw `tk-...` value. Enables consumer-side "by key"
	// export / delete queries (GDPR) without joining RequestEvent.
	//
	// Labels mirrors rc.ScopeAttrs verbatim — gateway treats it as an
	// opaque key/value map and does NOT inspect any specific dimension
	// name (tenant_id / workspace_id / org_id are all consumer-side
	// conventions). Same pattern UsageEvent and RequestEvent already use.
	// Added so a single RawBodyEvent is self-contained for downstream
	// business filtering without race-prone cross-topic joins.
	KeyID  string            `json:"key_id,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`

	// PR-2 SSE Hybrid fields (2026-05-25 schema RFC).
	//
	// FrameCount: set on aggregate events that represent a full SSE
	// stream. Number of frames concatenated into PayloadInline /
	// PendingPayload. Zero on non-SSE events.
	//
	// PayloadByteOffset / PayloadByteLength: only set when
	// PayloadStorage == external_ref. The event itself carries no
	// payload bytes; consumers read the aggregate's PayloadURI and
	// Range-get the [offset, offset+length) slice. Lets a failure-mode
	// SSE stream be reconstructed frame-by-frame from one S3 object,
	// at the cost of ~200B metadata per frame_ref event vs ~5KB per
	// per-frame inline event.
	//
	// AggregateEventID: only set on frame_ref events. Points back to
	// the aggregate event_id that holds the actual payload (and its
	// PayloadURI). Consumer joins frame_ref → aggregate by this id.
	FrameCount        int    `json:"frame_count,omitempty"`
	PayloadByteOffset int64  `json:"payload_byte_offset,omitempty"`
	PayloadByteLength int64  `json:"payload_byte_length,omitempty"`
	AggregateEventID  string `json:"aggregate_event_id,omitempty"`

	// PendingPayload carries the scrubbed payload bytes through the buffered
	// emitter's channel when PayloadStorage=external — the drain worker uploads
	// to the configured RawBodyStore (S3/file) and fills PayloadURI before the
	// event is forwarded to Kafka. Excluded from JSON so it never leaves the
	// process. nil for inline payloads and after a successful upload.
	PendingPayload []byte `json:"-"`
}

type RawBodyRef struct {
	EventID          string             `json:"event_id"`
	CaptureKind      RawBodyCaptureKind `json:"capture_kind"`
	AttemptIndex     int                `json:"attempt_index,omitempty"`
	PayloadStorage   RawBodyStorage     `json:"payload_storage"`
	PayloadURI       string             `json:"payload_uri,omitempty"`
	PayloadSizeBytes int64              `json:"payload_size_bytes,omitempty"`
	PayloadSHA256    string             `json:"payload_sha256,omitempty"`
	Truncated        bool               `json:"truncated,omitempty"`
	FrameSeq         int64              `json:"frame_seq,omitempty"`
	IsFinal          bool               `json:"is_final,omitempty"`
	StreamEndReason  string             `json:"stream_end_reason,omitempty"`
}
