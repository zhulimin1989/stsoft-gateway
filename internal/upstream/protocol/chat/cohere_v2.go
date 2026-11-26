package chat

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// CohereV2 implements protocol.ChatAdapter for Cohere's V2 Chat API
// (POST /v2/chat). The wire shape is genuinely different from OpenAI on
// every layer:
//
//   - URL: `{baseURL}/v2/chat`
//   - Auth: `Authorization: Bearer <token>`
//   - Body: `model` is required (V2 made it mandatory); `messages` array
//     uses {role, content} where content can be a plain string or an
//     array of typed blocks ({type:"text", text}); `tools` follows the
//     OpenAI-shaped function-calling schema (function.name + JSON-schema
//     parameters), but each tool call carries a unique `id`.
//   - Response: `{id, finish_reason, message:{role, content:[{type:text,
//     text}], tool_plan, tool_calls}, usage:{tokens:{input_tokens,
//     output_tokens}, billed_units:{...}}}`. finish_reason is UPPER-case
//     (COMPLETE / MAX_TOKENS / TOOL_CALLS / ERROR_LIMIT / ERROR).
//   - SSE: event-typed (`event: message-start` / `content-start` /
//     `content-delta` / `content-end` / `message-end` + `tool-call-start`
//     / `tool-call-delta` / `tool-call-end` + `citation-start` /
//     `citation-end`). Each event carries a `data: {...}` JSON payload.
//     Gateway maps event types to internal StandardStreamEvent.NativeEventType
//     so downstream formatters can preserve the original framing.
//
// Sources (researched 2026-05-17):
//   - https://docs.cohere.com/reference/chat
//   - https://docs.cohere.com/reference/chat-stream
//   - https://docs.cohere.com/v2/docs/streaming
//
// chat.CohereV2 stands alone (no embed *OpenAI) — response/SSE shapes
// don't overlap.
type CohereV2 struct{}

func NewCohereV2() *CohereV2 { return &CohereV2{} }

var (
	_ protocol.ChatAdapter = (*CohereV2)(nil)
	_ protocol.MultiChat   = (*CohereV2)(nil)
	// Cohere V2 chat does NOT implement RawChatPassthrough: the inbound
	// body is OpenAI-shaped; gateway must restructure messages/usage
	// before forwarding. Same-protocol fast-path requires OpenAI inbound
	// → OpenAI upstream, which doesn't apply here.
)

func (a *CohereV2) Name() string { return "cohere_v2_chat" }

// cohereV2Message is the wire request message shape. Content uses the
// simple-string form for outbound (Cohere accepts both string and block
// arrays for input — string is shorter and equivalent for plain text).
type cohereV2Message struct {
	Role    string `json:"role"`
	Content string `json:"content,omitempty"`
	// Tool messages have id + content; assistant messages with tool
	// calls have tool_plan + tool_calls. We model the union as separate
	// fields and omitempty them aggressively.
	ToolCallID string             `json:"tool_call_id,omitempty"`
	ToolPlan   string             `json:"tool_plan,omitempty"`
	ToolCalls  []cohereV2ToolCall `json:"tool_calls,omitempty"`
}

type cohereV2ToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"` // "function"
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type cohereV2Tool struct {
	Type     string         `json:"type"` // "function"
	Function map[string]any `json:"function"`
}

type cohereV2Request struct {
	Model       string            `json:"model"`
	Messages    []cohereV2Message `json:"messages"`
	Stream      bool              `json:"stream,omitempty"`
	Temperature *float64          `json:"temperature,omitempty"`
	TopP        *float64          `json:"p,omitempty"` // Cohere uses `p` not `top_p`
	MaxTokens   int               `json:"max_tokens,omitempty"`
	Tools       []cohereV2Tool    `json:"tools,omitempty"`
	ToolChoice  any               `json:"tool_choice,omitempty"`
}

func (a *CohereV2) BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error) {
	body, err := standardToCohereV2Body(std, plan.UpstreamModel)
	if err != nil {
		return nil, err
	}
	method, url := protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodPost,
		DefaultPathTemplate: "/v2/chat",
	})
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+plan.APIKey)
	return req, nil
}

