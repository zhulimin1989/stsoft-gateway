package response

import (
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/tokenplatform/gateway/internal/model"
)

// AnthropicFormatter formats StandardResponse as Anthropic Messages API format.
// Converts: choices[].message → content[], usage → input/output_tokens, finish_reason → stop_reason.
// Design ref: 网关接口规范.md — Anthropic /v1/messages response format
type AnthropicFormatter struct{}

func NewAnthropicFormatter() *AnthropicFormatter  { return &AnthropicFormatter{} }
func (f *AnthropicFormatter) Name() string        { return "anthropic" }
func (f *AnthropicFormatter) ContentType() string { return "application/json" }

func anthropicMessageID(id string) string {
	if id != "" {
		return id
	}
	return "msg_" + uuid.NewString()
}

// anthropicResponse is the Anthropic Messages API response format.
//
// Wire-shape contract (2026-05-25 conformance fix): every field below
// must always emit, even when its value is the JSON zero/null. The real
// Anthropic API emits `stop_reason` / `stop_sequence` on every terminal
// message, and Claude Code SDK's wrap logic breaks when any of these
// keys is absent (writes assistant entries without uuid → next-launch
// history-load crash). See docs/2026-05-25-claude-code-jsonl-corruption-handoff.md
type anthropicResponse struct {
	ID         string             `json:"id"`
	Type       string             `json:"type"` // "message"
	Role       string             `json:"role"` // "assistant"
	Model      string             `json:"model"`
	Content    []anthropicContent `json:"content"`
	StopReason string             `json:"stop_reason"`
	// StopSequence is *string so nil marshals to JSON null (matches
	// Anthropic default when no stop sequence triggered). No omitempty —
	// the field key must always be present.
	StopSequence *string        `json:"stop_sequence"`
	Usage        anthropicUsage `json:"usage"`
}

