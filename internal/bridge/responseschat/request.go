package responseschat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/tokenplatform/gateway/internal/bridge/bridgeutil/diagnostics"
	"github.com/tokenplatform/gateway/internal/bridge/bridgeutil/rawjson"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/capabilityspec"
	wireresponses "github.com/tokenplatform/gateway/internal/wire/responses"
)

const (
	codeInvalidRequest                        = "invalid_request"
	codeMissingParam                          = "missing_param"
	codeInvalidParam                          = "invalid_param"
	codeUnsupportedResponsesItem              = "unsupported_responses_item_type"
	codeUnsupportedToolChoice                 = "unsupported_tool_choice"
	codeToolAdjacencyViolation                = "tool_adjacency_violation"
	reasonResponsesStateNotForward            = "responses_state_not_forwarded"
	reasonFunctionCallArguments               = "function_call_arguments"
	reasonFunctionCallOutputString            = "function_call_output_stringified"
	reasonReasoningItemNotForwarded           = "reasoning_item_not_forwardable"
	reasonBuiltinToolsDropped                 = "builtin_tools_dropped"
	reasonFunctionCallMissingOutput           = "function_call_output_missing"
	reasonFunctionCallOutputOrphan            = "function_call_output_orphan"
	reasonFunctionCallOutputDup               = "function_call_output_duplicate"
	reasonFunctionCallDuplicate               = "function_call_duplicate"
	reasonMissingOutputPlaceholder            = "function_call_output_missing_placeholder"
	reasonReasoningContentForwarded           = "reasoning_content_forwarded"
	reasonReasoningContentPlaceholderInjected = "reasoning_content_placeholder_injected"

	requestFieldReasoningContent = "reasoning_content"
)

type Options struct {
	UpstreamModel           string
	RequestFieldDisposition map[string]string
	RequestParamPolicy      map[string]capabilityprofile.RequestParamPolicy
	CompatibilityMode       *capabilityprofile.CompatibilityMode

	// StrictToolAdjacency rejects malformed historical tool spans instead of
	// applying the production bridge default of dropping unsafe items.
	StrictToolAdjacency bool
	// SynthesizeMissingToolOutputErrors is an explicit compatibility escape
	// hatch for clients that prefer an error-valued tool result over dropping a
	// function_call whose output is absent. StrictToolAdjacency takes priority.
	SynthesizeMissingToolOutputErrors bool
}

type Meta struct {
	Stream bool `json:"stream,omitempty"`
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
	Model             string            `json:"model"`
	Messages          []chatMessage     `json:"messages"`
	MaxTokens         *int              `json:"max_tokens,omitempty"`
	Temperature       *float64          `json:"temperature,omitempty"`
	TopP              *float64          `json:"top_p,omitempty"`
	Stream            bool              `json:"stream,omitempty"`
	StreamOptions     json.RawMessage   `json:"stream_options,omitempty"`
	Tools             []json.RawMessage `json:"tools,omitempty"`
	ToolChoice        json.RawMessage   `json:"tool_choice,omitempty"`
	ResponseFormat    json.RawMessage   `json:"response_format,omitempty"`
	ReasoningEffort   string            `json:"reasoning_effort,omitempty"`
	ParallelToolCalls *bool             `json:"parallel_tool_calls,omitempty"`
	User              string            `json:"user,omitempty"`
}