// standardToCohereV2Body converts gateway's StandardRequest into Cohere
// V2's wire-format request body. Kept here (not in convert/) because it's
// the only wire-level mapping for this protocol — no compelling reason
// to scatter it across two packages until a second consumer needs it.
func standardToCohereV2Body(std *model.StandardRequest, upstreamModel string) ([]byte, error) {
	req := cohereV2Request{
		Model:       upstreamModel,
		Stream:      std.Stream,
		Temperature: std.Temperature,
		TopP:        std.TopP,
		MaxTokens:   std.MaxTokens,
	}
	if req.Model == "" {
		req.Model = std.Model
	}

	for _, m := range std.Messages {
		out := cohereV2Message{Role: m.Role, ToolCallID: m.ToolCallID}
		// content can be a plain string OR an array of content parts in
		// OpenAI shape — collapse to a single string for Cohere (it
		// accepts both, simple form is shorter on the wire).
		if len(m.Content) > 0 {
			// content is json.RawMessage in StandardMessage; unmarshal
			// into a string OR a []map and flatten.
			var s string
			if err := json.Unmarshal(m.Content, &s); err == nil {
				out.Content = s
			} else {
				// Try array form: [{type:"text", text:"..."}]
				var parts []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				}
				if err := json.Unmarshal(m.Content, &parts); err == nil {
					var b strings.Builder
					for _, p := range parts {
						if p.Type == "text" {
							b.WriteString(p.Text)
						}
					}
					out.Content = b.String()
				} else {
					// Fallback: use the raw JSON string. Lossy but
					// preserves debugging info.
					out.Content = string(m.Content)
				}
			}
		}
		// Map assistant tool_calls verbatim — Cohere's shape matches
		// OpenAI's (id + type=function + function{name, arguments}).
		for _, tc := range m.ToolCalls {
			out.ToolCalls = append(out.ToolCalls, cohereV2ToolCall{
				ID:   tc.ID,
				Type: tc.Type,
				Function: struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				}{Name: tc.Function.Name, Arguments: tc.Function.Arguments},
			})
		}
		req.Messages = append(req.Messages, out)
	}

	// Tools — Cohere V2 mirrors OpenAI's function-calling tool schema
	// (type=function + function:{name, description, parameters}). Pass
	// through opaquely without unpacking the JSON-schema parameters.
	for _, t := range std.Tools {
		// std.Tools entry shape is {"type":"function","function":{...}};
		// dump back to a map for the wire.
		raw, _ := json.Marshal(t)
		var tool cohereV2Tool
		if err := json.Unmarshal(raw, &tool); err == nil {
			req.Tools = append(req.Tools, tool)
		}
	}
	// tool_choice passes through opaquely (NONE | REQUIRED | {type, function:...})
	if len(std.ToolChoice) > 0 {
		var raw any
		if err := json.Unmarshal(std.ToolChoice, &raw); err == nil {
			req.ToolChoice = raw
		}
	}

	return json.Marshal(req)
}

// cohereV2ResponseShape is the non-streaming Chat V2 response.
type cohereV2ResponseShape struct {
	ID           string             `json:"id"`
	FinishReason string             `json:"finish_reason"`
	Message      cohereV2RespMsg    `json:"message"`
	Usage        cohereV2UsageBlock `json:"usage"`
}

type cohereV2RespMsg struct {
	Role    string             `json:"role"`
	Content []cohereV2RespPart `json:"content"`
	// tool_plan is the model's narration about what tools to use;
	// surfaced into the OpenAI-style message.content so cross-protocol
	// callers still see *something* when the model decides to call tools.
	ToolPlan  string             `json:"tool_plan"`
	ToolCalls []cohereV2ToolCall `json:"tool_calls"`
}

type cohereV2RespPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type cohereV2UsageBlock struct {
	BilledUnits struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"billed_units"`
	Tokens struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"tokens"`
}

func (a *CohereV2) ParseResponse(body []byte) (*model.StandardResponse, error) {
	var resp cohereV2ResponseShape
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}

	// Prefer tokens.* (the "true" raw input/output count) over
	// billed_units.* (post-deduplication count Cohere bills against).
	// Gateway's accounting layer separately bills via the publisher
	// pipeline; the raw count gives downstream observability the most
	// accurate signal.
	usage := model.StandardUsage{
		PromptTokens:     resp.Usage.Tokens.InputTokens,
		CompletionTokens: resp.Usage.Tokens.OutputTokens,
		TotalTokens:      resp.Usage.Tokens.InputTokens + resp.Usage.Tokens.OutputTokens,
		InputTokens:      resp.Usage.Tokens.InputTokens,
		OutputTokens:     resp.Usage.Tokens.OutputTokens,
	}
	if usage.PromptTokens == 0 && resp.Usage.BilledUnits.InputTokens > 0 {
		// Fallback to billed_units if tokens block was absent.
		usage.PromptTokens = resp.Usage.BilledUnits.InputTokens
		usage.CompletionTokens = resp.Usage.BilledUnits.OutputTokens
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		usage.InputTokens = usage.PromptTokens
		usage.OutputTokens = usage.CompletionTokens
	}
	usage.Normalize()

	// Flatten content blocks → single string (cf. Anthropic which does
	// the same in protocol/chat/anthropic.go).
	var textParts []string
	for _, p := range resp.Message.Content {
		if p.Type == "text" {
			textParts = append(textParts, p.Text)
		}
	}
	// tool_plan is the model's narration about which tools to use — surface
	// it as part of message.content so cross-protocol clients see context
	// rather than an empty assistant message paired with tool_calls.
	if resp.Message.ToolPlan != "" {
		textParts = append([]string{resp.Message.ToolPlan}, textParts...)
	}

	choice := model.StandardChoice{
		Index:        0,
		FinishReason: mapCohereV2FinishReason(resp.FinishReason),
		Message: model.StandardMessage{
			Role: resp.Message.Role,
		},
	}
	if len(textParts) > 0 {
		contentJSON, _ := json.Marshal(strings.Join(textParts, ""))
		choice.Message.Content = contentJSON
	}
	for _, tc := range resp.Message.ToolCalls {
		choice.Message.ToolCalls = append(choice.Message.ToolCalls, model.ToolCall{
			ID:   tc.ID,
			Type: tc.Type,
			Function: model.FunctionCall{
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
			},
		})
	}

	return &model.StandardResponse{
		ID:      resp.ID,
		Object:  "chat.completion",
		Choices: []model.StandardChoice{choice},
		Usage:   usage,
	}, nil
}

