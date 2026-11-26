package ingress

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/fieldpolicy"
	"github.com/tokenplatform/gateway/internal/model"
)

// DecodeCompletionRequest parses the client request into a StandardRequest
// and populates the RequestContext.
// This is the standardization step: client format → internal standard format.
// Design ref: 网关功能.md 一-2 请求解码 + 标准化
func DecodeCompletionRequest(r *http.Request, timeoutMs ...int) (*model.RequestContext, error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, model.ErrPayloadTooLarge
		}
		return nil, model.ErrInvalidJSON
	}
	clientBodySize := len(data)
	clientData := data

	// Parse into StandardRequest (internal standard format)
	var std model.StandardRequest
	if err := json.Unmarshal(data, &std); err != nil {
		// B-08 (2026-05-23 P-75): distinguish "JSON syntax broken" from
		// "JSON well-formed but field type mismatches struct". The catch-all
		// "Request body is not valid JSON" hid type-mismatch debug info
		// from SDK clients (body IS valid JSON; only one field's type is
		// wrong). UnmarshalTypeError carries the offending Field path so
		// we can echo it back as the OpenAI-spec `param` field.
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			field := typeErr.Field
			if field == "" {
				field = typeErr.Type.String()
			}
			return nil, &model.APIError{
				HTTPStatus: http.StatusBadRequest,
				Type:       "invalid_request_error",
				Code:       "invalid_type",
				Message: fmt.Sprintf("expected %s for field %q, got %s",
					typeErr.Type, field, typeErr.Value),
				Param: field,
			}
		}
		// Custom UnmarshalJSON inside StandardRequest fields (e.g.
		// StopSequences) may surface a model.APIError directly. Pass it
		// through so the field-specific validation message survives.
		var apiErr *model.APIError
		if errors.As(err, &apiErr) {
			return nil, apiErr
		}
		return nil, model.ErrInvalidJSON
	}

	// task #94: 客户端可能发 max_completion_tokens（OpenAI o1/o3 系列必需，
	// 普通模型也接受）或老版 max_tokens。统一存到 MaxTokens；MaxCompletionTokens
	// 清零以免下游 marshal 时同时输出两个字段被 OpenAI 上游 422。
	if std.MaxCompletionTokens > 0 {
		std.MaxTokens = std.MaxCompletionTokens
		std.MaxCompletionTokens = 0
	}

	if std.Model == "" {
		return nil, model.ErrMissingModel
	}

	if len(std.Messages) == 0 {
		return nil, model.ErrMissingMessages
	}

	// B-09 (2026-05-23 P-68) + B-10 (P-59): strict role/content/sequence
	// validation. Replaces the historical "at least one role is set" check
	// that let through orphan tool messages, null user content, unknown
	// roles, incomplete tool call/result sequences, and system-only conversations.
	if err := validateMessages(std.Messages); err != nil {
		return nil, err
	}
	data = normalizeEmptyArrayToolContent(data, &std)

	// Build RequestContext
	timeout := 60000
	if len(timeoutMs) > 0 && timeoutMs[0] > 0 {
		timeout = timeoutMs[0]
	}
	rc := model.NewRequestContext(timeout)
	applyHTTPMetadata(rc, r)

	rc.InboundProtocol = "openai"
	rc.ResponseContract = model.ResponseContractChatCompletions
	rc.Model = std.Model
	rc.Stream = std.Stream
	rc.MaxTokens = std.MaxTokens
	rc.BodySize = clientBodySize
	rc.RawBody = data
	rc.Std = &std // attach standard request to context
	rc.SetVendorExtra("cache_write_ttl", detectCacheWriteTTL(clientData))

	// RoutingHints — derived directly from the already-decoded StandardRequest
	// to avoid re-parsing the raw body. ExtractOpenAIHints remains exported for
	// fast-path / pre-decode callers that don't have a decoded struct yet.
	rc.Hints = BuildOpenAIHintsFromDecoded(&std)

	rc.CallType = "chat"
	populateClientContext(r, rc)
	populateStdContext(rc)

	// BUG-2: range-check numeric parameters before auth / dispatch so
	// illegal values produce a deterministic 400 invalid_param instead
	// of being forwarded upstream where each vendor handles them
	// differently (some 500, some silently misbehave).
	if err := ValidateStandardRequest(&std, NumericProfileOpenAI); err != nil {
		return nil, err
	}

	// B-02 (2026-05-23 P-66): response_format.type must be one of the
	// OpenAI-spec enum [text, json_object, json_schema]. Shape errors
	// (response_format as a string / unknown type) belong at decode time
	// as 400 invalid_request, NOT at routing-time as 422 capability_not_supported.
	// Capability-level decisions (json_mode / structured_outputs) still
	// happen in routing.policy_filter; the decoder only gates the shape.
	if err := validateResponseFormat(std.ResponseFormat); err != nil {
		return nil, err
	}

	// B-11 (2026-05-23 P-62): function tools must declare type=function
	// + non-empty function.name. Non-function server-side tools are allowed
	// only for known tool types and are preserved as Raw for routing /
	// capability admission; malformed or unknown shapes still get a
	// deterministic 400 here.
	if err := validateTools(std.Tools); err != nil {
		return nil, err
	}

	// B-06 (2026-05-23 P-62): tool_choice must be consistent with tools[]:
	//   - "required" requires non-empty tools
	//   - {type:"function",function:{name:X}} requires X to be in tools[]
	//   - any string value outside {none, auto, required} is rejected
	if err := validateToolChoice(std.ToolChoice, std.Tools); err != nil {
		return nil, err
	}

	return rc, nil
}