type anthropicContent struct {
	Type      string `json:"type"` // "text" or "tool_use"
	Text      string `json:"text,omitempty"`
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`
	// Tool use fields
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
}

type anthropicUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	// 2026-05-25 conformance: cache_creation_input_tokens and
	// cache_read_input_tokens emit on every response (0 when no cache).
	// Real Anthropic API never omits these; Claude Code's usage envelope
	// defaults them to 0 and any later arithmetic NaN's when absent.
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	// 2026-05-26 conformance follow-up: cache_creation (5m/1h breakdown
	// object) and service_tier (priority/standard/batch enum) are also
	// always emitted by real Anthropic API 2026. SDKs read them
	// unconditionally — same NaN/AttributeError class of bug as the prior
	// two cache fields if absent. Formatter补 default object/null when
	// not supplied; ServiceTier is *string so nil marshals to JSON null.
	CacheCreation           *anthropicCacheCreation `json:"cache_creation"`
	ServiceTier             *string                 `json:"service_tier"`
	ServerToolUse           *anthropicServerToolUse `json:"server_tool_use,omitempty"`
	ContainerUseInputTokens int                     `json:"container_use_input_tokens,omitempty"`
}

// anthropicCacheCreation is the Claude 4+ cache breakdown by TTL bucket
// (docs.anthropic.com/en/docs/build-with-claude/prompt-caching). 1.25× vs
// 2× input price tier — billing needs both numbers, not just the sum.
// Sub-keys also drop omitempty so the breakdown object's `{ephemeral_5m:0,
// ephemeral_1h:0}` shape matches the official wire example even when no
// cache activity occurred. 2026-05-26 conformance follow-up.
type anthropicCacheCreation struct {
	Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
	Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
}

// anthropicServerToolUse counts server-side built-in tool calls billed
// separately (web_search_requests at $10/1000).
type anthropicServerToolUse struct {
	WebSearchRequests int `json:"web_search_requests,omitempty"`
}

// applyAnthropicExtensionFromExtras reverse-projects Anthropic-specific
// vendor extras pushed to TokenExtras / VendorExtras (anthropic_ephemeral_5m/1h
// _input_tokens, anthropic_web_search_requests, anthropic_container_use_
// input_tokens, service_tier) back into the client-facing anthropicUsage
// envelope. Mirrors formatter_gemini.go::applyGeminiExtensionFromExtras —
// same fix shape for the other vendor-extras-loss bug.
func applyAnthropicExtensionFromExtras(u *anthropicUsage, tokenExtras map[string]int64, vendorExtras map[string]string) {
	if u == nil {
		return
	}
	if len(tokenExtras) > 0 {
		var cc *anthropicCacheCreation
		if v, ok := tokenExtras["anthropic_ephemeral_5m_input_tokens"]; ok && v > 0 {
			if cc == nil {
				cc = &anthropicCacheCreation{}
			}
			cc.Ephemeral5mInputTokens = int(v)
		}
		if v, ok := tokenExtras["anthropic_ephemeral_1h_input_tokens"]; ok && v > 0 {
			if cc == nil {
				cc = &anthropicCacheCreation{}
			}
			cc.Ephemeral1hInputTokens = int(v)
		}
		if cc != nil {
			u.CacheCreation = cc
		}
		if v, ok := tokenExtras["anthropic_web_search_requests"]; ok && v > 0 {
			u.ServerToolUse = &anthropicServerToolUse{WebSearchRequests: int(v)}
		}
		if v, ok := tokenExtras["anthropic_container_use_input_tokens"]; ok && v > 0 {
			u.ContainerUseInputTokens = int(v)
		}
	}
	if v, ok := vendorExtras["service_tier"]; ok && v != "" {
		tier := v
		u.ServiceTier = &tier
	}
}

// anthropicWireUsage projects internal StandardUsage to Anthropic wire form.
//
// task #102: gateway 内部 StandardUsage.InputTokens / PromptTokens 已经是
// 滚动加合后的总 input（fresh + cache_creation + cache_read），与 OpenAI /
// DeepSeek 的 prompt_tokens 语义对齐，方便控制面统一计费/统计。但 Anthropic
// wire 协议要求 input_tokens 仅是 fresh 部分（cache_creation_input_tokens 和
// cache_read_input_tokens 各自独立、不重叠），所以出 wire 时必须把 cache
// 部分减回去。
//
// 防御性回退：当 fresh < 0（说明 cache 字段或 InputTokens 之间不一致 —— 极
// 罕见，多半是上游 bug 或人造测试），直接吐 InputTokens 原值，让坏数据可见
// 而不是发负数让客户端炸掉。
func anthropicWireUsage(u model.StandardUsage) anthropicUsage {
	// Prefer vendor-original keys in TokenExtras (Phase 2 pass-through
	// 2026-05-21) over StandardUsage canonical aggregates. cache_creation_
	// input_tokens / cache_read_input_tokens land verbatim on Anthropic
	// wire; cross-vendor upstreams whose extras only fill the canonicals
	// fall back to the int field on StandardUsage.
	cacheCreation := int(u.TokenExtras["cache_creation_input_tokens"])
	if cacheCreation == 0 {
		cacheCreation = u.CacheWriteTokens
	}
	cacheRead := int(u.TokenExtras["cache_read_input_tokens"])
	if cacheRead == 0 {
		cacheRead = u.CacheHitTokens
	}
	fresh := u.InputTokens - cacheCreation - cacheRead
	if fresh < 0 {
		fresh = u.InputTokens
	}
	out := anthropicUsage{
		InputTokens:              fresh,
		OutputTokens:             u.OutputTokens,
		CacheCreationInputTokens: cacheCreation,
		CacheReadInputTokens:     cacheRead,
	}
	applyAnthropicExtensionFromExtras(&out, u.TokenExtras, u.VendorExtras)
	return out
}

func (f *AnthropicFormatter) FormatResponse(std *model.StandardResponse) ([]byte, error) {
	std.Usage.Normalize()
	resp := anthropicResponse{
		ID:    anthropicMessageID(std.ID),
		Type:  "message",
		Role:  "assistant",
		Model: std.Model,
		Usage: anthropicWireUsage(std.Usage),
	}
	// 2026-05-26 wire-shape conformance follow-up: real Anthropic API
	// always emits usage.cache_creation as an object even when no cache
	// activity occurred ({ephemeral_5m_input_tokens:0,
	// ephemeral_1h_input_tokens:0}). Default-allocate the empty object so
	// the key shape on wire matches the official example. ServiceTier is
	// *string so nil naturally marshals to JSON null — that is the right
	// shape when cross-protocol transform (OpenAI→Anthropic client) has
	// no upstream tier to project.
	if resp.Usage.CacheCreation == nil {
		resp.Usage.CacheCreation = &anthropicCacheCreation{}
	}
	if stopSequence := std.Usage.VendorExtras["stop_sequence"]; stopSequence != "" {
		resp.StopSequence = &stopSequence
	}

	// Convert choices to content blocks
	for _, choice := range std.Choices {
		// Map finish_reason → stop_reason
		if choice.FinishReason != "" {
			resp.StopReason = mapFinishReasonToAnthropic(choice.FinishReason)
		}

		if len(choice.Message.AnthropicContentBlocks) > 0 {
			resp.Content = append(resp.Content, anthropicContentFromNativeBlocks(choice.Message.AnthropicContentBlocks)...)
		} else if len(choice.Message.ToolCalls) > 0 {
			// Check for tool calls
			for _, tc := range choice.Message.ToolCalls {
				// 2026-05-25 conformance: tool_use blocks always carry
				// input as an object — `{}` when no arguments. Real API
				// never omits; Claude Code indexes block.input directly.
				args := tc.Function.Arguments
				if args == "" {
					args = "{}"
				}
				resp.Content = append(resp.Content, anthropicContent{
					Type:  "tool_use",
					ID:    tc.ID,
					Name:  tc.Function.Name,
					Input: json.RawMessage(args),
				})
			}
		} else {
			// Text content
			text := extractTextContent(choice.Message.Content)
			resp.Content = append(resp.Content, anthropicContent{
				Type: "text",
				Text: text,
			})
		}
	}

	if len(resp.Content) == 0 {
		resp.Content = []anthropicContent{{Type: "text", Text: ""}}
	}

	// 2026-05-25 conformance: terminal messages always carry stop_reason.
	// Default to end_turn when upstream supplied nothing (rare: early
	// disconnect / fallback paths). StopSequence stays nil → emits null.
	if resp.StopReason == "" {
		resp.StopReason = "end_turn"
	}

	return json.Marshal(resp)
}

func anthropicContentFromNativeBlocks(blocks []model.AnthropicContentBlock) []anthropicContent {
	out := make([]anthropicContent, 0, len(blocks))
	for _, block := range blocks {
		switch block.Type {
		case "text":
			out = append(out, anthropicContent{Type: "text", Text: block.Text})
		case "tool_use":
			input := block.Input
			if len(input) == 0 {
				input = json.RawMessage(`{}`)
			}
			out = append(out, anthropicContent{
				Type:  "tool_use",
				ID:    block.ID,
				Name:  block.Name,
				Input: input,
			})
		case "thinking":
			out = append(out, anthropicContent{
				Type:      "thinking",
				Thinking:  block.Thinking,
				Signature: block.Signature,
			})
		case "redacted_thinking":
			out = append(out, anthropicContent{
				Type: "redacted_thinking",
				Data: block.Data,
			})
		}
	}
	return out
}

func (f *AnthropicFormatter) FormatEvent(event *model.StandardStreamEvent) ([]byte, error) {
	if event == nil {
		return nil, nil
	}
	if event.NativeEventType != "" {
		return f.formatNativeEvent(event)
	}
	if event.Done {
		return f.encodeEvent("message_stop", map[string]any{"type": "message_stop"})
	}
	if event.Usage != nil && event.Usage.HasValues() {
		event.Usage.Normalize()
		payload := map[string]any{
			"type":  "message_delta",
			"delta": messageDeltaPayload(event.FinishReason),
			"usage": anthropicWireUsage(*event.Usage),
		}
		return f.encodeEvent("message_delta", payload)
	}
	if event.TextDelta != "" {
		return f.encodeEvent("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": event.OutputIndex,
			"delta": map[string]string{
				"type": "text_delta",
				"text": event.TextDelta,
			},
		})
	}
	if event.ReasoningDelta != "" {
		return f.encodeEvent("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": event.OutputIndex,
			"delta": map[string]string{
				"type":     "thinking_delta",
				"thinking": event.ReasoningDelta,
			},
		})
	}
	// M-63: signature_delta carries the cryptographic signature for the
	// preceding thinking block — Anthropic REQUIRES it on multi-turn
	// echo-back. Lost signature → upstream 400 on the next turn.
	if event.SignatureDelta != "" {
		return f.encodeEvent("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": event.OutputIndex,
			"delta": map[string]string{
				"type":      "signature_delta",
				"signature": event.SignatureDelta,
			},
		})
	}
	if len(event.ToolCallDeltas) > 0 {
		tc := event.ToolCallDeltas[0]
		return f.encodeEvent("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": event.OutputIndex,
			"delta": map[string]string{
				"type":         "input_json_delta",
				"partial_json": tc.Function.Arguments,
			},
		})
	}
	return nil, nil
}

