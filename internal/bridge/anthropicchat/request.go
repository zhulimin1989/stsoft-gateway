package anthropicchat

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/tokenplatform/gateway/internal/bridge/bridgeutil/diagnostics"
	"github.com/tokenplatform/gateway/internal/bridge/bridgeutil/rawjson"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/capabilityspec"
	wireanthropic "github.com/tokenplatform/gateway/internal/wire/anthropic"
)

const (
	codeUnsupportedAnthropicBridgeField    = "unsupported_anthropic_bridge_field"
	codeAnthropicBridgeToolResultOrphan    = "anthropic_bridge_tool_result_orphan"
	codeAnthropicBridgeToolLoopInterrupted = "anthropic_bridge_tool_loop_interrupted"
	codeUnsupportedToolChoice              = "unsupported_tool_choice"
	codeCrossProtocolContentNotAllowed     = "cross_protocol_content_not_allowed"
	codeMissingParam                       = "missing_param"
	codeInvalidRequest                     = "invalid_request"
)

var highRiskAnthropicTopLevelFields = []string{
	"mcp_servers",
	"service_tier",
	"container",
	"context_management",
}

type Options struct {
	UpstreamModel           string
	RequestFieldDisposition map[string]string
	RequestParamPolicy      map[string]capabilityprofile.RequestParamPolicy
	CompatibilityMode       *capabilityprofile.CompatibilityMode
}

type Meta struct {
	Stream        bool     `json:"stream,omitempty"`
	StopSequences []string `json:"stop_sequences,omitempty"`
}

type Error struct {
	HTTPStatus int
	Type       string
	Code       string
	Message    string
	Param      string
}

func (e *Error) Error() string {
	return fmt.Sprintf("[%s] %s: %s", e.Type, e.Code, e.Message)
}

type chatRequest struct {
	Model               string          `json:"model"`
	Messages            []chatMessage   `json:"messages"`
	MaxCompletionTokens int             `json:"max_completion_tokens,omitempty"`
	Temperature         *float64        `json:"temperature,omitempty"`
	TopP                *float64        `json:"top_p,omitempty"`
	Stream              bool            `json:"stream,omitempty"`
	StreamOptions       json.RawMessage `json:"stream_options,omitempty"`
	Stop                []string        `json:"stop,omitempty"`
	Tools               []chatTool      `json:"tools,omitempty"`
	ToolChoice          json.RawMessage `json:"tool_choice,omitempty"`
	ResponseFormat      json.RawMessage `json:"response_format,omitempty"`
	User                string          `json:"user,omitempty"`
	PromptCacheKey      string          `json:"prompt_cache_key,omitempty"`
}

