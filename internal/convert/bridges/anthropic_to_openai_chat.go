package bridges

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/convert"
	"github.com/tokenplatform/gateway/internal/model"
)

const (
	codeUnsupportedAnthropicBridgeField    = "unsupported_anthropic_bridge_field"
	codeAnthropicBridgeToolResultOrphan    = "anthropic_bridge_tool_result_orphan"
	codeAnthropicBridgeToolLoopInterrupted = "anthropic_bridge_tool_loop_interrupted"
	codeUnsupportedToolChoice              = "unsupported_tool_choice"
)

var highRiskAnthropicRawTopLevelFields = []string{
	"mcp_servers",
	"service_tier",
	"container",
	"context_management",
}

// AnthropicToOpenAIChatOptions carries planner-selected outbound settings for
// the explicit Anthropic Messages -> OpenAI Chat-family bridge.
type AnthropicToOpenAIChatOptions struct {
	UpstreamModel           string
	RequestFieldDisposition map[string]string
	RequestParamPolicy      map[string]capabilityprofile.RequestParamPolicy
	CompatibilityMode       *capabilityprofile.CompatibilityMode
}

type openAIChatBridgeRequest struct {
	Model               string               `json:"model"`
	Messages            []openAIChatMessage  `json:"messages"`
	MaxCompletionTokens int                  `json:"max_completion_tokens,omitempty"`
	Temperature         *float64             `json:"temperature,omitempty"`
	TopP                *float64             `json:"top_p,omitempty"`
	Stream              bool                 `json:"stream,omitempty"`
	Stop                []string             `json:"stop,omitempty"`
	Tools               []model.StandardTool `json:"tools,omitempty"`
	ToolChoice          json.RawMessage      `json:"tool_choice,omitempty"`
	ParallelToolCalls   *bool                `json:"parallel_tool_calls,omitempty"`
	ResponseFormat      json.RawMessage      `json:"response_format,omitempty"`
	User                string               `json:"user,omitempty"`
	ReasoningEffort     *string              `json:"reasoning_effort,omitempty"`
	FrequencyPenalty    *float64             `json:"frequency_penalty,omitempty"`
	PresencePenalty     *float64             `json:"presence_penalty,omitempty"`
	N                   *int                 `json:"n,omitempty"`
	LogProbs            *bool                `json:"logprobs,omitempty"`
	TopLogProbs         *int                 `json:"top_logprobs,omitempty"`
	Seed                *int                 `json:"seed,omitempty"`
	LogitBias           json.RawMessage      `json:"logit_bias,omitempty"`
}

type openAIChatMessage struct {
	Role       string           `json:"role"`
	Content    any              `json:"content"`
	Name       string           `json:"name,omitempty"`
	ToolCalls  []model.ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
}

type anthropicBridgeBlock struct {
	Type         string                `json:"type"`
	Text         string                `json:"text,omitempty"`
	ID           string                `json:"id,omitempty"`
	Name         string                `json:"name,omitempty"`
	Input        json.RawMessage       `json:"input,omitempty"`
	ToolUseID    string                `json:"tool_use_id,omitempty"`
	Content      json.RawMessage       `json:"content,omitempty"`
	Source       *anthropicImageSource `json:"source,omitempty"`
	ImageURL     *model.ImageURLDetail `json:"image_url,omitempty"`
	CacheControl json.RawMessage       `json:"cache_control,omitempty"`
	Citations    json.RawMessage       `json:"citations,omitempty"`
	Signature    string                `json:"signature,omitempty"`
	Data         string                `json:"data,omitempty"`
}

