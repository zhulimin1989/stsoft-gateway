package ingress

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
)

// imageGenerationRequest is the inbound POST /v1/images/generations request
// format — OpenAI's Images "generations" wire shape, which the 2026
// ecosystem (Azure OpenAI, compatible third parties) mirrors field-for-field.
//
// Per ADR-0013 image requests are pure same-wire zero-copy passthrough: the
// gateway never reshapes the body, so the decoder only needs `model` for
// routing plus a few optional fields for observability. `n` feeds
// MessageCount, while n/size/quality are preserved as requested image
// dimensions for the UsageEvent extractor. response_format is decoded so a
// malformed type surfaces as ErrInvalidJSON here rather than downstream.
//
// Required: model. Optional: prompt, n, size, quality, response_format.
type imageGenerationRequest struct {
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	N              *int   `json:"n,omitempty"`
	Size           string `json:"size,omitempty"`
	Quality        string `json:"quality,omitempty"`
	ResponseFormat string `json:"response_format,omitempty"`
}

// DecodeImageGenerationRequest parses a POST /v1/images/generations request
// and yields a populated RequestContext. Per ADR-0013 the body is forwarded
// verbatim (same-wire passthrough), so the raw bytes are stored on
// rc.RawBody to take the zero-copy fast path — deliberately NOT on
// rc.EmbeddingBody (which the fast-path explicitly excludes).
//
// Returns model.ErrMissingModel when the body parses but `model` is absent —
// callers turn it into a 400. Returns model.ErrPayloadTooLarge /
// model.ErrInvalidJSON for malformed input.
func DecodeImageGenerationRequest(r *http.Request, timeoutMs ...int) (*model.RequestContext, json.RawMessage, error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, nil, model.ErrPayloadTooLarge
		}
		return nil, nil, model.ErrInvalidJSON
	}

	var req imageGenerationRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, nil, model.ErrInvalidJSON
	}

	if req.Model == "" {
		return nil, nil, model.ErrMissingModel
	}

	timeout := 60000
	if len(timeoutMs) > 0 && timeoutMs[0] > 0 {
		timeout = timeoutMs[0]
	}
	rc := model.NewRequestContext(timeout)
	applyHTTPMetadata(rc, r)
	rc.InboundProtocol = "openai"
	rc.ResponseContract = model.ResponseContractImageGeneration
	rc.Model = req.Model
	rc.CallType = "image_generation"
	rc.BodySize = len(data)
	rc.RawBody = data
	// n defaults to 1 in OpenAI's spec; surface it as MessageCount purely
	// for observability (batch sizing in dashboards).
	rc.MessageCount = 1
	rc.RequestedImageCount = 1
	rc.RequestedImageSize = req.Size
	rc.RequestedImageQuality = req.Quality
	if req.N != nil {
		rc.RequestedImageCount = *req.N
	}
	if req.N != nil && *req.N > 0 {
		rc.MessageCount = *req.N
	}
	rc.Hints.Model = req.Model
	populateClientContext(r, rc)
	populateStdContext(rc)
	return rc, data, nil
}
