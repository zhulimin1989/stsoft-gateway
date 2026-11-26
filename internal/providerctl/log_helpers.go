package providerctl

import "github.com/tokenplatform/gateway/internal/model"

// requestIDOf returns rc.RequestID if rc is non-nil, otherwise "". Used by
// gate slog calls so a nil rc (e.g. test paths that don't materialize a
// full RequestContext) doesn't panic. PR-22AC.
func requestIDOf(rc *model.RequestContext) string {
	if rc == nil {
		return ""
	}
	return rc.RequestID
}

// clientRequestIDOf returns rc.ClientRequestID if rc is non-nil, otherwise "".
// Mirror of requestIDOf for the caller-supplied X-Client-Request-ID surfaced
// alongside the internal id in every request-scoped log line.
func clientRequestIDOf(rc *model.RequestContext) string {
	if rc == nil {
		return ""
	}
	return rc.ClientRequestID
}
