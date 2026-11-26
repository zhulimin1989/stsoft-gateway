package admindebug

// handlers_emit.go is the admindebug-side surface for the EmitRecorder
// debug facility added in PR-22G. Same lifecycle as
// internal/observe/emit_recorder.go — this whole file is removed when
// the debug surface is no longer needed:
//
//   1. rm internal/admindebug/handlers_emit.go
//   2. delete the two HandleFunc entries in module.go pointing here
//   3. revert wire_admindebug.go EmitRecorder dep field
//
// No state lives here; the recorder itself owns the buffer. Handlers are
// thin JSON wrappers around recorder.Snapshot / Counts.

import (
	"net/http"
	"strconv"

	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/outbox"
)

// handleEmitStats returns the per-(kind, result) lifetime counts and the
// ring buffer occupancy. UI surfaces them as cards / a heatmap.
func (m *module) handleEmitStats(w http.ResponseWriter, _ *http.Request) {
	rec := observe.CurrentEmitRecorder()
	if rec == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled": false,
			"counts":  map[string]uint64{},
			"buffered": 0,
			"total_seen": 0,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":    true,
		"counts":     rec.Counts(),
		"buffered":   rec.BufferedTotal(),
		"total_seen": rec.TotalSeen(),
	})
}

// handleEmitEvents returns recent EmitRecord entries (newest first),
// optionally filtered by ?kind=, ?result=, ?request_id= (substring),
// and capped at ?limit= per the recorder's buffer capacity.
//
// 2026-05-21: page cap removed — `?limit=` defaults to 0 (= whole
// buffer) and there is no upper bound from this handler. The recorder
// buffer itself is fixed-capacity (default 1000) so memory is bounded
// at construction, not here. Operators triaging a noisy incident need
// to see everything that's in the buffer at once.
//
// 2026-05-21: ?request_id= filter added so operators can pull all
// emit records for one request_id without grep-piping the whole dump.
// Match is case-sensitive substring (supports prefix paste).
//
// BUG-9 (2026-05-21): payloads are emitted UNMASKED. Event payload
// schemas (UsageEvent / RequestEvent / ErrorEvent / ProcessEvent /
// OpsEvent) are built with no raw key material — upstream_api_key
// fields are pre-masked at event construction (see request_event_
// builder.go MaskAPIKey), and key_id is a UUID, not the secret. So the
// substring-based MaskJSONInPlace was pure noise here, and worse, it
// blanked out observability metadata: any field name containing the
// substring "token" (prompt_tokens / completion_tokens / total_tokens
// / max_tokens / token_source) was redacted, hiding the very usage
// data the admindebug UI exists to surface. Removed the mask call;
// defence-in-depth lives upstream at event construction, not in this
// display path.
func (m *module) handleEmitEvents(w http.ResponseWriter, r *http.Request) {
	rec := observe.CurrentEmitRecorder()
	if rec == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled": false,
			"events":  []any{},
		})
		return
	}
	// limit=0 (default) means "whole buffer". UI sends ?limit= only
	// when the operator wants to throttle response size manually.
	limit := 0
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	kind := outbox.EventKind(r.URL.Query().Get("kind"))
	result := observe.EmitResult(r.URL.Query().Get("result"))
	requestID := r.URL.Query().Get("request_id")
	records := rec.SnapshotFiltered(kind, result, requestID, limit)

	// Emit events as-is. Payloads are already free of raw key material
	// by virtue of how event builders construct them — see BUG-9 doc
	// comment on this function. Masking here only obscured observability.
	events := make([]map[string]any, 0, len(records))
	for _, rec := range records {
		entry := map[string]any{
			"seq":          rec.Seq,
			"timestamp":    rec.Timestamp,
			"kind":         string(rec.Kind),
			"topic":        rec.Topic,
			"request_id":   rec.RequestID,
			"result":       string(rec.Result),
			"err_msg":      rec.ErrMsg,
			"payload_size": rec.PayloadSize,
		}
		if len(rec.Payload) > 0 {
			entry["payload"] = tryParseJSON(string(rec.Payload))
		}
		events = append(events, entry)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": true,
		"events":  events,
		"count":   len(events),
		"filter": map[string]any{
			"kind":       string(kind),
			"result":     string(result),
			"request_id": requestID,
			"limit":      limit,
		},
	})
}
