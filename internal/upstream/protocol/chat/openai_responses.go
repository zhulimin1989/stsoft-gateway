package chat

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// OpenAIResponses targets OpenAI's stateful `/v1/responses` endpoint —
// distinct on every layer from Chat Completions:
//
//   - URL: `<baseURL>/v1/responses`
//   - Auth: same as OpenAI Chat (Bearer / X-API-Key via plan.AuthType)
//   - Body: raw passthrough is the canonical entry point. The
//     BuildRequest path exists for fallback rewrites and uses the
//     Responses-shaped converter so stateful fields and builtin tools stay
//     on the native Responses wire schema.
//   - Response: top-level `{id, output:[{type:"message", content:[{
//     type:"output_text", text}]}], usage:{input_tokens, output_tokens,
//     total_tokens, output_tokens_details:{reasoning_tokens}}, status}`.
//     NOT the chat completion `choices[].message.content` shape — this
//     adapter therefore canNOT embed chat.OpenAI; ParseResponse is
//     hand-written against the Responses shape.
//   - SSE: typed events `response.created` / `response.in_progress` /
//     `response.output_text.delta` / `response.completed` /
//     `response.failed`. Stream metadata + final usage live on the
//     `response.completed` envelope's full Response object.
//
// Native Responses bindings set ResponsesModeNativePassthrough from the
// resolved outbound protocol. Compatible/Emulated Responses requests keep using
// the chat adapter and synthesize Responses envelopes after parsing the chat
// response.
//
// Sources (researched 2026-05-17):
//   - https://platform.openai.com/docs/api-reference/responses
//   - https://platform.openai.com/docs/api-reference/responses-streaming
//   - https://learn.microsoft.com/en-us/azure/foundry/openai/how-to/responses
//
// Issue ref: docs/2026-05-17-adapter-architecture-refactor.md P1-6.
type OpenAIResponses struct{}

func NewOpenAIResponses() *OpenAIResponses { return &OpenAIResponses{} }

var (
	_ protocol.ChatAdapter        = (*OpenAIResponses)(nil)
	_ protocol.RawChatPassthrough = (*OpenAIResponses)(nil)
	// NOTE: Responses streams emit ONE typed event per frame, no fan-out
	// — MultiChat is intentionally not implemented.
)

func (a *OpenAIResponses) Name() string { return "openai_responses" }

func (a *OpenAIResponses) BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error) {
	// Use the Responses-shaped converter (preserves stateful fields,
	// server-side tools, and unified Reasoning). The fast-path /
	// passthrough case is handled by BuildRequestRaw which never runs
	// this code; this branch only fires when the inbound body can't
	// be byte-forwarded (model rename forcing a rewrite, etc.).
	body, err := translatedChatRequestBody(plan, std, bindingspec.TranslatorStandardToOpenAIResponses)
	if err != nil {
		return nil, err
	}
	return a.BuildRequestRaw(plan, body)
}

func (a *OpenAIResponses) BuildRequestRaw(plan model.AttemptPlan, body []byte) (*http.Request, error) {
	method, url := protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodPost,
		DefaultPathTemplate: "/v1/responses",
	})
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	switch openAIResponsesAuthScheme(plan) {
	case "x-api-key":
		req.Header.Set("X-API-Key", plan.APIKey)
	default:
		req.Header.Set("Authorization", "Bearer "+plan.APIKey)
	}
	return req, nil
}

func openAIResponsesAuthScheme(plan model.AttemptPlan) string {
	if plan.OutboundSpec != nil && plan.OutboundSpec.AuthScheme != "" {
		return plan.OutboundSpec.AuthScheme
	}
	return plan.AuthType
}

// openAIResponsesShape is the non-streaming Responses-API response.
type openAIResponsesShape struct {
	ID                string                 `json:"id"`
	Object            string                 `json:"object"`
	CreatedAt         int64                  `json:"created_at"`
	Status            string                 `json:"status"`
	Model             string                 `json:"model"`
	Output            []openAIResponseOutput `json:"output"`
	Usage             openAIResponsesUsage   `json:"usage"`
	SystemFingerprint string                 `json:"system_fingerprint,omitempty"` // P0 #86
	ServiceTier       string                 `json:"service_tier,omitempty"`       // P0 #86
	// `error` populated when status == failed
	Error *openAIResponsesError `json:"error,omitempty"`
}

