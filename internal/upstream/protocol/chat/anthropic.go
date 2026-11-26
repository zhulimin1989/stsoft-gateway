package chat

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerusage"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// Anthropic implements protocol.ChatAdapter + protocol.RawChatPassthrough
// for the Anthropic Messages API protocol (POST {baseURL}/v1/messages,
// `x-api-key` auth, `anthropic-version` header, event-typed SSE stream).
//
// Anthropic's SSE stream is event-typed (event: message_start / content_block_*
// / message_delta / message_stop) and emits exactly ONE internal event per
// wire frame — no fan-out. That's why it implements ChatAdapter but NOT
// MultiChat (cf. OpenAI which can carry multiple choices in one frame).
type Anthropic struct{}

func NewAnthropic() *Anthropic { return &Anthropic{} }

var (
	_ protocol.ChatAdapter        = (*Anthropic)(nil)
	_ protocol.RawChatPassthrough = (*Anthropic)(nil)
)

func (a *Anthropic) Name() string { return "anthropic_messages" }

func (a *Anthropic) BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error) {
	body, err := translatedChatRequestBody(plan, std, bindingspec.TranslatorStandardToAnthropic)
	if err != nil {
		return nil, err
	}
	return a.BuildRequestRaw(plan, body)
}

func (a *Anthropic) BuildRequestRaw(plan model.AttemptPlan, body []byte) (*http.Request, error) {
	method, url := anthropicRequestTarget(plan)
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", plan.APIKey)

	// anthropic-version defaults to 2023-06-01; plan override wins.
	apiVersion := strings.TrimSpace(plan.APIVersion)
	if apiVersion == "" {
		apiVersion = "2023-06-01"
	}
	req.Header.Set("anthropic-version", apiVersion)

	// task #98 + BUG-5: anthropic-beta is the UNION of two sources —
	//   1) plan.AnthropicBeta       — platform-forced (control-server config)
	//   2) plan.ClientAnthropicBeta — client-requested (inbound header,
	//      captured by decoder_anthropic.go from the request's anthropic-beta
	//      and stashed on rc.VendorExtras["client_anthropic_beta"], then
	//      lifted onto the plan by routing.Planner).
	// Order is platform-first / client-appended (deterministic for caching),
	// duplicates collapsed, blank entries dropped. Empty union → no header,
	// so a stale beta flag never leaks into production traffic.
	if beta := mergeAnthropicBeta(plan.AnthropicBeta, plan.ClientAnthropicBeta); beta != "" {
		req.Header.Set("anthropic-beta", beta)
	}
	return req, nil
}

func anthropicRequestTarget(plan model.AttemptPlan) (string, string) {
	plan = normalizeAnthropicPathPrefix(plan)
	return protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodPost,
		DefaultPathPrefix:   "/v1",
		DefaultPathTemplate: "/messages",
	})
}

func normalizeAnthropicPathPrefix(plan model.AttemptPlan) model.AttemptPlan {
	if plan.OutboundSpec == nil {
		return plan
	}
	prefix := strings.TrimRight(strings.TrimSpace(plan.OutboundSpec.PathPrefix), "/")
	if prefix == "" || prefix == "/v1" || strings.HasSuffix(prefix, "/v1") {
		return plan
	}
	spec := *plan.OutboundSpec
	spec.PathPrefix = prefix + "/v1"
	plan.OutboundSpec = &spec
	return plan
}

