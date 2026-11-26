package observe

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

type rawBodyUnitEmitter struct {
	raw []*model.RawBodyEvent
}

func (e *rawBodyUnitEmitter) EmitUsage(_ *model.UsageEvent) {}
func (e *rawBodyUnitEmitter) EmitOps(_ *model.OpsEvent)     {}
func (e *rawBodyUnitEmitter) EmitRawBody(event *model.RawBodyEvent) {
	e.raw = append(e.raw, event)
}

func TestSafeRawBodyHeaders_RedactsVendorKeyHeaders(t *testing.T) {
	headers := http.Header{}
	headers.Set("Api-Key", "azure-secret")
	headers.Set("X-Api-Key", "generic-secret")
	headers.Set("X-Goog-Api-Key", "google-secret")
	headers.Set("X-Service-Token", "token-secret")
	headers.Set("X-Client-Secret", "client-secret")
	headers.Set("Content-Type", "application/json")

	got := safeRawBodyHeaders(headers)
	for _, key := range []string{"Api-Key", "X-Api-Key", "X-Goog-Api-Key", "X-Service-Token", "X-Client-Secret"} {
		if _, ok := got[key]; ok {
			t.Fatalf("sensitive header %q leaked into raw body headers: %+v", key, got)
		}
	}
	if got["Content-Type"] != "application/json" {
		t.Fatalf("non-sensitive header missing after redaction: %+v", got)
	}
}

func TestEmitClientResponseRawBody_ScrubsBeforeInlineAndHash(t *testing.T) {
	emitter := &rawBodyUnitEmitter{}
	rc := &model.RequestContext{RequestID: "req-raw-scrub"}
	payload := []byte(`{"api_key":"sk-secret-value","messages":[{"content":"ok"}]}`)

	EmitClientResponseRawBody(emitter, rc, 200, "application/json", payload)

	if len(emitter.raw) != 1 {
		t.Fatalf("expected one raw body event, got %d", len(emitter.raw))
	}
	ev := emitter.raw[0]
	if ev.CapturedAt == 0 || ev.PayloadStorage != model.RawBodyStorageInline {
		t.Fatalf("unexpected event metadata: %+v", ev)
	}
	if ev.ScrubSummary["api_key_json"] != 1 {
		t.Fatalf("expected api_key_json scrub hit, got %+v", ev.ScrubSummary)
	}
	decoded, err := base64.StdEncoding.DecodeString(ev.PayloadInline)
	if err != nil {
		t.Fatalf("decode inline payload: %v", err)
	}
	if strings.Contains(string(decoded), "sk-secret-value") {
		t.Fatalf("inline payload was not scrubbed: %q", decoded)
	}
	if len(rc.RawBodyRefs) != 1 || rc.RawBodyRefs[0].Truncated != ev.Truncated {
		t.Fatalf("raw refs not populated from event: refs=%+v event=%+v", rc.RawBodyRefs, ev)
	}
}

// AUDIT-6c (2026-05-24): the truncation branch at raw_body_capture.go:160-164
// (storedPayload > rawBodyExternalCapBytes → cut to cap + Truncated=true)
// was reached by zero existing tests. Coverage gap §3.6.
//
// Two invariants this test pins:
//  1. PayloadSizeBytes carries the ORIGINAL pre-truncation byte count (so the
//     consumer side can reconstruct "how much did we drop"); Truncated=true
//     signals the inline bytes are a prefix, not the whole thing.
//  2. PendingPayload (the bytes that ride to S3 via the drain worker) is
//     hard-capped at rawBodyExternalCapBytes — no matter how large the
//     upstream response, the gateway never queues > 10 MiB per event.
func TestBuildRawBodyEvent_PayloadExceedsExternalCap_TruncatedAndFlagged(t *testing.T) {
	emitter := &rawBodyUnitEmitter{}
	rc := &model.RequestContext{RequestID: "req-raw-truncate"}
	// Make payload comfortably larger than the cap so even after scrub-rule
	// processing (which is a no-op for "x" repeats) we still exceed cap.
	overshoot := 256 * 1024 // 256 KiB past the 10 MiB cap
	originalSize := rawBodyExternalCapBytes + overshoot
	payload := []byte(strings.Repeat("x", originalSize))

	EmitClientResponseRawBody(emitter, rc, 200, "text/plain", payload)

	if len(emitter.raw) != 1 {
		t.Fatalf("expected one raw body event, got %d", len(emitter.raw))
	}
	ev := emitter.raw[0]
	if !ev.Truncated {
		t.Fatalf("Truncated must be true for payload > rawBodyExternalCapBytes (got false, payload=%d cap=%d)", originalSize, rawBodyExternalCapBytes)
	}
	if ev.PayloadSizeBytes != int64(originalSize) {
		t.Fatalf("PayloadSizeBytes must report ORIGINAL size %d, got %d (consumer needs to know how much was dropped)", originalSize, ev.PayloadSizeBytes)
	}
	if len(ev.PendingPayload) != rawBodyExternalCapBytes {
		t.Fatalf("PendingPayload must be capped at %d bytes, got %d", rawBodyExternalCapBytes, len(ev.PendingPayload))
	}
	if ev.PayloadStorage != model.RawBodyStorageExternal {
		t.Fatalf("truncated payload (cap-sized) still routes to external storage, got %q", ev.PayloadStorage)
	}
	if ev.PayloadInline != "" {
		t.Fatalf("external (truncated) payload must not be inlined, got %d chars", len(ev.PayloadInline))
	}
	// RawBodyRef on rc must also carry the Truncated flag so downstream
	// consumers see the marker without re-reading the full event.
	if len(rc.RawBodyRefs) != 1 || !rc.RawBodyRefs[0].Truncated {
		t.Fatalf("RawBodyRef must propagate Truncated=true, got refs=%+v", rc.RawBodyRefs)
	}
	if rc.RawBodyRefs[0].PayloadSizeBytes != int64(originalSize) {
		t.Fatalf("RawBodyRef.PayloadSizeBytes must also be original size %d, got %d", originalSize, rc.RawBodyRefs[0].PayloadSizeBytes)
	}
}

