package observe

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/tokenplatform/gateway/internal/model"
)

// DefaultRawBodyInlineBytes is the package default for the inline cutoff:
// scrubbed payloads ≤ this size go onto the Kafka wire as base64-encoded
// PayloadInline; larger ones get uploaded to external storage (S3 / file)
// and only the URI rides Kafka.
//
// 4 KiB chosen at PR-3 (2026-05-25) so 100% raw body capture doesn't
// inflate Kafka message bodies — typical chat responses are 5-50 KiB,
// SSE frames are 100 B - 2 KiB. With the old 256 KiB cutoff, ~99% of
// non-SSE responses + every meaningful SSE frame went inline, putting
// the raw body bytes onto a wire optimized for small low-latency
// metadata. Now Kafka carries ~1 KiB envelopes; bulk content stays in
// object storage where it belongs.
//
// Runtime override:
//   - env GATEWAY_RAW_BODY_INLINE_BYTES (positive integer)
//   - yaml events.raw_body_inline_bytes
//   - SetRawBodyInlineThreshold (wired from cmd/gateway at startup)
const DefaultRawBodyInlineBytes = 4 * 1024

// rawBodyInlineThresholdBytes is read once per Capture (newPending) and
// stamped onto the rawBodyPending, so a runtime change after Capture
// doesn't shift the storage class of an in-flight event. Read/write
// guarded by atomic to avoid the per-request read tripping the race
// detector.
var rawBodyInlineThresholdBytes atomic.Int64

func init() {
	rawBodyInlineThresholdBytes.Store(int64(DefaultRawBodyInlineBytes))
}

// SetRawBodyInlineThreshold installs the inline cutoff. Called once at
// startup from cmd/gateway/wire_observe with the resolved config value.
// 0 or negative is a no-op (keeps the existing value); callers pass
// the default explicitly via DefaultRawBodyInlineBytes if they want to
// reset.
func SetRawBodyInlineThreshold(bytes int) {
	if bytes <= 0 {
		return
	}
	rawBodyInlineThresholdBytes.Store(int64(bytes))
}

// currentInlineThreshold returns the active inline cutoff. Cheap atomic
// load, fine on the hot path.
func currentInlineThreshold() int {
	return int(rawBodyInlineThresholdBytes.Load())
}

const rawBodyExternalCapBytes = 10 * 1024 * 1024

func rcPath(rc *model.RequestContext) string {
	if rc == nil {
		return ""
	}
	return rc.APIPath
}

func pathFromRequest(r *http.Request) string {
	if r == nil || r.URL == nil {
		return ""
	}
	return r.URL.Path
}

func shouldCaptureRawBody(rc *model.RequestContext, kind model.RawBodyCaptureKind, path string, status int) bool {
	if rc == nil {
		return false
	}
	decision := rc.RawBodyCaptureDecision
	if decision == nil {
		// Backward-compat default: an rc without a stamped decision captures,
		// preserving pre-policy emitter behavior (and the emitter unit tests).
		// In production this is unreachable — ingress stamps every real request
		// with a real policy or the disabled sentinel — so the total gate is
		// never bypassed here.
		return true
	}
	return decision.ShouldCapture(kind, rc, path, status)
}

func guaranteedRawBodyCapture(rc *model.RequestContext, kind model.RawBodyCaptureKind, path string, status int) bool {
	if rc == nil {
		return false
	}
	decision := rc.RawBodyCaptureDecision
	if decision == nil {
		return false
	}
	return decision.GuaranteedCapture(kind, rc, path, status)
}

func fillRawBodyPolicyFields(rc *model.RequestContext, event *model.RawBodyEvent) {
	if rc == nil || event == nil {
		return
	}
	decision := rc.RawBodyCaptureDecision
	if decision == nil {
		return
	}
	event.CapturePolicyID = decision.CapturePolicyID()
	event.RetentionClass = decision.RetentionClass()
	event.TenantHash = tenantHashForRequest(rc, decision.TenantLabelKey())
}

func fillRawBodyPendingPolicyFields(rc *model.RequestContext, pending *rawBodyPending) {
	if rc == nil || pending == nil {
		return
	}
	decision := rc.RawBodyCaptureDecision
	if decision == nil {
		return
	}
	pending.CapturePolicyID = decision.CapturePolicyID()
	pending.RetentionClass = decision.RetentionClass()
	pending.TenantHash = tenantHashForRequest(rc, decision.TenantLabelKey())
	pending.GuaranteedCapture = decision.GuaranteedCapture(pending.CaptureKind, rc, pending.Path, pending.StatusCode)
}