type messageValidationOptions struct {
	enforceToolAdjacency bool
}

// validateMessages enforces the OpenAI messages[] schema at ingress:
//   - role must be in {system, user, assistant, tool, developer}
//   - content must be string OR non-empty array, EXCEPT null is allowed
//     for assistant when accompanied by tool_calls
//   - tool role must match a pending assistant tool_call_id exactly once
//   - non-tool roles cannot appear while assistant tool_calls are pending
//   - the conversation must contain ≥1 user or assistant message
//
// B-09/B-10 (2026-05-23 P-68/P-59): previously the loose "at least one role
// is set" check accepted orphan tool messages, null user content, system-only
// conversations, and unknown role enum values — all of which OpenAI rejects.
func validateMessages(msgs []model.StandardMessage) error {
	return validateMessagesWithOptions(msgs, messageValidationOptions{enforceToolAdjacency: true})
}

func validateMessagesAllowingInterleavedToolResults(msgs []model.StandardMessage) error {
	return validateMessagesWithOptions(msgs, messageValidationOptions{enforceToolAdjacency: false})
}

func validateMessagesWithOptions(msgs []model.StandardMessage, opts messageValidationOptions) error {
	if len(msgs) == 0 {
		return model.ErrEmptyMessages
	}
	validRoles := map[string]bool{
		"system": true, "user": true, "assistant": true, "tool": true, "developer": true,
	}
	hasUserOrAsst := false
	pendingToolCallIDs := map[string]struct{}{}
	completedToolCallIDs := map[string]struct{}{}
	for i, msg := range msgs {
		if !validRoles[msg.Role] {
			return invalidParam(fmt.Sprintf("messages[%d].role", i),
				fmt.Sprintf("invalid role %q; must be one of [system, user, assistant, tool, developer]", msg.Role))
		}
		if err := validateMessageContent(msg, i); err != nil {
			return err
		}
		if msg.Role == "user" || msg.Role == "assistant" {
			hasUserOrAsst = true
		}
		if msg.Role == "tool" {
			toolCallID := strings.TrimSpace(msg.ToolCallID)
			if toolCallID == "" {
				return invalidParam(fmt.Sprintf("messages[%d].tool_call_id", i),
					"tool_call_id is required for tool messages")
			}
			if _, ok := completedToolCallIDs[toolCallID]; ok {
				return invalidParam(fmt.Sprintf("messages[%d].tool_call_id", i),
					fmt.Sprintf("duplicate tool_call_id %q", toolCallID))
			}
			if _, ok := pendingToolCallIDs[toolCallID]; !ok {
				if len(pendingToolCallIDs) == 0 {
					return invalidParam(fmt.Sprintf("messages[%d]", i),
						"tool message must follow an assistant message with tool_calls")
				}
				return invalidParam(fmt.Sprintf("messages[%d].tool_call_id", i),
					fmt.Sprintf("unknown tool_call_id %q", toolCallID))
			}
			delete(pendingToolCallIDs, toolCallID)
			completedToolCallIDs[toolCallID] = struct{}{}
			continue
		}
		if len(pendingToolCallIDs) > 0 && opts.enforceToolAdjacency {
			return invalidParam(fmt.Sprintf("messages[%d]", i),
				"non-tool message cannot appear before all pending tool_calls have tool results")
		}
		completedToolCallIDs = map[string]struct{}{}
		if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
			if opts.enforceToolAdjacency {
				pendingToolCallIDs = make(map[string]struct{}, len(msg.ToolCalls))
			}
			for j, tc := range msg.ToolCalls {
				toolCallID := strings.TrimSpace(tc.ID)
				if toolCallID == "" {
					return invalidParam(fmt.Sprintf("messages[%d].tool_calls[%d].id", i, j),
						"tool_call id is required")
				}
				if _, exists := pendingToolCallIDs[toolCallID]; exists {
					return invalidParam(fmt.Sprintf("messages[%d].tool_calls[%d].id", i, j),
						fmt.Sprintf("duplicate tool_call id %q", toolCallID))
				}
				pendingToolCallIDs[toolCallID] = struct{}{}
			}
		}
	}
	if len(pendingToolCallIDs) > 0 {
		return invalidParam("messages",
			"assistant tool_calls must be followed by matching tool messages")
	}
	if !hasUserOrAsst {
		return invalidParam("messages",
			"at least one user or assistant message is required")
	}
	return nil
}