// mergeAnthropicBeta unions multiple comma-separated anthropic-beta lists
// while preserving first-seen order and skipping blanks. The platform-forced
// list (first arg) is always emitted first so cache-keyed by-header upstreams
// (Anthropic prompt-caching) stay stable across requests with identical
// platform config; client betas append after.
func mergeAnthropicBeta(lists ...string) string {
	if len(lists) == 0 {
		return ""
	}
	seen := make(map[string]struct{})
	var out []string
	for _, list := range lists {
		for raw := range strings.SplitSeq(list, ",") {
			v := strings.TrimSpace(raw)
			if v == "" {
				continue
			}
			if _, dup := seen[v]; dup {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	return strings.Join(out, ",")
}

// anthropicRespShape is the union of fields we read from a non-streaming
// Messages response.
type anthropicRespShape struct {
	ID           string                    `json:"id"`
	Type         string                    `json:"type"`
	Model        string                    `json:"model"`
	Role         string                    `json:"role"`
	Content      []anthropicRespContentBlk `json:"content"`
	StopReason   string                    `json:"stop_reason"`
	StopSequence string                    `json:"stop_sequence,omitempty"` // P0 #86: surfaced on vendor_extras
	Usage        json.RawMessage           `json:"usage"`
}

type anthropicRespUsageExtras struct {
	// P0 #86 (2026-05-21): Claude 4 cache TTL bucket breakdown.
	CacheCreation *struct {
		Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
		Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation,omitempty"`
	ServerToolUse *struct {
		WebSearchRequests int `json:"web_search_requests"`
	} `json:"server_tool_use,omitempty"`
	ContainerUseInputTokens int    `json:"container_use_input_tokens,omitempty"`
	ServiceTier             string `json:"service_tier,omitempty"`
}

type anthropicRespContentBlk struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	Data      string          `json:"data,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
}

func (a *Anthropic) ParseResponse(body []byte) (*model.StandardResponse, error) {
	var resp anthropicRespShape
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}
	var usageExtras anthropicRespUsageExtras
	if len(resp.Usage) > 0 {
		_ = json.Unmarshal(resp.Usage, &usageExtras)
	}
	providerSnapshot := providerusage.DecodeAnthropicResponse(body, model.UsageEvidenceSourceProviderResponse)

	// task #102: Anthropic reports cache_creation and cache_read separately
	// from input_tokens but bills all three on the input side. Gateway's
	// PromptTokens semantic mirrors OpenAI/DeepSeek = "total input tokens that
	// participated in this inference"; therefore PromptTokens here is the
	// SUM of the three. Downstream control-server splits back by the cache
	// fields for per-tier pricing, so the total isn't double-counted.
	totalInput := 0
	outputTokens := 0
	cacheReadTokens := 0
	cacheCreationTokens := 0
	if providerSnapshot != nil && providerSnapshot.InvalidReason == "" {
		totalInput = providerSnapshot.PromptTokens
		outputTokens = providerSnapshot.OutputTokens
		cacheReadTokens = providerSnapshot.CacheReadInputTokens
		cacheCreationTokens = providerSnapshot.CacheCreationInputTokens
	}
	stdResp := &model.StandardResponse{
		ID:     resp.ID,
		Object: "chat.completion",
		Model:  resp.Model,
		Usage: model.StandardUsage{
			PromptTokens:         totalInput,
			CompletionTokens:     outputTokens,
			TotalTokens:          providerUsageTotal(providerSnapshot),
			CacheHitTokens:       cacheReadTokens,     // 0.1× tier
			CacheWriteTokens:     cacheCreationTokens, // 1.25× tier
			PromptCacheHitTokens: cacheReadTokens,
			ProviderUsage:        providerSnapshot,
		},
	}
	// Push every observed token-field with its VENDOR-ORIGINAL wire key
	// into TokenExtras (Phase 2 2026-05-21 — same pass-through convention
	// as openai.go and gemini.go). Top-level Anthropic cache fields land
	// as cache_read_input_tokens / cache_creation_input_tokens; the
	// 5m/1h ephemeral breakdown and server_tool_use counters stay on
	// their Anthropic-prefixed keys (no cross-vendor analogue).
	extras := map[string]int64{}
	if cacheReadTokens > 0 {
		extras["cache_read_input_tokens"] = int64(cacheReadTokens)
	}
	if cacheCreationTokens > 0 {
		extras["cache_creation_input_tokens"] = int64(cacheCreationTokens)
	}
	if usageExtras.CacheCreation != nil {
		if usageExtras.CacheCreation.Ephemeral5mInputTokens > 0 {
			extras["anthropic_ephemeral_5m_input_tokens"] = int64(usageExtras.CacheCreation.Ephemeral5mInputTokens)
		}
		if usageExtras.CacheCreation.Ephemeral1hInputTokens > 0 {
			extras["anthropic_ephemeral_1h_input_tokens"] = int64(usageExtras.CacheCreation.Ephemeral1hInputTokens)
		}
	}
	if usageExtras.ServerToolUse != nil && usageExtras.ServerToolUse.WebSearchRequests > 0 {
		extras["anthropic_web_search_requests"] = int64(usageExtras.ServerToolUse.WebSearchRequests)
	}
	if usageExtras.ContainerUseInputTokens > 0 {
		extras["anthropic_container_use_input_tokens"] = int64(usageExtras.ContainerUseInputTokens)
	}
	if len(extras) > 0 {
		stdResp.Usage.TokenExtras = extras
	}
	vendorExtras := map[string]string{}
	if usageExtras.ServiceTier != "" {
		vendorExtras["service_tier"] = usageExtras.ServiceTier
	}
	if resp.StopSequence != "" {
		vendorExtras["stop_sequence"] = resp.StopSequence
	}
	if len(vendorExtras) > 0 {
		stdResp.Usage.VendorExtras = vendorExtras
	}
	stdResp.Usage.Normalize()

	choice := model.StandardChoice{
		Index:        0,
		FinishReason: mapAnthropicStopReason(resp.StopReason),
		Message: model.StandardMessage{
			Role: "assistant",
		},
	}

	var textParts []string
	var toolCalls []model.ToolCall
	var nativeBlocks []model.AnthropicContentBlock
	for _, blk := range resp.Content {
		switch blk.Type {
		case "text":
			textParts = append(textParts, blk.Text)
			nativeBlocks = append(nativeBlocks, model.AnthropicContentBlock{
				Type: "text",
				Text: blk.Text,
			})
		case "tool_use":
			toolCalls = append(toolCalls, model.ToolCall{
				ID:   blk.ID,
				Type: "function",
				Function: model.FunctionCall{
					Name:      blk.Name,
					Arguments: string(blk.Input),
				},
			})
			nativeBlocks = append(nativeBlocks, model.AnthropicContentBlock{
				Type:  "tool_use",
				ID:    blk.ID,
				Name:  blk.Name,
				Input: blk.Input,
			})
		case "thinking":
			nativeBlocks = append(nativeBlocks, model.AnthropicContentBlock{
				Type:      "thinking",
				Thinking:  blk.Thinking,
				Signature: blk.Signature,
			})
		case "redacted_thinking":
			nativeBlocks = append(nativeBlocks, model.AnthropicContentBlock{
				Type: "redacted_thinking",
				Data: blk.Data,
			})
		}
	}
	if len(toolCalls) > 0 {
		choice.Message.ToolCalls = toolCalls
	}
	if len(nativeBlocks) > 0 {
		choice.Message.AnthropicContentBlocks = nativeBlocks
	}
	if len(textParts) > 0 {
		// strings.Join is O(n) — the earlier += loop allocated a new string
		// per iteration for multi-text-block messages.
		contentJSON, _ := json.Marshal(strings.Join(textParts, "\n"))
		choice.Message.Content = contentJSON
	}
	stdResp.Choices = []model.StandardChoice{choice}
	return stdResp, nil
}

func providerUsageTotal(snapshot *model.ProviderUsageSnapshot) int {
	if snapshot == nil {
		return 0
	}
	return snapshot.TotalTokens
}

// anthropicStreamFrame is the union shape of every Anthropic SSE event we
// care about; each `type` selects which fields are populated.
type anthropicStreamFrame struct {
	Type  string `json:"type"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
		// Signature carries Anthropic's signature_delta payload — a
		// cryptographic signature over the preceding thinking block.
		// Anthropic REQUIRES this be echoed back unmodified on the next
		// turn's request; missing signature → upstream 400. M-63.
		Signature string `json:"signature"`
	} `json:"delta"`
	Index   int `json:"index"`
	Message struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Role  string `json:"role"`
		Usage struct {
			InputTokens              int `json:"input_tokens"`
			OutputTokens             int `json:"output_tokens"`
			CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int `json:"cache_read_input_tokens"`
			// Phase A2 (2026-05-21): Anthropic Claude 4 SSE vendor extras
			// (cache TTL bucket breakdown / server tool use / container exec
			// / pricing tier). Mirror of the non-streaming ParseResponse
			// vendor extras at anthropic.go:80-100. Must push to StandardUsage.
			// TokenExtras / VendorExtras so they pass through to UsageEvent
			// and the formatter can reverse-project to client wire.
			CacheCreation *struct {
				Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
				Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
			} `json:"cache_creation,omitempty"`
			ServerToolUse *struct {
				WebSearchRequests int `json:"web_search_requests"`
			} `json:"server_tool_use,omitempty"`
			ContainerUseInputTokens int    `json:"container_use_input_tokens,omitempty"`
			ServiceTier             string `json:"service_tier,omitempty"`
		} `json:"usage"`
	} `json:"message"`
	ContentBlock struct {
		Type     string          `json:"type"`
		Text     string          `json:"text"`
		Thinking string          `json:"thinking"`
		Data     string          `json:"data"` // task #99: redacted_thinking encrypted blob
		ID       string          `json:"id"`
		Name     string          `json:"name"`
		Input    json.RawMessage `json:"input"`
	} `json:"content_block"`
	Usage struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
		// Mirror message_start vendor extras — message_delta may carry
		// updated cache_creation / server_tool_use as the request runs.
		CacheCreation *struct {
			Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
			Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
		} `json:"cache_creation,omitempty"`
		ServerToolUse *struct {
			WebSearchRequests int `json:"web_search_requests"`
		} `json:"server_tool_use,omitempty"`
		ContainerUseInputTokens int    `json:"container_use_input_tokens,omitempty"`
		ServiceTier             string `json:"service_tier,omitempty"`
	} `json:"usage"`
}

