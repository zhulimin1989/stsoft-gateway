package convert

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/tokenplatform/gateway/internal/model"
)

// DefaultTransitionalAnthropicMaxTokens is the cold-start value used when no
// override is supplied. See package-level doc on the trade-offs of this floor;
// platform owners can override at startup via SetTransitionalAnthropicMaxTokens
// (sourced from gateway.yaml platform.anthropic_fallback_max_output_tokens).
//
//   - 4096 (LiteLLM legacy): safe for budget pre-reservation but silently
//     truncates Claude 3.7 Sonnet / Sonnet 4 (which support 64K output).
//   - Model's own max_output (OpenRouter): no truncation but pre-reserves
//     the full ceiling against the client's balance, causing 402 errors
//     even for short answers (TimeToBuildBob "budget reservation trap").
//
// 8192 is the transitional middle ground: covers ~95% of real chat /
// medium-code-gen output lengths, leaves pre-reservation only 2× the
// LiteLLM legacy, and a full decoupling (cap vs reservation, fed by
// per-key P99 history) is tracked separately as a future PR.
//
// When Options.UpstreamMaxOutput is set (sourced from ModelCatalog via
// AttemptPlan), the convert layer uses min(transitionalAnthropicMaxTokens,
// UpstreamMaxOutput) so models with a smaller hard limit are respected.
const DefaultTransitionalAnthropicMaxTokens = 8192

// transitionalAnthropicMaxTokens is the runtime-tunable cap. Read on every
// cross-protocol → Anthropic request; written exactly once at startup via
// SetTransitionalAnthropicMaxTokens. Stored as int64 atomic so the rare
// future hot-reload path doesn't need a mutex.
var transitionalAnthropicMaxTokens atomic.Int64

func init() { transitionalAnthropicMaxTokens.Store(DefaultTransitionalAnthropicMaxTokens) }

// SetTransitionalAnthropicMaxTokens overrides the cold-start cap used by
// StandardToAnthropic when the client omits max_tokens. Wired at gateway
// startup from infra.Config.Platform.AnthropicFallbackMaxOutputTokens.
// A non-positive value is ignored (treated as "keep current"); pass an
// explicit DefaultTransitionalAnthropicMaxTokens to reset.
func SetTransitionalAnthropicMaxTokens(n int) {
	if n <= 0 {
		return
	}
	transitionalAnthropicMaxTokens.Store(int64(n))
}

// TransitionalAnthropicMaxTokens reports the current configured cap. Exposed
// for tests and the admindebug surface; production code paths read it via
// StandardToAnthropic internally.
func TransitionalAnthropicMaxTokens() int {
	return int(transitionalAnthropicMaxTokens.Load())
}

// anthropicBody is the wire format for the Anthropic Messages API. Field names
// match Anthropic's expectations; only fields that the API supports appear
// here, which means unsupported StandardRequest fields are silently filtered
// at marshal time.
type anthropicBody struct {
	Model        string            `json:"model"`
	Messages     json.RawMessage   `json:"messages"`
	MaxTokens    int               `json:"max_tokens"`
	System       json.RawMessage   `json:"system,omitempty"`
	Temperature  *float64          `json:"temperature,omitempty"`
	TopP         *float64          `json:"top_p,omitempty"`
	TopK         *int              `json:"top_k,omitempty"`
	Stream       bool              `json:"stream,omitempty"`
	Stop         []string          `json:"stop_sequences,omitempty"`
	OutputConfig json.RawMessage   `json:"output_config,omitempty"`
	Tools        json.RawMessage   `json:"tools,omitempty"`
	ToolChoice   json.RawMessage   `json:"tool_choice,omitempty"`
	Thinking     json.RawMessage   `json:"thinking,omitempty"`
	Metadata     map[string]string `json:"metadata,omitempty"`
}

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

type anthropicToolChoice struct {
	Type                   string `json:"type"`
	Name                   string `json:"name,omitempty"`
	DisableParallelToolUse bool   `json:"disable_parallel_tool_use,omitempty"`
}