func (f *AnthropicFormatter) formatNativeEvent(event *model.StandardStreamEvent) ([]byte, error) {
	switch event.NativeEventType {
	case "message_start":
		usage := model.StandardUsage{}
		if event.Usage != nil && event.Usage.HasValues() {
			usage = *event.Usage
		}
		payload := map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id":            anthropicMessageID(event.ID),
				"type":          "message",
				"role":          defaultAssistantRole(event.Role),
				"model":         event.Model,
				"content":       []any{},
				"stop_reason":   nil,
				"stop_sequence": nil,
				"usage":         anthropicWireUsage(usage),
			},
		}
		return f.encodeEvent("message_start", payload)
	case "content_block_start":
		payload := map[string]any{
			"type":          "content_block_start",
			"index":         event.OutputIndex,
			"content_block": anthropicContentBlockFromEvent(event),
		}
		return f.encodeEvent("content_block_start", payload)
	case "content_block_delta":
		payload := map[string]any{
			"type":  "content_block_delta",
			"index": event.OutputIndex,
			"delta": anthropicDeltaFromEvent(event),
		}
		return f.encodeEvent("content_block_delta", payload)
	case "content_block_stop":
		return f.encodeEvent("content_block_stop", map[string]any{
			"type":  "content_block_stop",
			"index": event.OutputIndex,
		})
	case "message_delta":
		usage := model.StandardUsage{}
		if event.Usage != nil && event.Usage.HasValues() {
			usage = *event.Usage
		}
		payload := map[string]any{
			"type":  "message_delta",
			"delta": messageDeltaPayload(event.FinishReason),
			"usage": anthropicWireUsage(usage),
		}
		return f.encodeEvent("message_delta", payload)
	case "message_stop":
		return f.encodeEvent("message_stop", map[string]any{"type": "message_stop"})
	default:
		return nil, nil
	}
}

