package ingress

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
)

// anthropicCountTokensRequest is the inbound /v1/messages/count_tokens
// request shape. Identical to /v1/messages but `max_tokens` is meaningless
// (the endpoint only inspects input size, no generation happens). We
// validate only model + messages presence; everything else passes through
// to the upstream verbatim.
type anthropicCountTokensRequest struct {
	Model    string            `json:"model"`
	Messages []json.RawMessage `json:"messages"`
}

// DecodeAnthropicCountTokensRequest parses POST /v1/messages/count_tokens.
// Body matches /v1/messages so we deliberately don't run a full
// StandardRequest conversion — count_tokens is forward-raw-to-upstream by
// design (the upstream owns the canonical token-counting logic).
//
// Source: https://docs.anthropic.com/en/api/messages-count-tokens
func DecodeAnthropicCountTokensRequest(r *http.Request, timeoutMs ...int) (*model.RequestContext, json.RawMessage, error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, nil, model.ErrPayloadTooLarge
		}
		return nil, nil, model.ErrInvalidJSON
	}

	var req anthropicCountTokensRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, nil, model.ErrInvalidJSON
	}
	if req.Model == "" {
		return nil, nil, model.ErrMissingModel
	}
	if len(req.Messages) == 0 {
		return nil, nil, &model.APIError{
			HTTPStatus: http.StatusBadRequest,
			Type:       "invalid_request_error",
			Code:       "missing_messages",
			Message:    "messages is required and must be non-empty",
		}
	}

	timeout := 60000
	if len(timeoutMs) > 0 && timeoutMs[0] > 0 {
		timeout = timeoutMs[0]
	}
	rc := model.NewRequestContext(timeout)
	applyHTTPMetadata(rc, r)
	rc.InboundProtocol = "anthropic"
	rc.ResponseContract = model.ResponseContractCountTokens
	rc.Model = req.Model
	rc.CallType = "count_tokens"
	rc.BodySize = len(data)
	rc.RawBody = data
	rc.CountTokensBody = data
	rc.Hints.Model = req.Model
	rc.Hints.MsgCount = len(req.Messages)
	populateClientContext(r, rc)
	populateStdContext(rc)
	return rc, data, nil
}