func tenantHashForRequest(rc *model.RequestContext, tenantLabelKey string) string {
	if rc == nil || tenantLabelKey == "" || len(rc.ScopeAttrs) == 0 {
		return ""
	}
	value := strings.TrimSpace(rc.ScopeAttrs[tenantLabelKey])
	if value == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:8])
}

// Each Emit*RawBody public function follows the same pattern:
//
//  1. If `emitter` implements RawBodyCapturer (production path: composite
//     emitter wraps a *RawBodyEmitter), build a rawBodyPending and enqueue
//     to the worker pool. The hot path does only:
//       - defensive payload copy
//       - uuid v7 event_id
//       - timestamp
//       - a few metadata fields already in hand
//       - non-blocking channel send
//     Scrub / sha256 / base64 / S3 upload / Kafka send all run in the
//     worker. This is the SLO < 1ms hot-path contract.
//
//  2. Else (legacy path: tests, embedded scenarios with a direct
//     RawBodyEventEmitter), fall back to the old in-line build → emit so
//     existing test fixtures and the LogEmitter dev path keep working.
//
// rc.AddRawBodyRef happens hot-path on BOTH branches with the metadata
// known at capture time (event_id, size, capture kind, storage class).
// PayloadURI / PayloadSHA256 / Truncated are only populated on the legacy
// branch — on the fast path the worker fills them on the RawBodyEvent and
// consumers wanting them must join via event_id, since the rc is long
// gone by the time the worker finishes.

func EmitClientRequestRawBody(emitter EventEmitter, rc *model.RequestContext, r *http.Request) {
	if emitter == nil || rc == nil || len(rc.RawBody) == 0 {
		return
	}
	if !shouldCaptureRawBody(rc, model.RawBodyCaptureClientRequest, pathFromRequest(r), 0) {
		recordRawBodySkipped(model.RawBodyCaptureClientRequest, "policy")
		return
	}
	if cap, ok := emitter.(RawBodyCapturer); ok {
		p := newPending(rc, model.RawBodyCaptureClientRequest, rc.RawBody)
		if r != nil {
			p.Method = r.Method
			p.Path = r.URL.Path
			p.ContentType = r.Header.Get("Content-Type")
			p.ContentEncoding = r.Header.Get("Content-Encoding")
			p.Headers = safeRawBodyHeaders(r.Header)
		}
		fillRawBodyPendingPolicyFields(rc, p)
		addRefFromPending(rc, p)
		cap.Capture(p)
		return
	}
	event := buildRawBodyEvent(rc, model.RawBodyCaptureClientRequest, rc.RawBody)
	if r != nil {
		event.Method = r.Method
		event.Path = r.URL.Path
		event.ContentType = r.Header.Get("Content-Type")
		event.ContentEncoding = r.Header.Get("Content-Encoding")
		event.Headers = safeRawBodyHeaders(r.Header)
	}
	fillRawBodyPolicyFields(rc, event)
	EmitRawBodyEvent(emitter, event)
	rc.AddRawBodyRef(rawBodyRefFromEvent(event))
}

