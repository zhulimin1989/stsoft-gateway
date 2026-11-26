package observe

import (
	"log/slog"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// LogStep writes a request-scoped lifecycle log in a consistent
// "==>/<==" style without including sensitive payloads or secrets.
func LogStep(rc *model.RequestContext, marker, step, result string, attrs map[string]any) {
	if rc == nil {
		return
	}

	fields := []any{
		"request_id", rc.RequestID,
		"step", step,
		"result", result,
	}
	// 2026-05-25: surface client-provided correlation ID in every step
	// log when present. Lets the operator follow a user-reported request
	// without first translating from client_request_id → internal request_id.
	if rc.ClientRequestID != "" {
		fields = append(fields, "client_request_id", rc.ClientRequestID)
	}
	if rc.KeyID != "" {
		fields = append(fields, "key_id", rc.KeyID)
	}
	if rc.ProductID != "" {
		fields = append(fields, "product_id", rc.ProductID)
	}
	if code := stepCode(step); code != "" {
		fields = append(fields, "step_code", code)
	}
	if rc.APIPath != "" {
		fields = append(fields, "path", rc.APIPath)
	}
	if rc.RequestMethod != "" {
		fields = append(fields, "method", rc.RequestMethod)
	}
	if rc.InboundProtocol != "" {
		fields = append(fields, "protocol", rc.InboundProtocol)
	}
	if rc.RequestedModel != "" {
		fields = append(fields, "requested_model", rc.RequestedModel)
	} else if rc.Model != "" {
		fields = append(fields, "requested_model", rc.Model)
	}
	if rc.ProviderID != "" {
		fields = append(fields, "provider", rc.ProviderID)
	}
	if rc.UpstreamModel != "" {
		fields = append(fields, "upstream_model", rc.UpstreamModel)
	}
	if rc.UpstreamKeyID != "" {
		fields = append(fields, "upstream_key_id", rc.UpstreamKeyID)
	}
	// Iterate the attrs map directly. Field ordering is non-deterministic
	// per call, but slog handlers don't depend on it and downstream
	// structured-log consumers index by key, not by position. The previous
	// sort.Strings step allocated a keys slice and ran a comparison-based
	// sort on every LogStep call — pure overhead on a hot path.
	for k, v := range attrs {
		if shouldSkipLogAttrKey(k) {
			continue
		}
		fields = append(fields, k, v)
	}

	msg := marker + " " + step
	switch result {
	case "reject", "error", "fallback", "retry", "timeout":
		slog.Warn(msg, fields...)
	default:
		// 主链路只保留异常路径日志(2026-05-25)。start / pass / success
		// / finish 类成功标记一律 Debug 级,需要 trace 时打开
		// LOG_LEVEL=debug。生产排查靠 reject / error / cb_transition_open
		// / routing rejected / upstream_plans_exhausted 等 Warn+ 行。
		slog.Debug(msg, fields...)
	}
}

func shouldSkipLogAttrKey(key string) bool {
	if isSensitiveLogKey(key) {
		return true
	}
	switch strings.ToLower(key) {
	case "request_id", "client_request_id", "key_id", "product_id", "step", "step_code", "result", "path", "method", "protocol", "requested_model", "provider", "upstream_model", "upstream_key_id":
		return true
	default:
		return false
	}
}

func isSensitiveLogKey(key string) bool {
	switch strings.ToLower(key) {
	case "api_key", "apikey", "authorization", "proxy_authorization", "secret", "password", "access_token", "refresh_token":
		return true
	default:
		return false
	}
}
