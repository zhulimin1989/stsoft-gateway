package chat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/capabilityspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// Zhipu implements protocol.ChatAdapter for 智谱 GLM Open Platform.
//
// Wire shape (as of 2026-05-17, verified against
// https://docs.bigmodel.cn/cn/guide/develop/openai/introduction +
// https://docs.bigmodel.cn/cn/guide/models/text/glm-4.7):
//
//   - URL: `{baseURL}/api/paas/v4/chat/completions` (国内站) or
//     `{baseURL}/api/paas/v4/chat/completions` on z.ai (海外站 — same
//     path, different base; provider config picks the BaseURL)
//   - Auth is binding-driven via OutboundSpec.AuthScheme. `bearer` passes the
//     key through unchanged; `jwt-or-bearer` preserves the legacy GLM dual mode
//     where exactly one "." means id.secret → per-request HS256 JWT, otherwise
//     plain Bearer token.
//   - Body: mostly OpenAI-compatible. The only V4 native divergence we
//     map today is reasoning control — OpenAI uses `reasoning_effort:
//     "low|medium|high"` while Zhipu V4 (GLM-4.7+) uses
//     `thinking: {"type": "enabled"}`. P1-3 fix:after StandardToOpenAI
//     produces the body, applyZhipuNativeReasoning() strips
//     reasoning_effort and injects the thinking field iff the request
//     carries a reasoning intent.
//   - Response + SSE: byte-for-byte OpenAI-shape including
//     `reasoning_content` in delta/message — delegated to chat.OpenAI
//     via embedding. (OpenAI parser already reads reasoning_content;
//     no Zhipu-specific work needed on response side.)
//
// Issue refs: docs/2026-05-17-adapter-architecture-refactor.md P1-3 (this
// PR) + P1-4 (Bearer auth dual mode, prior PR).
type Zhipu struct {
	*OpenAI
}

func NewZhipu() *Zhipu { return &Zhipu{OpenAI: NewOpenAI()} }

var (
	_ protocol.ChatAdapter        = (*Zhipu)(nil)
	_ protocol.RawChatPassthrough = (*Zhipu)(nil)
	_ protocol.MultiChat          = (*Zhipu)(nil)
)

func (a *Zhipu) Name() string { return "zhipu_v4_chat" }

func (a *Zhipu) BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error) {
	body, err := translatedChatRequestBody(plan, std, bindingspec.TranslatorStandardToOpenAI)
	if err != nil {
		return nil, err
	}
	body, err = applyZhipuNativeBody(plan, body, std)
	if err != nil {
		return nil, err
	}
	return a.BuildRequestRaw(plan, body)
}

// applyZhipuNativeReasoning maps gateway's unified Reasoning intent to
// Zhipu V4's `thinking` body field. The OpenAI body produced by
// StandardToOpenAI carries `reasoning_effort` (a Chat Completions field
// Zhipu doesn't read); we swap it out for `thinking: {type: "enabled"}`
// when the request has any reasoning intent at all.
//
// Why "enabled" and not the effort level: Zhipu V4 currently exposes a
// boolean on/off via the `type` field — there's no "low/medium/high"
// gradation on the wire. Carrying the gateway-side BudgetTokens into
// `thinking.budget_tokens` is undocumented for Zhipu (it's an
// Anthropic-shaped field there); avoid sending an extension Zhipu may
// silently ignore + cause confusion.
//
// When the binding declares thinking=adapt and the client did not request any
// reasoning/thinking field, we inject Zhipu's explicit opt-out
// `thinking: {"type": "disabled"}`. This is binding/profile driven, not
// model-name driven.
//
// The same body pass also injects `tool_stream=true` whenever the outbound GLM
// request is both streaming and tool-bearing; GLM needs that native switch to
// stream tool calls.
func applyZhipuNativeBody(plan model.AttemptPlan, body []byte, std *model.StandardRequest) ([]byte, error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		// Defensive: if body isn't a JSON object we can't extend it, but
		// also don't want to fail the request — pass through unchanged.
		return body, nil
	}
	changed := false
	if std != nil && std.ResolveReasoning() != nil {
		delete(payload, "reasoning_effort")
		payload["thinking"] = json.RawMessage(`{"type":"enabled"}`)
		changed = true
	} else if zhipuShouldInjectDisabledThinking(plan, std, payload) {
		payload["thinking"] = json.RawMessage(`{"type":"disabled"}`)
		changed = true
	}
	if zhipuShouldInjectToolStream(payload) {
		payload["tool_stream"] = json.RawMessage(`true`)
		changed = true
	}
	if !changed {
		return body, nil
	}
	return json.Marshal(payload)
}