func EmitUpstreamRequestRawBody(emitter EventEmitter, rc *model.RequestContext, r *http.Request, payload []byte) {
	if emitter == nil || rc == nil || r == nil || len(payload) == 0 {
		return
	}
	if !shouldCaptureRawBody(rc, model.RawBodyCaptureUpstreamRequest, pathFromRequest(r), 0) {
		recordRawBodySkipped(model.RawBodyCaptureUpstreamRequest, "policy")
		return
	}
	if cap, ok := emitter.(RawBodyCapturer); ok {
		p := newPending(rc, model.RawBodyCaptureUpstreamRequest, payload)
		p.AttemptIndex = nextAttemptIndex(rc)
		p.Method = r.Method
		p.Path = r.URL.Path
		p.URL = r.URL.String()
		p.ContentType = r.Header.Get("Content-Type")
		p.ContentEncoding = r.Header.Get("Content-Encoding")
		p.Headers = safeRawBodyHeaders(r.Header)
		p.ProviderID = rc.ProviderID
		p.UpstreamModel = rc.UpstreamModel
		p.ResolvedAPIType = rc.ExecutedApiType
		fillRawBodyPendingPolicyFields(rc, p)
		addRefFromPending(rc, p)
		cap.Capture(p)
		return
	}
	event := buildRawBodyEvent(rc, model.RawBodyCaptureUpstreamRequest, payload)
	event.AttemptIndex = nextAttemptIndex(rc)
	event.Method = r.Method
	event.Path = r.URL.Path
	event.URL = r.URL.String()
	event.ContentType = r.Header.Get("Content-Type")
	event.ContentEncoding = r.Header.Get("Content-Encoding")
	event.Headers = safeRawBodyHeaders(r.Header)
	event.ProviderID = rc.ProviderID
	event.UpstreamModel = rc.UpstreamModel
	event.ResolvedAPIType = rc.ExecutedApiType
	fillRawBodyPolicyFields(rc, event)
	EmitRawBodyEvent(emitter, event)
	rc.AddRawBodyRef(rawBodyRefFromEvent(event))
}

func EmitUpstreamResponseRawBody(emitter EventEmitter, rc *model.RequestContext, statusCode int, headers http.Header, payload []byte) {
	if emitter == nil || rc == nil || len(payload) == 0 {
		return
	}
	if !shouldCaptureRawBody(rc, model.RawBodyCaptureUpstreamResponse, rcPath(rc), statusCode) {
		recordRawBodySkipped(model.RawBodyCaptureUpstreamResponse, "policy")
		return
	}
	if cap, ok := emitter.(RawBodyCapturer); ok {
		p := newPending(rc, model.RawBodyCaptureUpstreamResponse, payload)
		p.AttemptIndex = nextAttemptIndex(rc)
		p.StatusCode = statusCode
		p.ContentType = headers.Get("Content-Type")
		p.ContentEncoding = headers.Get("Content-Encoding")
		p.Headers = safeRawBodyHeaders(headers)
		p.ProviderID = rc.ProviderID
		p.UpstreamModel = rc.UpstreamModel
		p.ResolvedAPIType = rc.ExecutedApiType
		fillRawBodyPendingPolicyFields(rc, p)
		addRefFromPending(rc, p)
		cap.Capture(p)
		return
	}
	event := buildRawBodyEvent(rc, model.RawBodyCaptureUpstreamResponse, payload)
	event.AttemptIndex = nextAttemptIndex(rc)
	event.StatusCode = statusCode
	event.ContentType = headers.Get("Content-Type")
	event.ContentEncoding = headers.Get("Content-Encoding")
	event.Headers = safeRawBodyHeaders(headers)
	event.ProviderID = rc.ProviderID
	event.UpstreamModel = rc.UpstreamModel
	event.ResolvedAPIType = rc.ExecutedApiType
	fillRawBodyPolicyFields(rc, event)
	EmitRawBodyEvent(emitter, event)
	rc.AddRawBodyRef(rawBodyRefFromEvent(event))
}