type anthropicImageSource struct {
	Type      string `json:"type,omitempty"`
	URL       string `json:"url,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
}

type openAIContentPart struct {
	Type     string                `json:"type"`
	Text     string                `json:"text,omitempty"`
	ImageURL *model.ImageURLDetail `json:"image_url,omitempty"`
}

type anthropicBridgeToolLifecycle struct {
	pending        map[string]string
	seenToolUseIDs map[string]struct{}
}

func newAnthropicBridgeToolLifecycle() *anthropicBridgeToolLifecycle {
	return &anthropicBridgeToolLifecycle{
		pending:        map[string]string{},
		seenToolUseIDs: map[string]struct{}{},
	}
}

func (l *anthropicBridgeToolLifecycle) hasPending() bool {
	return l != nil && len(l.pending) > 0
}

// AnthropicToOpenAIChatCacheControlFieldPaths returns client-request field
// paths for Anthropic cache_control hints that the explicit bridge strips
// before forwarding to OpenAI Chat. It is evidence-only; conversion remains
// fail-closed for semantic fields such as thinking and signatures.
func AnthropicToOpenAIChatCacheControlFieldPaths(rawBody []byte, std *model.StandardRequest) []string {
	paths := anthropicRawCacheControlFieldPaths(rawBody)
	if len(paths) > 0 {
		return paths
	}
	return anthropicStandardCacheControlFieldPaths(std)
}

// AnthropicToOpenAIChat converts an Anthropic Messages-shaped StandardRequest
// into OpenAI Chat Completions wire JSON. It is intentionally separate from
// convert.StandardToOpenAI so the default converter remains fail-closed for
// Anthropic tool_use/tool_result/image.source blocks.
func AnthropicToOpenAIChat(std *model.StandardRequest, opts AnthropicToOpenAIChatOptions) ([]byte, error) {
	if std == nil {
		return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, "", "standard request is nil")
	}
	if err := rejectHighRiskAnthropicRawTopLevelFields(std.AnthropicRawTopLevelFields); err != nil {
		return nil, err
	}
	if err := rejectUnsupportedTopLevel(std); err != nil {
		return nil, err
	}

	lifecycle := newAnthropicBridgeToolLifecycle()
	messages := make([]openAIChatMessage, 0, len(std.Messages))
	for i, msg := range std.Messages {
		converted, err := convertAnthropicBridgeMessage(i, msg, lifecycle)
		if err != nil {
			return nil, err
		}
		messages = append(messages, converted...)
	}
	if lifecycle.hasPending() {
		return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, "messages", "assistant tool_use without matching tool_result cannot be forwarded to OpenAI Chat")
	}

	tools, err := bridgeTools(std.Tools)
	if err != nil {
		return nil, err
	}
	toolChoice, err := bridgeToolChoice(std.ToolChoice)
	if err != nil {
		return nil, err
	}
	responseFormat, err := bridgeResponseFormat(std.ResponseFormat)
	if err != nil {
		return nil, err
	}
	user, err := bridgeUser(std)
	if err != nil {
		return nil, err
	}

	policyReq := &model.StandardRequest{
		Model:               upstreamModel(std, opts),
		MaxTokens:           std.MaxTokens,
		MaxCompletionTokens: std.MaxCompletionTokens,
		Temperature:         std.Temperature,
		TopP:                std.TopP,
		Stream:              std.Stream,
		Stop:                std.Stop,
		Tools:               tools,
		ToolChoice:          toolChoice,
		ParallelToolCalls:   std.ParallelToolCalls,
		ResponseFormat:      responseFormat,
		User:                user,
		ReasoningEffort:     std.ReasoningEffort,
		FrequencyPenalty:    std.FrequencyPenalty,
		PresencePenalty:     std.PresencePenalty,
		N:                   std.N,
		LogProbs:            std.LogProbs,
		TopLogProbs:         std.TopLogProbs,
		Seed:                std.Seed,
		LogitBias:           std.LogitBias,
	}
	if policyReq.MaxTokens > 0 {
		policyReq.MaxCompletionTokens = policyReq.MaxTokens
		policyReq.MaxTokens = 0
	}
	if err := convert.ApplyOpenAIRequestParamPolicy(policyReq, convert.Options{
		RequestParamPolicy: opts.RequestParamPolicy,
		CompatibilityMode:  opts.CompatibilityMode,
	}); err != nil {
		return nil, err
	}

	out := openAIChatBridgeRequest{
		Model:               policyReq.Model,
		Messages:            messages,
		MaxCompletionTokens: policyReq.MaxCompletionTokens,
		Temperature:         policyReq.Temperature,
		TopP:                policyReq.TopP,
		Stream:              policyReq.Stream,
		Stop:                []string(policyReq.Stop),
		Tools:               policyReq.Tools,
		ToolChoice:          policyReq.ToolChoice,
		ParallelToolCalls:   policyReq.ParallelToolCalls,
		ResponseFormat:      policyReq.ResponseFormat,
		User:                policyReq.User,
		ReasoningEffort:     policyReq.ReasoningEffort,
		FrequencyPenalty:    policyReq.FrequencyPenalty,
		PresencePenalty:     policyReq.PresencePenalty,
		N:                   policyReq.N,
		LogProbs:            policyReq.LogProbs,
		TopLogProbs:         policyReq.TopLogProbs,
		Seed:                policyReq.Seed,
		LogitBias:           policyReq.LogitBias,
	}
	return json.Marshal(out)
}

func rejectHighRiskAnthropicRawTopLevelFields(fields map[string]json.RawMessage) error {
	for _, field := range highRiskAnthropicRawTopLevelFields {
		if _, ok := fields[field]; ok {
			return bridgeAPIError(
				model.CodeCrossProtocolContentNotAllowed,
				field,
				"Anthropic top-level field "+field+" cannot be safely mapped by anthropic_to_openai_chat",
			)
		}
	}
	return nil
}

func upstreamModel(std *model.StandardRequest, opts AnthropicToOpenAIChatOptions) string {
	if opts.UpstreamModel != "" {
		return opts.UpstreamModel
	}
	return std.Model
}

func rejectUnsupportedTopLevel(std *model.StandardRequest) error {
	if len(std.Thinking) > 0 {
		return bridgeAPIError(codeUnsupportedAnthropicBridgeField, "thinking", "Anthropic thinking is not supported by anthropic_to_openai_chat")
	}
	if len(std.StreamOptions) > 0 {
		return bridgeAPIError(codeUnsupportedAnthropicBridgeField, "stream_options", "stream_options is not supported by Anthropic Messages")
	}
	if std.Reasoning != nil {
		return bridgeAPIError(codeUnsupportedAnthropicBridgeField, "reasoning", "reasoning cannot be safely mapped from Anthropic Messages to OpenAI Chat")
	}
	if std.ThinkingBudget != nil {
		return bridgeAPIError(codeUnsupportedAnthropicBridgeField, "thinking_budget", "thinking_budget is not supported by anthropic_to_openai_chat")
	}
	if std.TopK != nil {
		return bridgeAPIError(codeUnsupportedAnthropicBridgeField, "top_k", "Anthropic top_k has no OpenAI Chat equivalent")
	}
	if len(std.SafetySettings) > 0 {
		return bridgeAPIError(codeUnsupportedAnthropicBridgeField, "safety_settings", "safety_settings is not supported by anthropic_to_openai_chat")
	}
	if len(std.GeminiNativeTools) > 0 {
		return bridgeAPIError(codeUnsupportedAnthropicBridgeField, "gemini_native_tools", "native Gemini tools are not supported by anthropic_to_openai_chat")
	}
	if len(std.Tags) > 0 {
		return bridgeAPIError(codeUnsupportedAnthropicBridgeField, "tags", "tags cannot be forwarded to OpenAI Chat")
	}
	return nil
}

func convertAnthropicBridgeMessage(index int, msg model.StandardMessage, lifecycle *anthropicBridgeToolLifecycle) ([]openAIChatMessage, error) {
	if lifecycle.hasPending() && msg.Role != "user" {
		return nil, bridgeAPIError(codeAnthropicBridgeToolLoopInterrupted, fmt.Sprintf("messages[%d].role", index), "assistant tool_use must be followed immediately by user tool_result blocks before any other message")
	}

	switch msg.Role {
	case "system":
		content, err := bridgeSystemContent(index, msg.Content)
		if err != nil {
			return nil, err
		}
		return []openAIChatMessage{{Role: "system", Content: content, Name: msg.Name}}, nil
	case "user":
		return bridgeUserMessage(index, msg, lifecycle)
	case "assistant":
		return bridgeAssistantMessage(index, msg, lifecycle)
	default:
		return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, fmt.Sprintf("messages[%d].role", index), "unsupported Anthropic bridge role: "+msg.Role)
	}
}

func bridgeSystemContent(index int, raw json.RawMessage) (string, error) {
	if s, ok := rawJSONString(raw); ok {
		return s, nil
	}
	blocks, ok, err := parseBridgeBlocks(raw)
	if err != nil {
		return "", bridgeAPIError(codeUnsupportedAnthropicBridgeField, fmt.Sprintf("messages[%d].content", index), err.Error())
	}
	if !ok {
		return "", bridgeAPIError(codeUnsupportedAnthropicBridgeField, fmt.Sprintf("messages[%d].content", index), "content must be a string or an array of Anthropic content blocks")
	}
	texts := make([]string, 0, len(blocks))
	for j, block := range blocks {
		if err := rejectUnsupportedBlockFields(block, fmt.Sprintf("messages[%d].content[%d]", index, j)); err != nil {
			return "", err
		}
		if block.Type != "text" {
			return "", bridgeAPIError(codeUnsupportedAnthropicBridgeField, fmt.Sprintf("messages[%d].content[%d]", index, j), "system content only supports text blocks")
		}
		texts = append(texts, block.Text)
	}
	return strings.Join(texts, "\n"), nil
}

func bridgeUserMessage(index int, msg model.StandardMessage, lifecycle *anthropicBridgeToolLifecycle) ([]openAIChatMessage, error) {
	blocks, ok, err := parseBridgeBlocks(msg.Content)
	if err != nil {
		return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, fmt.Sprintf("messages[%d].content", index), err.Error())
	}
	if !ok {
		if lifecycle.hasPending() {
			return nil, bridgeAPIError(codeAnthropicBridgeToolLoopInterrupted, fmt.Sprintf("messages[%d].content", index), "assistant tool_use must be followed by a user message containing only tool_result blocks")
		}
		content, err := bridgeOrdinaryContent(index, msg.Content, "user")
		if err != nil {
			return nil, err
		}
		return []openAIChatMessage{{Role: "user", Content: content, Name: msg.Name}}, nil
	}

	toolPrefixLen := 0
	for toolPrefixLen < len(blocks) && blocks[toolPrefixLen].Type == "tool_result" {
		toolPrefixLen++
	}
	for j := toolPrefixLen; j < len(blocks); j++ {
		if blocks[j].Type == "tool_result" {
			code := codeUnsupportedAnthropicBridgeField
			if lifecycle.hasPending() {
				code = codeAnthropicBridgeToolLoopInterrupted
			}
			return nil, bridgeAPIError(code, fmt.Sprintf("messages[%d].content[%d]", index, j), "tool_result blocks must form the prefix of a user content array")
		}
	}
	if toolPrefixLen > 0 {
		out := make([]openAIChatMessage, 0, toolPrefixLen+1)
		for j := 0; j < toolPrefixLen; j++ {
			toolMessage, err := bridgeToolResultMessage(index, j, blocks[j], lifecycle)
			if err != nil {
				return nil, err
			}
			out = append(out, toolMessage)
		}
		if toolPrefixLen == len(blocks) {
			return out, nil
		}
		if lifecycle.hasPending() {
			return nil, bridgeAPIError(codeAnthropicBridgeToolLoopInterrupted, fmt.Sprintf("messages[%d].content", index), "tool_result prefix must resolve all pending assistant tool_use ids before user text/image content")
		}
		content, err := bridgeContentBlocks(index, blocks[toolPrefixLen:], "user")
		if err != nil {
			return nil, err
		}
		out = append(out, openAIChatMessage{Role: "user", Content: content, Name: msg.Name})
		return out, nil
	}

	if lifecycle.hasPending() {
		return nil, bridgeAPIError(codeAnthropicBridgeToolLoopInterrupted, fmt.Sprintf("messages[%d].content", index), "assistant tool_use must be followed by user tool_result blocks before ordinary user content")
	}
	content, err := bridgeContentBlocks(index, blocks, "user")
	if err != nil {
		return nil, err
	}
	return []openAIChatMessage{{Role: "user", Content: content, Name: msg.Name}}, nil
}

func bridgeToolResultMessage(index, blockIndex int, block anthropicBridgeBlock, lifecycle *anthropicBridgeToolLifecycle) (openAIChatMessage, error) {
	param := fmt.Sprintf("messages[%d].content[%d]", index, blockIndex)
	if err := rejectUnsupportedBlockFields(block, param); err != nil {
		return openAIChatMessage{}, err
	}
	if block.ToolUseID == "" {
		return openAIChatMessage{}, bridgeAPIError(codeAnthropicBridgeToolResultOrphan, param+".tool_use_id", "tool_result missing tool_use_id")
	}
	if _, ok := lifecycle.pending[block.ToolUseID]; !ok {
		return openAIChatMessage{}, bridgeAPIError(codeAnthropicBridgeToolResultOrphan, param+".tool_use_id", "tool_result does not match a pending assistant tool_use")
	}
	delete(lifecycle.pending, block.ToolUseID)
	content, err := bridgeToolResultContent(param+".content", block.Content)
	if err != nil {
		return openAIChatMessage{}, err
	}
	return openAIChatMessage{
		Role:       "tool",
		ToolCallID: block.ToolUseID,
		Content:    content,
	}, nil
}

func bridgeAssistantMessage(index int, msg model.StandardMessage, lifecycle *anthropicBridgeToolLifecycle) ([]openAIChatMessage, error) {
	blocks, ok, err := parseBridgeBlocks(msg.Content)
	if err != nil {
		return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, fmt.Sprintf("messages[%d].content", index), err.Error())
	}
	if !ok {
		content, err := bridgeOrdinaryContent(index, msg.Content, "assistant")
		if err != nil {
			return nil, err
		}
		return []openAIChatMessage{{Role: "assistant", Content: content, Name: msg.Name}}, nil
	}

	var textParts []string
	var toolCalls []model.ToolCall
	for j, block := range blocks {
		param := fmt.Sprintf("messages[%d].content[%d]", index, j)
		if err := rejectUnsupportedBlockFields(block, param); err != nil {
			return nil, err
		}
		switch block.Type {
		case "text":
			if block.Text != "" {
				textParts = append(textParts, block.Text)
			}
		case "tool_use":
			if block.ID == "" {
				return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, param+".id", "tool_use id is required")
			}
			if block.Name == "" {
				return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, param+".name", "tool_use name is required")
			}
			if _, exists := lifecycle.seenToolUseIDs[block.ID]; exists {
				return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, param+".id", "duplicate tool_use id")
			}
			args, err := bridgeToolUseArguments(param+".input", block.Input)
			if err != nil {
				return nil, err
			}
			lifecycle.seenToolUseIDs[block.ID] = struct{}{}
			lifecycle.pending[block.ID] = block.Name
			toolCalls = append(toolCalls, model.ToolCall{
				ID:   block.ID,
				Type: "function",
				Function: model.FunctionCall{
					Name:      block.Name,
					Arguments: args,
				},
			})
		default:
			return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, param, "assistant content block is not supported by anthropic_to_openai_chat: "+block.Type)
		}
	}

	var content any
	if len(textParts) > 0 {
		content = strings.Join(textParts, "\n")
	}
	return []openAIChatMessage{{
		Role:      "assistant",
		Content:   content,
		Name:      msg.Name,
		ToolCalls: toolCalls,
	}}, nil
}

func bridgeOrdinaryContent(index int, raw json.RawMessage, role string) (any, error) {
	if s, ok := rawJSONString(raw); ok {
		return s, nil
	}
	blocks, ok, err := parseBridgeBlocks(raw)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, fmt.Sprintf("messages[%d].content", index), "content must be a string or an array of Anthropic content blocks")
	}
	return bridgeContentBlocks(index, blocks, role)
}

func bridgeContentBlocks(index int, blocks []anthropicBridgeBlock, role string) (any, error) {
	texts := make([]string, 0, len(blocks))
	parts := make([]openAIContentPart, 0, len(blocks))
	needsParts := false
	for j, block := range blocks {
		param := fmt.Sprintf("messages[%d].content[%d]", index, j)
		if err := rejectUnsupportedBlockFields(block, param); err != nil {
			return nil, err
		}
		switch block.Type {
		case "text":
			texts = append(texts, block.Text)
			parts = append(parts, openAIContentPart{Type: "text", Text: block.Text})
		case "image":
			if role != "user" {
				return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, param, "image blocks are only supported on user messages")
			}
			url, err := bridgeImageURL(param+".source", block.Source)
			if err != nil {
				return nil, err
			}
			needsParts = true
			parts = append(parts, openAIContentPart{Type: "image_url", ImageURL: &model.ImageURLDetail{URL: url}})
		case "image_url":
			if role != "user" {
				return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, param, "image_url blocks are only supported on user messages")
			}
			if block.ImageURL == nil || block.ImageURL.URL == "" {
				return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, param+".image_url", "image_url.url is required")
			}
			needsParts = true
			parts = append(parts, openAIContentPart{Type: "image_url", ImageURL: block.ImageURL})
		default:
			return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, param, "content block is not supported by anthropic_to_openai_chat: "+block.Type)
		}
	}
	if needsParts {
		return parts, nil
	}
	return strings.Join(texts, "\n"), nil
}

func bridgeImageURL(param string, source *anthropicImageSource) (string, error) {
	if source == nil {
		return "", bridgeAPIError(codeUnsupportedAnthropicBridgeField, param, "image source is required")
	}
	switch source.Type {
	case "url":
		if source.URL == "" {
			return "", bridgeAPIError(codeUnsupportedAnthropicBridgeField, param+".url", "image source url is required")
		}
		return source.URL, nil
	case "base64":
		if source.MediaType == "" || source.Data == "" {
			return "", bridgeAPIError(codeUnsupportedAnthropicBridgeField, param, "base64 image source requires media_type and data")
		}
		return "data:" + source.MediaType + ";base64," + source.Data, nil
	default:
		return "", bridgeAPIError(codeUnsupportedAnthropicBridgeField, param+".type", "unsupported Anthropic image source type: "+source.Type)
	}
}

func bridgeToolUseArguments(param string, raw json.RawMessage) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "{}", nil
	}
	if !json.Valid(raw) {
		return "", bridgeAPIError(codeUnsupportedAnthropicBridgeField, param, "tool_use input must be valid JSON")
	}
	if strings.HasPrefix(trimmed, "{") {
		return trimmed, nil
	}
	return "", bridgeAPIError(codeUnsupportedAnthropicBridgeField, param, "tool_use input must be a JSON object")
}

func bridgeToolResultContent(param string, raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	if s, ok := rawJSONString(raw); ok {
		return s, nil
	}
	blocks, ok, err := parseBridgeBlocks(raw)
	if err != nil {
		return "", bridgeAPIError(codeUnsupportedAnthropicBridgeField, param, err.Error())
	}
	if ok {
		texts := make([]string, 0, len(blocks))
		for j, block := range blocks {
			blockParam := fmt.Sprintf("%s[%d]", param, j)
			if err := rejectUnsupportedBlockFields(block, blockParam); err != nil {
				return "", err
			}
			if block.Type != "text" {
				return "", bridgeAPIError(codeUnsupportedAnthropicBridgeField, blockParam, "tool_result content only supports text blocks")
			}
			texts = append(texts, block.Text)
		}
		return strings.Join(texts, "\n"), nil
	}
	return string(raw), nil
}

func bridgeTools(tools []model.StandardTool) ([]model.StandardTool, error) {
	if len(tools) == 0 {
		return nil, nil
	}
	out := make([]model.StandardTool, 0, len(tools))
	for i, tool := range tools {
		if !tool.IsFunction() {
			return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, fmt.Sprintf("tools[%d]", i), "only custom function tools can be mapped to OpenAI Chat")
		}
		if strings.TrimSpace(tool.Function.Name) == "" {
			return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, fmt.Sprintf("tools[%d].name", i), "function tool name is required")
		}
		out = append(out, tool)
	}
	return out, nil
}

func bridgeToolChoice(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var choice struct {
		Type string `json:"type"`
		Name string `json:"name,omitempty"`
	}
	if err := json.Unmarshal(raw, &choice); err != nil {
		return nil, bridgeAPIError(codeUnsupportedToolChoice, "tool_choice", "tool_choice must be an Anthropic tool_choice object")
	}
	switch choice.Type {
	case "auto":
		return json.RawMessage(`"auto"`), nil
	case "any":
		return json.RawMessage(`"required"`), nil
	case "none":
		return json.RawMessage(`"none"`), nil
	case "tool":
		if choice.Name == "" {
			return nil, bridgeAPIError(codeUnsupportedToolChoice, "tool_choice.name", "tool_choice tool name is required")
		}
		out, _ := json.Marshal(map[string]any{
			"type": "function",
			"function": map[string]any{
				"name": choice.Name,
			},
		})
		return out, nil
	default:
		return nil, bridgeAPIError(codeUnsupportedToolChoice, "tool_choice.type", "unsupported Anthropic tool_choice type: "+choice.Type)
	}
}

func bridgeResponseFormat(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var openAI struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &openAI); err == nil && openAI.Type != "" {
		return raw, nil
	}
	var anthropic struct {
		Format *struct {
			Type   string          `json:"type"`
			Schema json.RawMessage `json:"schema,omitempty"`
		} `json:"format,omitempty"`
	}
	if err := json.Unmarshal(raw, &anthropic); err != nil || anthropic.Format == nil {
		return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, "output_config", "output_config cannot be mapped to OpenAI response_format")
	}
	switch anthropic.Format.Type {
	case "text":
		return nil, nil
	case "json_schema":
		out, _ := json.Marshal(map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   "response",
				"schema": anthropic.Format.Schema,
			},
		})
		return out, nil
	default:
		return nil, bridgeAPIError(codeUnsupportedAnthropicBridgeField, "output_config.format.type", "unsupported output_config format: "+anthropic.Format.Type)
	}
}

func bridgeUser(std *model.StandardRequest) (string, error) {
	if std == nil {
		return "", nil
	}
	if len(std.Metadata) == 0 {
		return std.User, nil
	}
	if len(std.Metadata) == 1 {
		if userID, ok := std.Metadata["user_id"]; ok {
			if std.User != "" {
				return std.User, nil
			}
			return userID, nil
		}
	}
	return "", bridgeAPIError(codeUnsupportedAnthropicBridgeField, "metadata", "Anthropic metadata other than user_id cannot be mapped to OpenAI Chat")
}

func parseBridgeBlocks(raw json.RawMessage) ([]anthropicBridgeBlock, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	var blocks []anthropicBridgeBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, false, nil
	}
	if len(blocks) == 0 {
		return nil, false, nil
	}
	return blocks, true, nil
}

func anthropicRawCacheControlFieldPaths(rawBody []byte) []string {
	if len(rawBody) == 0 || !strings.Contains(string(rawBody), `"cache_control"`) {
		return nil
	}
	var req struct {
		System   json.RawMessage `json:"system,omitempty"`
		Messages []struct {
			Content json.RawMessage `json:"content,omitempty"`
		} `json:"messages,omitempty"`
		Tools []json.RawMessage `json:"tools,omitempty"`
	}
	if err := json.Unmarshal(rawBody, &req); err != nil {
		return nil
	}
	var paths []string
	paths = append(paths, cacheControlBlockFieldPaths(req.System, "$.system")...)
	for i, msg := range req.Messages {
		paths = append(paths, cacheControlBlockFieldPaths(msg.Content, fmt.Sprintf("$.messages[%d].content", i))...)
	}
	for i, rawTool := range req.Tools {
		if rawHasCacheControl(rawTool) {
			paths = append(paths, fmt.Sprintf("$.tools[%d].cache_control", i))
		}
	}
	return paths
}

func anthropicStandardCacheControlFieldPaths(std *model.StandardRequest) []string {
	if std == nil {
		return nil
	}
	var paths []string
	for i, msg := range std.Messages {
		paths = append(paths, cacheControlBlockFieldPaths(msg.Content, fmt.Sprintf("$.messages[%d].content", i))...)
	}
	for i, tool := range std.Tools {
		if len(tool.AnthropicCacheControl) > 0 {
			paths = append(paths, fmt.Sprintf("$.tools[%d].cache_control", i))
		}
	}
	return paths
}

func cacheControlBlockFieldPaths(raw json.RawMessage, prefix string) []string {
	if len(raw) == 0 {
		return nil
	}
	var blocks []struct {
		CacheControl json.RawMessage `json:"cache_control,omitempty"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil
	}
	paths := make([]string, 0, len(blocks))
	for i, block := range blocks {
		if len(block.CacheControl) > 0 {
			paths = append(paths, fmt.Sprintf("%s[%d].cache_control", prefix, i))
		}
	}
	return paths
}

func rawHasCacheControl(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var head struct {
		CacheControl json.RawMessage `json:"cache_control,omitempty"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return false
	}
	return len(head.CacheControl) > 0
}

func rejectUnsupportedBlockFields(block anthropicBridgeBlock, param string) error {
	if len(block.Citations) > 0 {
		return bridgeAPIError(codeUnsupportedAnthropicBridgeField, param+".citations", "citations are not supported by anthropic_to_openai_chat")
	}
	if block.Signature != "" {
		return bridgeAPIError(codeUnsupportedAnthropicBridgeField, param+".signature", "thinking signatures are not supported by anthropic_to_openai_chat")
	}
	switch block.Type {
	case "thinking", "redacted_thinking":
		return bridgeAPIError(codeUnsupportedAnthropicBridgeField, param, "thinking blocks are not supported by anthropic_to_openai_chat")
	}
	return nil
}

func rawJSONString(raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

func bridgeAPIError(code, param, message string) *model.APIError {
	message = strings.TrimSpace(message)
	if message == "" {
		message = code
	} else if !strings.Contains(message, code) {
		message = code + ": " + message
	}
	return &model.APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       code,
		Message:    message,
		Param:      param,
	}
}
