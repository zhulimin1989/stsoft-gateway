package response

// Video create response id wrapping (ADR-0017 §4/§5).
//
// The video_generation create request travels the standard dispatch link
// (request side may zero-copy), but the upstream 2xx response body carries
// the raw Ark task id ({"id":"cgt-*"}). The gateway contract is that the
// upstream id NEVER reaches the client — the client only ever sees the
// self-contained HMAC job id it later presents to the pinned poll route.
//
// Seam choice (option b of the T4 brief): WriteResult is the single
// chokepoint every non-streamed 2xx body flows through — fast path,
// adapter/formatter, and passthrough all branch AFTER the early
// streamed/empty/error returns. Rewriting result.Body right before the
// write-mode branch covers every mode with one hook and keeps the request
// side untouched (request fast path stays enabled; video responses are
// buffered JSON, not streams).

import (
	"encoding/json"
	"log/slog"
	"time"

	"github.com/tokenplatform/gateway/internal/jobid"
	"github.com/tokenplatform/gateway/internal/model"
)

// videoJobIDTTL is the mint-time validity of a create-issued job id.
// ADR-0017: 7 days — Ark retains task metadata comfortably longer, and the
// poll route answers 410 job_expired past this horizon.
const videoJobIDTTL = 7 * 24 * time.Hour

// videoWireArk mirrors the poll route's wire pin (ingress/job_tasks.go).
const videoWireArk = "ark"

// SetVideoJobCodec installs the ADR-0017 job id codec used to wrap
// video_generation create responses. nil (default) = wrapping disabled:
// bodies pass through unchanged with a warn so the missing configuration
// is visible without breaking create traffic.
func (r *Responder) SetVideoJobCodec(codec *jobid.Codec) {
	r.updateRuntime(func(rt *responderRuntime) {
		rt.videoJobCodec = codec
	})
}

// wrapVideoCreateResult swaps result.Body's top-level "id" (the upstream
// cgt-* task id) for a freshly minted gateway job id. Mutates result.Body
// in place so every downstream write mode ships the wrapped body. Any
// skip (no codec / non-JSON / no id / mint failure) leaves the body as-is
// — availability over purity, warn-logged for the id-leak audit trail.
func (r *Responder) wrapVideoCreateResult(rc *model.RequestContext, result *model.UpstreamResult, rt *responderRuntime) {
	codec := rt.videoJobCodec
	if codec == nil {
		slog.Warn("video job id codec not configured; create response id not wrapped",
			"request_id", rc.RequestID,
			"provider_id", rc.ProviderID)
		return
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(result.Body, &obj); err != nil {
		slog.Warn("video create response is not a JSON object; id not wrapped",
			"request_id", rc.RequestID, "error", err)
		return
	}
	rawID, ok := obj["id"]
	if !ok {
		slog.Warn("video create response has no top-level id; not wrapped",
			"request_id", rc.RequestID)
		return
	}
	var upTaskID string
	if err := json.Unmarshal(rawID, &upTaskID); err != nil || upTaskID == "" {
		slog.Warn("video create response id is not a string; not wrapped",
			"request_id", rc.RequestID)
		return
	}

	scopeSecret, ok := codec.SecretFor(codec.ActiveKID())
	if !ok {
		// Unreachable — NewCodec guarantees the active kid resolves.
		slog.Warn("video job codec active kid has no secret; id not wrapped",
			"request_id", rc.RequestID)
		return
	}
	now := time.Now()
	id, err := codec.Encode(jobid.Payload{
		Wire:       videoWireArk,
		ProviderID: rc.ProviderID,
		Model:      rc.Model,
		UpTaskID:   upTaskID,
		UpKeyRef:   rc.UpstreamKeyID,
		ScopeHash:  jobid.ScopeHash(scopeSecret, rc.ProductID, rc.UserID, rc.KeyID),
		IAT:        now.Unix(),
		EXP:        now.Add(videoJobIDTTL).Unix(),
	})
	if err != nil {
		slog.Warn("video job id mint failed; create response id not wrapped",
			"request_id", rc.RequestID, "error", err)
		return
	}
	encoded, err := json.Marshal(id)
	if err != nil {
		return
	}
	obj["id"] = encoded
	wrapped, err := json.Marshal(obj)
	if err != nil {
		slog.Warn("video create response re-marshal failed; id not wrapped",
			"request_id", rc.RequestID, "error", err)
		return
	}
	result.Body = wrapped
	// Internal trace keeps the upstream task id (never the client response);
	// UsageEvent.vendor_extras is a gateway-internal billing projection.
	rc.SetVendorExtra("up_task_id", upTaskID)
	rc.SetVendorExtra("video_job_id_hash", jobid.Hash(id))
}