type openAIResponseOutput struct {
	ID      string                      `json:"id"`
	Type    string                      `json:"type"`   // "message" / "function_call" / "reasoning" / ...
	Status  string                      `json:"status"` // for message items
	Role    string                      `json:"role"`   // "assistant"
	Content []openAIResponseContentPart `json:"content"`
	// function_call fields (type=function_call). #47 2026-05-26.
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	// reasoning fields (type=reasoning). #47 2026-05-26.
	Summary []openAIResponseSummary `json:"summary,omitempty"`
}

type openAIResponseContentPart struct {
	Type string `json:"type"` // "output_text" / "refusal"
	Text string `json:"text"`
	// Refusal carries the safety-filter message when Type=="refusal".
	// Distinct wire key from Text per OpenAI Responses spec. #47.
	Refusal string `json:"refusal,omitempty"`
}

type openAIResponseSummary struct {
	Type string `json:"type"` // "summary_text"
	Text string `json:"text"`
}

type openAIResponsesUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	TotalTokens        int `json:"total_tokens"`
	InputTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details,omitempty"`
	OutputTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details,omitempty"`
}

type openAIResponsesError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (a *OpenAIResponses) ParseResponse(body []byte) (*model.StandardResponse, error) {
	var resp openAIResponsesShape
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}

	// Walk output[] and map each item type into the StandardMessage
	// shape that chat-completions consumers expect.
	// #47 2026-05-26: previously this loop dropped every non-message
	// item (function_call / reasoning) and ignored refusal content
	// parts within message items. That made Compatible-mode
	// cross-binding /v1/responses unusable for any client that needed
	// tool calls or expected proper safety-filter signalling.
	var (
		textParts      []string
		reasoningParts []string
		refusalParts   []string
		toolCalls      []model.ToolCall
		sawRefusal     bool
	)
	for _, item := range resp.Output {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					if part.Text != "" {
						textParts = append(textParts, part.Text)
					}
				case "refusal":
					// Refusal text uses the dedicated `refusal` wire
					// field, NOT `text`. Mark the response as
					// content-filtered (drives finish_reason mapping
					// below) AND collect the text so it can land on
					// StandardMessage.Refusal — Chat Completions
					// clients read message.refusal directly when
					// rendering safety-filter responses. 2026-05-26
					// wire-shape conformance fix.
					sawRefusal = true
					if part.Refusal != "" {
						refusalParts = append(refusalParts, part.Refusal)
					}
				}
			}
		case "function_call":
			// Map to chat-completions tool_calls. Note: call_id (the
			// stable identifier clients use to correlate the function
			// result back to this call) is what goes into
			// ToolCall.ID — NOT item.id (fc_xxx, which is an internal
			// item identifier and useless to the client).
			if item.CallID == "" || item.Name == "" {
				// Malformed function_call item — skip rather than emit
				// an unresolvable tool_call entry that would break the
				// client's tool loop.
				continue
			}
			toolCalls = append(toolCalls, model.ToolCall{
				ID:   item.CallID,
				Type: "function",
				Function: model.FunctionCall{
					Name:      item.Name,
					Arguments: item.Arguments,
				},
			})
		case "reasoning":
			for _, summary := range item.Summary {
				if summary.Text != "" {
					reasoningParts = append(reasoningParts, summary.Text)
				}
			}
		}
		// Unknown types (custom_tool_call / image_generation_call /
		// computer_use / file_search_call / web_search_call ...) are
		// intentionally skipped here. Compatible mode rejects most of
		// these up-front via enforceResponsesContract (#47 P0-2);
		// anything that slipped through is preserved best-effort via
		// the text/reasoning extraction above and gracefully ignored
		// otherwise.
	}

	usage := model.StandardUsage{
		PromptTokens:     resp.Usage.InputTokens,
		CompletionTokens: resp.Usage.OutputTokens,
		TotalTokens:      resp.Usage.TotalTokens,
		InputTokens:      resp.Usage.InputTokens,
		OutputTokens:     resp.Usage.OutputTokens,
	}
	if resp.Usage.InputTokensDetails != nil {
		usage.PromptCacheHitTokens = resp.Usage.InputTokensDetails.CachedTokens
		usage.CacheHitTokens = resp.Usage.InputTokensDetails.CachedTokens
		usage.PromptTokensDetails = &model.StandardPromptTokenDetails{
			CachedTokens: resp.Usage.InputTokensDetails.CachedTokens,
		}
	}
	if resp.Usage.OutputTokensDetails != nil {
		usage.CompletionTokensDetails = &model.StandardCompletionTokenDetails{
			ReasoningTokens: resp.Usage.OutputTokensDetails.ReasoningTokens,
		}
	}
	// P0 #86 (2026-05-21): Responses API vendor extras with raw key names.
	vendorExtras := map[string]string{}
	if resp.ServiceTier != "" {
		vendorExtras["service_tier"] = resp.ServiceTier
	}
	if resp.SystemFingerprint != "" {
		vendorExtras["system_fingerprint"] = resp.SystemFingerprint
	}
	if len(vendorExtras) > 0 {
		usage.VendorExtras = vendorExtras
	}
	usage.Normalize()

	choice := model.StandardChoice{
		Index:        0,
		FinishReason: mapResponsesStatus(resp.Status),
		Message: model.StandardMessage{
			Role: "assistant",
		},
	}
	if len(textParts) > 0 {
		contentJSON, _ := json.Marshal(strings.Join(textParts, ""))
		choice.Message.Content = contentJSON
	}
	// #47: surface tool_calls + reasoning_content + content_filter
	// finish_reason. Order of precedence on finish_reason:
	//   tool_calls (any) > content_filter (any) > status-mapped default
	// because clients branch on tool_calls first to enter the tool loop;
	// content_filter is informative but a tool_call response that ALSO
	// had a refusal part would still need the tool branch run.
	if len(toolCalls) > 0 {
		choice.Message.ToolCalls = toolCalls
		choice.FinishReason = "tool_calls"
	} else if sawRefusal {
		choice.FinishReason = "content_filter"
	}
	if len(reasoningParts) > 0 {
		choice.Message.ReasoningContent = strings.Join(reasoningParts, "")
	}
	// 2026-05-26 wire-shape conformance: surface refusal text to
	// StandardMessage.Refusal so the OpenAI formatter writes it on the
	// client wire body as message.refusal. The refusal field landed on
	// StandardMessage in the earlier OpenAI Chat Completions wire
	// conformance pass; this branch makes the Responses adapter feed it.
	if len(refusalParts) > 0 {
		refusalJSON, _ := json.Marshal(strings.Join(refusalParts, ""))
		choice.Message.Refusal = refusalJSON
	}

	stdResp := &model.StandardResponse{
		ID:      resp.ID,
		Object:  "chat.completion",
		Model:   resp.Model,
		Choices: []model.StandardChoice{choice},
		Usage:   usage,
	}
	// 2026-05-26 wire-shape conformance: lift system_fingerprint /
	// service_tier from upstream raw body into first-class
	// StandardResponse fields. The VendorExtras line above keeps the
	// same values under raw vendor keys for billing — both paths coexist.
	if resp.SystemFingerprint != "" {
		fp := resp.SystemFingerprint
		stdResp.SystemFingerprint = &fp
	}
	if resp.ServiceTier != "" {
		tier := resp.ServiceTier
		stdResp.ServiceTier = &tier
	}
	return stdResp, nil
}

