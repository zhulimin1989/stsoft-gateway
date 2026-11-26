package ingress

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
)

// embeddingRequest is the OpenAI embeddings request format.
type embeddingRequest struct {
	Model          string          `json:"model"`
	Input          json.RawMessage `json:"input"`                     // string, []string, or []int
	EncodingFormat string          `json:"encoding_format,omitempty"` // "float" or "base64"
	Dimensions     *int            `json:"dimensions,omitempty"`
	User           string          `json:"user,omitempty"`
}

// DecodeEmbeddingRequest parses an embeddings request.
func DecodeEmbeddingRequest(r *http.Request, timeoutMs ...int) (*model.RequestContext, json.RawMessage, error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, nil, model.ErrPayloadTooLarge
		}
		return nil, nil, model.ErrInvalidJSON
	}

	var req embeddingRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, nil, model.ErrInvalidJSON
	}

	if req.Model == "" {
		return nil, nil, model.ErrMissingModel
	}
	// M-59 (probe-105, 2026-05-23): json.RawMessage captures the literal
	// "null" as a 4-byte payload, so the previous `len(req.Input) == 0`
	// check let `{"input": null}` slip through to routing and 503 there.
	// Treat null + every non-string/non-array JSON type as "input missing
	// or invalid" at the decoder boundary so the response is a clean 400
	// rather than a downstream 503 with no useful error message.
	if len(req.Input) == 0 || bytes.Equal(bytes.TrimSpace(req.Input), []byte("null")) {
		return nil, nil, &model.APIError{
			HTTPStatus: http.StatusBadRequest,
			Type:       "invalid_request_error",
			Code:       "missing_input",
			Message:    "input is required",
		}
	}
	// Shape gate: OpenAI's embeddings input is string / []string /
	// []int / [][]int. Anything else (object, bool, raw number) is a
	// client mistake — reject loudly so it never reaches the upstream
	// adapter (which would itself 400, but with a less actionable
	// error). The JSON first byte uniquely identifies the type after
	// TrimSpace: '"'=string, '['=array. Everything else is invalid.
	trimmedInput := bytes.TrimLeft(req.Input, " \t\r\n")
	if len(trimmedInput) > 0 {
		switch trimmedInput[0] {
		case '"', '[':
			// ok
		default:
			return nil, nil, &model.APIError{
				HTTPStatus: http.StatusBadRequest,
				Type:       "invalid_request_error",
				Code:       "invalid_param",
				Message:    "input must be a string or an array of strings/token-id arrays",
				Param:      "input",
			}
		}
	}

	timeout := 60000
	if len(timeoutMs) > 0 && timeoutMs[0] > 0 {
		timeout = timeoutMs[0]
	}
	rc := model.NewRequestContext(timeout)
	applyHTTPMetadata(rc, r)
	rc.InboundProtocol = "openai"
	rc.ResponseContract = model.ResponseContractEmbeddings
	rc.Model = req.Model
	rc.BodySize = len(data)
	rc.RawBody = data

	rc.CallType = "embedding"
	populateClientContext(r, rc)
	rc.EndUser = req.User

	return rc, data, nil
}
