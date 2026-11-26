package ingress

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
)

// rerankRequest is the inbound /v1/rerank request format. Gateway adopts
// Cohere V2's rerank wire shape as canonical because it's the de-facto
// reference in 2026 — Jina / Voyage / DashScope mostly mirror it with
// minor field renames that their per-protocol adapters translate.
//
// Required: model + query + documents (non-empty).
// Optional: top_n (cap returned results), max_tokens_per_doc (truncate
// per-document), return_documents (echo doc text into response).
type rerankRequest struct {
	Model           string   `json:"model"`
	Query           string   `json:"query"`
	Documents       []string `json:"documents"`
	TopN            *int     `json:"top_n,omitempty"`
	MaxTokensPerDoc *int     `json:"max_tokens_per_doc,omitempty"`
	ReturnDocuments *bool    `json:"return_documents,omitempty"`
}

// DecodeRerankRequest parses a /v1/rerank request and yields a populated
// RequestContext. The decoded body is stored on rc.RerankRequest;
// downstream dispatch / transport layers check this to take the rerank
// path (distinct from chat and embed).
//
// Returns (nil, raw, err) when the body parses but a required field is
// missing — callers turn the err into a 400 response. Returns
// model.ErrPayloadTooLarge / model.ErrInvalidJSON for malformed input.
func DecodeRerankRequest(r *http.Request, timeoutMs ...int) (*model.RequestContext, json.RawMessage, error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, nil, model.ErrPayloadTooLarge
		}
		return nil, nil, model.ErrInvalidJSON
	}

	var req rerankRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, nil, model.ErrInvalidJSON
	}

	if req.Model == "" {
		return nil, nil, model.ErrMissingModel
	}
	if req.Query == "" {
		return nil, nil, &model.APIError{
			HTTPStatus: http.StatusBadRequest,
			Type:       "invalid_request_error",
			Code:       "missing_query",
			Message:    "query is required",
		}
	}
	if len(req.Documents) == 0 {
		return nil, nil, &model.APIError{
			HTTPStatus: http.StatusBadRequest,
			Type:       "invalid_request_error",
			Code:       "missing_documents",
			Message:    "documents is required and must be non-empty",
		}
	}

	timeout := 60000
	if len(timeoutMs) > 0 && timeoutMs[0] > 0 {
		timeout = timeoutMs[0]
	}
	rc := model.NewRequestContext(timeout)
	applyHTTPMetadata(rc, r)
	rc.InboundProtocol = "openai"
	rc.ResponseContract = model.ResponseContractRerank
	rc.Model = req.Model
	rc.CallType = "rerank"
	rc.BodySize = len(data)
	rc.RawBody = data
	rc.RerankRequest = &model.RerankRequest{
		Model:           req.Model,
		Query:           req.Query,
		Documents:       req.Documents,
		TopN:            req.TopN,
		MaxTokensPerDoc: req.MaxTokensPerDoc,
		ReturnDocuments: req.ReturnDocuments,
	}
	rc.Hints.Model = req.Model
	populateClientContext(r, rc)
	populateStdContext(rc)
	return rc, data, nil
}