func (a *Anthropic) ParseSSEEvent(line []byte) (*model.StandardStreamEvent, error) {
	raw, ok := protocol.SSEDataPayload(line)
	if !ok {
		return nil, nil
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	var f anthropicStreamFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	switch f.Type {
	case "message_start":
		ev := &model.StandardStreamEvent{
			ID:              f.Message.ID,
			Object:          "chat.completion.chunk",
			Model:           f.Message.Model,
			Role:            f.Message.Role,
			NativeEventType: "message_start",
		}
		if ev.Role == "" {
			ev.Role = "assistant"
		}
		if usage := anthropicStreamUsage(
			f.Message.Usage.InputTokens,
			f.Message.Usage.OutputTokens,
			f.Message.Usage.CacheCreationInputTokens,
			f.Message.Usage.CacheReadInputTokens,
		); usage != nil {
			ev.Usage = usage
			anthropicAttachStreamExtras(
				usage,
				f.Message.Usage.CacheCreation,
				f.Message.Usage.ServerToolUse,
				f.Message.Usage.ContainerUseInputTokens,
				f.Message.Usage.ServiceTier,
				f.Message.Usage.CacheCreationInputTokens,
				f.Message.Usage.CacheReadInputTokens,
			)
		}
		return ev, nil

	case "content_block_start":
		ev := &model.StandardStreamEvent{
			Object:           "chat.completion.chunk",
			NativeEventType:  "content_block_start",
			ContentBlockType: f.ContentBlock.Type,
			OutputIndex:      f.Index,
		}
		switch f.ContentBlock.Type {
		case "tool_use":
			// BUG-fix 2026-05-23 (token-platform-bug-report FC-001):
			// Anthropic spec emits content_block_start with input:{} as a
			// PLACEHOLDER. The actual arguments arrive via subsequent
			// content_block_delta input_json_delta frames. If we propagate
			// the literal "{}" as the Arguments value on this start frame,
			// OpenAI/Responses-shape clients concatenate per Index and end
			// up with `"{}" + "<all deltas>"` = `{}{"city":"Shanghai"}` —
			// invalid JSON that breaks every downstream SDK's
			// json.loads(arguments) path. Emit empty string instead so the
			// accumulation lines up: "" + delta1 + delta2 ... = valid JSON.
			ev.ToolCallDeltas = []model.ToolCallDelta{{
				Index: f.Index,
				ID:    f.ContentBlock.ID,
				Type:  "function",
				Function: model.FunctionCallDelta{
					Name:      f.ContentBlock.Name,
					Arguments: "",
				},
			}}
		case "thinking":
			ev.ReasoningDelta = f.ContentBlock.Thinking
		case "redacted_thinking":
			// task #99: encrypted thinking blob — preserved end-to-end so
			// Anthropic multi-turn thread continuity holds (next request
			// echoes it back). NOT surfaced to cross-protocol clients
			// (OpenAI/Gemini formatters skip this field).
			ev.RedactedThinkingData = f.ContentBlock.Data
		}
		return ev, nil

	case "content_block_delta":
		switch f.Delta.Type {
		case "text_delta":
			return &model.StandardStreamEvent{
				Object:           "chat.completion.chunk",
				NativeEventType:  "content_block_delta",
				ContentBlockType: "text",
				OutputIndex:      f.Index,
				TextDelta:        f.Delta.Text,
			}, nil
		case "thinking_delta":
			return &model.StandardStreamEvent{
				Object:           "chat.completion.chunk",
				NativeEventType:  "content_block_delta",
				ContentBlockType: "thinking",
				OutputIndex:      f.Index,
				ReasoningDelta:   f.Delta.Thinking,
			}, nil
		case "input_json_delta":
			return &model.StandardStreamEvent{
				Object:           "chat.completion.chunk",
				NativeEventType:  "content_block_delta",
				ContentBlockType: "tool_use",
				OutputIndex:      f.Index,
				ToolCallDeltas: []model.ToolCallDelta{{
					Index: f.Index,
					Type:  "function",
					Function: model.FunctionCallDelta{
						Arguments: f.Delta.PartialJSON,
					},
				}},
			}, nil
		case "signature_delta":
			// M-63: Anthropic extended-thinking signature must survive
			// the parse→format roundtrip so multi-turn echo-back works.
			// Same protocol (Anthropic→Anthropic): formatter writes it
			// back as signature_delta wire event. Cross-protocol
			// (Anthropic→OpenAI/Gemini): formatter silent-drops because
			// those clients can't echo it.
			return &model.StandardStreamEvent{
				Object:           "chat.completion.chunk",
				NativeEventType:  "content_block_delta",
				ContentBlockType: "thinking",
				OutputIndex:      f.Index,
				SignatureDelta:   f.Delta.Signature,
			}, nil
		}
		return nil, nil

	case "content_block_stop":
		return &model.StandardStreamEvent{
			Object:           "chat.completion.chunk",
			NativeEventType:  "content_block_stop",
			ContentBlockType: f.ContentBlock.Type,
			OutputIndex:      f.Index,
		}, nil

	case "message_delta":
		ev := &model.StandardStreamEvent{
			Object:          "chat.completion.chunk",
			NativeEventType: "message_delta",
		}
		if f.Delta.StopReason != "" {
			ev.FinishReason = mapAnthropicStopReason(f.Delta.StopReason)
		}
		if usage := anthropicStreamUsage(
			f.Usage.InputTokens,
			f.Usage.OutputTokens,
			f.Usage.CacheCreationInputTokens,
			f.Usage.CacheReadInputTokens,
		); usage != nil {
			ev.Usage = usage
			anthropicAttachStreamExtras(
				usage,
				f.Usage.CacheCreation,
				f.Usage.ServerToolUse,
				f.Usage.ContainerUseInputTokens,
				f.Usage.ServiceTier,
				f.Usage.CacheCreationInputTokens,
				f.Usage.CacheReadInputTokens,
			)
		}
		return ev, nil

	case "message_stop":
		return &model.StandardStreamEvent{Done: true, NativeEventType: "message_stop"}, nil

	default:
		// ping / unrecognised — skip silently.
		return nil, nil
	}
}

// IsTerminalFrame returns true for Anthropic's logical-end-of-stream
// marker: `event: message_stop` (the documented end-of-message event in
// the Anthropic Messages SSE protocol). M-7 C1. The matcher checks both
// the `event:` line and the `data:` payload's `"type":"message_stop"`
// because Anthropic SSE events MUST carry a paired `event:` + `data:`
// per spec, but the `event:` line alone is the canonical signal — if a
// client / mid-proxy strips the data line we still detect termination.
//
// Other Anthropic event types that arrive mid-stream (content_block_*,
// message_start, message_delta, ping) are NOT terminators.
func (a *Anthropic) IsTerminalFrame(event []byte) bool {
	if len(event) == 0 {
		return false
	}
	// Fast path 1: `event: message_stop` line.
	for _, line := range bytes.Split(event, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		if !bytes.HasPrefix(line, []byte("event:")) {
			continue
		}
		rest := bytes.TrimSpace(line[len("event:"):])
		if bytes.Equal(rest, []byte("message_stop")) {
			return true
		}
	}
	// Fast path 2: data payload type:"message_stop" (defensive — when
	// upstream omits the `event:` header line but keeps the typed data).
	if data, ok := protocol.SSEDataPayload(event); ok {
		if bytes.Contains(data, []byte(`"type":"message_stop"`)) {
			return true
		}
	}
	return false
}

// ParseEvent is a transitional alias for ParseSSEEvent matching the
// legacy upstream.ResponseAdapter interface so chat.Anthropic can be
// registered in the legacy bundle template without dispatch-layer code
// changes. To be removed once dispatch consumes protocol.ChatAdapter
// directly.
func (a *Anthropic) ParseEvent(line []byte) (*model.StandardStreamEvent, error) {
	return a.ParseSSEEvent(line)
}

// anthropicStreamUsage normalises stream usage to gateway's StandardUsage
// shape. Returns nil when every input is zero so callers can detect
// "no usage in this frame" without inspecting fields.
//
// task #102: when called from message_delta inputTokens=0 (Anthropic
// doesn't re-emit input_tokens after message_start); the formatter
// ultimately subtracts the cache parts back out for wire output so the
// `input_tokens` field a client sees stays "fresh-only".
// anthropicAttachStreamExtras pushes Anthropic SSE vendor extras
// (cache TTL buckets, server_tool_use, container_use_input_tokens,
// service_tier, and the top-level cache_creation/read fields under their
// original wire names) onto a StandardUsage. Wired by both message_start
// and message_delta — matches the non-streaming ParseResponse vendor
// extras shape at anthropic.go:140-180. Phase A2 (2026-05-21).
func anthropicAttachStreamExtras(
	u *model.StandardUsage,
	cacheCreation *struct {
		Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
		Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
	},
	serverToolUse *struct {
		WebSearchRequests int `json:"web_search_requests"`
	},
	containerUseInputTokens int,
	serviceTier string,
	topLevelCacheCreationInputTokens int,
	topLevelCacheReadInputTokens int,
) {
	if u == nil {
		return
	}
	if u.TokenExtras == nil {
		u.TokenExtras = make(map[string]int64)
	}
	if topLevelCacheCreationInputTokens > 0 {
		u.TokenExtras["cache_creation_input_tokens"] = int64(topLevelCacheCreationInputTokens)
	}
	if topLevelCacheReadInputTokens > 0 {
		u.TokenExtras["cache_read_input_tokens"] = int64(topLevelCacheReadInputTokens)
	}
	if cacheCreation != nil {
		if cacheCreation.Ephemeral5mInputTokens > 0 {
			u.TokenExtras["anthropic_ephemeral_5m_input_tokens"] = int64(cacheCreation.Ephemeral5mInputTokens)
		}
		if cacheCreation.Ephemeral1hInputTokens > 0 {
			u.TokenExtras["anthropic_ephemeral_1h_input_tokens"] = int64(cacheCreation.Ephemeral1hInputTokens)
		}
	}
	if serverToolUse != nil && serverToolUse.WebSearchRequests > 0 {
		u.TokenExtras["anthropic_web_search_requests"] = int64(serverToolUse.WebSearchRequests)
	}
	if containerUseInputTokens > 0 {
		u.TokenExtras["anthropic_container_use_input_tokens"] = int64(containerUseInputTokens)
	}
	if len(u.TokenExtras) == 0 {
		u.TokenExtras = nil
	}
	if serviceTier != "" {
		if u.VendorExtras == nil {
			u.VendorExtras = make(map[string]string)
		}
		u.VendorExtras["service_tier"] = serviceTier
	}
}

func anthropicStreamUsage(inputTokens, outputTokens, cacheWriteTokens, cacheHitTokens int) *model.StandardUsage {
	if inputTokens == 0 && outputTokens == 0 && cacheWriteTokens == 0 && cacheHitTokens == 0 {
		return nil
	}
	totalInput := inputTokens + cacheWriteTokens + cacheHitTokens
	return &model.StandardUsage{
		InputTokens:          totalInput,
		PromptTokens:         totalInput,
		OutputTokens:         outputTokens,
		CompletionTokens:     outputTokens,
		TotalTokens:          totalInput + outputTokens,
		CacheHitTokens:       cacheHitTokens,
		CacheWriteTokens:     cacheWriteTokens,
		PromptCacheHitTokens: cacheHitTokens,
	}
}

// mapAnthropicStopReason normalises Anthropic's stop_reason values to
// OpenAI-canonical finish_reason {stop, length, tool_calls, content_filter,
// function_call}. Cross-protocol clients (OpenAI SDKs) switch on
// finish_reason; leaking non-canonical literals (refusal, stop_sequence,
// pause_turn) broke their happy paths. M-62 (2026-05-23). Unknown
// future-spec values still passthrough for forward compatibility.
func mapAnthropicStopReason(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence", "pause_turn":
		// stop_sequence: hit a caller-supplied stop string — semantically
		// "stop" (completion ended at a clean boundary).
		// pause_turn: long-running server tool paused; the turn isn't done
		// but this assistant message IS — clients treat as stop.
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "refusal":
		// Claude 3.5+ safety refusal — OpenAI canonical for
		// safety-mediated end-of-completion is content_filter.
		return "content_filter"
	default:
		return reason
	}
}