// StandardToAnthropic converts a StandardRequest into an Anthropic Messages
// API JSON body. System messages embedded in the messages array are extracted
// to the top-level "system" field. max_tokens is filled in with a default if
// the caller did not specify one (Anthropic requires it).
func StandardToAnthropic(std *model.StandardRequest, opts Options) ([]byte, error) {
	if std == nil {
		return nil, errNilStandardRequest
	}
	if err := rejectOpenAIToolHistory(std.Messages); err != nil {
		return nil, err
	}

	functionTools, droppedTools := filterFunctionTools(std.Tools)
	toolNameMap := buildAnthropicToolNameMap(functionTools)
	systemContent, nonSystem := splitSystemMessages(std.Messages)
	msgsJSON, err := normalizeAnthropicMessages(nonSystem)
	if err != nil {
		return nil, err
	}

	maxTokens := std.MaxTokens
	if maxTokens <= 0 {
		maxTokens = TransitionalAnthropicMaxTokens()
		if opts.UpstreamMaxOutput > 0 && opts.UpstreamMaxOutput < maxTokens {
			// Model's hard limit is below the transitional cap — respect it
			// (e.g. Claude 3 Haiku tops at 4096).
			maxTokens = opts.UpstreamMaxOutput
		}
	}

	body := anthropicBody{
		Model:       opts.UpstreamModel,
		Messages:    msgsJSON,
		MaxTokens:   maxTokens,
		System:      systemContent,
		Temperature: std.Temperature,
		TopP:        std.TopP,
		TopK:        std.TopK,
		Stream:      std.Stream,
		Stop:        []string(std.Stop),
	}
	if metadata := anthropicMetadata(std); len(metadata) > 0 {
		body.Metadata = metadata
	}

	if len(std.Tools) > 0 {
		// Drop non-function tools — Anthropic Messages API only knows
		// function-typed tools (despite the wire keyword being just "tool"
		// rather than "function"). Server-side OpenAI primitives like
		// web_search / code_interpreter have no Anthropic analogue, so
		// the convert layer is the right place to drop + warn.
		if len(droppedTools) > 0 {
			warnNonFunctionToolsDropped("anthropic", std, droppedTools)
		}
		if len(functionTools) > 0 {
			toolsJSON, err := normalizeAnthropicTools(functionTools, toolNameMap)
			if err != nil {
				return nil, err
			}
			body.Tools = toolsJSON
		}
	}
	if len(std.ToolChoice) > 0 || std.ParallelToolCalls != nil {
		toolChoiceJSON, err := normalizeAnthropicToolChoice(std.ToolChoice, std.ParallelToolCalls, toolNameMap)
		if err != nil {
			return nil, err
		}
		body.ToolChoice = toolChoiceJSON
	}
	if len(std.ResponseFormat) > 0 {
		outputConfigJSON, err := normalizeAnthropicOutputConfig(std.ResponseFormat)
		if err != nil {
			return nil, err
		}
		body.OutputConfig = outputConfigJSON
	}
	if thinking := buildAnthropicThinking(std); len(thinking) > 0 {
		body.Thinking = thinking
	}

	return json.Marshal(body)
}

func rejectOpenAIToolHistory(messages []model.StandardMessage) error {
	for i, msg := range messages {
		if msg.Role == "tool" {
			return model.NewCrossProtocolToolHistoryNotAllowed(
				fmt.Sprintf("messages[%d]", i),
				"cross_protocol_tool_history_not_allowed: openai role=tool history not enabled in default outbound",
			)
		}
		if len(msg.ToolCalls) > 0 {
			return model.NewCrossProtocolToolHistoryNotAllowed(
				fmt.Sprintf("messages[%d]", i),
				"cross_protocol_tool_history_not_allowed: openai assistant.tool_calls history not enabled in default outbound",
			)
		}
	}
	return nil
}

