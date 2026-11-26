package auth

import (
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
)

// SingleCallCapChecker rejects requests whose estimated token usage exceeds
// the key's MaxTokensPerCall budget. This is the token-denominated safety net
// for the gateway-zero-billing architecture: it bounds the worst-case spend
// of a single request without the gateway needing any tariff knowledge.
//
// Estimation policy (V1):
//   - Use rc.MaxTokens (the request's max_tokens upper bound, set by the
//     ingress decoder before auth runs). This is what the client declared as
//     the most-expensive output it might generate.
//   - Prompt-side estimation is intentionally NOT included in V1 (it would
//     require a tokenizer on the auth hot path). A future enhancement may add
//     prompt token estimation via internal/tokencount.
//   - If KeyMeta.MaxTokensPerCall is 0 (unset) → skip the check.
//
// Spec: docs/2026-05-12-gateway-control-plane-contract.md
//
//	§一 原则 3 (safety net) + A.3 N-4
type SingleCallCapChecker struct{}

func NewSingleCallCapChecker() *SingleCallCapChecker { return &SingleCallCapChecker{} }

func (c *SingleCallCapChecker) Name() string { return "single_call_cap" }

func (c *SingleCallCapChecker) Check(_ *http.Request, rc *model.RequestContext) error {
	if rc == nil || rc.Meta == nil {
		return nil
	}
	cap := rc.Meta.MaxTokensPerCall
	if cap <= 0 {
		// No cap configured for this key.
		return nil
	}
	estimated := int64(rc.MaxTokens)
	if estimated <= 0 {
		// Request didn't declare a max_tokens upper bound (some protocols
		// allow this); without an upper bound we can't preemptively cap.
		// The pre-deduct gates (allowance_check) still apply.
		return nil
	}
	if estimated > cap {
		return &model.APIError{
			HTTPStatus: http.StatusRequestEntityTooLarge,
			Type:       "invalid_request_error",
			Code:       "single_call_too_large",
			Message:    "Requested max_tokens exceeds the key's single-call ceiling",
			Metadata: map[string]any{
				"max_tokens_requested": estimated,
				"max_tokens_per_call":  cap,
			},
		}
	}
	return nil
}