// validateMessageContent enforces the OpenAI content shape: string or array
// of content parts. Empty content is allowed only for assistant tool calls
// and tool results (B-10).
func validateMessageContent(msg model.StandardMessage, i int) error {
	// Empty json.RawMessage means the client sent `"content":null` collapsed
	// or didn't send the field at all. Either is illegal except for
	// assistant+tool_calls.
	if len(msg.Content) == 0 {
		if messageAllowsEmptyContent(msg) {
			return nil
		}
		return invalidParam(fmt.Sprintf("messages[%d].content", i),
			"content is required for non-assistant messages")
	}
	trimmed := bytes.TrimSpace(msg.Content)
	if bytes.Equal(trimmed, []byte("null")) {
		if messageAllowsEmptyContent(msg) {
			return nil
		}
		return invalidParam(fmt.Sprintf("messages[%d].content", i),
			"content must not be null for non-assistant messages")
	}
	// First byte determines shape: " = string, [ = array of parts.
	if len(trimmed) == 0 {
		return invalidParam(fmt.Sprintf("messages[%d].content", i),
			"content is empty")
	}
	switch trimmed[0] {
	case '"':
		// string form — always valid
		return nil
	case '[':
		if bytes.Equal(trimmed, []byte("[]")) {
			if messageAllowsEmptyContent(msg) {
				return nil
			}
			return invalidParam(fmt.Sprintf("messages[%d].content", i),
				"content array must be non-empty")
		}
		if containsAnthropicSpecificOpenAIContentPart(trimmed) {
			return model.NewCrossProtocolContentNotAllowed(fmt.Sprintf("messages[%d].content", i),
				"cross_protocol_content_not_allowed: anthropic block in openai message content")
		}
		return nil
	default:
		return invalidParam(fmt.Sprintf("messages[%d].content", i),
			"content must be a string or array of content parts")
	}
}

func messageAllowsEmptyContent(msg model.StandardMessage) bool {
	if msg.Role == "assistant" && len(msg.ToolCalls) > 0 {
		return true
	}
	// `tool` role MAY have empty content in some OpenAI specs (the
	// tool_call_id carries the binding); keep lenient there to avoid
	// breaking legitimate multi-turn tool workflows.
	return msg.Role == "tool"
}

func normalizeEmptyArrayToolContent(rawBody []byte, std *model.StandardRequest) []byte {
	if std == nil || len(std.Messages) == 0 {
		return rawBody
	}
	changed := map[int]struct{}{}
	for i := range std.Messages {
		if !messageAllowsEmptyContent(std.Messages[i]) {
			continue
		}
		if !bytes.Equal(bytes.TrimSpace(std.Messages[i].Content), []byte("[]")) {
			continue
		}
		std.Messages[i].Content = nil
		changed[i] = struct{}{}
	}
	if len(changed) == 0 {
		return rawBody
	}
	if normalized, err := normalizeRawBodyEmptyArrayToolContent(rawBody, changed); err == nil {
		return normalized
	}
	if normalized, err := json.Marshal(std); err == nil {
		return normalized
	}
	return rawBody
}