func anthropicMetadata(std *model.StandardRequest) map[string]string {
	if std == nil {
		return nil
	}
	out := make(map[string]string, 1)
	if user := strings.TrimSpace(std.User); user != "" {
		out["user_id"] = user
	} else if user := strings.TrimSpace(std.Metadata["user_id"]); user != "" {
		out["user_id"] = user
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// buildAnthropicThinking produces the Anthropic `thinking` payload.
//
// Precedence:
//  1. Explicit unified Reasoning — caller upgraded to the new API, synthesise
//     a fresh blob from it. This is lossy with respect to Anthropic-only
//     extension fields (e.g. interleaved_thinking) — that's the cost of
//     opting into the unified shape.
//  2. Legacy Thinking blob — pass through verbatim so any Anthropic-only
//     fields the unified struct doesn't model survive routing.
//  3. Cross-protocol legacy fields — derive a budget from OpenAI's
//     ReasoningEffort or Gemini's ThinkingBudget when the request originated
//     in those protocols but routed to an Anthropic upstream.
func buildAnthropicThinking(std *model.StandardRequest) json.RawMessage {
	if std == nil {
		return nil
	}
	if std.Reasoning != nil {
		if budget := reasoningBudget(std.Reasoning); budget > 0 {
			return anthropicThinkingBlob(budget)
		}
	}
	if len(std.Thinking) > 0 {
		return std.Thinking
	}
	if std.ReasoningEffort != nil && *std.ReasoningEffort != "" {
		if budget := EffortToBudget(*std.ReasoningEffort); budget > 0 {
			return anthropicThinkingBlob(budget)
		}
	}
	if std.ThinkingBudget != nil && *std.ThinkingBudget > 0 {
		return anthropicThinkingBlob(*std.ThinkingBudget)
	}
	return nil
}

func reasoningBudget(r *model.Reasoning) int {
	if r == nil {
		return 0
	}
	if r.BudgetTokens > 0 {
		return r.BudgetTokens
	}
	return EffortToBudget(r.Effort)
}

func anthropicThinkingBlob(budget int) json.RawMessage {
	return json.RawMessage(`{"type":"enabled","budget_tokens":` + strconv.Itoa(budget) + `}`)
}

// splitSystemMessages walks the messages list and returns the combined
// system content + the non-system messages in original order.
//
// 2026-05-26 #57: pre-fix this function overwrote systemContent on
// every loop iteration, so when an OpenAI request carried multiple
// system messages (canonical pattern: system #1 = persona/role,
// system #2 = runtime RAG/preferences/safety) only the LAST one
// survived. The first system — typically the load-bearing role
// definition — silently vanished, breaking persona / safety
// constraints in cross-protocol routing.
//
// Combining rule:
//   - 0 system messages → systemContent is nil (no "system" field
//     in Anthropic request)
//   - 1 system message → original Content passes through byte-for-
//     byte (zero overhead, preserves any wire shape including
//     cache_control on content-block arrays)
//   - N system messages, ALL plain strings → joined with "\n\n",
//     re-marshalled as a single JSON string
//   - N system messages, ANY non-string content → built as an
//     Anthropic content-block array (Anthropic API spec accepts
//     `system` as either a string or an array of TextContentBlock;
//     the array form preserves per-block cache_control)
func splitSystemMessages(messages []model.StandardMessage) (systemContent json.RawMessage, nonSystem []model.StandardMessage) {
	nonSystem = make([]model.StandardMessage, 0, len(messages))
	var systemContents []json.RawMessage
	for _, msg := range messages {
		if msg.Role == "system" {
			if len(msg.Content) > 0 {
				systemContents = append(systemContents, msg.Content)
			}
			continue
		}
		nonSystem = append(nonSystem, msg)
	}
	switch len(systemContents) {
	case 0:
		return nil, nonSystem
	case 1:
		return systemContents[0], nonSystem
	default:
		return mergeAnthropicSystemContents(systemContents), nonSystem
	}
}

// mergeAnthropicSystemContents combines multiple system message contents
// into the form Anthropic's `system` field accepts. Strings-only inputs
// produce a joined string (preferred — keeps the request smaller and
// matches how OpenAI presents concatenated systems to the model).
// Mixed inputs build an array of content blocks preserving per-block
// shape (including cache_control).
func mergeAnthropicSystemContents(contents []json.RawMessage) json.RawMessage {
	// Pass 1: detect whether every input is a plain JSON string. If so,
	// concatenate as strings and return early.
	parts := make([]string, 0, len(contents))
	allStrings := true
	for _, c := range contents {
		var s string
		if err := json.Unmarshal(c, &s); err != nil {
			allStrings = false
			break
		}
		parts = append(parts, s)
	}
	if allStrings {
		joined, _ := json.Marshal(strings.Join(parts, "\n\n"))
		return joined
	}

	// Pass 2: at least one entry is a content-block array (or some
	// other structured shape). Build an Anthropic array, flattening
	// nested arrays and wrapping bare strings as text blocks.
	var blocks []json.RawMessage
	for _, c := range contents {
		var arr []json.RawMessage
		if err := json.Unmarshal(c, &arr); err == nil {
			blocks = append(blocks, arr...)
			continue
		}
		var s string
		if err := json.Unmarshal(c, &s); err == nil {
			wrapped, _ := json.Marshal(map[string]string{"type": "text", "text": s})
			blocks = append(blocks, wrapped)
			continue
		}
		// Single content-block object — pass through as-is.
		blocks = append(blocks, c)
	}
	out, _ := json.Marshal(blocks)
	return out
}

func normalizeAnthropicMessages(messages []model.StandardMessage) (json.RawMessage, error) {
	type anthropicMessage struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	}

	out := make([]anthropicMessage, 0, len(messages))
	for _, msg := range messages {
		content, err := normalizeAnthropicMessageContent(msg.Content)
		if err != nil {
			return nil, err
		}
		out = append(out, anthropicMessage{
			Role:    msg.Role,
			Content: content,
		})
	}
	return json.Marshal(out)
}

// normalizeAnthropicMessageContent preserves Anthropic-native message content
// for same-protocol routing. OpenAI-to-Anthropic translation is not part of the
// default outbound path; explicit bridges own cross-protocol shape changes.
func normalizeAnthropicMessageContent(raw json.RawMessage) (any, error) {
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		return asString, nil
	}
	return raw, nil
}