// cohereV2StreamFrame is the union of fields we read across all V2 SSE
// event types. `type` selects which fields are populated; we omitempty
// everything else.
type cohereV2StreamFrame struct {
	Type  string `json:"type"`
	ID    string `json:"id,omitempty"`
	Index int    `json:"index,omitempty"`
	Delta struct {
		Message struct {
			Role    string `json:"role,omitempty"`
			Content struct {
				Type string `json:"type,omitempty"`
				Text string `json:"text,omitempty"`
			} `json:"content,omitempty"`
			ToolPlan  string `json:"tool_plan,omitempty"`
			ToolCalls struct {
				ID       string `json:"id,omitempty"`
				Type     string `json:"type,omitempty"`
				Function struct {
					Name      string `json:"name,omitempty"`
					Arguments string `json:"arguments,omitempty"`
				} `json:"function,omitempty"`
			} `json:"tool_calls,omitempty"`
		} `json:"message,omitempty"`
		FinishReason string             `json:"finish_reason,omitempty"`
		Usage        cohereV2UsageBlock `json:"usage,omitempty"`
	} `json:"delta"`
}

// ParseSSEEvent maps one Cohere V2 SSE event into a StandardStreamEvent.
// Events we don't recognise (citation-start / citation-end / unknown
// future types) are silently skipped so the stream remains forward-
// compatible.
func (a *CohereV2) ParseSSEEvent(line []byte) (*model.StandardStreamEvent, error) {
	raw, ok := protocol.SSEDataPayload(line)
	if !ok {
		return nil, nil
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	var f cohereV2StreamFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	switch f.Type {
	case "message-start":
		ev := &model.StandardStreamEvent{
			ID:              f.ID,
			Object:          "chat.completion.chunk",
			Role:            f.Delta.Message.Role,
			NativeEventType: "message-start",
		}
		if ev.Role == "" {
			ev.Role = "assistant"
		}
		return ev, nil
	case "content-start":
		return &model.StandardStreamEvent{
			Object:           "chat.completion.chunk",
			NativeEventType:  "content-start",
			ContentBlockType: f.Delta.Message.Content.Type,
			OutputIndex:      f.Index,
		}, nil
	case "content-delta":
		return &model.StandardStreamEvent{
			Object:          "chat.completion.chunk",
			NativeEventType: "content-delta",
			OutputIndex:     f.Index,
			TextDelta:       f.Delta.Message.Content.Text,
		}, nil
	case "content-end":
		return &model.StandardStreamEvent{
			Object:          "chat.completion.chunk",
			NativeEventType: "content-end",
			OutputIndex:     f.Index,
		}, nil
	case "tool-call-start":
		return &model.StandardStreamEvent{
			Object:           "chat.completion.chunk",
			NativeEventType:  "tool-call-start",
			ContentBlockType: "tool_use",
			OutputIndex:      f.Index,
			ToolCallDeltas: []model.ToolCallDelta{{
				Index: f.Index,
				ID:    f.Delta.Message.ToolCalls.ID,
				Type:  f.Delta.Message.ToolCalls.Type,
				Function: model.FunctionCallDelta{
					Name:      f.Delta.Message.ToolCalls.Function.Name,
					Arguments: f.Delta.Message.ToolCalls.Function.Arguments,
				},
			}},
		}, nil
	case "tool-call-delta":
		return &model.StandardStreamEvent{
			Object:           "chat.completion.chunk",
			NativeEventType:  "tool-call-delta",
			ContentBlockType: "tool_use",
			OutputIndex:      f.Index,
			ToolCallDeltas: []model.ToolCallDelta{{
				Index: f.Index,
				Function: model.FunctionCallDelta{
					Arguments: f.Delta.Message.ToolCalls.Function.Arguments,
				},
			}},
		}, nil
	case "tool-call-end":
		return &model.StandardStreamEvent{
			Object:           "chat.completion.chunk",
			NativeEventType:  "tool-call-end",
			ContentBlockType: "tool_use",
			OutputIndex:      f.Index,
		}, nil
	case "message-end":
		ev := &model.StandardStreamEvent{
			Object:          "chat.completion.chunk",
			NativeEventType: "message-end",
			Done:            true,
		}
		if f.Delta.FinishReason != "" {
			ev.FinishReason = mapCohereV2FinishReason(f.Delta.FinishReason)
		}
		// usage on message-end carries the final billed/raw token counts.
		raw := f.Delta.Usage
		if raw.Tokens.InputTokens > 0 || raw.Tokens.OutputTokens > 0 {
			ev.Usage = &model.StandardUsage{
				InputTokens:      raw.Tokens.InputTokens,
				OutputTokens:     raw.Tokens.OutputTokens,
				PromptTokens:     raw.Tokens.InputTokens,
				CompletionTokens: raw.Tokens.OutputTokens,
				TotalTokens:      raw.Tokens.InputTokens + raw.Tokens.OutputTokens,
			}
			ev.Usage.Normalize()
		}
		return ev, nil
	default:
		// citation-start / citation-end / unknown — skip silently.
		// Future Cohere event types must be safe to ignore for clients
		// that don't know them.
		return nil, nil
	}
}

// IsTerminalFrame returns true for Cohere V2's logical-end-of-stream
// marker: `event: message-end`. M-7 C1.
//
// Cohere V2 also has `event: message-start` / `content-start` /
// `tool-call-start` / `*-delta` / `*-end` events; only the top-level
// message-end signals "stream is complete from upstream POV".
func (a *CohereV2) IsTerminalFrame(event []byte) bool {
	if len(event) == 0 {
		return false
	}
	for _, line := range bytes.Split(event, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if !bytes.HasPrefix(line, []byte("event:")) {
			continue
		}
		rest := bytes.TrimSpace(line[len("event:"):])
		if bytes.Equal(rest, []byte("message-end")) {
			return true
		}
	}
	// Defensive: data-payload type field — matches upstream that
	// omits the event: header line but keeps the typed payload.
	if data, ok := protocol.SSEDataPayload(event); ok {
		if bytes.Contains(data, []byte(`"type":"message-end"`)) {
			return true
		}
	}
	return false
}

// ParseEvent is the legacy-name alias for ParseSSEEvent (matches the
// upstream.ResponseAdapter / response.SSEEventParser interface). Bundle
// templates register chat.CohereV2 as both Request and Response, so it
// must satisfy ResponseAdapter for the legacy wiring. Same pattern as
// the other chat adapters in this package.
func (a *CohereV2) ParseEvent(line []byte) (*model.StandardStreamEvent, error) {
	return a.ParseSSEEvent(line)
}

// ParseEvents is the legacy-name alias for ParseSSEEvents (matches the
// response.SSEMultiEventParser interface).
func (a *CohereV2) ParseEvents(line []byte) ([]*model.StandardStreamEvent, error) {
	return a.ParseSSEEvents(line)
}

// ParseSSEEvents — Cohere V2 has no fan-out (each frame is ONE event),
// so the multi-event interface trivially returns a single-element slice.
// Implemented to satisfy protocol.MultiChat so downstream callers that
// preferentially use ParseSSEEvents see consistent behaviour across
// chat protocols.
func (a *CohereV2) ParseSSEEvents(line []byte) ([]*model.StandardStreamEvent, error) {
	ev, err := a.ParseSSEEvent(line)
	if err != nil {
		return nil, err
	}
	if ev == nil {
		return nil, nil
	}
	return []*model.StandardStreamEvent{ev}, nil
}

// mapCohereV2FinishReason normalises Cohere's UPPER_CASE finish reasons
// to gateway's OpenAI-aligned lowercase form.
func mapCohereV2FinishReason(reason string) string {
	switch reason {
	case "COMPLETE":
		return "stop"
	case "MAX_TOKENS":
		return "length"
	case "TOOL_CALLS", "TOOL_CALL":
		return "tool_calls"
	case "ERROR", "ERROR_LIMIT", "ERROR_TOXIC":
		// Distinguish errors from natural stops so downstream content
		// moderation / retry logic can react.
		return "content_filter"
	default:
		// Pass through unknown values lowercase'd so clients can still
		// see the raw signal.
		return strings.ToLower(reason)
	}
}