// openAIResponsesStreamFrame is the SSE event payload union. The wire
// envelope is `event: <type>` + `data: <json>`; this struct decodes the
// JSON. Field union semantics:
//   - response.created / response.in_progress / response.completed /
//     response.failed envelopes contain `response` (the full Response
//     object).
//   - response.output_text.delta carries `delta` (string) + `item_id`
//   - `content_index` etc.
type openAIResponsesStreamFrame struct {
	Type           string `json:"type"`
	SequenceNumber int    `json:"sequence_number,omitempty"`

	// For .delta variants
	Delta        string `json:"delta,omitempty"`
	ItemID       string `json:"item_id,omitempty"`
	ContentIndex int    `json:"content_index,omitempty"`

	// For response.* envelope events
	Response *openAIResponsesShape `json:"response,omitempty"`
}

func (a *OpenAIResponses) ParseSSEEvent(line []byte) (*model.StandardStreamEvent, error) {
	raw, ok := protocol.SSEDataPayload(line)
	if !ok {
		return nil, nil
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	var f openAIResponsesStreamFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}

	switch f.Type {
	case "response.created", "response.in_progress":
		// Lifecycle envelope. response.in_progress is emitted while the
		// model is still generating — there's no useful per-token delta
		// here, but we surface the response id + model so downstream
		// formatters can use it (X-Request-ID correlation, affinity
		// writing).
		ev := &model.StandardStreamEvent{
			Object:          "chat.completion.chunk",
			NativeEventType: f.Type,
		}
		if f.Response != nil {
			ev.ID = f.Response.ID
			ev.Model = f.Response.Model
		}
		return ev, nil

	case "response.output_text.delta":
		return &model.StandardStreamEvent{
			Object:          "chat.completion.chunk",
			NativeEventType: "response.output_text.delta",
			TextDelta:       f.Delta,
			OutputIndex:     f.ContentIndex,
		}, nil

	case "response.completed":
		ev := &model.StandardStreamEvent{
			Object:          "chat.completion.chunk",
			NativeEventType: "response.completed",
			Done:            true,
		}
		if f.Response != nil {
			ev.ID = f.Response.ID
			ev.Model = f.Response.Model
			ev.FinishReason = mapResponsesStatus(f.Response.Status)
			// Usage rides on the completed envelope's response object.
			if f.Response.Usage.TotalTokens > 0 || f.Response.Usage.OutputTokens > 0 {
				usage := &model.StandardUsage{
					InputTokens:      f.Response.Usage.InputTokens,
					OutputTokens:     f.Response.Usage.OutputTokens,
					PromptTokens:     f.Response.Usage.InputTokens,
					CompletionTokens: f.Response.Usage.OutputTokens,
					TotalTokens:      f.Response.Usage.TotalTokens,
				}
				if d := f.Response.Usage.OutputTokensDetails; d != nil {
					usage.CompletionTokensDetails = &model.StandardCompletionTokenDetails{
						ReasoningTokens: d.ReasoningTokens,
					}
				}
				usage.Normalize()
				ev.Usage = usage
			}
		}
		return ev, nil

	case "response.failed":
		ev := &model.StandardStreamEvent{
			Object:          "chat.completion.chunk",
			NativeEventType: "response.failed",
			Done:            true,
			FinishReason:    "error",
		}
		if f.Response != nil {
			ev.ID = f.Response.ID
			ev.Model = f.Response.Model
		}
		return ev, nil

	case "response.incomplete":
		// Rare partial-output close: model hit max_output_tokens or
		// context-length before naturally finishing. IsTerminalFrame
		// already recognized this as terminal — surface it here so
		// downstream native-passthrough state-sync can mark
		// ResponsesSSEState.CompletedSent and the EOF safety-net does
		// not double-emit a synthetic response.completed.
		ev := &model.StandardStreamEvent{
			Object:          "chat.completion.chunk",
			NativeEventType: "response.incomplete",
			Done:            true,
			FinishReason:    "length",
		}
		if f.Response != nil {
			ev.ID = f.Response.ID
			ev.Model = f.Response.Model
		}
		return ev, nil

	default:
		// Unknown / future event types — silently skip so stream remains
		// forward-compatible. Categories we know exist but don't yet
		// surface: response.output_item.added / response.image_generation_call.* /
		// response.refusal.* etc.
		return nil, nil
	}
}

