package convert

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/capabilityspec"
	"github.com/tokenplatform/gateway/internal/fieldpolicy"
	"github.com/tokenplatform/gateway/internal/model"
)

// filterFunctionTools returns the subset of tools that Compatible
// adapters (Chat Completions / Anthropic / Gemini) can actually emit:
// type="function" with no Raw payload override. The dropped slice is
// returned for caller-side observability (warn / rc.Hints.DroppedBuiltinTools).
// Both slices are nil when input is empty / all-function so callers can
// keep their existing nil checks.
//
// Lives here (convert package) on purpose: this is THE place that "I
// drop these tools" becomes truth, not a prediction. Decoder layer is
// not allowed to call this — see the decoder/convert separation
// principle documented on model.StandardTool.
func filterFunctionTools(tools []model.StandardTool) (keep []model.StandardTool, dropped []string) {
	if len(tools) == 0 {
		return nil, nil
	}
	keep = make([]model.StandardTool, 0, len(tools))
	seen := make(map[string]struct{}, len(tools))
	for _, t := range tools {
		if t.IsFunction() {
			keep = append(keep, t)
			continue
		}
		key := t.Type
		if key == "" {
			key = "(empty_type)"
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		dropped = append(dropped, key)
	}
	if len(keep) == 0 {
		keep = nil
	}
	return keep, dropped
}

// warnNonFunctionToolsDropped emits the canonical "we dropped these
// server-side tools because the target adapter is Compatible-mode"
// warn. Called by every Compatible adapter that filtered tools, with
// adapter name (openai / anthropic / gemini) for triage.
func warnNonFunctionToolsDropped(adapter string, std *model.StandardRequest, dropped []string) {
	if len(dropped) == 0 {
		return
	}
	slog.Warn("convert: non-function tools dropped (Compatible-mode adapter cannot honor)",
		"adapter", adapter,
		"model", std.Model,
		"dropped_types", dropped,
	)
}

// StandardToOpenAI converts a StandardRequest into an OpenAI-compatible JSON
// body. Since the standard format is already OpenAI-shaped, this is mostly a
// passthrough with model-name substitution and stripping of fields that other
// providers introduced (Anthropic's Thinking, Gemini's TopK / SafetySettings).
//
// User-supplied Metadata and Tags (see model.StandardRequest comments) are
// also stripped today: this is a **forwarding-policy** decision (the current
// policy is "don't pass user labels upstream"), NOT a "platform-internal"
// status. Task #22 will introduce a per-provider capability registry that
// makes this decision data-driven (preserve / adapt / drop / reject); same
// registry will drive fast-path eligibility (task #26). Until then the
// strip happens here and the fast path bails on Metadata/Tags presence via
// rc.RequiresUpstreamBodyRewrite (set in ingress decoder).
func StandardToOpenAI(std *model.StandardRequest, opts Options) ([]byte, error) {
	if std == nil {
		return nil, errNilStandardRequest
	}

	out := *std
	// Drop non-function tools (web_search, custom, code_interpreter,
	// file_search, etc.) — Chat Completions only understands function
	// tools. The fact-based warn fires here, after the routing decision
	// has effectively chosen "Chat-compat path"; decoder layer cannot
	// emit this warn because at decode time the chosen api_type is
	// still unknown. See model.StandardTool doc for the design rule.
	if kept, dropped := filterFunctionTools(std.Tools); len(dropped) > 0 {
		out.Tools = kept
		warnNonFunctionToolsDropped("openai", std, dropped)
	}
	out.Model = opts.UpstreamModel
	// User Metadata/Tags: forwarding decision delegated to the central
	// fieldpolicy registry. Today every provider has Drop for both fields,
	// so behavior is identical to the previous hard-coded `out.Metadata=nil`.
	// Wiring the registry here makes the decision data-driven — flipping
	// the policy in one place (fieldpolicy/fieldpolicy.go) changes
	// forwarding without touching this file.
	if fieldpolicy.PolicyFor(fieldpolicy.ProviderOpenAI, fieldpolicy.FieldMetadata) == fieldpolicy.Drop {
		out.Metadata = nil
	}
	if fieldpolicy.PolicyFor(fieldpolicy.ProviderOpenAI, fieldpolicy.FieldTags) == fieldpolicy.Drop {
		out.Tags = nil
	}
	// Cross-protocol fields that don't exist on OpenAI's API. Binding-scoped
	// provider extension profiles may opt selected fields back into preserve
	// for OpenAI-compatible vendors (e.g. MiniMax thinking/reasoning_split).
	if !preserveRequestField(opts, "thinking") {
		out.Thinking = nil
	}
	if !preserveRequestField(opts, "reasoning_split") {
		out.ReasoningSplit = nil
	}
	out.ThinkingBudget = nil // Gemini-only field
	out.TopK = nil           // Anthropic/Gemini only
	out.SafetySettings = nil // Gemini-only field
	// OpenAI Responses-only stateful fields. Chat Completions rejects unknown
	// fields with 422 on strict modes; emulated binding (PR-22BB) routes
	// /v1/responses to Chat upstreams via this same converter so the drop
	// must happen here. standard.go:189-191 long claimed
	// "silent-dropped for any other upstream" — this aligns implementation
	// with that comment.
	out.PreviousResponseID = ""
	out.Store = nil
	out.Truncation = ""
	if err := rejectAnthropicSpecificOpenAIBlocks(std.Messages); err != nil {
		return nil, err
	}
	out.Messages = append([]model.StandardMessage(nil), std.Messages...)

	// task #94: 把内部统一的 MaxTokens 转写到 wire 字段 max_completion_tokens 上。
	// 该字段是 OpenAI 现代 API 的推荐字段：
	//   - o1 / o3 / o4 系列：max_tokens 已 deprecated（被忽略且可能让模型耗尽
	//     reasoning token 后没钱说话），只接受 max_completion_tokens
	//   - gpt-4o / gpt-4 / gpt-3.5：两个字段都接受
	// 同时输出两个字段会被 OpenAI 422，所以 MaxTokens 清零、用 MaxCompletionTokens。
	if out.MaxTokens > 0 {
		out.MaxCompletionTokens = out.MaxTokens
		out.MaxTokens = 0
	}
	if err := ApplyOpenAIRequestParamPolicy(&out, opts); err != nil {
		return nil, err
	}

	// Resolve unified Reasoning into the legacy `reasoning_effort` field
	// that Chat Completions consumes, then drop the unified Reasoning
	// struct itself so we don't ship `reasoning: {...}` to upstreams that
	// only know `reasoning_effort`.
	out.Reasoning = nil
	if resolved := std.ResolveReasoning(); resolved != nil {
		effort := resolved.Effort
		if effort == "" && resolved.BudgetTokens > 0 {
			effort = BudgetToEffort(resolved.BudgetTokens)
		}
		if effort != "" {
			eff := effort
			out.ReasoningEffort = &eff
		}
	}

	if len(std.ToolChoice) > 0 {
		toolChoice, err := normalizeOpenAIToolChoice(std.ToolChoice)
		if err != nil {
			return nil, err
		}
		out.ToolChoice = toolChoice
	}
	if len(std.ResponseFormat) > 0 {
		responseFormat, err := normalizeOpenAIResponseFormat(std.ResponseFormat)
		if err != nil {
			return nil, err
		}
		out.ResponseFormat = responseFormat
	}

	return json.Marshal(out)
}

// ResponsesToOpenAIChat converts a decoded Responses API request into a Chat
// Completions body for explicit responses_to_chat emulation.
//
// It deliberately differs from StandardToOpenAI only where the Responses
// bridge contract needs chat-emulation semantics:
//   - max_output_tokens (stored internally as MaxTokens) becomes max_tokens,
//     matching LiteLLM's Responses->Chat bridge and GLM's chat-only surface.
//   - stream=true forces stream_options.include_usage=true so the synthesized
//     response.completed event can carry usage.
//   - Responses state fields remain gateway-only and are not forwarded.
func ResponsesToOpenAIChat(std *model.StandardRequest, opts Options) ([]byte, error) {
	body, err := StandardToOpenAI(std, opts)
	if err != nil {
		return nil, err
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, err
	}
	if value, ok := wire["max_completion_tokens"]; ok {
		wire["max_tokens"] = value
		delete(wire, "max_completion_tokens")
	}
	delete(wire, "previous_response_id")
	delete(wire, "store")
	delete(wire, "truncation")
	if std != nil && std.Stream {
		if err := forceStreamIncludeUsage(wire); err != nil {
			return nil, err
		}
	}
	return json.Marshal(wire)
}

func forceStreamIncludeUsage(wire map[string]json.RawMessage) error {
	streamOptions := map[string]any{}
	if raw, ok := wire["stream_options"]; ok && len(raw) > 0 {
		var existing map[string]any
		if err := json.Unmarshal(raw, &existing); err == nil && existing != nil {
			streamOptions = existing
		}
	}
	streamOptions["include_usage"] = true
	raw, err := json.Marshal(streamOptions)
	if err != nil {
		return err
	}
	wire["stream_options"] = raw
	return nil
}

func preserveRequestField(opts Options, field string) bool {
	switch opts.RequestFieldDisposition[field] {
	case capabilityprofile.FieldActionPreserve, capabilityprofile.FieldActionPassthroughRaw:
		return true
	default:
		return false
	}
}

// ApplyOpenAIRequestParamPolicy applies binding-scoped OpenAI-compatible
// request parameter policy to a request body that is about to be marshaled to
// Chat Completions wire shape. Dedicated bridges use this helper so the
// planner-stamped OutboundSpec policy is honored without routing through the
// default StandardToOpenAI converter.
func ApplyOpenAIRequestParamPolicy(out *model.StandardRequest, opts Options) error {
	for _, decision := range EvaluateOpenAIRequestParamPolicy(out, opts.RequestParamPolicy) {
		switch decision.Action {
		case capabilityprofile.ParamPolicyActionPreserve:
			continue
		case capabilityprofile.ParamPolicyActionOmit, capabilityprofile.ParamPolicyActionOmitWithWarning:
			if err := ensureCompatibilityActionAllowed(decision.Action, decision.Param, opts); err != nil {
				return err
			}
			omitOpenAIParam(out, decision.Param)
		case capabilityprofile.ParamPolicyActionNormalize, capabilityprofile.ParamPolicyActionNormalizeWithWarning:
			if err := ensureCompatibilityActionAllowed(decision.Action, decision.Param, opts); err != nil {
				return err
			}
			if err := normalizeOpenAIParam(out, decision.Param, decision.Policy.FixedValue); err != nil {
				return err
			}
		case capabilityprofile.ParamPolicyActionReject:
			return fmt.Errorf("request_param_policy_reject: param=%s value=%s fixed_value=%s", decision.Param, decision.ClientValue, decision.Policy.FixedValue)
		}
	}
	return nil
}

func ensureCompatibilityActionAllowed(action, param string, opts Options) error {
	switch action {
	case capabilityprofile.ParamPolicyActionOmitWithWarning, capabilityprofile.ParamPolicyActionNormalizeWithWarning:
		if !capabilityprofile.CompatibilityOpenAIClientDefaultsEnabled(opts.CompatibilityMode) {
			return fmt.Errorf("request_param_policy_compatibility_disabled: param=%s action=%s", param, action)
		}
	}
	return nil
}

type RequestParamPolicyDecision struct {
	Param       string
	FieldPath   string
	Action      string
	ClientValue string
	Policy      capabilityprofile.RequestParamPolicy
}

func EvaluateOpenAIRequestParamPolicy(std *model.StandardRequest, policies map[string]capabilityprofile.RequestParamPolicy) []RequestParamPolicyDecision {
	if std == nil || len(policies) == 0 {
		return nil
	}
	out := make([]RequestParamPolicyDecision, 0, len(policies))
	for param, policy := range policies {
		current, present := openAIParamValue(std, param)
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
		out = append(out, RequestParamPolicyDecision{
			Param:       param,
			FieldPath:   "$." + param,
			Action:      action,
			ClientValue: current,
			Policy:      policy,
		})
	}
	return out
}

func openAIParamValue(std *model.StandardRequest, param string) (string, bool) {
	switch param {
	case capabilityspec.ParamTemperature:
		if std.Temperature == nil {
			return "", false
		}
		return strconv.FormatFloat(*std.Temperature, 'g', -1, 64), true
	case capabilityspec.ParamTopP:
		if std.TopP == nil {
			return "", false
		}
		return strconv.FormatFloat(*std.TopP, 'g', -1, 64), true
	case capabilityspec.ParamPresencePenalty:
		if std.PresencePenalty == nil {
			return "", false
		}
		return strconv.FormatFloat(*std.PresencePenalty, 'g', -1, 64), true
	case capabilityspec.ParamFrequencyPenalty:
		if std.FrequencyPenalty == nil {
			return "", false
		}
		return strconv.FormatFloat(*std.FrequencyPenalty, 'g', -1, 64), true
	case capabilityspec.ParamN:
		if std.N == nil {
			return "", false
		}
		return strconv.Itoa(*std.N), true
	default:
		return "", false
	}
}

func omitOpenAIParam(std *model.StandardRequest, param string) {
	switch param {
	case capabilityspec.ParamTemperature:
		std.Temperature = nil
	case capabilityspec.ParamTopP:
		std.TopP = nil
	case capabilityspec.ParamPresencePenalty:
		std.PresencePenalty = nil
	case capabilityspec.ParamFrequencyPenalty:
		std.FrequencyPenalty = nil
	case capabilityspec.ParamN:
		std.N = nil
	}
}

func normalizeOpenAIParam(std *model.StandardRequest, param, fixedValue string) error {
	switch param {
	case capabilityspec.ParamTemperature:
		v, err := strconv.ParseFloat(fixedValue, 64)
		if err != nil {
			return fmt.Errorf("request_param_policy_normalize: param=%s invalid_fixed_value=%q", param, fixedValue)
		}
		std.Temperature = &v
	case capabilityspec.ParamTopP:
		v, err := strconv.ParseFloat(fixedValue, 64)
		if err != nil {
			return fmt.Errorf("request_param_policy_normalize: param=%s invalid_fixed_value=%q", param, fixedValue)
		}
		std.TopP = &v
	case capabilityspec.ParamPresencePenalty:
		v, err := strconv.ParseFloat(fixedValue, 64)
		if err != nil {
			return fmt.Errorf("request_param_policy_normalize: param=%s invalid_fixed_value=%q", param, fixedValue)
		}
		std.PresencePenalty = &v
	case capabilityspec.ParamFrequencyPenalty:
		v, err := strconv.ParseFloat(fixedValue, 64)
		if err != nil {
			return fmt.Errorf("request_param_policy_normalize: param=%s invalid_fixed_value=%q", param, fixedValue)
		}
		std.FrequencyPenalty = &v
	case capabilityspec.ParamN:
		v, err := strconv.Atoi(fixedValue)
		if err != nil {
			return fmt.Errorf("request_param_policy_normalize: param=%s invalid_fixed_value=%q", param, fixedValue)
		}
		std.N = &v
	}
	return nil
}

// StandardToOpenAIResponses converts a StandardRequest into the OpenAI
// `/v1/responses` Native wire shape. Unlike StandardToOpenAI, it:
//
//   - keeps Responses-only stateful fields (previous_response_id, store,
//     truncation) — the whole point of this endpoint is preserving them
//   - keeps ALL tools, including non-function types whose raw payload
//     was preserved by the decoder in StandardTool.Raw — server-side
//     tools (web_search, custom, code_interpreter, file_search etc.)
//     are exactly what /v1/responses was designed to execute
//   - keeps the unified Reasoning struct on wire (Responses understands
//     "reasoning":{effort/budget_tokens/...} directly)
//   - still strips fields owned by other protocols (Anthropic.Thinking,
//     Gemini.TopK / SafetySettings / ThinkingBudget) — Responses doesn't
//     understand those
//
// Used by the OpenAIResponses adapter's BuildRequest path when the
// inbound request CAN'T be byte-forwarded via BuildRequestRaw (e.g.
// upstream_model rename forces a body rewrite). The fast-path /
// passthrough case still uses BuildRequestRaw and skips this entirely.
func StandardToOpenAIResponses(std *model.StandardRequest, opts Options) ([]byte, error) {
	if std == nil {
		return nil, errNilStandardRequest
	}

	out := *std
	out.Model = opts.UpstreamModel

	// Strip user labels per current forwarding policy. Same fieldpolicy
	// gating as StandardToOpenAI — keep the two adapters consistent
	// until per-provider capability registry (task #22) takes over.
	if fieldpolicy.PolicyFor(fieldpolicy.ProviderOpenAI, fieldpolicy.FieldMetadata) == fieldpolicy.Drop {
		out.Metadata = nil
	}
	if fieldpolicy.PolicyFor(fieldpolicy.ProviderOpenAI, fieldpolicy.FieldTags) == fieldpolicy.Drop {
		out.Tags = nil
	}

	// Cross-protocol fields that Responses doesn't understand.
	out.Thinking = nil       // Anthropic-only
	out.ThinkingBudget = nil // Gemini-only
	out.TopK = nil           // Anthropic/Gemini only
	out.SafetySettings = nil // Gemini-only
	if err := rejectAnthropicSpecificOpenAIBlocks(std.Messages); err != nil {
		return nil, err
	}

	// max_tokens semantics: Responses uses max_output_tokens. Mirror the
	// renormalization StandardToOpenAI does so admission's MaxTokens
	// lands on the right wire field. responsesRequest decoder reads
	// max_output_tokens into rc.MaxTokens; here we marshal it back out
	// on the wire field the upstream expects. Since out is a copy of
	// std, we just leave MaxTokens unset on the wire alias below and
	// emit max_output_tokens via the wireBody struct.

	// Tools: ALL tools forwarded as-is. StandardTool.MarshalJSON emits
	// Raw verbatim for non-function types so e.g. web_search arrives at
	// upstream with every original field intact.
	out.Messages = append([]model.StandardMessage(nil), std.Messages...)

	if len(std.ToolChoice) > 0 {
		toolChoice, err := normalizeOpenAIToolChoice(std.ToolChoice)
		if err != nil {
			return nil, err
		}
		out.ToolChoice = toolChoice
	}
	if len(std.ResponseFormat) > 0 {
		responseFormat, err := normalizeOpenAIResponseFormat(std.ResponseFormat)
		if err != nil {
			return nil, err
		}
		out.ResponseFormat = responseFormat
	}

	return marshalOpenAIResponsesWireBody(out)
}

func rejectAnthropicSpecificOpenAIBlocks(messages []model.StandardMessage) error {
	for i, msg := range messages {
		if containsAnthropicSpecificOpenAIBlocks(msg.Content) {
			return model.NewCrossProtocolContentNotAllowed(
				fmt.Sprintf("messages[%d].content", i),
				"cross_protocol_content_not_allowed: anthropic block in openai outbound",
			)
		}
	}
	return nil
}

func containsAnthropicSpecificOpenAIBlocks(raw json.RawMessage) bool {
	var blocks []struct {
		Type   string          `json:"type"`
		Source json.RawMessage `json:"source,omitempty"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil || len(blocks) == 0 {
		return false
	}
	for _, block := range blocks {
		switch block.Type {
		case "tool_use", "tool_result":
			return true
		case "image":
			if isJSONObject(block.Source) {
				return true
			}
		}
	}
	return false
}

func isJSONObject(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")
}

type openAIResponsesInputMessage struct {
	Type    string          `json:"type,omitempty"`
	Role    string          `json:"role,omitempty"`
	Content json.RawMessage `json:"content"`
}

func marshalOpenAIResponsesWireBody(out model.StandardRequest) ([]byte, error) {
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, err
	}

	delete(wire, "messages")
	delete(wire, "max_tokens")
	delete(wire, "max_completion_tokens")

	input, instructions, err := openAIResponsesInputFromMessages(out.Messages)
	if err != nil {
		return nil, err
	}
	inputRaw, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	wire["input"] = inputRaw
	if instructions != "" {
		instructionsRaw, err := json.Marshal(instructions)
		if err != nil {
			return nil, err
		}
		wire["instructions"] = instructionsRaw
	}
	if out.MaxTokens > 0 {
		maxOutputRaw, err := json.Marshal(out.MaxTokens)
		if err != nil {
			return nil, err
		}
		wire["max_output_tokens"] = maxOutputRaw
	}

	return json.Marshal(wire)
}

func openAIResponsesInputFromMessages(messages []model.StandardMessage) ([]openAIResponsesInputMessage, string, error) {
	input := make([]openAIResponsesInputMessage, 0, len(messages))
	var instructions []string
	for _, msg := range messages {
		if msg.Role == "system" || msg.Role == "developer" {
			if text := openAIResponsesInstructionText(msg.Content); text != "" {
				instructions = append(instructions, text)
			}
			continue
		}
		content, err := openAIResponsesContentFromStandard(msg.Role, msg.Content)
		if err != nil {
			return nil, "", err
		}
		input = append(input, openAIResponsesInputMessage{
			Type:    "message",
			Role:    msg.Role,
			Content: content,
		})
	}
	return input, strings.Join(instructions, "\n\n"), nil
}

func openAIResponsesInstructionText(raw json.RawMessage) string {
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}

	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text,omitempty"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		texts := make([]string, 0, len(parts))
		for _, part := range parts {
			switch part.Type {
			case "text", "input_text", "output_text":
				if part.Text != "" {
					texts = append(texts, part.Text)
				}
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, "\n")
		}
	}

	return strings.TrimSpace(string(raw))
}

func openAIResponsesContentFromStandard(role string, raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return json.RawMessage("null"), nil
	}
	var parts []model.ContentPart
	if err := json.Unmarshal(raw, &parts); err != nil || len(parts) == 0 {
		return append(json.RawMessage(nil), raw...), nil
	}

	responsesParts := make([]map[string]any, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "text":
			textType := "input_text"
			if role == "assistant" {
				textType = "output_text"
			}
			responsesParts = append(responsesParts, map[string]any{
				"type": textType,
				"text": part.Text,
			})
		case "image_url":
			if part.ImageURL == nil || part.ImageURL.URL == "" {
				return append(json.RawMessage(nil), raw...), nil
			}
			item := map[string]any{
				"type":      "input_image",
				"image_url": part.ImageURL.URL,
			}
			if part.ImageURL.Detail != "" {
				item["detail"] = part.ImageURL.Detail
			}
			responsesParts = append(responsesParts, item)
		default:
			return append(json.RawMessage(nil), raw...), nil
		}
	}
	return json.Marshal(responsesParts)
}

func normalizeOpenAIToolChoice(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	var openAI struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &openAI); err == nil {
		if openAI.Type == "function" {
			return raw, nil
		}
		switch openAI.Type {
		case "tool":
			var native struct {
				Type string `json:"type"`
				Name string `json:"name"`
			}
			if err := json.Unmarshal(raw, &native); err == nil && native.Name != "" {
				return json.Marshal(map[string]any{
					"type": "function",
					"function": map[string]any{
						"name": native.Name,
					},
				})
			}
		case "any":
			return json.Marshal("required")
		case "auto":
			return json.Marshal("auto")
		}
	}

	var shorthand string
	if err := json.Unmarshal(raw, &shorthand); err == nil {
		switch shorthand {
		case "auto", "required", "none":
			return raw, nil
		}
	}

	return raw, nil
}

func normalizeOpenAIResponseFormat(raw json.RawMessage) (json.RawMessage, error) {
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
	if err := json.Unmarshal(raw, &anthropic); err == nil && anthropic.Format != nil {
		switch anthropic.Format.Type {
		case "text":
			return nil, nil
		case "json_schema":
			return json.Marshal(map[string]any{
				"type": "json_schema",
				"json_schema": map[string]any{
					"name":   "response",
					"schema": anthropic.Format.Schema,
				},
			})
		}
	}

	return raw, nil
}

func mustMarshalJSON(v any) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}