func (a *Zhipu) BuildRequestRaw(plan model.AttemptPlan, body []byte) (*http.Request, error) {
	var err error
	body, err = applyZhipuNativeBody(plan, body, nil)
	if err != nil {
		return nil, err
	}
	if plan.OutboundSpec != nil {
		return a.buildRequestRawFromOutboundSpec(plan, body)
	}
	// PR-22AN.14: prefer plan.ResolvedBaseURL when the planner snapshot
	// supplied an api-type-specific URL root (multi-binding providers
	// like Zhipu glm_coding where the upstream may live at a distinct
	// path root). Falls back to plan.BaseURL for single-protocol
	// providers and for the legacy probe path that bypasses the planner.
	// #69 2026-05-27: path root is api_type-specific. glm →
	// "/api/paas/v4", glm_coding → "/api/coding/paas/v4" (from the
	// resolved api_type's Profile.OutboundPathPrefix). Falls back to the
	// std GLM root when the api_type is empty / unregistered (legacy probe
	// path that bypasses the planner, or single-binding setups that never
	// stamped ResolvedApiType).
	pathPrefix := zhipuDefaultPathPrefix(plan)
	url := protocol.JoinURL(plan.EffectiveBaseURL(), pathPrefix+"/chat/completions")
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	// Binding-driven auth. Missing AuthScheme keeps the legacy key-shape
	// fallback via zhipuAuthToken for compatibility with old probe paths.
	token, err := zhipuAuthToken(plan)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return req, nil
}

func (a *Zhipu) buildRequestRawFromOutboundSpec(plan model.AttemptPlan, body []byte) (*http.Request, error) {
	method, url := protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodPost,
		DefaultPathPrefix:   zhipuDefaultPathPrefix(plan),
		DefaultPathTemplate: "/chat/completions",
	})
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	token, err := zhipuAuthToken(plan)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return req, nil
}

func zhipuDefaultPathPrefix(plan model.AttemptPlan) string {
	if plan.ResolvedApiType != "" {
		if spec, ok := providerprofile.ResolveAPITypeSpec(plan.ResolvedApiType); ok && spec.OutboundPathPrefix != "" {
			return spec.OutboundPathPrefix
		}
	}
	return "/api/paas/v4"
}

func zhipuAuthToken(plan model.AttemptPlan) (string, error) {
	scheme, legacyFallback := zhipuAuthScheme(plan)
	if legacyFallback && plan.OutboundSpec != nil {
		slog.Warn("zhipu auth_scheme missing; using legacy key-shape fallback",
			"provider_id", plan.ProviderID,
			"binding_name", plan.OutboundSpec.BindingName,
		)
	}
	switch scheme {
	case bindingspec.AuthBearer:
		return plan.APIKey, nil
	case bindingspec.AuthJWTOrBearer:
		return zhipuJWTOrBearer(plan.APIKey)
	default:
		return "", fmt.Errorf("zhipu unsupported auth_scheme %q", scheme)
	}
}

func zhipuAuthScheme(plan model.AttemptPlan) (string, bool) {
	if plan.OutboundSpec != nil {
		if scheme := strings.TrimSpace(plan.OutboundSpec.AuthScheme); scheme != "" {
			return scheme, false
		}
		return bindingspec.AuthJWTOrBearer, true
	}
	return bindingspec.AuthJWTOrBearer, true
}

func zhipuJWTOrBearer(apiKey string) (string, error) {
	if strings.Count(apiKey, ".") != 1 {
		return apiKey, nil
	}
	jwt, err := protocol.ZhipuJWT(apiKey)
	if err != nil {
		return "", fmt.Errorf("zhipu JWT generation failed: %w", err)
	}
	return jwt, nil
}

func zhipuShouldInjectDisabledThinking(plan model.AttemptPlan, std *model.StandardRequest, payload map[string]json.RawMessage) bool {
	if plan.OutboundSpec == nil || plan.OutboundSpec.RequestFieldDisposition[capabilityspec.ParamThinking] != capabilityprofile.FieldActionAdapt {
		return false
	}
	if zhipuStandardHasThinkingRequest(std) || zhipuPayloadHasThinkingRequest(payload) {
		return false
	}
	return true
}

func zhipuStandardHasThinkingRequest(std *model.StandardRequest) bool {
	if std == nil {
		return false
	}
	return std.ResolveReasoning() != nil ||
		std.Reasoning != nil ||
		(std.ReasoningEffort != nil && *std.ReasoningEffort != "") ||
		std.ThinkingBudget != nil ||
		len(std.Thinking) > 0
}

func zhipuPayloadHasThinkingRequest(payload map[string]json.RawMessage) bool {
	for _, field := range []string{"thinking", "reasoning", "reasoning_effort"} {
		if raw, ok := payload[field]; ok && len(raw) > 0 && string(raw) != "null" {
			return true
		}
	}
	return false
}

func zhipuShouldInjectToolStream(payload map[string]json.RawMessage) bool {
	var stream bool
	if err := json.Unmarshal(payload["stream"], &stream); err != nil || !stream {
		return false
	}
	var tools []json.RawMessage
	if err := json.Unmarshal(payload["tools"], &tools); err != nil || len(tools) == 0 {
		return false
	}
	return true
}