func EmitUpstreamResponseSSEFrameRawBody(emitter EventEmitter, rc *model.RequestContext, statusCode int, headers http.Header, payload []byte, frameSeq int64, isFinal bool, streamEndReason string) {
	if emitter == nil || rc == nil || len(payload) == 0 {
		return
	}
	if !shouldCaptureRawBody(rc, model.RawBodyCaptureUpstreamResponse, rcPath(rc), statusCode) {
		recordRawBodySkipped(model.RawBodyCaptureUpstreamResponse, "policy")
		return
	}
	// PR-2 Hybrid: rc.SSECapture is initialised at stream start when
	// raw_body_sse_mode=hybrid. Per-frame emit becomes an Append into
	// the rc-owned buffer; one aggregate event is emitted at stream
	// terminal (EmitUpstreamResponseSSETerminalRawBody), 500× fewer
	// Kafka messages on the normal path.
	if rc.SSECapture != nil {
		rc.SSECapture.AppendUpstream(frameSeq, payload, time.Now().UnixNano(), isFinal, streamEndReason)
		return
	}
	if cap, ok := emitter.(RawBodyCapturer); ok {
		p := newPending(rc, model.RawBodyCaptureUpstreamResponse, payload)
		p.AttemptIndex = nextAttemptIndex(rc)
		p.StatusCode = statusCode
		p.ContentType = headers.Get("Content-Type")
		p.ContentEncoding = headers.Get("Content-Encoding")
		p.Headers = safeRawBodyHeaders(headers)
		p.ProviderID = rc.ProviderID
		p.UpstreamModel = rc.UpstreamModel
		p.ResolvedAPIType = rc.ExecutedApiType
		p.FrameSeq = frameSeq
		p.IsFinal = isFinal
		p.StreamEndReason = streamEndReason
		fillRawBodyPendingPolicyFields(rc, p)
		addRefFromPending(rc, p)
		cap.Capture(p)
		return
	}
	event := buildRawBodyEvent(rc, model.RawBodyCaptureUpstreamResponse, payload)
	event.AttemptIndex = nextAttemptIndex(rc)
	event.StatusCode = statusCode
	event.ContentType = headers.Get("Content-Type")
	event.ContentEncoding = headers.Get("Content-Encoding")
	event.Headers = safeRawBodyHeaders(headers)
	event.ProviderID = rc.ProviderID
	event.UpstreamModel = rc.UpstreamModel
	event.ResolvedAPIType = rc.ExecutedApiType
	event.FrameSeq = frameSeq
	event.IsFinal = isFinal
	event.StreamEndReason = streamEndReason
	fillRawBodyPolicyFields(rc, event)
	EmitRawBodyEvent(emitter, event)
	rc.AddRawBodyRef(rawBodyRefFromEvent(event))
}

func EmitUpstreamResponseSSETerminalRawBody(emitter EventEmitter, rc *model.RequestContext, statusCode int, headers http.Header, frameSeq int64, streamEndReason string) {
	if emitter == nil || rc == nil {
		return
	}
	if !shouldCaptureRawBody(rc, model.RawBodyCaptureUpstreamResponse, rcPath(rc), statusCode) {
		recordRawBodySkipped(model.RawBodyCaptureUpstreamResponse, "policy")
		return
	}
	// PR-2 Hybrid: drain rc.SSECapture upstream side into one
	// aggregate event + (on failure) N frame_ref events.
	if rc.SSECapture != nil {
		emitSSEHybridUpstream(emitter, rc, statusCode, headers, streamEndReason)
		return
	}
	if cap, ok := emitter.(RawBodyCapturer); ok {
		p := newPending(rc, model.RawBodyCaptureUpstreamResponse, nil)
		p.AttemptIndex = nextAttemptIndex(rc)
		p.StatusCode = statusCode
		p.ContentType = headers.Get("Content-Type")
		p.ContentEncoding = headers.Get("Content-Encoding")
		p.Headers = safeRawBodyHeaders(headers)
		p.ProviderID = rc.ProviderID
		p.UpstreamModel = rc.UpstreamModel
		p.ResolvedAPIType = rc.ExecutedApiType
		p.FrameSeq = frameSeq
		p.IsFinal = true
		p.StreamEndReason = streamEndReason
		fillRawBodyPendingPolicyFields(rc, p)
		addRefFromPending(rc, p)
		cap.Capture(p)
		return
	}
	event := buildRawBodyEvent(rc, model.RawBodyCaptureUpstreamResponse, nil)
	event.AttemptIndex = nextAttemptIndex(rc)
	event.StatusCode = statusCode
	event.ContentType = headers.Get("Content-Type")
	event.ContentEncoding = headers.Get("Content-Encoding")
	event.Headers = safeRawBodyHeaders(headers)
	event.ProviderID = rc.ProviderID
	event.UpstreamModel = rc.UpstreamModel
	event.ResolvedAPIType = rc.ExecutedApiType
	event.FrameSeq = frameSeq
	event.IsFinal = true
	event.StreamEndReason = streamEndReason
	fillRawBodyPolicyFields(rc, event)
	EmitRawBodyEvent(emitter, event)
	rc.AddRawBodyRef(rawBodyRefFromEvent(event))
}