func (f *AnthropicFormatter) encodeEvent(eventName string, payload any) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", eventName, data)), nil
}

func anthropicContentBlockFromEvent(event *model.StandardStreamEvent) map[string]any {
	switch event.ContentBlockType {
	case "tool_use":
		block := map[string]any{
			"type":  "tool_use",
			"input": map[string]any{},
		}
		if len(event.ToolCallDeltas) > 0 {
			tc := event.ToolCallDeltas[0]
			if tc.ID != "" {
				block["id"] = tc.ID
			}
			if tc.Function.Name != "" {
				block["name"] = tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				block["input"] = normalizeJSONRawMessage(tc.Function.Arguments)
			}
		}
		return block
	case "thinking":
		return map[string]any{
			"type":     "thinking",
			"thinking": "",
		}
	case "redacted_thinking":
		// task #99: 原样回传 redacted_thinking block（含 data 加密 blob），
		// Anthropic 客户端下次请求 multi-turn 时需要这个 block 维持 thread continuity。
		return map[string]any{
			"type": "redacted_thinking",
			"data": event.RedactedThinkingData,
		}
	default:
		return map[string]any{
			"type": "text",
			"text": "",
		}
	}
}

func anthropicDeltaFromEvent(event *model.StandardStreamEvent) map[string]any {
	switch event.ContentBlockType {
	case "tool_use":
		partialJSON := ""
		if len(event.ToolCallDeltas) > 0 {
			partialJSON = event.ToolCallDeltas[0].Function.Arguments
		}
		return map[string]any{
			"type":         "input_json_delta",
			"partial_json": partialJSON,
		}
	case "thinking":
		// M-63: when ContentBlockType is "thinking" the event might be
		// either a thinking_delta (ReasoningDelta non-empty) or a
		// signature_delta (SignatureDelta non-empty). Both are sent
		// during the same Anthropic thinking block; the formatter
		// must produce the matching wire shape.
		if event.SignatureDelta != "" {
			return map[string]any{
				"type":      "signature_delta",
				"signature": event.SignatureDelta,
			}
		}
		return map[string]any{
			"type":     "thinking_delta",
			"thinking": event.ReasoningDelta,
		}
	default:
		return map[string]any{
			"type": "text_delta",
			"text": event.TextDelta,
		}
	}
}

func messageDeltaPayload(finishReason string) map[string]any {
	payload := map[string]any{}
	if finishReason != "" {
		payload["stop_reason"] = mapFinishReasonToAnthropic(finishReason)
	}
	return payload
}

func defaultAssistantRole(role string) string {
	if role != "" {
		return role
	}
	return "assistant"
}

func normalizeJSONRawMessage(raw string) any {
	if raw == "" {
		return map[string]any{}
	}
	var decoded any
	if err := json.Unmarshal([]byte(raw), &decoded); err == nil {
		return decoded
	}
	return map[string]any{}
}

func mapFinishReasonToAnthropic(reason string) string {
	switch reason {
	case "stop":
		return "end_turn"
	case "length":
		return "max_tokens"
	case "tool_calls":
		return "tool_use"
	default:
		return reason
	}
}

// extractTextContent extracts text from Content which may be a JSON string or raw message.
func extractTextContent(content json.RawMessage) string {
	if len(content) == 0 {
		return ""
	}
	// Try as quoted string first
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	// Return raw
	return string(content)
}
