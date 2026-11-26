package chat

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/tokenplatform/gateway/internal/convert"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerusage"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// Gemini implements protocol.ChatAdapter for Google's Gemini generateContent
// API. Unlike OpenAI / Anthropic / Doubao / Zhipu / Azure, Gemini's wire
// shape is **fundamentally different** — there's no shared response struct.
// chat.Gemini therefore stands alone, no embedding of chat.OpenAI.
//
// Wire shape (as of 2026-05-17):
//
//   - URL: `{baseURL}/{api-version}/models/{model}:generateContent`
//     for non-streaming, `:streamGenerateContent` for streaming. The
//     model name and action live in the path, so JoinURL's tail-match
//     dedup doesn't help — StripBaseSuffix normalises `/v1beta` or `/v1`
//     prefixes that operators sometimes include in BaseURL.
//   - API version: default `v1beta` (the only version supporting
//     experimental features like thinking); override per route via
//     plan.APIVersion.
//   - Auth: `x-goog-api-key: <key>` header.
//   - Body: BuildRequest converts gateway StandardRequest to Gemini-native
//     JSON. BuildRequestRaw preserves an already-Gemini-shaped body while
//     using plan.Stream to choose the URL action.
//   - Response: `{candidates: [...], usageMetadata: {...}}`. Each
//     candidate has its own `content.parts[]` (text + functionCall) plus
//     a `finishReason`.
//   - SSE: chunks share the response schema. Empty-candidate frames are
//     valid (usage-only at stream end). Gemini does NOT emit an explicit
//     terminator frame — when a finishReason fires we synthesize a
//     Done=true event so downstream formatters can write
//     `data: [DONE]` (OpenAI) or `event: message_stop` (Anthropic).
type Gemini struct{}

func NewGemini() *Gemini { return &Gemini{} }

var (
	_ protocol.ChatAdapter        = (*Gemini)(nil)
	_ protocol.RawChatPassthrough = (*Gemini)(nil)
	_ protocol.MultiChat          = (*Gemini)(nil)
)

func (a *Gemini) Name() string { return "gemini_generate" }

func (a *Gemini) BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error) {
	body, err := convert.StandardToGemini(std, convert.Options{UpstreamModel: plan.UpstreamModel})
	if err != nil {
		return nil, err
	}

	rawPlan := plan
	rawPlan.Stream = std.Stream
	return a.BuildRequestRaw(rawPlan, body)
}

func (a *Gemini) BuildRequestRaw(plan model.AttemptPlan, body []byte) (*http.Request, error) {
	action := "generateContent"
	if plan.Stream {
		action = "streamGenerateContent"
	}
	apiVersion := "v1beta"
	if plan.APIVersion != "" {
		apiVersion = plan.APIVersion
	}
	method, url := geminiRequestTarget(plan, apiVersion, action)

	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", plan.APIKey)
	return req, nil
}

func geminiRequestTarget(plan model.AttemptPlan, apiVersion, action string) (string, string) {
	method, target := protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodPost,
		DefaultPathPrefix:   "/{api_version}",
		DefaultPathTemplate: "/models/{upstream_model}:{action}",
		StripBaseSuffix:     "/" + apiVersion,
		Vars: map[string]string{
			"api_version":    apiVersion,
			"upstream_model": plan.UpstreamModel,
			"action":         action,
		},
	})
	if plan.Stream && plan.GeminiAltSSE {
		target = withGeminiAltSSE(target)
	}
	return method, target
}

func withGeminiAltSSE(target string) string {
	u, err := url.Parse(target)
	if err != nil {
		return target
	}
	q := u.Query()
	q.Set("alt", "sse")
	u.RawQuery = q.Encode()
	return u.String()
}

// geminiRespShape captures the subset of the generateContent response
// gateway actually reads. Future thinking-mode fields go here; keep the
// struct private to the adapter file.
type geminiRespShape struct {
	Candidates    []geminiCandidate    `json:"candidates"`
	UsageMetadata *geminiUsageMetadata `json:"usageMetadata"`
}