func EmitClientResponseRawBody(emitter EventEmitter, rc *model.RequestContext, statusCode int, contentType string, payload []byte) {
	if emitter == nil || rc == nil || len(payload) == 0 {
		return
	}
	if !shouldCaptureRawBody(rc, model.RawBodyCaptureClientResponse, rcPath(rc), statusCode) {
		recordRawBodySkipped(model.RawBodyCaptureClientResponse, "policy")
		return
	}
	if cap, ok := emitter.(RawBodyCapturer); ok {
		p := newPending(rc, model.RawBodyCaptureClientResponse, payload)
		p.StatusCode = statusCode
		p.ContentType = contentType
		p.ProviderID = rc.ProviderID
		p.UpstreamModel = rc.UpstreamModel
		p.ResolvedAPIType = rc.ExecutedApiType
		fillRawBodyPendingPolicyFields(rc, p)
		addRefFromPending(rc, p)
		cap.Capture(p)
		return
	}
	event := buildRawBodyEvent(rc, model.RawBodyCaptureClientResponse, payload)
	event.StatusCode = statusCode
	event.ContentType = contentType
	event.ProviderID = rc.ProviderID
	event.UpstreamModel = rc.UpstreamModel
	event.ResolvedAPIType = rc.ExecutedApiType
	fillRawBodyPolicyFields(rc, event)
	EmitRawBodyEvent(emitter, event)
	rc.AddRawBodyRef(rawBodyRefFromEvent(event))
}

func EmitClientResponseSSEFrameRawBody(emitter EventEmitter, rc *model.RequestContext, statusCode int, contentType string, payload []byte, frameSeq int64, isFinal bool, streamEndReason string) {
	if emitter == nil || rc == nil || len(payload) == 0 {
		return
	}
	if !shouldCaptureRawBody(rc, model.RawBodyCaptureClientResponse, rcPath(rc), statusCode) {
		recordRawBodySkipped(model.RawBodyCaptureClientResponse, "policy")
		return
	}
	if rc.SSECapture != nil {
		rc.SSECapture.AppendClient(frameSeq, payload, time.Now().UnixNano(), isFinal, streamEndReason)
		return
	}
	if cap, ok := emitter.(RawBodyCapturer); ok {
		p := newPending(rc, model.RawBodyCaptureClientResponse, payload)
		p.StatusCode = statusCode
		p.ContentType = contentType
		p.ProviderID = rc.ProviderID
		p.UpstreamModel = rc.UpstreamModel
		p.ResolvedAPIType = rc.ExecutedApiType
		p.FrameSeq = frameSeq
		p.IsFinal = isFinal
		p.StreamEndReason = streamEndReason
		fillRawBodyPendingPolicyFields(rc, p)
		addRefFromPending(rc, p)
		cap.Capture(p)
		return
	}
	event := buildRawBodyEvent(rc, model.RawBodyCaptureClientResponse, payload)
	event.StatusCode = statusCode
	event.ContentType = contentType
	event.ProviderID = rc.ProviderID
	event.UpstreamModel = rc.UpstreamModel
	event.ResolvedAPIType = rc.ExecutedApiType
	event.FrameSeq = frameSeq
	event.IsFinal = isFinal
	event.StreamEndReason = streamEndReason
	fillRawBodyPolicyFields(rc, event)
	EmitRawBodyEvent(emitter, event)
	rc.AddRawBodyRef(rawBodyRefFromEvent(event))
}

func EmitClientResponseSSETerminalRawBody(emitter EventEmitter, rc *model.RequestContext, statusCode int, contentType string, frameSeq int64, streamEndReason string) {
	if emitter == nil || rc == nil {
		return
	}
	if !shouldCaptureRawBody(rc, model.RawBodyCaptureClientResponse, rcPath(rc), statusCode) {
		recordRawBodySkipped(model.RawBodyCaptureClientResponse, "policy")
		return
	}
	if rc.SSECapture != nil {
		emitSSEHybridClient(emitter, rc, statusCode, contentType, streamEndReason)
		return
	}
	if cap, ok := emitter.(RawBodyCapturer); ok {
		p := newPending(rc, model.RawBodyCaptureClientResponse, nil)
		p.StatusCode = statusCode
		p.ContentType = contentType
		p.ProviderID = rc.ProviderID
		p.UpstreamModel = rc.UpstreamModel
		p.ResolvedAPIType = rc.ExecutedApiType
		p.FrameSeq = frameSeq
		p.IsFinal = true
		p.StreamEndReason = streamEndReason
		fillRawBodyPendingPolicyFields(rc, p)
		addRefFromPending(rc, p)
		cap.Capture(p)
		return
	}
	event := buildRawBodyEvent(rc, model.RawBodyCaptureClientResponse, nil)
	event.StatusCode = statusCode
	event.ContentType = contentType
	event.ProviderID = rc.ProviderID
	event.UpstreamModel = rc.UpstreamModel
	event.ResolvedAPIType = rc.ExecutedApiType
	event.FrameSeq = frameSeq
	event.IsFinal = true
	event.StreamEndReason = streamEndReason
	fillRawBodyPolicyFields(rc, event)
	EmitRawBodyEvent(emitter, event)
	rc.AddRawBodyRef(rawBodyRefFromEvent(event))
}