type chatMessage struct {
	Role       string     `json:"role"`
	Content    any        `json:"content"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type chatPart struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	ImageURL *imageURLDetail `json:"image_url,omitempty"`
}

type imageURLDetail struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type chatTool struct {
	Type     string       `json:"type"`
	Function toolFunction `json:"function"`
}

type toolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type toolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function functionCall `json:"function"`
}

type functionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type anthropicBlock struct {
	Type         string                `json:"type"`
	Text         string                `json:"text,omitempty"`
	ID           string                `json:"id,omitempty"`
	Name         string                `json:"name,omitempty"`
	Input        json.RawMessage       `json:"input,omitempty"`
	ToolUseID    string                `json:"tool_use_id,omitempty"`
	Content      json.RawMessage       `json:"content,omitempty"`
	Source       *anthropicImageSource `json:"source,omitempty"`
	ImageURL     *imageURLDetail       `json:"image_url,omitempty"`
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

type toolLifecycle struct {
	pending        map[string]string
	seenToolUseIDs map[string]struct{}
}

func TranslateRequest(raw []byte, opts Options) (chatBody []byte, meta Meta, decisions []diagnostics.Decision, err error) {
	req, err := wireanthropic.Decode(raw)
	if err != nil {
		return nil, meta, decisions, bridgeError(codeInvalidRequest, "", "request body is not valid JSON")
	}
	if err := validateRequired(req, &decisions); err != nil {
		return nil, meta, decisions, err
	}
	if err := rejectUnsupportedTopLevel(req, &decisions); err != nil {
		return nil, meta, decisions, err
	}

	lifecycle := newToolLifecycle()
	messages := make([]chatMessage, 0, len(req.Messages)+1)
	if len(req.System) > 0 {
		content, err := bridgeSystemContent("$.system", req.System, &decisions)
		if err != nil {
			return nil, meta, decisions, err
		}
		messages = append(messages, chatMessage{Role: "system", Content: content})
	}
	for i, msg := range req.Messages {
		converted, err := convertMessage(i, msg, lifecycle, &decisions)
		if err != nil {
			return nil, meta, decisions, err
		}
		messages = append(messages, converted...)
	}
	if lifecycle.hasPending() {
		diagnostics.Add(&decisions, "$.messages", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return nil, meta, decisions, bridgeError(codeUnsupportedAnthropicBridgeField, "messages", "assistant tool_use without matching tool_result cannot be forwarded to OpenAI Chat")
	}

	tools, err := bridgeTools(req.Tools, &decisions)
	if err != nil {
		return nil, meta, decisions, err
	}
	toolChoice, err := bridgeToolChoice(req.ToolChoice, &decisions)
	if err != nil {
		return nil, meta, decisions, err
	}
	responseFormat, err := bridgeResponseFormat(req.OutputConfig, &decisions)
	if err != nil {
		return nil, meta, decisions, err
	}
	user, err := bridgeUser(req.Metadata, &decisions)
	if err != nil {
		return nil, meta, decisions, err
	}
	promptCacheKey, err := bridgePromptCacheKey(req.RawFields, &decisions)
	if err != nil {
		return nil, meta, decisions, err
	}

	stream := req.Stream != nil && *req.Stream
	out := chatRequest{
		Model:               upstreamModel(req.Model, opts),
		Messages:            messages,
		MaxCompletionTokens: req.MaxTokens,
		Temperature:         req.Temperature,
		TopP:                req.TopP,
		Stream:              stream,
		Stop:                append([]string(nil), req.StopSequences...),
		Tools:               tools,
		ToolChoice:          toolChoice,
		ResponseFormat:      responseFormat,
		User:                user,
		PromptCacheKey:      promptCacheKey,
	}
	if stream {
		out.StreamOptions = json.RawMessage(`{"include_usage":true}`)
		diagnostics.Add(&decisions, "$.stream_options.include_usage", diagnostics.ActionSerialize, "stream_usage_required")
	}
	if err := applyRequestParamPolicy(&out, opts, &decisions); err != nil {
		return nil, meta, decisions, err
	}
	body, err := json.Marshal(out)
	if err != nil {
		return nil, meta, decisions, err
	}
	meta = Meta{Stream: stream, StopSequences: append([]string(nil), req.StopSequences...)}
	return body, meta, decisions, nil
}

func validateRequired(req wireanthropic.Request, decisions *[]diagnostics.Decision) error {
	if strings.TrimSpace(req.Model) == "" {
		diagnostics.Add(decisions, "$.model", diagnostics.ActionReject, codeMissingParam)
		return bridgeError(codeMissingParam, "model", "model is required")
	}
	if req.MaxTokens <= 0 {
		diagnostics.Add(decisions, "$.max_tokens", diagnostics.ActionReject, codeMissingParam)
		return bridgeError(codeMissingParam, "max_tokens", "max_tokens is required")
	}
	if len(req.Messages) == 0 {
		diagnostics.Add(decisions, "$.messages", diagnostics.ActionReject, codeMissingParam)
		return bridgeError(codeMissingParam, "messages", "messages is required")
	}
	return nil
}

func rejectUnsupportedTopLevel(req wireanthropic.Request, decisions *[]diagnostics.Decision) error {
	for _, field := range highRiskAnthropicTopLevelFields {
		if _, ok := req.RawFields[field]; ok {
			diagnostics.Add(decisions, "$."+field, diagnostics.ActionReject, codeCrossProtocolContentNotAllowed)
			return bridgeError(codeCrossProtocolContentNotAllowed, field, "Anthropic top-level field "+field+" cannot be safely mapped by anthropic_to_openai_chat")
		}
	}
	rejects := []string{
		"stream_options",
		"reasoning",
		"thinking_budget",
		"safety_settings",
		"gemini_native_tools",
		"tags",
	}
	if len(req.Thinking) > 0 {
		diagnostics.Add(decisions, "$.thinking", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return bridgeError(codeUnsupportedAnthropicBridgeField, "thinking", "Anthropic thinking is not supported by anthropic_to_openai_chat")
	}
	if req.TopK != nil {
		diagnostics.Add(decisions, "$.top_k", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return bridgeError(codeUnsupportedAnthropicBridgeField, "top_k", "Anthropic top_k has no OpenAI Chat equivalent")
	}
	for _, field := range rejects {
		if _, ok := req.RawFields[field]; ok {
			diagnostics.Add(decisions, "$."+field, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
			return bridgeError(codeUnsupportedAnthropicBridgeField, field, field+" cannot be safely mapped from Anthropic Messages to OpenAI Chat")
		}
	}
	return nil
}

func upstreamModel(model string, opts Options) string {
	if opts.UpstreamModel != "" {
		return opts.UpstreamModel
	}
	return model
}

func newToolLifecycle() *toolLifecycle {
	return &toolLifecycle{
		pending:        map[string]string{},
		seenToolUseIDs: map[string]struct{}{},
	}
}

func (l *toolLifecycle) hasPending() bool {
	return l != nil && len(l.pending) > 0
}

func convertMessage(index int, msg wireanthropic.Message, lifecycle *toolLifecycle, decisions *[]diagnostics.Decision) ([]chatMessage, error) {
	if lifecycle.hasPending() && msg.Role != "user" {
		path := fmt.Sprintf("$.messages[%d].role", index)
		diagnostics.Add(decisions, path, diagnostics.ActionReject, codeAnthropicBridgeToolLoopInterrupted)
		return nil, bridgeError(codeAnthropicBridgeToolLoopInterrupted, strings.TrimPrefix(path, "$."), "assistant tool_use must be followed immediately by user tool_result blocks before any other message")
	}
	switch msg.Role {
	case "system":
		content, err := bridgeSystemContent(fmt.Sprintf("$.messages[%d].content", index), msg.Content, decisions)
		if err != nil {
			return nil, err
		}
		return []chatMessage{{Role: "system", Content: content}}, nil
	case "user":
		return bridgeUserMessage(index, msg.Content, lifecycle, decisions)
	case "assistant":
		return bridgeAssistantMessage(index, msg.Content, lifecycle, decisions)
	default:
		path := fmt.Sprintf("$.messages[%d].role", index)
		diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), "unsupported Anthropic bridge role: "+msg.Role)
	}
}

func bridgeSystemContent(path string, raw json.RawMessage, decisions *[]diagnostics.Decision) (string, error) {
	if s, ok := rawjson.String(raw); ok {
		return s, nil
	}
	blocks, ok, err := parseBlocks(raw)
	if err != nil {
		return "", bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), err.Error())
	}
	if !ok {
		diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return "", bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), "content must be a string or an array of Anthropic content blocks")
	}
	texts := make([]string, 0, len(blocks))
	for j, block := range blocks {
		blockPath := fmt.Sprintf("%s[%d]", path, j)
		recordCacheControl(block.CacheControl, blockPath, decisions)
		if err := rejectUnsupportedBlockFields(block, blockPath, decisions); err != nil {
			return "", err
		}
		if block.Type != "text" {
			diagnostics.Add(decisions, blockPath, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
			return "", bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(blockPath, "$."), "system content only supports text blocks")
		}
		texts = append(texts, block.Text)
	}
	return strings.Join(texts, "\n"), nil
}

func bridgeUserMessage(index int, raw json.RawMessage, lifecycle *toolLifecycle, decisions *[]diagnostics.Decision) ([]chatMessage, error) {
	path := fmt.Sprintf("$.messages[%d].content", index)
	blocks, ok, err := parseBlocks(raw)
	if err != nil {
		return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), err.Error())
	}
	if !ok {
		if lifecycle.hasPending() {
			diagnostics.Add(decisions, path, diagnostics.ActionReject, codeAnthropicBridgeToolLoopInterrupted)
			return nil, bridgeError(codeAnthropicBridgeToolLoopInterrupted, strings.TrimPrefix(path, "$."), "assistant tool_use must be followed by a user message containing only tool_result blocks")
		}
		content, err := bridgeOrdinaryContent(index, raw, "user", decisions)
		if err != nil {
			return nil, err
		}
		return []chatMessage{{Role: "user", Content: content}}, nil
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
			blockPath := fmt.Sprintf("$.messages[%d].content[%d]", index, j)
			diagnostics.Add(decisions, blockPath, diagnostics.ActionReject, code)
			return nil, bridgeError(code, strings.TrimPrefix(blockPath, "$."), "tool_result blocks must form the prefix of a user content array")
		}
	}
	if toolPrefixLen > 0 {
		out := make([]chatMessage, 0, toolPrefixLen+1)
		for j := 0; j < toolPrefixLen; j++ {
			toolMessage, err := bridgeToolResultMessage(index, j, blocks[j], lifecycle, decisions)
			if err != nil {
				return nil, err
			}
			out = append(out, toolMessage)
		}
		if toolPrefixLen == len(blocks) {
			return out, nil
		}
		if lifecycle.hasPending() {
			diagnostics.Add(decisions, path, diagnostics.ActionReject, codeAnthropicBridgeToolLoopInterrupted)
			return nil, bridgeError(codeAnthropicBridgeToolLoopInterrupted, strings.TrimPrefix(path, "$."), "tool_result prefix must resolve all pending assistant tool_use ids before user text/image content")
		}
		content, err := bridgeContentBlocks(index, blocks[toolPrefixLen:], "user", toolPrefixLen, decisions)
		if err != nil {
			return nil, err
		}
		out = append(out, chatMessage{Role: "user", Content: content})
		return out, nil
	}

	if lifecycle.hasPending() {
		diagnostics.Add(decisions, path, diagnostics.ActionReject, codeAnthropicBridgeToolLoopInterrupted)
		return nil, bridgeError(codeAnthropicBridgeToolLoopInterrupted, strings.TrimPrefix(path, "$."), "assistant tool_use must be followed by user tool_result blocks before ordinary user content")
	}
	content, err := bridgeContentBlocks(index, blocks, "user", 0, decisions)
	if err != nil {
		return nil, err
	}
	return []chatMessage{{Role: "user", Content: content}}, nil
}

func bridgeToolResultMessage(index, blockIndex int, block anthropicBlock, lifecycle *toolLifecycle, decisions *[]diagnostics.Decision) (chatMessage, error) {
	path := fmt.Sprintf("$.messages[%d].content[%d]", index, blockIndex)
	recordCacheControl(block.CacheControl, path, decisions)
	if err := rejectUnsupportedBlockFields(block, path, decisions); err != nil {
		return chatMessage{}, err
	}
	if block.ToolUseID == "" {
		diagnostics.Add(decisions, path+".tool_use_id", diagnostics.ActionReject, codeAnthropicBridgeToolResultOrphan)
		return chatMessage{}, bridgeError(codeAnthropicBridgeToolResultOrphan, strings.TrimPrefix(path+".tool_use_id", "$."), "tool_result missing tool_use_id")
	}
	if _, ok := lifecycle.pending[block.ToolUseID]; !ok {
		diagnostics.Add(decisions, path+".tool_use_id", diagnostics.ActionReject, codeAnthropicBridgeToolResultOrphan)
		return chatMessage{}, bridgeError(codeAnthropicBridgeToolResultOrphan, strings.TrimPrefix(path+".tool_use_id", "$."), "tool_result does not match a pending assistant tool_use")
	}
	delete(lifecycle.pending, block.ToolUseID)
	content, err := bridgeToolResultContent(path+".content", block.Content, decisions)
	if err != nil {
		return chatMessage{}, err
	}
	return chatMessage{Role: "tool", ToolCallID: block.ToolUseID, Content: content}, nil
}

func bridgeAssistantMessage(index int, raw json.RawMessage, lifecycle *toolLifecycle, decisions *[]diagnostics.Decision) ([]chatMessage, error) {
	path := fmt.Sprintf("$.messages[%d].content", index)
	blocks, ok, err := parseBlocks(raw)
	if err != nil {
		return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), err.Error())
	}
	if !ok {
		content, err := bridgeOrdinaryContent(index, raw, "assistant", decisions)
		if err != nil {
			return nil, err
		}
		return []chatMessage{{Role: "assistant", Content: content}}, nil
	}

	var textParts []string
	var toolCalls []toolCall
	for j, block := range blocks {
		blockPath := fmt.Sprintf("$.messages[%d].content[%d]", index, j)
		recordCacheControl(block.CacheControl, blockPath, decisions)
		if err := rejectUnsupportedBlockFields(block, blockPath, decisions); err != nil {
			return nil, err
		}
		switch block.Type {
		case "text":
			if block.Text != "" {
				textParts = append(textParts, block.Text)
			}
		case "tool_use":
			if block.ID == "" {
				diagnostics.Add(decisions, blockPath+".id", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
				return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(blockPath+".id", "$."), "tool_use id is required")
			}
			if block.Name == "" {
				diagnostics.Add(decisions, blockPath+".name", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
				return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(blockPath+".name", "$."), "tool_use name is required")
			}
			if _, exists := lifecycle.seenToolUseIDs[block.ID]; exists {
				diagnostics.Add(decisions, blockPath+".id", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
				return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(blockPath+".id", "$."), "duplicate tool_use id")
			}
			args, err := bridgeToolUseArguments(blockPath+".input", block.Input, decisions)
			if err != nil {
				return nil, err
			}
			lifecycle.seenToolUseIDs[block.ID] = struct{}{}
			lifecycle.pending[block.ID] = block.Name
			toolCalls = append(toolCalls, toolCall{
				ID:   block.ID,
				Type: "function",
				Function: functionCall{
					Name:      block.Name,
					Arguments: args,
				},
			})
		default:
			diagnostics.Add(decisions, blockPath, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
			return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(blockPath, "$."), "assistant content block is not supported by anthropic_to_openai_chat: "+block.Type)
		}
	}

	var content any
	if len(textParts) > 0 {
		content = strings.Join(textParts, "\n")
	}
	return []chatMessage{{Role: "assistant", Content: content, ToolCalls: toolCalls}}, nil
}

func bridgeOrdinaryContent(index int, raw json.RawMessage, role string, decisions *[]diagnostics.Decision) (any, error) {
	if s, ok := rawjson.String(raw); ok {
		return s, nil
	}
	blocks, ok, err := parseBlocks(raw)
	if err != nil {
		return nil, err
	}
	if !ok {
		path := fmt.Sprintf("$.messages[%d].content", index)
		diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), "content must be a string or an array of Anthropic content blocks")
	}
	return bridgeContentBlocks(index, blocks, role, 0, decisions)
}

func bridgeContentBlocks(index int, blocks []anthropicBlock, role string, offset int, decisions *[]diagnostics.Decision) (any, error) {
	texts := make([]string, 0, len(blocks))
	parts := make([]chatPart, 0, len(blocks))
	needsParts := false
	for j, block := range blocks {
		originalIndex := j + offset
		path := fmt.Sprintf("$.messages[%d].content[%d]", index, originalIndex)
		recordCacheControl(block.CacheControl, path, decisions)
		if err := rejectUnsupportedBlockFields(block, path, decisions); err != nil {
			return nil, err
		}
		switch block.Type {
		case "text":
			texts = append(texts, block.Text)
			parts = append(parts, chatPart{Type: "text", Text: block.Text})
		case "image":
			if role != "user" {
				diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
				return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), "image blocks are only supported on user messages")
			}
			url, err := bridgeImageURL(path+".source", block.Source, decisions)
			if err != nil {
				return nil, err
			}
			needsParts = true
			parts = append(parts, chatPart{Type: "image_url", ImageURL: &imageURLDetail{URL: url}})
		case "image_url":
			if role != "user" {
				diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
				return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), "image_url blocks are only supported on user messages")
			}
			if block.ImageURL == nil || block.ImageURL.URL == "" {
				diagnostics.Add(decisions, path+".image_url", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
				return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path+".image_url", "$."), "image_url.url is required")
			}
			needsParts = true
			parts = append(parts, chatPart{Type: "image_url", ImageURL: block.ImageURL})
		default:
			diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
			return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), "content block is not supported by anthropic_to_openai_chat: "+block.Type)
		}
	}
	if needsParts {
		return parts, nil
	}
	return strings.Join(texts, "\n"), nil
}

func bridgeImageURL(path string, source *anthropicImageSource, decisions *[]diagnostics.Decision) (string, error) {
	if source == nil {
		diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return "", bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), "image source is required")
	}
	switch source.Type {
	case "url":
		if source.URL == "" {
			diagnostics.Add(decisions, path+".url", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
			return "", bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path+".url", "$."), "image source url is required")
		}
		return source.URL, nil
	case "base64":
		if source.MediaType == "" || source.Data == "" {
			diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
			return "", bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), "base64 image source requires media_type and data")
		}
		return "data:" + source.MediaType + ";base64," + source.Data, nil
	default:
		diagnostics.Add(decisions, path+".type", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return "", bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path+".type", "$."), "unsupported Anthropic image source type: "+source.Type)
	}
}

func bridgeToolUseArguments(path string, raw json.RawMessage, decisions *[]diagnostics.Decision) (string, error) {
	trimmed := rawjson.TrimmedString(raw)
	if trimmed == "" || trimmed == "null" {
		diagnostics.Add(decisions, path, diagnostics.ActionSerialize, "tool_use_input_arguments")
		return "{}", nil
	}
	if !json.Valid(raw) {
		diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return "", bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), "tool_use input must be valid JSON")
	}
	if strings.HasPrefix(trimmed, "{") {
		diagnostics.Add(decisions, path, diagnostics.ActionSerialize, "tool_use_input_arguments")
		return trimmed, nil
	}
	diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
	return "", bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), "tool_use input must be a JSON object")
}

func bridgeToolResultContent(path string, raw json.RawMessage, decisions *[]diagnostics.Decision) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	if s, ok := rawjson.String(raw); ok {
		return s, nil
	}
	blocks, ok, err := parseBlocks(raw)
	if err != nil {
		return "", bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), err.Error())
	}
	if ok {
		texts := make([]string, 0, len(blocks))
		for j, block := range blocks {
			blockPath := fmt.Sprintf("%s[%d]", path, j)
			recordCacheControl(block.CacheControl, blockPath, decisions)
			if err := rejectUnsupportedBlockFields(block, blockPath, decisions); err != nil {
				return "", err
			}
			if block.Type != "text" {
				diagnostics.Add(decisions, blockPath, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
				return "", bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(blockPath, "$."), "tool_result content only supports text blocks")
			}
			texts = append(texts, block.Text)
		}
		return strings.Join(texts, "\n"), nil
	}
	return string(raw), nil
}

func bridgeTools(rawTools []json.RawMessage, decisions *[]diagnostics.Decision) ([]chatTool, error) {
	if len(rawTools) == 0 {
		return nil, nil
	}
	out := make([]chatTool, 0, len(rawTools))
	for i, rawTool := range rawTools {
		path := fmt.Sprintf("$.tools[%d]", i)
		var head struct {
			Type         string          `json:"type"`
			Name         string          `json:"name"`
			Description  string          `json:"description,omitempty"`
			InputSchema  json.RawMessage `json:"input_schema,omitempty"`
			Function     *toolFunction   `json:"function,omitempty"`
			CacheControl json.RawMessage `json:"cache_control,omitempty"`
		}
		if err := json.Unmarshal(rawTool, &head); err != nil {
			diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
			return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), "tool is not valid JSON")
		}
		recordCacheControl(head.CacheControl, path, decisions)
		if head.Type == "function" {
			if head.Function == nil {
				diagnostics.Add(decisions, path+".function", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
				return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path+".function", "$."), "tools[].function is required when tools[].type is function")
			}
			if strings.TrimSpace(head.Function.Name) == "" {
				diagnostics.Add(decisions, path+".function.name", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
				return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path+".function.name", "$."), "function tool name is required")
			}
			out = append(out, chatTool{Type: "function", Function: *head.Function})
			continue
		}
		if head.Type != "" {
			diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
			return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), "only custom function tools can be mapped to OpenAI Chat")
		}
		if strings.TrimSpace(head.Name) == "" {
			diagnostics.Add(decisions, path+".name", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
			return nil, bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path+".name", "$."), "function tool name is required")
		}
		out = append(out, chatTool{
			Type: "function",
			Function: toolFunction{
				Name:        head.Name,
				Description: head.Description,
				Parameters:  rawjson.Clone(head.InputSchema),
			},
		})
	}
	return out, nil
}

func bridgeToolChoice(raw json.RawMessage, decisions *[]diagnostics.Decision) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var choice struct {
		Type string `json:"type"`
		Name string `json:"name,omitempty"`
	}
	if err := json.Unmarshal(raw, &choice); err != nil {
		diagnostics.Add(decisions, "$.tool_choice", diagnostics.ActionReject, codeUnsupportedToolChoice)
		return nil, bridgeError(codeUnsupportedToolChoice, "tool_choice", "tool_choice must be an Anthropic tool_choice object")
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
			diagnostics.Add(decisions, "$.tool_choice.name", diagnostics.ActionReject, codeUnsupportedToolChoice)
			return nil, bridgeError(codeUnsupportedToolChoice, "tool_choice.name", "tool_choice tool name is required")
		}
		out, _ := json.Marshal(map[string]any{
			"type": "function",
			"function": map[string]any{
				"name": choice.Name,
			},
		})
		return out, nil
	default:
		diagnostics.Add(decisions, "$.tool_choice.type", diagnostics.ActionReject, codeUnsupportedToolChoice)
		return nil, bridgeError(codeUnsupportedToolChoice, "tool_choice.type", "unsupported Anthropic tool_choice type: "+choice.Type)
	}
}

func bridgeResponseFormat(raw json.RawMessage, decisions *[]diagnostics.Decision) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var openAI struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &openAI); err == nil && openAI.Type != "" {
		return rawjson.Clone(raw), nil
	}
	var anthropic struct {
		Format *struct {
			Type   string          `json:"type"`
			Schema json.RawMessage `json:"schema,omitempty"`
		} `json:"format,omitempty"`
	}
	if err := json.Unmarshal(raw, &anthropic); err != nil || anthropic.Format == nil {
		diagnostics.Add(decisions, "$.output_config", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return nil, bridgeError(codeUnsupportedAnthropicBridgeField, "output_config", "output_config cannot be mapped to OpenAI response_format")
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
		diagnostics.Add(decisions, "$.output_config.format.type", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return nil, bridgeError(codeUnsupportedAnthropicBridgeField, "output_config.format.type", "unsupported output_config format: "+anthropic.Format.Type)
	}
}

func bridgeUser(metadata map[string]json.RawMessage, decisions *[]diagnostics.Decision) (string, error) {
	if len(metadata) == 0 {
		return "", nil
	}
	if len(metadata) == 1 {
		if rawUser, ok := metadata["user_id"]; ok {
			userID, ok := rawjson.String(rawUser)
			if !ok {
				diagnostics.Add(decisions, "$.metadata.user_id", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
				return "", bridgeError(codeUnsupportedAnthropicBridgeField, "metadata.user_id", "metadata.user_id must be a string")
			}
			return userID, nil
		}
	}
	diagnostics.Add(decisions, "$.metadata", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
	return "", bridgeError(codeUnsupportedAnthropicBridgeField, "metadata", "Anthropic metadata other than user_id cannot be mapped to OpenAI Chat")
}

// bridgePromptCacheKey carries a caller-supplied top-level prompt_cache_key
// through to OpenAI Chat unchanged. Anthropic Messages has no such field, but
// OpenAI-compatible upstreams with session-scoped prefix caching (Tencent
// TokenHub/ADP) only cache precisely when it is present, so dropping it here
// silently caps the hit rate. Passthrough only: absent stays absent.
func bridgePromptCacheKey(fields map[string]json.RawMessage, decisions *[]diagnostics.Decision) (string, error) {
	raw, ok := fields["prompt_cache_key"]
	if !ok {
		return "", nil
	}
	key, ok := rawjson.String(raw)
	if !ok {
		diagnostics.Add(decisions, "$.prompt_cache_key", diagnostics.ActionReject, codeInvalidRequest)
		return "", bridgeError(codeInvalidRequest, "prompt_cache_key", "prompt_cache_key must be a string")
	}
	return key, nil
}

func parseBlocks(raw json.RawMessage) ([]anthropicBlock, bool, error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	var blocks []anthropicBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, false, nil
	}
	if len(blocks) == 0 {
		return nil, false, nil
	}
	return blocks, true, nil
}

func recordCacheControl(raw json.RawMessage, path string, decisions *[]diagnostics.Decision) {
	if len(raw) > 0 {
		diagnostics.Add(decisions, path+".cache_control", diagnostics.ActionStrip, "cache_control_hint_not_forwarded")
	}
}

func rejectUnsupportedBlockFields(block anthropicBlock, path string, decisions *[]diagnostics.Decision) error {
	if len(block.Citations) > 0 {
		diagnostics.Add(decisions, path+".citations", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path+".citations", "$."), "citations are not supported by anthropic_to_openai_chat")
	}
	if block.Signature != "" {
		diagnostics.Add(decisions, path+".signature", diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path+".signature", "$."), "thinking signatures are not supported by anthropic_to_openai_chat")
	}
	switch block.Type {
	case "thinking", "redacted_thinking":
		diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedAnthropicBridgeField)
		return bridgeError(codeUnsupportedAnthropicBridgeField, strings.TrimPrefix(path, "$."), "thinking blocks are not supported by anthropic_to_openai_chat")
	}
	return nil
}

func applyRequestParamPolicy(out *chatRequest, opts Options, decisions *[]diagnostics.Decision) error {
	if out == nil || len(opts.RequestParamPolicy) == 0 {
		return nil
	}
	for param, policy := range opts.RequestParamPolicy {
		current, present := chatParamValue(out, param)
		if !present {
			continue
		}
		action := policy.OnMismatch
		if policy.FixedValue != "" && current == policy.FixedValue {
			action = policy.OnEqual
		}
		if action == "" {
			action = capabilityprofile.ParamPolicyActionPreserve
		}
		switch action {
		case capabilityprofile.ParamPolicyActionPreserve:
			continue
		case capabilityprofile.ParamPolicyActionOmit, capabilityprofile.ParamPolicyActionOmitWithWarning:
			if err := ensureCompatibilityActionAllowed(action, param, opts); err != nil {
				diagnostics.Add(decisions, "$."+param, diagnostics.ActionReject, "request_param_policy_compatibility_disabled")
				return err
			}
			omitChatParam(out, param)
			diagnostics.Add(decisions, "$."+param, diagnostics.ActionDrop, "request_param_policy")
		case capabilityprofile.ParamPolicyActionNormalize, capabilityprofile.ParamPolicyActionNormalizeWithWarning:
			if err := ensureCompatibilityActionAllowed(action, param, opts); err != nil {
				diagnostics.Add(decisions, "$."+param, diagnostics.ActionReject, "request_param_policy_compatibility_disabled")
				return err
			}
			if err := normalizeChatParam(out, param, policy.FixedValue); err != nil {
				return err
			}
			diagnostics.Add(decisions, "$."+param, diagnostics.ActionClamp, "request_param_policy")
		case capabilityprofile.ParamPolicyActionReject:
			diagnostics.Add(decisions, "$."+param, diagnostics.ActionReject, "request_param_policy")
			return bridgeError("unsupported_param", param, "unsupported parameter")
		}
	}
	return nil
}

func ensureCompatibilityActionAllowed(action, param string, opts Options) error {
	switch action {
	case capabilityprofile.ParamPolicyActionOmitWithWarning, capabilityprofile.ParamPolicyActionNormalizeWithWarning:
		if !capabilityprofile.CompatibilityOpenAIClientDefaultsEnabled(opts.CompatibilityMode) {
			return bridgeError("unsupported_param", param, "unsupported parameter")
		}
	}
	return nil
}

func chatParamValue(out *chatRequest, param string) (string, bool) {
	switch param {
	case capabilityspec.ParamTemperature:
		if out.Temperature == nil {
			return "", false
		}
		return strconv.FormatFloat(*out.Temperature, 'g', -1, 64), true
	case capabilityspec.ParamTopP:
		if out.TopP == nil {
			return "", false
		}
		return strconv.FormatFloat(*out.TopP, 'g', -1, 64), true
	default:
		return "", false
	}
}

func omitChatParam(out *chatRequest, param string) {
	switch param {
	case capabilityspec.ParamTemperature:
		out.Temperature = nil
	case capabilityspec.ParamTopP:
		out.TopP = nil
	}
}

func normalizeChatParam(out *chatRequest, param, fixedValue string) error {
	switch param {
	case capabilityspec.ParamTemperature:
		v, err := strconv.ParseFloat(fixedValue, 64)
		if err != nil {
			return bridgeError(codeUnsupportedAnthropicBridgeField, param, "request_param_policy_normalize invalid fixed value")
		}
		out.Temperature = &v
	case capabilityspec.ParamTopP:
		v, err := strconv.ParseFloat(fixedValue, 64)
		if err != nil {
			return bridgeError(codeUnsupportedAnthropicBridgeField, param, "request_param_policy_normalize invalid fixed value")
		}
		out.TopP = &v
	}
	return nil
}

func bridgeError(code, param, message string) *Error {
	message = strings.TrimSpace(message)
	if message == "" {
		message = code
	} else if !strings.Contains(message, code) {
		message = code + ": " + message
	}
	return &Error{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       code,
		Message:    message,
		Param:      param,
	}
}