type chatMessage struct {
	Role             string          `json:"role"`
	Content          json.RawMessage `json:"content"`
	Refusal          json.RawMessage `json:"refusal"`
	ToolCalls        []toolCall      `json:"tool_calls,omitempty"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
	ToolCallID       string          `json:"tool_call_id,omitempty"`
}

type chatPart struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	ImageURL *imageURLDetail `json:"image_url,omitempty"`
	VideoURL *videoURLDetail `json:"video_url,omitempty"`
}

type imageURLDetail struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type videoURLDetail struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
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

func TranslateRequest(raw []byte, opts Options) (chatBody []byte, meta Meta, decisions []diagnostics.Decision, err error) {
	req, err := wireresponses.Decode(raw)
	if err != nil {
		return nil, meta, decisions, bridgeError(codeInvalidRequest, "", "request body is not valid JSON")
	}
	if strings.TrimSpace(req.Model) == "" {
		diagnostics.Add(&decisions, "$.model", diagnostics.ActionReject, codeMissingParam)
		return nil, meta, decisions, bridgeError(codeMissingParam, "model", "model is required")
	}
	if len(req.Input) == 0 || rawjson.IsNull(req.Input) {
		diagnostics.Add(&decisions, "$.input", diagnostics.ActionReject, codeMissingParam)
		return nil, meta, decisions, bridgeError(codeMissingParam, "input", "input is required")
	}

	messages, msgInputIndices, err := bridgeInput(req, opts, &decisions)
	if err != nil {
		return nil, meta, decisions, err
	}
	if req.Instructions != nil && *req.Instructions != "" {
		content, _ := json.Marshal(*req.Instructions)
		messages = append([]chatMessage{{Role: "system", Content: content}}, messages...)
		msgInputIndices = append([][]int{nil}, msgInputIndices...)
	}

	tools, err := bridgeTools(req.Tools, &decisions)
	if err != nil {
		return nil, meta, decisions, err
	}
	toolChoice, err := bridgeToolChoice(req.ToolChoice, &decisions)
	if err != nil {
		return nil, meta, decisions, err
	}
	responseFormat, err := bridgeResponseFormat(req.Text.Format, &decisions)
	if err != nil {
		return nil, meta, decisions, err
	}
	reasoningEffort, err := bridgeReasoning(req.Reasoning, &decisions)
	if err != nil {
		return nil, meta, decisions, err
	}

	stream := req.Stream != nil && *req.Stream
	out := chatRequest{
		Model:             upstreamModel(req.Model, opts),
		Messages:          messages,
		MaxTokens:         req.MaxOutputTokens,
		Temperature:       req.Temperature,
		TopP:              req.TopP,
		Stream:            stream,
		Tools:             tools,
		ToolChoice:        toolChoice,
		ResponseFormat:    responseFormat,
		ReasoningEffort:   reasoningEffort,
		ParallelToolCalls: req.ParallelToolCalls,
	}
	if req.User != nil && *req.User != "" {
		out.User = *req.User
	}
	if stream {
		streamOptions, err := forceStreamIncludeUsage(req.StreamOptions)
		if err != nil {
			diagnostics.Add(&decisions, "$.stream_options", diagnostics.ActionReject, codeInvalidParam)
			return nil, meta, decisions, bridgeError(codeInvalidParam, "stream_options", "stream_options must be a JSON object")
		}
		out.StreamOptions = streamOptions
		diagnostics.Add(&decisions, "$.stream_options.include_usage", diagnostics.ActionSerialize, "stream_usage_required")
	}
	recordDroppedTopLevel(req, &decisions)
	if err := applyRequestParamPolicy(&out, opts, &decisions); err != nil {
		return nil, meta, decisions, err
	}
	if err := validateChatMessages(messages, msgInputIndices); err != nil {
		return nil, meta, decisions, err
	}
	if err := validateToolAdjacency(messages, msgInputIndices); err != nil {
		return nil, meta, decisions, err
	}
	body, err := json.Marshal(out)
	if err != nil {
		return nil, meta, decisions, err
	}
	meta = Meta{Stream: stream}
	return body, meta, decisions, nil
}

// requestReasoningContentDisposition resolves the binding's field-disposition
// action for the reasoning_content field. Only the registered actions
// "preserve" and "adapt" enable reasoning round-trip; any other value
// (including unset) falls back to the historical strip behavior, so OpenAI/
// GLM/Kimi bindings that never set this stay byte-identical.
func requestReasoningContentDisposition(opts Options) string {
	switch strings.ToLower(strings.TrimSpace(opts.RequestFieldDisposition[requestFieldReasoningContent])) {
	case capabilityprofile.FieldActionPreserve:
		return capabilityprofile.FieldActionPreserve
	case capabilityprofile.FieldActionAdapt:
		return capabilityprofile.FieldActionAdapt
	default:
		return ""
	}
}

func bridgeInput(req wireresponses.Request, opts Options, decisions *[]diagnostics.Decision) ([]chatMessage, [][]int, error) {
	var asString string
	if err := json.Unmarshal(req.Input, &asString); err == nil {
		content, _ := json.Marshal(asString)
		return []chatMessage{{Role: "user", Content: content}}, [][]int{{0}}, nil
	}

	var items []wireresponses.InputItem
	if err := json.Unmarshal(req.Input, &items); err != nil || len(items) == 0 {
		return nil, nil, bridgeError(codeInvalidParam, "input", "input must be a string or array of response items")
	}

	reasoningContentDisposition := requestReasoningContentDisposition(opts)
	scanned, err := scanToolItems(items, opts, decisions)
	if err != nil {
		return nil, nil, err
	}
	messages := make([]chatMessage, 0, len(items))
	msgInputIndices := make([][]int, 0, len(items))
	var span assistantInputSpan
	flushSpan := func() error {
		if !span.hasAny() {
			span.reset()
			return nil
		}
		content, hasContent, err := span.content.raw()
		if err != nil {
			return err
		}
		toolCalls := make([]toolCall, 0, len(span.calls))
		toolCallInputIndices := make([]int, 0, len(span.calls))
		toolOutputs := make([]scannedFunctionCallOutput, 0, len(span.calls))
		for _, call := range span.calls {
			output, ok := scanned.outputByCallID[call.Call.ID]
			if !ok {
				continue
			}
			toolCalls = append(toolCalls, call.Call)
			toolCallInputIndices = append(toolCallInputIndices, call.Index)
			toolOutputs = append(toolOutputs, output)
		}
		if hasContent || len(toolCalls) > 0 {
			msg := chatMessage{
				Role:      "assistant",
				Content:   content,
				ToolCalls: toolCalls,
			}
			if span.pendingReasoningContent != "" {
				msg.ReasoningContent = span.pendingReasoningContent
				for _, index := range span.pendingReasoningIndices {
					diagnostics.Add(decisions, fmt.Sprintf("$.input[%d]", index), diagnostics.ActionSerialize, reasonReasoningContentForwarded)
				}
			} else if reasoningContentDisposition == capabilityprofile.FieldActionAdapt {
				msg.ReasoningContent = " "
				if index, ok := span.firstInputIndex(); ok {
					diagnostics.Add(decisions, fmt.Sprintf("$.input[%d]", index), diagnostics.ActionSerialize, reasonReasoningContentPlaceholderInjected)
				}
			}
			indices := span.content.indices()
			if len(toolCallInputIndices) > 0 {
				indices = toolCallInputIndices
			}
			messages = append(messages, msg)
			msgInputIndices = append(msgInputIndices, indices)
		}
		for _, output := range toolOutputs {
			messages = append(messages, output.Message)
			msgInputIndices = append(msgInputIndices, []int{output.Index})
		}
		span.reset()
		return nil
	}

	for i, item := range items {
		switch typ := strings.TrimSpace(item.Type); typ {
		case "", "message", "text", "input_text":
			role := normalizeResponsesRole(item.Role)
			if role == "" {
				role = "user"
			}
			content, err := bridgeContent(item)
			if err != nil {
				return nil, nil, err
			}
			if role == "assistant" {
				span.content.add(content, i)
				continue
			}
			if err := flushSpan(); err != nil {
				return nil, nil, err
			}
			messages = append(messages, chatMessage{Role: role, Content: content})
			msgInputIndices = append(msgInputIndices, []int{i})
		case "function_call":
			if call, ok := scanned.callByIndex[i]; ok {
				if _, hasOutput := scanned.outputByCallID[call.Call.ID]; hasOutput {
					span.calls = append(span.calls, call)
				}
			}
		case "function_call_output":
			if err := flushSpan(); err != nil {
				return nil, nil, err
			}
		case "reasoning":
			switch reasoningContentDisposition {
			case capabilityprofile.FieldActionPreserve, capabilityprofile.FieldActionAdapt:
				if reasoningContent := extractReasoningContent(item); reasoningContent != "" {
					span.addReasoningContent(reasoningContent, i)
				}
			default:
				diagnostics.Add(decisions, fmt.Sprintf("$.input[%d]", i), diagnostics.ActionStrip, reasonReasoningItemNotForwarded)
			}
		default:
			path := fmt.Sprintf("$.input[%d].type", i)
			diagnostics.Add(decisions, path, diagnostics.ActionReject, codeUnsupportedResponsesItem)
			return nil, nil, bridgeError(codeUnsupportedResponsesItem, strings.TrimPrefix(path, "$."), fmt.Sprintf("Responses input item type %q cannot be safely mapped by the stateless responses_to_chat bridge", typ))
		}
	}
	if err := flushSpan(); err != nil {
		return nil, nil, err
	}
	if len(messages) == 0 {
		return nil, nil, bridgeError(codeInvalidParam, "input", "input must be a string or array of response items")
	}
	return messages, msgInputIndices, nil
}

type scannedToolItems struct {
	callByIndex    map[int]scannedFunctionCall
	callByID       map[string]scannedFunctionCall
	outputByCallID map[string]scannedFunctionCallOutput
}

type scannedFunctionCall struct {
	Call  toolCall
	Index int
}

type scannedFunctionCallOutput struct {
	Message chatMessage
	Index   int
	Status  string
}

func scanToolItems(items []wireresponses.InputItem, opts Options, decisions *[]diagnostics.Decision) (scannedToolItems, error) {
	scanned := scannedToolItems{
		callByIndex:    make(map[int]scannedFunctionCall),
		callByID:       make(map[string]scannedFunctionCall),
		outputByCallID: make(map[string]scannedFunctionCallOutput),
	}
	for i, item := range items {
		switch strings.TrimSpace(item.Type) {
		case "function_call":
			call, err := bridgeFunctionCall(item, i, decisions)
			if err != nil {
				return scanned, err
			}
			next := scannedFunctionCall{Call: call, Index: i}
			if existing, ok := scanned.callByID[call.ID]; ok {
				diagnostics.Add(decisions, fmt.Sprintf("$.input[%d]", i), diagnostics.ActionDrop, reasonFunctionCallDuplicate)
				if opts.StrictToolAdjacency && !sameToolCall(existing.Call, call) {
					return scanned, toolAdjacencyBridgeError(fmt.Sprintf("input[%d]", i), fmt.Sprintf("duplicate function_call %q conflicts with input[%d]", call.ID, existing.Index))
				}
				continue
			}
			scanned.callByID[call.ID] = next
			scanned.callByIndex[i] = next
		case "function_call_output":
			msg, err := bridgeFunctionCallOutput(item, i, decisions)
			if err != nil {
				return scanned, err
			}
			next := scannedFunctionCallOutput{
				Message: msg,
				Index:   i,
				Status:  strings.TrimSpace(item.Status),
			}
			if existing, ok := scanned.outputByCallID[msg.ToolCallID]; ok {
				keep, drop := chooseFunctionCallOutput(existing, next)
				diagnostics.Add(decisions, fmt.Sprintf("$.input[%d]", drop.Index), diagnostics.ActionDrop, reasonFunctionCallOutputDup)
				if opts.StrictToolAdjacency {
					return scanned, toolAdjacencyBridgeError(fmt.Sprintf("input[%d]", next.Index), fmt.Sprintf("duplicate function_call_output for %q", msg.ToolCallID))
				}
				scanned.outputByCallID[msg.ToolCallID] = keep
				continue
			}
			scanned.outputByCallID[msg.ToolCallID] = next
		}
	}
	for callID, output := range scanned.outputByCallID {
		if _, ok := scanned.callByID[callID]; ok {
			continue
		}
		diagnostics.Add(decisions, fmt.Sprintf("$.input[%d]", output.Index), diagnostics.ActionDrop, reasonFunctionCallOutputOrphan)
		if opts.StrictToolAdjacency {
			return scanned, toolAdjacencyBridgeError(fmt.Sprintf("input[%d]", output.Index), fmt.Sprintf("orphan function_call_output %q has no matching function_call", callID))
		}
		delete(scanned.outputByCallID, callID)
	}
	for callID, call := range scanned.callByID {
		if _, ok := scanned.outputByCallID[callID]; ok {
			continue
		}
		if opts.StrictToolAdjacency {
			return scanned, toolAdjacencyBridgeError(fmt.Sprintf("input[%d]", call.Index), fmt.Sprintf("function_call %q is missing a matching function_call_output", callID))
		}
		if opts.SynthesizeMissingToolOutputErrors {
			content, _ := json.Marshal(`{"error":"missing tool output"}`)
			scanned.outputByCallID[callID] = scannedFunctionCallOutput{
				Message: chatMessage{Role: "tool", ToolCallID: callID, Content: content},
				Index:   call.Index,
				Status:  "synthetic_error",
			}
			diagnostics.Add(decisions, fmt.Sprintf("$.input[%d]", call.Index), diagnostics.ActionSerialize, reasonMissingOutputPlaceholder)
			continue
		}
		diagnostics.Add(decisions, fmt.Sprintf("$.input[%d]", call.Index), diagnostics.ActionDrop, reasonFunctionCallMissingOutput)
	}
	return scanned, nil
}

func sameToolCall(a, b toolCall) bool {
	return a.ID == b.ID &&
		a.Type == b.Type &&
		a.Function.Name == b.Function.Name &&
		a.Function.Arguments == b.Function.Arguments
}

func chooseFunctionCallOutput(a, b scannedFunctionCallOutput) (keep, drop scannedFunctionCallOutput) {
	aCompleted := strings.EqualFold(a.Status, "completed")
	bCompleted := strings.EqualFold(b.Status, "completed")
	if bCompleted && !aCompleted {
		return b, a
	}
	return a, b
}

type assistantInputSpan struct {
	content                 assistantContentAccumulator
	calls                   []scannedFunctionCall
	pendingReasoningContent string
	pendingReasoningIndices []int
}

func (s *assistantInputSpan) hasAny() bool {
	return s.content.hasAny() || len(s.calls) > 0
}

func (s *assistantInputSpan) reset() {
	s.content.reset()
	s.calls = s.calls[:0]
	s.pendingReasoningContent = ""
	s.pendingReasoningIndices = s.pendingReasoningIndices[:0]
}

func (s *assistantInputSpan) addReasoningContent(text string, index int) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if s.pendingReasoningContent == "" {
		s.pendingReasoningContent = text
		s.pendingReasoningIndices = append(s.pendingReasoningIndices, index)
		return
	}
	s.pendingReasoningContent += "\n" + text
	s.pendingReasoningIndices = append(s.pendingReasoningIndices, index)
}

func (s assistantInputSpan) firstInputIndex() (int, bool) {
	if len(s.content.inputIndices) > 0 {
		return s.content.inputIndices[0], true
	}
	if len(s.calls) > 0 {
		return s.calls[0].Index, true
	}
	return 0, false
}

type assistantContentAccumulator struct {
	raws         []json.RawMessage
	inputIndices []int
}

func (a *assistantContentAccumulator) add(raw json.RawMessage, index int) {
	a.raws = append(a.raws, rawjson.Clone(raw))
	a.inputIndices = append(a.inputIndices, index)
}

func (a assistantContentAccumulator) hasAny() bool {
	return len(a.raws) > 0
}

func (a assistantContentAccumulator) indices() []int {
	if len(a.inputIndices) == 0 {
		return nil
	}
	return append([]int(nil), a.inputIndices...)
}

func (a assistantContentAccumulator) raw() (json.RawMessage, bool, error) {
	switch len(a.raws) {
	case 0:
		return nil, false, nil
	case 1:
		return rawjson.Clone(a.raws[0]), true, nil
	}
	allStrings := true
	stringsOut := make([]string, 0, len(a.raws))
	for _, raw := range a.raws {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			allStrings = false
			break
		}
		stringsOut = append(stringsOut, text)
	}
	if allStrings {
		out, err := json.Marshal(strings.Join(stringsOut, "\n"))
		return out, true, err
	}
	parts := make([]json.RawMessage, 0, len(a.raws))
	for _, raw := range a.raws {
		var text string
		if err := json.Unmarshal(raw, &text); err == nil {
			part, marshalErr := json.Marshal(chatPart{Type: "text", Text: text})
			if marshalErr != nil {
				return nil, false, marshalErr
			}
			parts = append(parts, part)
			continue
		}
		var rawParts []json.RawMessage
		if err := json.Unmarshal(raw, &rawParts); err != nil {
			return nil, false, bridgeError(codeInvalidParam, "input", "input must be a string or array of response items")
		}
		for _, part := range rawParts {
			parts = append(parts, rawjson.Clone(part))
		}
	}
	out, err := json.Marshal(parts)
	return out, true, err
}

func (a *assistantContentAccumulator) reset() {
	a.raws = a.raws[:0]
	a.inputIndices = a.inputIndices[:0]
}

func bridgeContent(item wireresponses.InputItem) (json.RawMessage, error) {
	if len(item.Content) == 0 {
		if item.Text != "" {
			return json.Marshal(item.Text)
		}
		return json.Marshal("")
	}
	var asString string
	if err := json.Unmarshal(item.Content, &asString); err == nil {
		return json.Marshal(asString)
	}
	var partsIn []wireresponses.ContentItem
	if err := json.Unmarshal(item.Content, &partsIn); err != nil {
		return nil, bridgeError(codeInvalidParam, "input", "input must be a string or array of response items")
	}
	parts := make([]chatPart, 0, len(partsIn))
	for _, part := range partsIn {
		switch part.Type {
		case "input_text", "output_text", "text":
			parts = append(parts, chatPart{Type: "text", Text: part.Text})
		case "input_image", "image_url":
			url, detail := parseImage(part)
			if url == "" {
				return nil, bridgeError(codeInvalidParam, "input", "input must be a string or array of response items")
			}
			parts = append(parts, chatPart{Type: "image_url", ImageURL: &imageURLDetail{URL: url, Detail: detail}})
		case "input_video", "video_url":
			url, detail := parseVideo(part)
			if url == "" {
				return nil, bridgeError(codeInvalidParam, "input", "input must be a string or array of response items")
			}
			parts = append(parts, chatPart{Type: "video_url", VideoURL: &videoURLDetail{URL: url, Detail: detail}})
		default:
			return nil, bridgeError(codeInvalidParam, "input", "input must be a string or array of response items")
		}
	}
	return json.Marshal(parts)
}

type reasoningTextPart struct {
	Type          string `json:"type"`
	Text          string `json:"text,omitempty"`
	ReasoningText string `json:"reasoning_text,omitempty"`
}

func extractReasoningContent(item wireresponses.InputItem) string {
	if text := extractReasoningText(item.Summary, true); text != "" {
		return text
	}
	return extractReasoningText(item.Content, false)
}

func extractReasoningText(raw json.RawMessage, summary bool) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var asString string
	if err := json.Unmarshal(trimmed, &asString); err == nil {
		return strings.TrimSpace(asString)
	}
	var parts []reasoningTextPart
	if err := json.Unmarshal(trimmed, &parts); err == nil {
		return joinReasoningTextParts(parts, summary)
	}
	var part reasoningTextPart
	if err := json.Unmarshal(trimmed, &part); err == nil {
		return joinReasoningTextParts([]reasoningTextPart{part}, summary)
	}
	return ""
}

func joinReasoningTextParts(parts []reasoningTextPart, summary bool) string {
	texts := make([]string, 0, len(parts))
	for _, part := range parts {
		if !summary && part.Type != "reasoning_text" && part.Type != "summary_text" && part.ReasoningText == "" {
			continue
		}
		text := part.Text
		if text == "" {
			text = part.ReasoningText
		}
		text = strings.TrimSpace(text)
		if text == "" {
			continue
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, "\n")
}

func parseImage(part wireresponses.ContentItem) (string, string) {
	if part.URL != "" {
		return part.URL, part.Detail
	}
	if len(part.ImageURL) == 0 {
		return "", ""
	}
	var asString string
	if err := json.Unmarshal(part.ImageURL, &asString); err == nil {
		return asString, part.Detail
	}
	var ref wireresponses.ImageRef
	if err := json.Unmarshal(part.ImageURL, &ref); err == nil {
		return ref.URL, ref.Detail
	}
	return "", ""
}

func parseVideo(part wireresponses.ContentItem) (string, string) {
	if part.URL != "" {
		return part.URL, part.Detail
	}
	if len(part.VideoURL) == 0 {
		return "", ""
	}
	var asString string
	if err := json.Unmarshal(part.VideoURL, &asString); err == nil {
		return asString, part.Detail
	}
	var ref wireresponses.VideoRef
	if err := json.Unmarshal(part.VideoURL, &ref); err == nil {
		return ref.URL, ref.Detail
	}
	return "", ""
}

func bridgeFunctionCall(item wireresponses.InputItem, index int, decisions *[]diagnostics.Decision) (toolCall, error) {
	callID := strings.TrimSpace(item.CallID)
	if callID == "" {
		path := fmt.Sprintf("$.input[%d].call_id", index)
		diagnostics.Add(decisions, path, diagnostics.ActionReject, codeInvalidParam)
		return toolCall{}, bridgeError(codeInvalidParam, strings.TrimPrefix(path, "$."), "call_id is required for function_call items")
	}
	name := strings.TrimSpace(item.Name)
	if name == "" {
		path := fmt.Sprintf("$.input[%d].name", index)
		diagnostics.Add(decisions, path, diagnostics.ActionReject, codeInvalidParam)
		return toolCall{}, bridgeError(codeInvalidParam, strings.TrimPrefix(path, "$."), "name is required for function_call items")
	}
	args, err := bridgeFunctionCallArguments(item.Arguments, index, decisions)
	if err != nil {
		return toolCall{}, err
	}
	return toolCall{
		ID:   callID,
		Type: "function",
		Function: functionCall{
			Name:      name,
			Arguments: args,
		},
	}, nil
}

func bridgeFunctionCallArguments(raw json.RawMessage, index int, decisions *[]diagnostics.Decision) (string, error) {
	path := fmt.Sprintf("$.input[%d].arguments", index)
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		diagnostics.Add(decisions, path, diagnostics.ActionSerialize, reasonFunctionCallArguments)
		return "{}", nil
	}
	var asString string
	if err := json.Unmarshal(trimmed, &asString); err == nil {
		diagnostics.Add(decisions, path, diagnostics.ActionSerialize, reasonFunctionCallArguments)
		if strings.TrimSpace(asString) == "" {
			return "{}", nil
		}
		return asString, nil
	}
	if !json.Valid(trimmed) {
		diagnostics.Add(decisions, path, diagnostics.ActionReject, codeInvalidParam)
		return "", bridgeError(codeInvalidParam, strings.TrimPrefix(path, "$."), "arguments must be a JSON string or JSON value")
	}
	diagnostics.Add(decisions, path, diagnostics.ActionSerialize, reasonFunctionCallArguments)
	return string(trimmed), nil
}

func bridgeFunctionCallOutput(item wireresponses.InputItem, index int, decisions *[]diagnostics.Decision) (chatMessage, error) {
	callID := strings.TrimSpace(item.CallID)
	if callID == "" {
		path := fmt.Sprintf("$.input[%d].call_id", index)
		diagnostics.Add(decisions, path, diagnostics.ActionReject, codeInvalidParam)
		return chatMessage{}, bridgeError(codeInvalidParam, strings.TrimPrefix(path, "$."), "call_id is required for function_call_output items")
	}
	content, err := bridgeFunctionCallOutputContent(item.Output, index, decisions)
	if err != nil {
		return chatMessage{}, err
	}
	return chatMessage{Role: "tool", ToolCallID: callID, Content: content}, nil
}

func bridgeFunctionCallOutputContent(raw json.RawMessage, index int, decisions *[]diagnostics.Decision) (json.RawMessage, error) {
	path := fmt.Sprintf("$.input[%d].output", index)
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.Marshal("")
	}
	var asString string
	if err := json.Unmarshal(trimmed, &asString); err == nil {
		return json.Marshal(asString)
	}
	if !json.Valid(trimmed) {
		diagnostics.Add(decisions, path, diagnostics.ActionReject, codeInvalidParam)
		return nil, bridgeError(codeInvalidParam, "input", "input must be a string or array of response items")
	}
	diagnostics.Add(decisions, path, diagnostics.ActionSerialize, reasonFunctionCallOutputString)
	return json.Marshal(string(trimmed))
}

func bridgeTools(rawTools []json.RawMessage, decisions *[]diagnostics.Decision) ([]json.RawMessage, error) {
	if len(rawTools) == 0 {
		return nil, nil
	}
	out := make([]json.RawMessage, 0, len(rawTools))
	for i, rawTool := range rawTools {
		if len(rawTool) == 0 {
			continue
		}
		var head struct {
			Type        string          `json:"type"`
			Name        string          `json:"name"`
			Description string          `json:"description,omitempty"`
			Parameters  json.RawMessage `json:"parameters,omitempty"`
		}
		if err := json.Unmarshal(rawTool, &head); err != nil {
			path := fmt.Sprintf("$.tools[%d]", i)
			diagnostics.Add(decisions, path, diagnostics.ActionReject, codeInvalidRequest)
			return nil, bridgeError(codeInvalidRequest, strings.TrimPrefix(path, "$."), "tool is not valid JSON")
		}
		if head.Type == "function" && strings.TrimSpace(head.Name) != "" {
			wire, err := json.Marshal(map[string]any{
				"type": "function",
				"function": toolFunction{
					Name:        head.Name,
					Description: head.Description,
					Parameters:  rawjson.Clone(head.Parameters),
				},
			})
			if err != nil {
				return nil, err
			}
			out = append(out, wire)
			continue
		}
		// Non-function tools (web_search / namespace / mcp / code_interpreter /
		// etc.) have no Chat Completions representation; forwarding them verbatim
		// makes chat-only upstreams reject the request (4xx). The admission layer
		// (responsesadmit) intentionally admits these and relies on this drop, so
		// strip them here and record the loss — the request stays at bridge_low_loss.
		diagnostics.Add(decisions, fmt.Sprintf("$.tools[%d]", i), diagnostics.ActionDrop, reasonBuiltinToolsDropped)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func bridgeToolChoice(raw json.RawMessage, decisions *[]diagnostics.Decision) (json.RawMessage, error) {
	if len(raw) == 0 || rawjson.IsNull(raw) {
		return nil, nil
	}
	var shorthand string
	if err := json.Unmarshal(raw, &shorthand); err == nil {
		switch shorthand {
		case "auto", "required", "none":
			return rawjson.Clone(raw), nil
		default:
			diagnostics.Add(decisions, "$.tool_choice", diagnostics.ActionReject, codeUnsupportedToolChoice)
			return nil, bridgeError(codeUnsupportedToolChoice, "tool_choice", "unsupported tool_choice value: "+shorthand)
		}
	}
	var choice struct {
		Type     string `json:"type"`
		Name     string `json:"name,omitempty"`
		Function struct {
			Name string `json:"name,omitempty"`
		} `json:"function,omitempty"`
	}
	if err := json.Unmarshal(raw, &choice); err != nil {
		diagnostics.Add(decisions, "$.tool_choice", diagnostics.ActionReject, codeUnsupportedToolChoice)
		return nil, bridgeError(codeUnsupportedToolChoice, "tool_choice", "tool_choice must be a string or object")
	}
	switch choice.Type {
	case "auto":
		return json.RawMessage(`"auto"`), nil
	case "none":
		return json.RawMessage(`"none"`), nil
	case "any", "required":
		return json.RawMessage(`"required"`), nil
	case "tool":
		if strings.TrimSpace(choice.Name) == "" {
			diagnostics.Add(decisions, "$.tool_choice.name", diagnostics.ActionReject, codeUnsupportedToolChoice)
			return nil, bridgeError(codeUnsupportedToolChoice, "tool_choice.name", "tool_choice tool name is required")
		}
		return marshalToolChoiceFunction(choice.Name)
	case "function":
		name := strings.TrimSpace(choice.Function.Name)
		if name == "" {
			diagnostics.Add(decisions, "$.tool_choice.function.name", diagnostics.ActionReject, codeUnsupportedToolChoice)
			return nil, bridgeError(codeUnsupportedToolChoice, "tool_choice.function.name", "tool_choice function name is required")
		}
		return marshalToolChoiceFunction(name)
	default:
		diagnostics.Add(decisions, "$.tool_choice.type", diagnostics.ActionReject, codeUnsupportedToolChoice)
		return nil, bridgeError(codeUnsupportedToolChoice, "tool_choice.type", "unsupported tool_choice type: "+choice.Type)
	}
}

func marshalToolChoiceFunction(name string) (json.RawMessage, error) {
	out, err := json.Marshal(map[string]any{
		"type": "function",
		"function": map[string]any{
			"name": name,
		},
	})
	return out, err
}

func bridgeResponseFormat(raw json.RawMessage, decisions *[]diagnostics.Decision) (json.RawMessage, error) {
	if len(raw) == 0 || rawjson.IsNull(raw) {
		return nil, nil
	}
	var format struct {
		Type       string `json:"type"`
		Schema     json.RawMessage
		JSONSchema struct {
			Schema json.RawMessage `json:"schema,omitempty"`
		} `json:"json_schema,omitempty"`
	}
	if err := json.Unmarshal(raw, &format); err != nil {
		diagnostics.Add(decisions, "$.text.format", diagnostics.ActionReject, codeInvalidParam)
		return nil, bridgeError(codeInvalidParam, "text.format", "text.format must be a JSON object")
	}
	switch format.Type {
	case "", "text":
		return nil, nil
	case "json_schema":
		schema := rawjson.Clone(format.Schema)
		if len(schema) == 0 {
			schema = rawjson.Clone(format.JSONSchema.Schema)
		}
		out, err := json.Marshal(map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   "response",
				"schema": schema,
			},
		})
		return out, err
	default:
		return rawjson.Clone(raw), nil
	}
}

func bridgeReasoning(raw json.RawMessage, decisions *[]diagnostics.Decision) (string, error) {
	if len(raw) == 0 || rawjson.IsNull(raw) {
		return "", nil
	}
	var reasoning struct {
		Effort       string `json:"effort,omitempty"`
		BudgetTokens int    `json:"budget_tokens,omitempty"`
	}
	if err := json.Unmarshal(raw, &reasoning); err != nil {
		diagnostics.Add(decisions, "$.reasoning", diagnostics.ActionReject, codeInvalidParam)
		return "", bridgeError(codeInvalidParam, "reasoning", "reasoning must be a JSON object")
	}
	if strings.TrimSpace(reasoning.Effort) != "" {
		return reasoning.Effort, nil
	}
	return budgetToEffort(reasoning.BudgetTokens), nil
}

func budgetToEffort(budget int) string {
	switch {
	case budget <= 0:
		return ""
	case budget < 2048:
		return "minimal"
	case budget < 6144:
		return "low"
	case budget < 12288:
		return "medium"
	default:
		return "high"
	}
}

func forceStreamIncludeUsage(raw json.RawMessage) (json.RawMessage, error) {
	streamOptions := map[string]any{}
	if len(raw) > 0 && !rawjson.IsNull(raw) {
		var existing map[string]any
		if err := json.Unmarshal(raw, &existing); err != nil {
			return nil, err
		}
		if existing != nil {
			streamOptions = existing
		}
	}
	streamOptions["include_usage"] = true
	return json.Marshal(streamOptions)
}

func recordDroppedTopLevel(req wireresponses.Request, decisions *[]diagnostics.Decision) {
	dropIfPresent := func(field, reason string) {
		if _, ok := req.RawFields[field]; ok {
			diagnostics.Add(decisions, "$."+field, diagnostics.ActionDrop, reason)
		}
	}
	dropIfPresent("metadata", "forwarding_policy")
	dropIfPresent("tags", "forwarding_policy")
	dropIfPresent("store", reasonResponsesStateNotForward)
	dropIfPresent("previous_response_id", reasonResponsesStateNotForward)
	dropIfPresent("truncation", reasonResponsesStateNotForward)
}

func validateChatMessages(msgs []chatMessage, msgInputIndices [][]int) error {
	if len(msgs) == 0 {
		return bridgeError(codeInvalidParam, "input", "input must be a string or array of response items")
	}
	validRoles := map[string]bool{
		"system": true, "user": true, "assistant": true, "tool": true, "developer": true,
	}
	hasUserOrAsst := false
	for i, msg := range msgs {
		if !validRoles[msg.Role] {
			return invalidMessageParam(i, ".role", msgInputIndices, fmt.Sprintf("invalid role %q; must be one of [system, user, assistant, tool, developer]", msg.Role))
		}
		if err := validateMessageContent(msg, i, msgInputIndices); err != nil {
			return err
		}
		if msg.Role == "user" || msg.Role == "assistant" {
			hasUserOrAsst = true
		}
	}
	if !hasUserOrAsst {
		return bridgeError(codeInvalidParam, "input", "at least one user or assistant message is required")
	}
	return nil
}

func validateToolAdjacency(msgs []chatMessage, msgInputIndices [][]int) error {
	pendingToolCallIDs := map[string]struct{}{}
	completedToolCallIDs := map[string]struct{}{}
	for i, msg := range msgs {
		if msg.Role == "tool" {
			toolCallID := strings.TrimSpace(msg.ToolCallID)
			if toolCallID == "" {
				return toolAdjacencyMessageError(i, ".tool_call_id", msgInputIndices, "tool_call_id is required for tool messages")
			}
			if _, ok := completedToolCallIDs[toolCallID]; ok {
				return toolAdjacencyMessageError(i, ".tool_call_id", msgInputIndices, fmt.Sprintf("duplicate tool_call_id %q", toolCallID))
			}
			if _, ok := pendingToolCallIDs[toolCallID]; !ok {
				if len(pendingToolCallIDs) == 0 {
					return toolAdjacencyMessageError(i, "", msgInputIndices, "tool message must follow an assistant message with tool_calls")
				}
				return toolAdjacencyMessageError(i, ".tool_call_id", msgInputIndices, fmt.Sprintf("unknown tool_call_id %q", toolCallID))
			}
			delete(pendingToolCallIDs, toolCallID)
			completedToolCallIDs[toolCallID] = struct{}{}
			continue
		}
		if len(pendingToolCallIDs) > 0 {
			return toolAdjacencyMessageError(i, "", msgInputIndices, "non-tool message cannot appear before all pending tool_calls have tool results")
		}
		completedToolCallIDs = map[string]struct{}{}
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
			pendingToolCallIDs = make(map[string]struct{}, len(msg.ToolCalls))
			for j, tc := range msg.ToolCalls {
				toolCallID := strings.TrimSpace(tc.ID)
				if toolCallID == "" {
					return toolAdjacencyMessageError(i, fmt.Sprintf(".tool_calls[%d].id", j), msgInputIndices, "tool_call id is required")
				}
				if _, exists := pendingToolCallIDs[toolCallID]; exists {
					return toolAdjacencyMessageError(i, fmt.Sprintf(".tool_calls[%d].id", j), msgInputIndices, fmt.Sprintf("duplicate tool_call id %q", toolCallID))
				}
				pendingToolCallIDs[toolCallID] = struct{}{}
			}
		}
	}
	if len(pendingToolCallIDs) > 0 {
		return toolAdjacencyBridgeError(responseInputParamForMessagesParam("messages", msgInputIndices), "assistant tool_calls must be followed by matching tool messages")
	}
	return nil
}

func toolAdjacencyMessageError(messageIndex int, suffix string, msgInputIndices [][]int, message string) error {
	param := fmt.Sprintf("messages[%d]%s", messageIndex, suffix)
	return toolAdjacencyBridgeError(responseInputParamForMessagesParam(param, msgInputIndices), message)
}

func toolAdjacencyBridgeError(param, message string) error {
	return bridgeError(codeToolAdjacencyViolation, param, message)
}

func validateMessageContent(msg chatMessage, i int, msgInputIndices [][]int) error {
	trimmed := bytes.TrimSpace(msg.Content)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		if messageAllowsEmptyContent(msg) {
			return nil
		}
		return invalidMessageParam(i, ".content", msgInputIndices, "content is required for non-assistant messages")
	}
	switch trimmed[0] {
	case '"':
		return nil
	case '[':
		if bytes.Equal(trimmed, []byte("[]")) && !messageAllowsEmptyContent(msg) {
			return invalidMessageParam(i, ".content", msgInputIndices, "content array must be non-empty")
		}
		return nil
	default:
		return invalidMessageParam(i, ".content", msgInputIndices, "content must be a string or array of content parts")
	}
}

func messageAllowsEmptyContent(msg chatMessage) bool {
	return (msg.Role == "assistant" && len(msg.ToolCalls) > 0) || msg.Role == "tool"
}

func invalidMessageParam(messageIndex int, suffix string, msgInputIndices [][]int, message string) error {
	param := fmt.Sprintf("messages[%d]%s", messageIndex, suffix)
	return bridgeError(codeInvalidParam, responseInputParamForMessagesParam(param, msgInputIndices), message)
}

func responseInputParamForMessagesParam(param string, msgInputIndices [][]int) string {
	if param == "messages" {
		if len(msgInputIndices) == 0 {
			return "input"
		}
		indices := msgInputIndices[len(msgInputIndices)-1]
		if len(indices) == 0 {
			return "input"
		}
		return fmt.Sprintf("input[%d]", indices[len(indices)-1])
	}
	const prefix = "messages["
	if !strings.HasPrefix(param, prefix) {
		return param
	}
	closeBracket := strings.IndexByte(param[len(prefix):], ']')
	if closeBracket < 0 {
		return param
	}
	closeBracket += len(prefix)
	msgIndex, err := strconv.Atoi(param[len(prefix):closeBracket])
	if err != nil || msgIndex < 0 || msgIndex >= len(msgInputIndices) {
		return param
	}
	indices := msgInputIndices[msgIndex]
	if len(indices) == 0 {
		return param
	}
	suffix := param[closeBracket+1:]
	if inputIndex, mappedSuffix, ok := responseFunctionCallParamForSuffix(indices, suffix); ok {
		return fmt.Sprintf("input[%d]%s", inputIndex, mappedSuffix)
	}
	return fmt.Sprintf("input[%d]%s", indices[0], suffix)
}

func responseFunctionCallParamForSuffix(inputIndices []int, suffix string) (int, string, bool) {
	const toolCallsPrefix = ".tool_calls["
	if !strings.HasPrefix(suffix, toolCallsPrefix) {
		return 0, "", false
	}
	closeBracket := strings.IndexByte(suffix[len(toolCallsPrefix):], ']')
	if closeBracket < 0 {
		return 0, "", false
	}
	closeBracket += len(toolCallsPrefix)
	toolCallIndex, err := strconv.Atoi(suffix[len(toolCallsPrefix):closeBracket])
	if err != nil || toolCallIndex < 0 || toolCallIndex >= len(inputIndices) {
		return 0, "", false
	}
	mappedSuffix := suffix[closeBracket+1:]
	if mappedSuffix == ".id" {
		mappedSuffix = ".call_id"
	}
	return inputIndices[toolCallIndex], mappedSuffix, true
}

func normalizeResponsesRole(role string) string {
	switch role {
	case "developer":
		return "system"
	case "user", "assistant", "system", "tool":
		return role
	default:
		return role
	}
}

func upstreamModel(model string, opts Options) string {
	if opts.UpstreamModel != "" {
		return opts.UpstreamModel
	}
	return model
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
			return bridgeError(codeInvalidParam, param, "request_param_policy_normalize invalid fixed value")
		}
		out.Temperature = &v
	case capabilityspec.ParamTopP:
		v, err := strconv.ParseFloat(fixedValue, 64)
		if err != nil {
			return bridgeError(codeInvalidParam, param, "request_param_policy_normalize invalid fixed value")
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
