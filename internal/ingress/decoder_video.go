package ingress

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
)

// videoTaskCreateRequest is the inbound POST /api/v3/contents/generations/tasks
// request format — Volcengine Ark's native video-generation task-create wire
// shape (Seedance, ADR-0017).
//
// Per ADR-0017 create requests are pure same-wire zero-copy passthrough: the
// gateway never reshapes the body, so the decoder only needs `model` for
// routing plus callback_url for the managed-job-mode rejection (§8). The
// optional generation params (duration / resolution / ratio / generate_audio)
// are decoded purely so a malformed type surfaces as ErrInvalidJSON here
// rather than downstream — read-only, never rewritten (image decoder
// precedent, ADR-0013).
//
// Required: model. Rejected: non-empty callback_url.
type videoTaskCreateRequest struct {
	Model       string `json:"model"`
	CallbackURL string `json:"callback_url,omitempty"`
	// Observability-only optional params. json.Number for duration so both
	// integer and fractional second values decode without reshaping.
	Duration      json.Number `json:"duration,omitempty"`
	Resolution    string      `json:"resolution,omitempty"`
	Ratio         string      `json:"ratio,omitempty"`
	GenerateAudio *bool       `json:"generate_audio,omitempty"`
}

// DecodeVideoTaskCreateRequest parses a POST /api/v3/contents/generations/tasks
// request and yields a populated RequestContext. Per ADR-0017 the body is
// forwarded verbatim (same-wire passthrough on the native ark protocol), so
// the raw bytes are stored on rc.RawBody to take the zero-copy fast path —
// deliberately NOT on rc.EmbeddingBody (which the fast-path explicitly
// excludes).
//
// Returns model.ErrMissingModel when the body parses but `model` is absent —
// callers turn it into a 400. Returns model.ErrPayloadTooLarge /
// model.ErrInvalidJSON for malformed input. A non-empty callback_url is a
// 400 semantic error (ADR-0017 §8): the gateway runs Ark video in managed
// job mode where clients poll; upstream callbacks would bypass the job-id
// indirection and leak upstream task identity.
func DecodeVideoTaskCreateRequest(r *http.Request, timeoutMs ...int) (*model.RequestContext, json.RawMessage, error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, nil, model.ErrPayloadTooLarge
		}
		return nil, nil, model.ErrInvalidJSON
	}

	var req videoTaskCreateRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, nil, model.ErrInvalidJSON
	}

	if req.Model == "" {
		return nil, nil, model.ErrMissingModel
	}
	if req.CallbackURL != "" {
		return nil, nil, &model.APIError{
			HTTPStatus: http.StatusBadRequest,
			Type:       "invalid_request_error",
			Code:       "callback_url_not_supported",
			Message:    "callback_url is not supported in managed gateway job mode; use polling.",
		}
	}

	timeout := 60000
	if len(timeoutMs) > 0 && timeoutMs[0] > 0 {
		timeout = timeoutMs[0]
	}
	rc := model.NewRequestContext(timeout)
	applyHTTPMetadata(rc, r)
	rc.InboundProtocol = "ark"
	rc.ResponseContract = model.ResponseContractVideoTask
	rc.Model = req.Model
	rc.CallType = "video_generation"
	rc.Stream = false // the Ark video task API has no streaming variant
	rc.BodySize = len(data)
	rc.RawBody = data
	rc.MessageCount = 1
	rc.Hints.Model = req.Model
	populateClientContext(r, rc)
	populateStdContext(rc)
	return rc, data, nil
}