// mapResponsesStatus normalises the Responses API status field
// (in_progress / completed / failed / incomplete / cancelled) into
// gateway's OpenAI Chat finish_reason vocabulary.
func mapResponsesStatus(status string) string {
	switch status {
	case "completed":
		return "stop"
	case "incomplete":
		// max_output_tokens reached or context length exceeded.
		return "length"
	case "failed", "cancelled":
		return "error"
	case "in_progress", "":
		return "" // not terminal yet
	default:
		return status
	}
}

// IsTerminalFrame returns true for OpenAI Responses' logical-end-of-stream
// markers: `response.completed` (success) and `response.failed`
// (terminal error). Both indicate "upstream considers this stream
// complete" — `response.failed` is a clean delivery of failure, not
// a network truncation. `response.incomplete` (rare, partial-output
// hard timeout) also counts as a terminal delivery. M-7 C1.
//
// Intermediate events (response.created / in_progress / output_text.delta
// / output_item.added / etc.) are not terminators.
func (a *OpenAIResponses) IsTerminalFrame(event []byte) bool {
	if len(event) == 0 {
		return false
	}
	for _, line := range bytes.Split(event, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if !bytes.HasPrefix(line, []byte("event:")) {
			continue
		}
		rest := bytes.TrimSpace(line[len("event:"):])
		switch string(rest) {
		case "response.completed", "response.failed", "response.incomplete":
			return true
		}
	}
	// Defensive: data-payload type field.
	if data, ok := protocol.SSEDataPayload(event); ok {
		switch {
		case bytes.Contains(data, []byte(`"type":"response.completed"`)),
			bytes.Contains(data, []byte(`"type":"response.failed"`)),
			bytes.Contains(data, []byte(`"type":"response.incomplete"`)):
			return true
		}
	}
	return false
}

// ParseEvent is the legacy alias so chat.OpenAIResponses satisfies the
// upstream.ResponseAdapter interface for legacy bundle wiring. See note
// in chat.Anthropic.ParseEvent.
func (a *OpenAIResponses) ParseEvent(line []byte) (*model.StandardStreamEvent, error) {
	return a.ParseSSEEvent(line)
}