func buildAnthropicToolNameMap(tools []model.StandardTool) map[string]string {
	if len(tools) == 0 {
		return nil
	}
	out := make(map[string]string, len(tools))
	used := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		original := tool.Function.Name
		if original == "" {
			continue
		}
		candidate := sanitizeAnthropicToolName(original)
		unique := candidate
		for suffix := 2; ; suffix++ {
			if _, ok := used[unique]; !ok {
				break
			}
			suffixText := "_" + strconv.Itoa(suffix)
			base := candidate
			if len(base)+len(suffixText) > 64 {
				base = base[:64-len(suffixText)]
			}
			unique = base + suffixText
		}
		used[unique] = struct{}{}
		out[original] = unique
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeAnthropicToolName(name string) string {
	name = strings.TrimSpace(name)
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '_' || r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" {
		out = "tool"
	}
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

func mappedAnthropicToolName(name string, toolNameMap map[string]string) string {
	if mapped, ok := toolNameMap[name]; ok && mapped != "" {
		return mapped
	}
	return name
}

func normalizeAnthropicInputSchema(raw json.RawMessage) json.RawMessage {
	const defaultSchema = `{"type":"object","properties":{}}`
	if len(raw) == 0 {
		return json.RawMessage(defaultSchema)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil || schema == nil {
		return json.RawMessage(defaultSchema)
	}
	if _, ok := schema["type"]; !ok {
		schema["type"] = "object"
	}
	if _, ok := schema["properties"]; !ok {
		schema["properties"] = map[string]any{}
	}
	out, err := json.Marshal(schema)
	if err != nil {
		return json.RawMessage(defaultSchema)
	}
	return out
}

func normalizeAnthropicTools(tools []model.StandardTool, toolNameMap map[string]string) (json.RawMessage, error) {
	if len(tools) == 0 {
		return nil, nil
	}

	out := make([]anthropicTool, 0, len(tools))
	for _, tool := range tools {
		if tool.Type != "" && tool.Type != "function" {
			continue
		}
		if tool.Function.Name == "" {
			continue
		}
		out = append(out, anthropicTool{
			Name:        mappedAnthropicToolName(tool.Function.Name, toolNameMap),
			Description: tool.Function.Description,
			InputSchema: normalizeAnthropicInputSchema(tool.Function.Parameters),
		})
	}
	if len(out) == 0 {
		return nil, nil
	}
	return json.Marshal(out)
}

func normalizeAnthropicToolChoice(raw json.RawMessage, parallelToolCalls *bool, toolNameMap map[string]string) (json.RawMessage, error) {
	disableParallel := parallelToolCalls != nil && !*parallelToolCalls
	if len(raw) == 0 {
		if disableParallel {
			return json.Marshal(anthropicToolChoice{Type: "auto", DisableParallelToolUse: true})
		}
		return nil, nil
	}

	withParallel := func(choice anthropicToolChoice) anthropicToolChoice {
		if disableParallel {
			choice.DisableParallelToolUse = true
		}
		return choice
	}

	var native anthropicToolChoice
	if err := json.Unmarshal(raw, &native); err == nil && native.Type != "" && native.Type != "function" {
		if native.Name != "" {
			native.Name = mappedAnthropicToolName(native.Name, toolNameMap)
		}
		return json.Marshal(withParallel(native))
	}

	var openAI struct {
		Type     string `json:"type"`
		Function *struct {
			Name string `json:"name"`
		} `json:"function,omitempty"`
	}
	if err := json.Unmarshal(raw, &openAI); err == nil {
		switch openAI.Type {
		case "function":
			if openAI.Function != nil && openAI.Function.Name != "" {
				return json.Marshal(withParallel(anthropicToolChoice{
					Type: "tool",
					Name: mappedAnthropicToolName(openAI.Function.Name, toolNameMap),
				}))
			}
		case "required":
			return json.Marshal(withParallel(anthropicToolChoice{Type: "any"}))
		case "auto", "any", "tool":
			return json.Marshal(withParallel(anthropicToolChoice{Type: openAI.Type}))
		}
	}

	var shorthand string
	if err := json.Unmarshal(raw, &shorthand); err == nil {
		switch shorthand {
		case "auto":
			return json.Marshal(withParallel(anthropicToolChoice{Type: "auto"}))
		case "required":
			return json.Marshal(withParallel(anthropicToolChoice{Type: "any"}))
		case "none":
			return nil, nil
		}
	}

	return raw, nil
}

func normalizeAnthropicOutputConfig(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	var native struct {
		Format json.RawMessage `json:"format"`
	}
	if err := json.Unmarshal(raw, &native); err == nil && len(native.Format) > 0 {
		return raw, nil
	}

	// Inbound shapes we need to recognise:
	//
	//   OpenAI Chat Completions response_format:
	//     {"type":"json_schema","json_schema":{"name":"x","schema":{...}}}
	//
	//   OpenAI Responses text.format (decoder strips the "format" wrapper):
	//     {"type":"json_schema","schema":{...}}
	//
	// Both must produce Anthropic's output_config shape:
	//     {"format":{"type":"json_schema","schema":{...}}}
	var openAI struct {
		Type       string          `json:"type"`
		Schema     json.RawMessage `json:"schema,omitempty"` // Responses-style flat schema
		JSONSchema *struct {
			Name   string          `json:"name,omitempty"`
			Schema json.RawMessage `json:"schema,omitempty"`
		} `json:"json_schema,omitempty"`
	}
	if err := json.Unmarshal(raw, &openAI); err == nil {
		switch openAI.Type {
		case "text":
			return nil, nil
		case "json_object":
			return json.Marshal(map[string]any{
				"format": map[string]any{
					"type": "json_schema",
					"schema": map[string]any{
						"type":                 "object",
						"additionalProperties": true,
					},
				},
			})
		case "json_schema":
			// Prefer the nested json_schema.schema (Chat Completions form);
			// fall back to a top-level schema (Responses text.format form).
			schema := json.RawMessage(nil)
			if openAI.JSONSchema != nil && len(openAI.JSONSchema.Schema) > 0 {
				schema = openAI.JSONSchema.Schema
			} else if len(openAI.Schema) > 0 {
				schema = openAI.Schema
			}
			if len(schema) > 0 {
				return json.Marshal(map[string]any{
					"format": map[string]any{
						"type":   "json_schema",
						"schema": schema,
					},
				})
			}
		}
	}

	return raw, nil
}