type geminiCandidate struct {
	Content      geminiContent `json:"content"`
	FinishReason string        `json:"finishReason"`
	Index        int           `json:"index"`
}

type geminiContent struct {
	Role  string       `json:"role"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text         string          `json:"text,omitempty"`
	FunctionCall *geminiFuncCall `json:"functionCall,omitempty"`
}

type geminiFuncCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type geminiUsageMetadata struct {
	PromptTokenCount     int `json:"promptTokenCount"`
	CandidatesTokenCount int `json:"candidatesTokenCount"`
	TotalTokenCount      int `json:"totalTokenCount"`
	// Pre-2026-05-21 these five fields were absent from the adapter parse,
	// so any cross-protocol Gemini path (and same-protocol Gemini→Gemini
	// which is forced through this adapter by responder.canResponseFastPath
	// returning false for Gemini) silently dropped them. Both the
	// UsageEvent token_extras AND the client-facing usageMetadata lost
	// thoughts / cached / modality breakdown. Fix re-adds the wire fields
	// and ParseResponse pushes them to StandardUsage.TokenExtras with
	// vendor-original camelCase keys (no normalization).
	ThoughtsTokenCount      int                         `json:"thoughtsTokenCount,omitempty"`
	CachedContentTokenCount int                         `json:"cachedContentTokenCount,omitempty"`
	ToolUsePromptTokenCount int                         `json:"toolUsePromptTokenCount,omitempty"`
	PromptTokensDetails     []geminiUsageModalityDetail `json:"promptTokensDetails,omitempty"`
	CandidatesTokensDetails []geminiUsageModalityDetail `json:"candidatesTokensDetails,omitempty"`
}

// geminiUsageModalityDetail is one entry in
// promptTokensDetails / candidatesTokensDetails. modality ∈
// {TEXT, IMAGE, VIDEO, AUDIO}.
type geminiUsageModalityDetail struct {
	Modality   string `json:"modality"`
	TokenCount int    `json:"tokenCount"`
}

func (a *Gemini) ParseResponse(body []byte) (*model.StandardResponse, error) {
	var resp geminiRespShape
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}

	stdResp := &model.StandardResponse{Object: "chat.completion"}
	if resp.UsageMetadata != nil {
		prompt, completion := providerusage.NormalizeGeminiTokenCounts(
			resp.UsageMetadata.PromptTokenCount,
			resp.UsageMetadata.ToolUsePromptTokenCount,
			resp.UsageMetadata.CandidatesTokenCount,
			resp.UsageMetadata.ThoughtsTokenCount,
		)
		stdResp.Usage = model.StandardUsage{
			PromptTokens:     prompt,
			CompletionTokens: completion,
			TotalTokens:      resp.UsageMetadata.TotalTokenCount,
		}
		stdResp.Usage.Normalize()
		// Push vendor-raw extension fields into TokenExtras with camelCase
		// keys (Gemini wire convention). Billing resolves these by their
		// vendor-original names — gateway does not normalize to cross-vendor
		// canonical keys.
		extras := map[string]int64{}
		if resp.UsageMetadata.ThoughtsTokenCount > 0 {
			extras["thoughtsTokenCount"] = int64(resp.UsageMetadata.ThoughtsTokenCount)
		}
		if resp.UsageMetadata.CachedContentTokenCount > 0 {
			extras["cachedContentTokenCount"] = int64(resp.UsageMetadata.CachedContentTokenCount)
		}
		if resp.UsageMetadata.ToolUsePromptTokenCount > 0 {
			extras["toolUsePromptTokenCount"] = int64(resp.UsageMetadata.ToolUsePromptTokenCount)
			extras["gemini_tool_use_prompt_token_count"] = int64(resp.UsageMetadata.ToolUsePromptTokenCount)
		}
		// Modality breakdown — flatten array-of-(modality,tokenCount) into
		// flat keys for both prompt and candidate sides.
		for _, d := range resp.UsageMetadata.PromptTokensDetails {
			if d.TokenCount > 0 && d.Modality != "" {
				key := "gemini_modality_" + strings.ToLower(d.Modality) + "_tokens"
				extras[key] = int64(d.TokenCount)
			}
		}
		for _, d := range resp.UsageMetadata.CandidatesTokensDetails {
			if d.TokenCount > 0 && d.Modality != "" {
				key := "gemini_candidate_modality_" + strings.ToLower(d.Modality) + "_tokens"
				extras[key] = int64(d.TokenCount)
			}
		}
		if len(extras) > 0 {
			stdResp.Usage.TokenExtras = extras
		}
	}

	for _, candidate := range resp.Candidates {
		hasFunctionCall := geminiCandidateHasFunctionCall(candidate)
		choice := model.StandardChoice{
			Index:        candidate.Index,
			FinishReason: mapGeminiFinishReason(candidate.FinishReason, hasFunctionCall),
			Message: model.StandardMessage{
				// Gemini "model" → standard "assistant" (alignment with
				// OpenAI/Anthropic role naming).
				Role: "assistant",
			},
		}

		var textParts []string
		var toolCalls []model.ToolCall
		for _, part := range candidate.Content.Parts {
			if part.FunctionCall != nil {
				toolCalls = append(toolCalls, model.ToolCall{
					ID:   "call_" + part.FunctionCall.Name,
					Type: "function",
					Function: model.FunctionCall{
						Name:      part.FunctionCall.Name,
						Arguments: string(part.FunctionCall.Args),
					},
				})
			} else if part.Text != "" {
				textParts = append(textParts, part.Text)
			}
		}
		if len(toolCalls) > 0 {
			choice.Message.ToolCalls = toolCalls
		}
		if len(textParts) > 0 {
			contentJSON, _ := json.Marshal(strings.Join(textParts, ""))
			choice.Message.Content = contentJSON
		}
		stdResp.Choices = append(stdResp.Choices, choice)
	}
	return stdResp, nil
}

// ParseSSEEvent — single-event path. For n=1 streams (default, 99% of
// traffic) equivalent to ParseSSEEvents()[0]. For n>1 Gemini reuses the
// candidate-index assignment that ParseSSEEvents preserves; this method
// flattens per-candidate deltas into one event for backward compat.
// New code SHOULD use ParseSSEEvents.
func (a *Gemini) ParseSSEEvent(line []byte) (*model.StandardStreamEvent, error) {
	events, err := a.ParseSSEEvents(line)
	if err != nil || len(events) == 0 {
		return nil, err
	}
	if len(events) == 1 {
		return events[0], nil
	}
	primary := events[0]
	for _, ev := range events[1:] {
		primary.TextDelta += ev.TextDelta
		primary.ToolCallDeltas = append(primary.ToolCallDeltas, ev.ToolCallDeltas...)
		if primary.FinishReason == "" && ev.FinishReason != "" {
			primary.FinishReason = ev.FinishReason
		}
		// Usage already on primary from ParseSSEEvents — don't double-count.
	}
	return primary, nil
}

// ParseSSEEvents fans a Gemini SSE chunk out into one event per candidate.
// Each candidate keeps its own OutputIndex / FinishReason / TextDelta /
// ToolCallDeltas. Usage object travels with candidate 0 only.
//
// Empty-candidate chunks (Gemini emits a usage-only frame at stream end)
// produce one event carrying just Usage. When any candidate has a
// finishReason we synthesize a Done=true event so downstream formatters
// emit their terminator frame (`data: [DONE]` / `event: message_stop`) —
// Gemini does not send an explicit terminator on its own.
//
// Spec parity: mirrors OpenAI.ParseSSEEvents (GW-6).
func (a *Gemini) ParseSSEEvents(line []byte) ([]*model.StandardStreamEvent, error) {
	raw, ok := protocol.SSEDataPayload(line)
	if !ok {
		return nil, nil
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}

	var resp geminiRespShape
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}

	var usage *model.StandardUsage
	if resp.UsageMetadata != nil {
		prompt, completion := providerusage.NormalizeGeminiTokenCounts(
			resp.UsageMetadata.PromptTokenCount,
			resp.UsageMetadata.ToolUsePromptTokenCount,
			resp.UsageMetadata.CandidatesTokenCount,
			resp.UsageMetadata.ThoughtsTokenCount,
		)
		usage = &model.StandardUsage{
			PromptTokens:     prompt,
			CompletionTokens: completion,
			TotalTokens:      resp.UsageMetadata.TotalTokenCount,
		}
		usage.Normalize()
		// Phase A2 (2026-05-21): SSE-side mirror of the ParseResponse vendor
		// extras push at L150-180. Without this, streaming Gemini wire loses
		// thoughtsTokenCount / cachedContentTokenCount / toolUsePromptTokenCount
		// / modality breakdown on the way to UsageEvent.token_extras + client
		// SSE chunk reverse projection (formatter_gemini.go::FormatEvent).
		extras := map[string]int64{}
		if resp.UsageMetadata.ThoughtsTokenCount > 0 {
			extras["thoughtsTokenCount"] = int64(resp.UsageMetadata.ThoughtsTokenCount)
		}
		if resp.UsageMetadata.CachedContentTokenCount > 0 {
			extras["cachedContentTokenCount"] = int64(resp.UsageMetadata.CachedContentTokenCount)
		}
		if resp.UsageMetadata.ToolUsePromptTokenCount > 0 {
			extras["toolUsePromptTokenCount"] = int64(resp.UsageMetadata.ToolUsePromptTokenCount)
			extras["gemini_tool_use_prompt_token_count"] = int64(resp.UsageMetadata.ToolUsePromptTokenCount)
		}
		for _, d := range resp.UsageMetadata.PromptTokensDetails {
			if d.TokenCount > 0 && d.Modality != "" {
				extras["gemini_modality_"+strings.ToLower(d.Modality)+"_tokens"] = int64(d.TokenCount)
			}
		}
		for _, d := range resp.UsageMetadata.CandidatesTokensDetails {
			if d.TokenCount > 0 && d.Modality != "" {
				extras["gemini_candidate_modality_"+strings.ToLower(d.Modality)+"_tokens"] = int64(d.TokenCount)
			}
		}
		if len(extras) > 0 {
			usage.TokenExtras = extras
		}
	}

	if len(resp.Candidates) == 0 {
		event := &model.StandardStreamEvent{Object: "chat.completion.chunk"}
		if usage != nil {
			event.Usage = usage
		}
		return []*model.StandardStreamEvent{event}, nil
	}

	out := make([]*model.StandardStreamEvent, 0, len(resp.Candidates)+1)
	hasFinishReason := false
	for i, candidate := range resp.Candidates {
		hasFunctionCall := geminiCandidateHasFunctionCall(candidate)
		event := &model.StandardStreamEvent{
			Object:      "chat.completion.chunk",
			OutputIndex: candidate.Index,
		}
		if candidate.FinishReason != "" {
			event.FinishReason = mapGeminiFinishReason(candidate.FinishReason, hasFunctionCall)
			hasFinishReason = true
		}
		for _, part := range candidate.Content.Parts {
			if part.FunctionCall != nil {
				event.ToolCallDeltas = append(event.ToolCallDeltas, model.ToolCallDelta{
					Index: candidate.Index,
					ID:    "call_" + part.FunctionCall.Name,
					Type:  "function",
					Function: model.FunctionCallDelta{
						Name:      part.FunctionCall.Name,
						Arguments: string(part.FunctionCall.Args),
					},
				})
			} else if part.Text != "" {
				event.TextDelta += part.Text
			}
		}
		if i == 0 && usage != nil {
			event.Usage = usage
		}
		out = append(out, event)
	}
	if hasFinishReason {
		out = append(out, &model.StandardStreamEvent{
			Object: "chat.completion.chunk",
			Done:   true,
		})
	}
	return out, nil
}

// IsTerminalFrame returns true for Gemini's logical-end-of-stream marker:
// a candidate carrying a non-empty `finishReason` (STOP / MAX_TOKENS /
// SAFETY / RECITATION / ...). Per the streamGenerateContent spec the
// LAST chunk in a stream is the one with finishReason set; everything
// before is incremental content. M-7 C1.
//
// Caveat: Gemini sometimes emits a trailing usageMetadata-only chunk
// AFTER the finishReason chunk. Returning true on the finishReason
// chunk is still correct — the stream is logically terminated at that
// point; any subsequent frame is supplementary.
//
// Byte-level fast-path: look for `"finishReason":` substring in the
// data payload. False positives are possible only on adversarial
// upstream content (a user message containing the literal string),
// but Gemini emits finishReason only on metadata frames the wrapper
// produces — content text is in `parts.text`, not at the candidate
// top level.
func (a *Gemini) IsTerminalFrame(event []byte) bool {
	data, ok := protocol.SSEDataPayload(event)
	if !ok {
		return false
	}
	return bytes.Contains(data, []byte(`"finishReason":`)) &&
		!bytes.Contains(data, []byte(`"finishReason":""`)) &&
		!bytes.Contains(data, []byte(`"finishReason": ""`))
}

// ParseEvent / ParseEvents — transitional legacy-name aliases for the
// old upstream.ResponseAdapter / response.SSEMultiEventParser interfaces.
// Removed once dispatch consumes protocol.ChatAdapter directly.
func (a *Gemini) ParseEvent(line []byte) (*model.StandardStreamEvent, error) {
	return a.ParseSSEEvent(line)
}

func (a *Gemini) ParseEvents(line []byte) ([]*model.StandardStreamEvent, error) {
	return a.ParseSSEEvents(line)
}

func geminiCandidateHasFunctionCall(candidate geminiCandidate) bool {
	for _, part := range candidate.Content.Parts {
		if part.FunctionCall != nil {
			return true
		}
	}
	return false
}

// mapGeminiFinishReason normalises Gemini's finishReason enum to
// OpenAI-canonical finish_reason. M-62 (2026-05-23): pre-fix, every
// safety-class value (SAFETY / RECITATION / BLOCKLIST / PROHIBITED_CONTENT
// / SPII) leaked verbatim into OpenAI-shape responses; OpenAI SDKs that
// switch on finish_reason saw unknown literals and silently fell into
// "completion ended for unknown reason" handling, masking content-filter
// triggers that ops dashboards / safety review pipelines need to surface.
// Reference: https://ai.google.dev/api/generate-content#FinishReason
func mapGeminiFinishReason(reason string, hasFunctionCall bool) string {
	if hasFunctionCall && reason == "STOP" {
		return "tool_calls"
	}
	switch reason {
	case "STOP":
		return "stop"
	case "MAX_TOKENS":
		return "length"
	case "FUNCTION_CALL":
		// Tolerate legacy mocks / non-spec inputs. Official Gemini tool
		// calls use STOP plus parts[].functionCall.
		return "tool_calls"
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
		// All safety-mediated terminations map to OpenAI's
		// content_filter. Distinguishing the specific Gemini reason is
		// preserved in rc.NativeFinishReason / events.vendor_extras for
		// dashboards; the wire field stays canonical for SDKs.
		return "content_filter"
	case "MALFORMED_FUNCTION_CALL":
		// Gemini attempted a tool call but emitted malformed arguments.
		// Do not normalize this into successful tool_calls; downstream
		// clients need to see a provider-specific terminal reason.
		return "malformed_function_call"
	case "LANGUAGE", "OTHER", "FINISH_REASON_UNSPECIFIED":
		// Generic non-error terminations — treat as natural stop. Clients
		// don't have a more specific category for these.
		return "stop"
	default:
		return reason
	}
}
