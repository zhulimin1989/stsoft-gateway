package auth

import (
	"log/slog"
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
)

// GuardrailChecker enforces request admission constraints attached to the key.
// It rejects policy violations before rate/quota admission mutates state.
type GuardrailChecker struct{}

func NewGuardrailChecker() *GuardrailChecker { return &GuardrailChecker{} }

func (c *GuardrailChecker) Name() string { return "guardrail_checker" }

func (c *GuardrailChecker) Check(r *http.Request, rc *model.RequestContext) error {
	if rc.Meta == nil || rc.Meta.Guardrails == nil {
		return nil
	}

	gr := rc.Meta.Guardrails
	// 2026-05-25: each guardrail reject now emits the actual vs limit
	// numbers / flags inline so triage can answer "by how much did the
	// request exceed the key's policy" without re-parsing rc + KeyMeta
	// after the fact. Pairs with rc.MarkFailure's stage+code收口 slog —
	// these inline lines provide the discriminating data the收口 slog
	// intentionally redacts (rc.MarkFailure strips message to avoid
	// leaking arbitrary err.Error()s).
	if gr.MaxMessages > 0 && rc.MessageCount > gr.MaxMessages {
		slog.Warn("guardrail rejected: message count exceeded",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"actual_messages", rc.MessageCount,
			"limit_messages", gr.MaxMessages,
		)
		return guardrailError("guardrail_message_count_exceeded", "messages", "Request exceeds the maximum allowed message count for this key")
	}
	if gr.MaxOutputTokens > 0 && rc.MaxTokens > gr.MaxOutputTokens {
		slog.Warn("guardrail rejected: max_tokens exceeded",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"requested_max_tokens", rc.MaxTokens,
			"limit_max_output_tokens", gr.MaxOutputTokens,
		)
		return guardrailError("guardrail_max_tokens_exceeded", "max_tokens", "Requested max_tokens exceeds the key guardrail")
	}
	if gr.AllowTools != nil && !*gr.AllowTools && rc.HasToolCalls {
		slog.Warn("guardrail rejected: tools not allowed for key",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"has_tool_calls", true,
		)
		return guardrailError("guardrail_tools_not_allowed", "tools", "Tool use is not allowed for this key")
	}
	if gr.AllowVision != nil && !*gr.AllowVision && rc.HasVision {
		slog.Warn("guardrail rejected: vision not allowed for key",
			"request_id", rc.RequestID,
			"client_request_id", rc.ClientRequestID,
			"key_id", rc.KeyID,
			"has_vision", true,
		)
		return guardrailError("guardrail_vision_not_allowed", "messages", "Vision input is not allowed for this key")
	}
	return nil
}

func guardrailError(code string, param string, message string) *model.APIError {
	return &model.APIError{
		HTTPStatus: http.StatusForbidden,
		Type:       "permission_error",
		Code:       code,
		Message:    message,
		Param:      param,
	}
}