// newPending allocates a rawBodyPending with the metadata every capture
// site supplies (ids, kind, payload copy, captured_at). Caller fills the
// kind-specific fields (Method/Path/Headers/StatusCode/FrameSeq/...)
// before invoking RawBodyCapturer.Capture.
//
// The payload is defensively copied — SSE per-frame buffers are reused by
// the reader on every iteration, so a reference would race with the next
// read. Non-SSE rc.RawBody / response body slices are stable for the
// request lifetime, but copying uniformly keeps the contract simple and
// avoids a foot-gun in future callers.
func newPending(rc *model.RequestContext, kind model.RawBodyCaptureKind, payload []byte) *rawBodyPending {
	id, err := uuid.NewV7()
	if err != nil {
		id = uuid.New()
	}
	var copied []byte
	if len(payload) > 0 {
		copied = make([]byte, len(payload))
		copy(copied, payload)
	}
	return &rawBodyPending{
		EventID:          id.String(),
		RequestID:        rc.RequestID,
		ClientRequestID:  rc.ClientRequestID,
		CaptureKind:      kind,
		CapturedAtMicros: time.Now().UnixMicro(),
		Payload:          copied,
		MediaKind:        "text",
		InlineThreshold:  currentInlineThreshold(),
		// Identity + business attribution — 2026-05-25 schema RFC.
		// KeyID is gateway's own concept (rc.KeyID). Labels is a verbatim
		// snapshot of rc.ScopeAttrs; gateway does NOT read any specific
		// dimension name from it (consumer convention only).
		KeyID:  rc.KeyID,
		Labels: cloneScopeLabels(rc),
	}
}

// addRefFromPending appends a partial RawBodyRef to rc.RawBodyRefs from the
// information already known on the hot path. Compared to the legacy
// rawBodyRefFromEvent helper, this ref OMITS:
//   - PayloadURI (worker fills on the event; consumers join by event_id)
//   - PayloadSHA256 (worker computes after scrub; same join)
//   - Truncated (worker decides after scrub)
//
// The fields present (EventID, CaptureKind, AttemptIndex, PayloadStorage,
// PayloadSizeBytes, FrameSeq, IsFinal, StreamEndReason) are enough for
// RequestEvent.raw_body_refs to answer "this request produced N captures
// of kinds [...]" without joining RawBodyEvent. Consumers needing
// payload-level fields read RawBodyEvent directly.
func addRefFromPending(rc *model.RequestContext, p *rawBodyPending) {
	if rc == nil || p == nil {
		return
	}
	storage := model.RawBodyStorageInline
	if int64(len(p.Payload)) > int64(p.InlineThreshold) {
		storage = model.RawBodyStorageExternal
	}
	rc.AddRawBodyRef(model.RawBodyRef{
		EventID:          p.EventID,
		CaptureKind:      p.CaptureKind,
		AttemptIndex:     p.AttemptIndex,
		PayloadStorage:   storage,
		PayloadSizeBytes: int64(len(p.Payload)),
		FrameSeq:         p.FrameSeq,
		IsFinal:          p.IsFinal,
		StreamEndReason:  p.StreamEndReason,
	})
}