func normalizeRawBodyEmptyArrayToolContent(rawBody []byte, messageIndexes map[int]struct{}) ([]byte, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return nil, err
	}
	rawMessages, ok := body["messages"]
	if !ok {
		return rawBody, nil
	}
	var messages []map[string]json.RawMessage
	if err := json.Unmarshal(rawMessages, &messages); err != nil {
		return nil, err
	}
	for index := range messageIndexes {
		if index < 0 || index >= len(messages) {
			continue
		}
		if bytes.Equal(bytes.TrimSpace(messages[index]["content"]), []byte("[]")) {
			messages[index]["content"] = json.RawMessage("null")
		}
	}
	normalizedMessages, err := json.Marshal(messages)
	if err != nil {
		return nil, err
	}
	body["messages"] = normalizedMessages
	return json.Marshal(body)
}

func containsAnthropicSpecificOpenAIContentPart(raw []byte) bool {
	var parts []struct {
		Type   string          `json:"type"`
		Source json.RawMessage `json:"source,omitempty"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil || len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		switch part.Type {
		case "tool_use", "tool_result":
			return true
		case "image":
			if isJSONObject(part.Source) {
				return true
			}
		}
	}
	return false
}

func isJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}'
}

// validateTools enforces the OpenAI tools[] schema at ingress. Function tools
// are structurally validated; known non-function/server-side tools are allowed
// only when StandardTool.Raw preserved their original wire payload. Unknown
// tool types still fail closed so misspellings do not bypass capability
// admission.
func validateTools(tools []model.StandardTool) error {
	for i, t := range tools {
		if t.Type == "" {
			return invalidParam(fmt.Sprintf("tools[%d].type", i),
				"type is required")
		}
		if t.Type != "function" {
			if len(t.Raw) == 0 {
				return invalidParam(fmt.Sprintf("tools[%d]", i),
					"non-function tools must preserve raw payload")
			}
			if !isKnownNonFunctionToolType(t.Type) {
				return invalidParam(fmt.Sprintf("tools[%d].type", i),
					fmt.Sprintf("unsupported non-function tool type %q", t.Type))
			}
			continue
		}
		if t.Function.Name == "" {
			return invalidParam(fmt.Sprintf("tools[%d].function.name", i),
				"name is required")
		}
		if len(t.Function.Parameters) > 0 {
			// parameters, when present, must be a JSON object (JSON Schema).
			trimmed := bytes.TrimSpace(t.Function.Parameters)
			if len(trimmed) == 0 || trimmed[0] != '{' {
				return invalidParam(fmt.Sprintf("tools[%d].function.parameters", i),
					"must be a JSON Schema object")
			}
		}
	}
	return nil
}

func isKnownNonFunctionToolType(toolType string) bool {
	switch strings.ToLower(strings.TrimSpace(toolType)) {
	case "web_search", "web_search_preview",
		"file_search",
		"code_interpreter",
		"image_generation",
		"computer_use", "computer_use_preview",
		"mcp",
		"custom",
		"web_search_20250305",
		"code_execution", "code_execution_20250522",
		"bash_20250124",
		"text_editor_20250124", "text_editor_20250429",
		"computer_20241022", "computer_20250124":
		return true
	default:
		return false
	}
}

// validateToolChoice enforces the OpenAI tool_choice semantics relative to
// the tools[] array. B-06 (P-62).
//
// Accepted shapes:
//   - absent / null → no-op
//   - "none" / "auto" → no-op
//   - "required" → tools[] must be non-empty
//   - {type:"function", function:{name:X}} → X must be in tools[].function.name
//   - {type:"auto"|"none"|"required"} → accepted as SDK compatibility aliases
func validateToolChoice(raw json.RawMessage, tools []model.StandardTool) error {
	if len(raw) == 0 {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) == "null" {
		return nil
	}
	// String form first.
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return invalidParam("tool_choice", "must be string or object")
		}
		switch strings.ToLower(s) {
		case "none", "auto":
			return nil
		case "required":
			if len(tools) == 0 {
				return invalidParam("tool_choice",
					"'required' requires non-empty tools array")
			}
			return nil
		default:
			return invalidParam("tool_choice",
				fmt.Sprintf("must be 'none' / 'auto' / 'required' or object, got %q", s))
		}
	}
	// Object form.
	if trimmed[0] != '{' {
		return invalidParam("tool_choice", "must be string or object")
	}
	var obj struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return invalidParam("tool_choice", "must be string or object")
	}
	switch strings.ToLower(strings.TrimSpace(obj.Type)) {
	case "auto", "none":
		return nil
	case "required", "any":
		if len(tools) == 0 {
			return invalidParam("tool_choice",
				"'required' requires non-empty tools array")
		}
		return nil
	}
	if obj.Type != "function" {
		return invalidParam("tool_choice.type",
			fmt.Sprintf("must be 'function', got %q", obj.Type))
	}
	if obj.Function.Name == "" {
		return invalidParam("tool_choice.function.name", "required when type=function")
	}
	for _, t := range tools {
		if t.IsFunction() && t.Function.Name == obj.Function.Name {
			return nil
		}
	}
	return invalidParam("tool_choice.function.name",
		fmt.Sprintf("tool %q not present in tools[]", obj.Function.Name))
}

// validateResponseFormat enforces the OpenAI ResponseFormat type enum at the
// ingress layer. Returns 400 invalid_request for shape / enum violations so
// SDK clients get a precise error instead of a 422 capability_not_supported.
//
// Allowed shapes:
//   - absent / null literal → no-op
//   - {"type":"text"} / {"type":"json_object"} / {"type":"json_schema",...}
//   - {"type":""} or {} (missing type) — treated as no-op (real OpenAI is lenient)
//
// Rejected:
//   - non-object JSON (string / array / number)
//   - object with unknown `type` value
func validateResponseFormat(raw []byte) error {
	if len(raw) == 0 {
		return nil
	}
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) == "null" {
		return nil
	}
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return invalidParam("response_format", "must be a JSON object")
	}
	var payload struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return invalidParam("response_format", "must be a JSON object")
	}
	switch strings.ToLower(strings.TrimSpace(payload.Type)) {
	case "", "text", "json_object", "json_schema":
		return nil
	default:
		return invalidParam("response_format.type",
			"must be one of [text, json_object, json_schema]")
	}
}

// populateClientContext extracts HTTP-level client metadata from the request
// and writes it into rc. Called by all 4 decoders to avoid duplication.
func populateClientContext(r *http.Request, rc *model.RequestContext) {
	rc.ClientIP = RealIP(r.RemoteAddr, r.Header.Get("X-Forwarded-For"), currentTrustedProxies())
	rc.UserAgent = r.Header.Get("User-Agent")
	rc.APIPath = r.URL.Path
	rc.ClientRequestID = canonicalClientRequestID(r.Header)
	rc.AppName = r.Header.Get("X-App-Name")
	rc.SessionID = r.Header.Get("X-Session-ID")
}

// populateStdContext derives analytics fields from the already-parsed StandardRequest.
// No-op if rc.Std is nil.
func populateStdContext(rc *model.RequestContext) {
	if rc.Std == nil {
		return
	}
	rc.EndUser = rc.Std.User
	rc.MessageCount = len(rc.Std.Messages)
	rc.HasToolCalls = len(rc.Std.Tools) > 0
	rc.HasVision = rc.HasVision || detectVision(rc.Std.Messages)
	rc.ModelParameters = extractModelParams(rc.Std)
	rc.Metadata = rc.Std.Metadata
	rc.Tags = rc.Std.Tags
	rc.RequiresUpstreamBodyRewrite = requiresUpstreamBodyRewrite(rc.Std)
	rc.RequestFeatures.Stream = rc.Std.Stream
	rc.RequestFeatures.HasTools = len(rc.Std.Tools) > 0
	rc.RequestFeatures.HasVision = rc.HasVision
	rc.RequestFeatures.Reasoning = rc.Std.ResolveReasoning() != nil
	rc.RequestFeatures.JSONMode = hasJSONResponseFormat(rc.Std.ResponseFormat)
	rc.RequestFeatures.ResponsesStateful = rc.Std.PreviousResponseID != "" || rc.Std.Store != nil || rc.Std.Truncation != ""
	rc.RequestRequirement = model.BuildRequestRequirement(rc)
}

func hasJSONResponseFormat(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var payload struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(payload.Type)) {
	case "json_object", "json_schema":
		return true
	default:
		return false
	}
}

// requiresUpstreamBodyRewrite reports whether the parsed StandardRequest
// carries any field that the convert layer would mutate before sending
// upstream — meaning zero-copy fast-path passthrough is unsafe.
//
// PR-22V: data-driven via fieldpolicy.AllFields(). A field disqualifies
// fast-path iff (a) it's set on the request AND (b) at least one known
// provider has a non-Preserve policy for it. New fields participate by
// registering a PolicyFor row plus an IsFieldSet case; no change here.
//
// Provider is unknown at decode time, so we use the AnyProviderRewrites
// projection — conservative but exact: if every provider preserves a
// given field, fast-path is safe regardless of which one we'll pick.
func requiresUpstreamBodyRewrite(std *model.StandardRequest) bool {
	if std == nil {
		return false
	}
	for _, f := range fieldpolicy.AllFields() {
		if fieldpolicy.IsFieldSet(std, f) && fieldpolicy.AnyProviderRewrites(f) {
			return true
		}
	}
	return false
}

// detectCacheWriteTTL extracts the literal cache_control.ttl string from
// the raw request body, or "" if cache_control is absent / ttl is unset /
// ttl is not a string.
//
// Opaque pass-through: this function MUST NOT interpret, enumerate, or
// fabricate TTL values. Whatever the upstream-bound request says, that's
// what flows downstream. Cost computation in control-server looks the
// value up against model_tariff_dimensions; unknown buckets fall back
// to the main tariff rate.
//
// Why byte-scan vs the parsed Std — Std normalization may drop or rename
// cache_control fields when converting from Anthropic-style to our
// internal StandardRequest, so the raw body is the only reliable source.
//
// See docs (control-server): docs/superpowers/specs/2026-05-10-cache-write-ttl-design.md
func detectCacheWriteTTL(rawBody []byte) string {
	if len(rawBody) == 0 || !bytes.Contains(rawBody, []byte(`"cache_control"`)) {
		return ""
	}
	return extractStringField(rawBody, "ttl", 32)
}

// extractStringField returns the literal string value of the first
// occurrence of `"<key>": "<value>"` in rawBody, with up to maxLen
// bytes in the value. Returns "" when:
//   - the key is not present
//   - the value is not a JSON string (number, null, object, etc.)
//   - the value's length exceeds maxLen (defensive cap)
//   - the value is the empty string
//
// Intentionally minimal: no JSON escape handling, no duplicate-key
// precedence, no nested-key navigation. Callers should pre-filter via
// bytes.Contains on a parent key when ambiguity is possible (see
// detectCacheWriteTTL gating on "cache_control"). Suitable for
// observability signals where the value space is short ASCII.
func extractStringField(rawBody []byte, key string, maxLen int) string {
	needle := make([]byte, 0, len(key)+2)
	needle = append(needle, '"')
	needle = append(needle, key...)
	needle = append(needle, '"')
	idx := bytes.Index(rawBody, needle)
	if idx < 0 {
		return ""
	}
	p := idx + len(needle)
	p = skipWhitespace(rawBody, p)
	if p >= len(rawBody) || rawBody[p] != ':' {
		return ""
	}
	p = skipWhitespace(rawBody, p+1)
	if p >= len(rawBody) || rawBody[p] != '"' {
		return ""
	}
	p++
	end := bytes.IndexByte(rawBody[p:], '"')
	if end <= 0 || end > maxLen {
		return ""
	}
	return string(rawBody[p : p+end])
}

func skipWhitespace(b []byte, p int) int {
	for p < len(b) {
		c := b[p]
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			return p
		}
		p++
	}
	return p
}

// detectVision returns true if any message content contains an image block.
// Uses bytes.Contains on the raw json.RawMessage for performance (no full parse needed).
func detectVision(messages []model.StandardMessage) bool {
	for _, msg := range messages {
		if bytes.Contains(msg.Content, []byte(`"image_url"`)) ||
			bytes.Contains(msg.Content, []byte(`"image"`)) {
			return true
		}
	}
	return false
}

// extractModelParams collects sampling parameters into a flat map for analytics.
// Returns nil if no params are set (avoids allocation for plain requests).
func extractModelParams(std *model.StandardRequest) map[string]any {
	p := make(map[string]any)
	if std.Temperature != nil {
		p["temperature"] = *std.Temperature
	}
	if std.TopP != nil {
		p["top_p"] = *std.TopP
	}
	if std.MaxTokens > 0 {
		p["max_tokens"] = std.MaxTokens
	}
	if std.N != nil {
		p["n"] = *std.N
	}
	if std.Seed != nil {
		p["seed"] = *std.Seed
	}
	if std.FrequencyPenalty != nil {
		p["frequency_penalty"] = *std.FrequencyPenalty
	}
	if std.PresencePenalty != nil {
		p["presence_penalty"] = *std.PresencePenalty
	}
	if len(std.StreamOptions) > 0 {
		var streamOptions struct {
			IncludeUsage *bool `json:"include_usage,omitempty"`
		}
		if json.Unmarshal(std.StreamOptions, &streamOptions) == nil && streamOptions.IncludeUsage != nil {
			p["stream_options.include_usage"] = *streamOptions.IncludeUsage
		}
	}
	if len(p) == 0 {
		return nil
	}
	return p
}
