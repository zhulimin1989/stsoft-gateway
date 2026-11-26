package model

import (
	"context"
	"errors"
)

// StatusClientClosedRequest is the de-facto HTTP status used by gateways when
// the downstream client closes/cancels a request before a response completes.
const StatusClientClosedRequest = 499

const CodeClientCancelled = "client_cancelled"

var ErrClientCancelled = &APIError{
	HTTPStatus: StatusClientClosedRequest,
	Type:       "client_error",
	Code:       CodeClientCancelled,
	Message:    "Request was cancelled by the client",
}

// IsClientCancellationResult distinguishes a downstream cancellation from a
// provider that legitimately returned HTTP 499. Both the synthetic status and
// the original context cancellation must be present.
func IsClientCancellationResult(result *UpstreamResult) bool {
	return result != nil &&
		result.StatusCode == StatusClientClosedRequest &&
		errors.Is(result.Error, context.Canceled)
}