// AUDIT-6c companion: payload EXACTLY at the cap must NOT be flagged
// truncated (boundary condition — the > comparison at line 161 is strict).
func TestBuildRawBodyEvent_PayloadExactlyAtCap_NotTruncated(t *testing.T) {
	emitter := &rawBodyUnitEmitter{}
	rc := &model.RequestContext{RequestID: "req-raw-exact-cap"}
	payload := []byte(strings.Repeat("x", rawBodyExternalCapBytes))

	EmitClientResponseRawBody(emitter, rc, 200, "text/plain", payload)

	if len(emitter.raw) != 1 {
		t.Fatalf("expected one raw body event, got %d", len(emitter.raw))
	}
	ev := emitter.raw[0]
	if ev.Truncated {
		t.Fatalf("payload exactly at cap (%d) must not be flagged truncated", rawBodyExternalCapBytes)
	}
	if len(ev.PendingPayload) != rawBodyExternalCapBytes {
		t.Fatalf("PendingPayload at exact cap should equal cap bytes, got %d", len(ev.PendingPayload))
	}
	if ev.PayloadSizeBytes != int64(rawBodyExternalCapBytes) {
		t.Fatalf("PayloadSizeBytes mismatch at exact cap: got %d want %d", ev.PayloadSizeBytes, rawBodyExternalCapBytes)
	}
}

func TestEmitClientResponseRawBody_LargePayloadDefersUploadToDrain(t *testing.T) {
	// Contract changed: buildRawBodyEvent no longer uploads synchronously.
	// External-sized payloads now ride PendingPayload through the buffered
	// emitter; the drain worker pool (BufferedEmitter.drainRawBody) is
	// responsible for calling RawBodyStore.PutRawBody and filling PayloadURI
	// before the event is forwarded to the inner sink. The request-handler
	// hot path must stay decoupled from the network — see emitter.go
	// finalizeExternalPayload.
	emitter := &rawBodyUnitEmitter{}
	rc := &model.RequestContext{RequestID: "req-raw-external"}
	payload := []byte(strings.Repeat("x", currentInlineThreshold()+1))

	EmitClientResponseRawBody(emitter, rc, 200, "text/plain", payload)

	if len(emitter.raw) != 1 {
		t.Fatalf("expected one raw body event, got %d", len(emitter.raw))
	}
	ev := emitter.raw[0]
	if ev.PayloadStorage != model.RawBodyStorageExternal {
		t.Fatalf("PayloadStorage = %q, want %q", ev.PayloadStorage, model.RawBodyStorageExternal)
	}
	if ev.PayloadURI != "" {
		t.Fatalf("PayloadURI must be unset at capture time, got %q (upload now happens in drain)", ev.PayloadURI)
	}
	if ev.PayloadInline != "" {
		t.Fatalf("external payload must not inline body, got %d chars", len(ev.PayloadInline))
	}
	if len(ev.PendingPayload) == 0 {
		t.Fatalf("PendingPayload must carry bytes to the drain worker")
	}
	if ev.Truncated {
		t.Fatalf("payload at inline-threshold+1 must not be flagged truncated")
	}
	if len(rc.RawBodyRefs) != 1 || rc.RawBodyRefs[0].PayloadStorage != model.RawBodyStorageExternal {
		t.Fatalf("ref must carry external storage marker: %+v", rc.RawBodyRefs)
	}
}
