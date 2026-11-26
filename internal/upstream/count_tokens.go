package upstream

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// buildAnthropicCountTokensRequest constructs the HTTP request for
// the binding-selected count_tokens endpoint. Body is forwarded verbatim:
// the upstream owns canonical token counting and the gateway does no body
// manipulation. Anthropic protocol headers are still code because they are
// wire-protocol mechanics, not provider/model facts.
//
// Source: https://docs.anthropic.com/en/api/messages-count-tokens
func buildAnthropicCountTokensRequest(plan model.AttemptPlan, body []byte) (*http.Request, error) {
	method, url := protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodPost,
		DefaultPathPrefix:   "/v1",
		DefaultPathTemplate: "/messages/count_tokens",
	})
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	switch countTokensAuthScheme(plan) {
	case "", bindingspec.AuthXAPIKey:
		req.Header.Set("x-api-key", plan.APIKey)
	case bindingspec.AuthBearer:
		req.Header.Set("Authorization", "Bearer "+plan.APIKey)
	default:
		return nil, fmt.Errorf("count_tokens: unsupported auth scheme %q", countTokensAuthScheme(plan))
	}

	apiVersion := strings.TrimSpace(plan.APIVersion)
	if apiVersion == "" {
		apiVersion = "2023-06-01"
	}
	req.Header.Set("anthropic-version", apiVersion)

	if beta := strings.TrimSpace(plan.AnthropicBeta); beta != "" {
		req.Header.Set("anthropic-beta", beta)
	}
	return req, nil
}

func countTokensAuthScheme(plan model.AttemptPlan) string {
	if plan.OutboundSpec != nil && strings.TrimSpace(plan.OutboundSpec.AuthScheme) != "" {
		return strings.TrimSpace(plan.OutboundSpec.AuthScheme)
	}
	return strings.TrimSpace(plan.AuthType)
}