func buildRawBodyEvent(rc *model.RequestContext, kind model.RawBodyCaptureKind, payload []byte) *model.RawBodyEvent {
	storedPayload, scrubSummary := scrubRawBody(payload)
	truncated := false
	if len(storedPayload) > rawBodyExternalCapBytes {
		storedPayload = storedPayload[:rawBodyExternalCapBytes]
		truncated = true
	}
	sum := sha256.Sum256(storedPayload)
	id, err := uuid.NewV7()
	if err != nil {
		id = uuid.New()
	}
	event := &model.RawBodyEvent{
		Version:          model.RawBodyEventVersion,
		EventType:        model.RawBodyEventType,
		EventID:          id.String(),
		RequestID:        rc.RequestID,
		ClientRequestID:  rc.ClientRequestID,
		CapturedAt:       time.Now().UnixMicro(),
		CaptureKind:      kind,
		PayloadSizeBytes: int64(len(payload)),
		PayloadSHA256:    hex.EncodeToString(sum[:]),
		ScrubSummary:     scrubSummary,
		Truncated:        truncated,
		MediaKind:        "text",
		KeyID:            rc.KeyID,
		Labels:           cloneScopeLabels(rc),
	}
	fillRawBodyPolicyFields(rc, event)
	if len(storedPayload) <= currentInlineThreshold() {
		event.PayloadStorage = model.RawBodyStorageInline
		event.PayloadInline = base64.StdEncoding.EncodeToString(storedPayload)
		recordRawBodyPayload(kind, model.RawBodyStorageInline, len(storedPayload))
		return event
	}
	// External-sized payloads do NOT upload here. The request-handler goroutine
	// is the hot path and must never block on S3/disk I/O. Attach the scrubbed
	// bytes to the event's transient PendingPayload field; BufferedEmitter's
	// drain worker pool calls RawBodyStore.PutRawBody and fills PayloadURI
	// before forwarding to Kafka. Ordering guarantee: any RawBodyEvent that
	// reaches Kafka with PayloadStorage=external has a URI pointing to a real
	// object (or a "failed:..." sentinel when the upload errored).
	event.PayloadStorage = model.RawBodyStorageExternal
	event.PendingPayload = storedPayload
	recordRawBodyPayload(kind, model.RawBodyStorageExternal, len(storedPayload))
	return event
}

var rawBodyScrubRules = []struct {
	name string
	re   *regexp.Regexp
}{
	{name: "authorization_bearer", re: regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)},
	{name: "api_key_json", re: regexp.MustCompile(`(?i)("(?:api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|authorization)"\s*:\s*")[^"]+(")`)},
	{name: "api_key_query", re: regexp.MustCompile(`(?i)((?:api[_-]?key|access[_-]?token|refresh[_-]?token)=)[^&\s]+`)},
}

func scrubRawBody(payload []byte) ([]byte, map[string]int) {
	out := string(payload)
	summary := make(map[string]int)
	for _, rule := range rawBodyScrubRules {
		matches := rule.re.FindAllStringSubmatch(out, -1)
		if len(matches) == 0 {
			continue
		}
		summary[rule.name] = len(matches)
		out = rule.re.ReplaceAllString(out, "${1}[REDACTED]${2}")
	}
	return []byte(out), summary
}

func rawBodyRefFromEvent(event *model.RawBodyEvent) model.RawBodyRef {
	if event == nil {
		return model.RawBodyRef{}
	}
	return model.RawBodyRef{
		EventID:          event.EventID,
		CaptureKind:      event.CaptureKind,
		AttemptIndex:     event.AttemptIndex,
		PayloadStorage:   event.PayloadStorage,
		PayloadURI:       event.PayloadURI,
		PayloadSizeBytes: event.PayloadSizeBytes,
		PayloadSHA256:    event.PayloadSHA256,
		Truncated:        event.Truncated,
		FrameSeq:         event.FrameSeq,
		IsFinal:          event.IsFinal,
		StreamEndReason:  event.StreamEndReason,
	}
}

func nextAttemptIndex(rc *model.RequestContext) int {
	if rc == nil {
		return 0
	}
	return len(rc.EventAttempts) + 1
}

func safeRawBodyHeaders(headers http.Header) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	out := make(map[string]string, len(headers))
	for k, values := range headers {
		if len(values) == 0 || isSensitiveHeader(k) {
			continue
		}
		out[k] = values[0]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func isSensitiveHeader(key string) bool {
	switch http.CanonicalHeaderKey(key) {
	case "Authorization", "Proxy-Authorization", "X-Api-Key", "X-Goog-Api-Key", "Cookie", "Set-Cookie":
		return true
	}
	normalized := strings.ToLower(key)
	return strings.Contains(normalized, "authorization") ||
		strings.Contains(normalized, "api-key") ||
		strings.Contains(normalized, "apikey") ||
		strings.Contains(normalized, "token") ||
		strings.Contains(normalized, "secret") ||
		strings.Contains(normalized, "cookie")
}
