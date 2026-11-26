package ingress

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// responsesModeHeader is the legacy per-request switch that used to
// flip /v1/responses into Native passthrough. PR-22AN.13 retires this
// surface: api_type=openai_responses on the resolved binding is now
// the canonical Native trigger. The header is ignored (with a
// deprecation warning) during the grace period and rejected with 400
// after.
const responsesModeHeader = "X-Gateway-Responses-Mode"

// responsesModeHeaderStrict returns true when the env var requesting
// immediate strict rejection is set. Default off — the gateway
// silently swallows the header (after one warn log) during the
// transition window so existing clients keep working until they're
// migrated off.
func responsesModeHeaderStrict() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("GATEWAY_RESPONSES_MODE_HEADER_STRICT")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// ingressRawFirstResponsesEnv is the G6 raw-first three-state switch for
// the /v1/responses decoder (design/G6-ingress-raw-first.md §3). Per-
// protocol switches stay independent (_GEMINI landed with commit D, _CHAT
// follows in a later phase). Resolved per request (mirrors
// responsesModeHeaderStrict) so tests and live rollback flip without
// redeploy.
const ingressRawFirstResponsesEnv = "GATEWAY_INGRESS_RAWFIRST_RESPONSES"

// responsesRawFirstMode resolves the three-state switch for the responses
// decoder (shared parser: rawfirst_mode.go). Unknown items no longer 400
// at decode under raw_first — the decoder registers a FeatureInventory
// mark and admits; the post-planner chain (responsesadmit →
// enforceResponsesContract → transport convert guard → bridge fail-closed
// reject) owns the rejection.
func responsesRawFirstMode() string {
	return ingressRawFirstModeFromEnv(ingressRawFirstResponsesEnv)
}

type responsesRequest struct {
	Model             string            `json:"model"`
	Input             json.RawMessage   `json:"input"`
	Instructions      string            `json:"instructions,omitempty"`
	Stream            bool              `json:"stream,omitempty"`
	MaxOutputTokens   int               `json:"max_output_tokens,omitempty"`
	Temperature       *float64          `json:"temperature,omitempty"`
	TopP              *float64          `json:"top_p,omitempty"`
	ToolChoice        json.RawMessage   `json:"tool_choice,omitempty"`
	ParallelToolCalls *bool             `json:"parallel_tool_calls,omitempty"`
	Text              responsesText     `json:"text,omitempty"`
	Metadata          map[string]string `json:"metadata,omitempty"`
	// Tags mirrors Chat Completions' tags[] — caller-provided labels that
	// flow into observability events for business-dimension aggregation
	// (cost center / environment / feature flag). 2026-05-18 (PR-22H):
	// added because the decoder was silently dropping the field, causing
	// every Responses-API request to come through with empty std.Tags.
	Tags []string `json:"tags,omitempty"`
	User string   `json:"user,omitempty"`
	// Tools captures the raw tool blobs so non-function types
	// (web_search, custom, code_interpreter, file_search, etc.) can
	// round-trip byte-for-byte through Native passthrough. Function
	// tools are structurally re-decoded in parseAllResponsesTools.
	Tools     []json.RawMessage `json:"tools,omitempty"`
	Reasoning *model.Reasoning  `json:"reasoning,omitempty"`
	// Stateful session fields (task #103): previous_response_id chains turns
	// to a prior response so the upstream can decrypt cached state; store
	// controls whether THIS turn's response is persistable on the upstream
	// (also drives our gateway-side affinity write); truncation tells the
	// upstream how to handle context overflow ("auto"/"disabled").
	PreviousResponseID string `json:"previous_response_id,omitempty"`
	Store              *bool  `json:"store,omitempty"`
	Truncation         string `json:"truncation,omitempty"`
}

type responsesText struct {
	Format json.RawMessage `json:"format,omitempty"`
}

type responsesTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type responsesInputItem struct {
	Type      string          `json:"type,omitempty"`
	Role      string          `json:"role,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	Text      string          `json:"text,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Output    json.RawMessage `json:"output,omitempty"`
}

type responsesContentItem struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	ImageURL json.RawMessage `json:"image_url,omitempty"`
	VideoURL json.RawMessage `json:"video_url,omitempty"`
	URL      string          `json:"url,omitempty"`
	Detail   string          `json:"detail,omitempty"`
}

type responsesImageRef struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

type responsesVideoRef struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

// DecodeResponsesRequest parses an OpenAI Responses API request into StandardRequest.
// It reuses the existing chat forwarding chain for both streaming and non-streaming calls.
func DecodeResponsesRequest(r *http.Request, timeoutMs ...int) (*model.RequestContext, error) {
	// PR-22AN.13: X-Gateway-Responses-Mode is being retired. Native vs
	// Compatible is now decided by the resolved api_type
	// (openai_responses → Native; otherwise → Compatible). The header
	// is preserved here only to surface deprecation feedback to
	// clients that haven't migrated yet.
	if r.Header.Get(responsesModeHeader) != "" {
		if responsesModeHeaderStrict() {
			return nil, model.ErrResponsesModeHeaderRetired
		}
		// One warn per request — operators consume from central logs.
		// PR-22AN umbrella's AN.13 spec mentions a richer DeprecationWarning
		// event with per-(provider,key) dedup; that lands separately so
		// the event-bus dependency stays out of the inbound decoder.
		slog.Warn("X-Gateway-Responses-Mode header is deprecated; configure protocol_bindings instead",
			"header_value", r.Header.Get(responsesModeHeader),
			"path", r.URL.Path,
		)
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, model.ErrPayloadTooLarge
		}
		return nil, model.ErrInvalidJSON
	}

	var req responsesRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, model.ErrInvalidJSON
	}
	if req.Model == "" {
		return nil, model.ErrMissingModel
	}
	// M-61 (audit follow-up to M-59, 2026-05-23): json.RawMessage captures
	// a literal "null" as 4 bytes, so `len() == 0` lets {"input": null}
	// slip through. parseResponsesInput then Unmarshal-into-string the
	// "null" literal successfully (Go's encoding/json treats null as the
	// zero-value for string targets), producing an empty user message
	// that gets forwarded upstream and burns quota on a silent client
	// mistake. Reject at the decoder boundary.
	if len(req.Input) == 0 || bytes.Equal(bytes.TrimSpace(req.Input), []byte("null")) {
		return nil, model.ErrMissingInput
	}
	rawFirstMode := responsesRawFirstMode()
	msgs, dispositions, inventory, err := parseResponsesInputWithDispositions(req.Input, rawFirstMode)
	// Divergence accounting (design §3/§4): shadow counts "raw-first would
	// have admitted this request" (upper bound — parse aborts at the first
	// unknown item, later validations can't run); raw_first counts "legacy
	// would have rejected this request" only when the request is actually
	// admitted. legacy_reject records no divergence — there is no configured
	// new behavior to diverge from.
	if !inventory.Empty() {
		switch rawFirstMode {
		case rawFirstModeShadow:
			observe.RecordIngressRawFirstDivergence("responses", rawFirstModeShadow)
		case rawFirstModeRawFirst:
			if err == nil {
				observe.RecordIngressRawFirstDivergence("responses", rawFirstModeRawFirst)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	if req.Instructions != "" {
		sys, _ := json.Marshal(req.Instructions)
		msgs = append([]model.StandardMessage{{
			Role:    "system",
			Content: sys,
		}}, msgs...)
	}

	tools, builtinToolTypes, err := parseAllResponsesTools(req.Tools)
	if err != nil {
		return nil, model.ErrInvalidJSON
	}
	std := &model.StandardRequest{
		Model:              req.Model,
		Messages:           msgs,
		Stream:             req.Stream,
		MaxTokens:          req.MaxOutputTokens,
		Temperature:        req.Temperature,
		TopP:               req.TopP,
		ToolChoice:         req.ToolChoice,
		ParallelToolCalls:  req.ParallelToolCalls,
		Metadata:           req.Metadata,
		Tags:               req.Tags,
		User:               req.User,
		Tools:              tools,
		ResponseFormat:     req.Text.Format,
		Reasoning:          req.Reasoning,
		PreviousResponseID: req.PreviousResponseID,
		Store:              req.Store,
		Truncation:         req.Truncation,
	}
	if req.Stream {
		std.StreamOptions = json.RawMessage(`{"include_usage":true}`)
	}

	timeout := 60000
	if len(timeoutMs) > 0 && timeoutMs[0] > 0 {
		timeout = timeoutMs[0]
	}
	rc := model.NewRequestContext(timeout)
	applyHTTPMetadata(rc, r)
	rc.InboundProtocol = "responses"
	rc.ResponseContract = model.ResponseContractResponses
	// PR-22AN.13: rc.ResponsesMode is now driven by the resolved
	// api_type, not by the X-Gateway-Responses-Mode header. The
	// decoder sets a safe default; the dispatch layer flips this to
	// Native iff plan.ResolvedApiType == "openai_responses". Stateful
	// fields are tolerated here (validation happens post-planner once
	// the api_type is known — see dispatch.go enforceResponsesContract).
	rc.ResponsesMode = model.ResponsesModeCompatible
	rc.Model = std.Model
	rc.Stream = std.Stream
	rc.MaxTokens = std.MaxTokens
	rc.BodySize = len(data)
	rc.RawBody = data
	rc.Std = std
	// G6: decoder-registered request facts (unknown input item types etc.).
	// Empty unless the raw-first switch admits marked requests — the后置
	// admission chain (responsesadmit / enforceResponsesContract / transport
	// convert guard) keys off this.
	rc.FeatureInventory = inventory
	rc.SetVendorExtra("cache_write_ttl", detectCacheWriteTTL(data))
	rc.CallType = "chat"
	rc.Hints.Model = std.Model
	rc.Hints.Stream = std.Stream
	rc.Hints.MsgCount = len(std.Messages)
	rc.Hints.HasTools = len(std.Tools) > 0
	rc.Hints.PreviousResponseID = std.PreviousResponseID
	// Decoder responsibility: record the FACT that the client sent these
	// builtin tool types. Whether they're actually dropped is a routing
	// decision belonging to convert/adapter layers (Compatible bindings
	// filter at convert time and warn there; Native passthrough preserves
	// them byte-for-byte). Decoder does not predict the path nor warn here.
	rc.Hints.BuiltinTools = builtinToolTypes
	for _, disposition := range dispositions {
		disposition.ProtocolFrom = rc.InboundProtocol
		rc.RecordFieldDisposition(disposition)
	}
	populateClientContext(r, rc)
	populateStdContext(rc)

	// BUG-2: range-check numeric parameters. Responses uses the same
	// numeric range envelope as OpenAI Chat (separate enum so future
	// drift is one-line).
	if err := ValidateStandardRequest(std, NumericProfileResponses); err != nil {
		return nil, err
	}
	return rc, nil
}

func parseResponsesInput(raw json.RawMessage) ([]model.StandardMessage, error) {
	msgs, _, _, err := parseResponsesInputWithDispositions(raw, rawFirstModeLegacyReject)
	return msgs, err
}

func parseResponsesInputWithDispositions(raw json.RawMessage, rawFirstMode string) ([]model.StandardMessage, []model.FieldDisposition, model.FeatureInventory, error) {
	var inventory model.FeatureInventory
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		content, _ := json.Marshal(asString)
		return []model.StandardMessage{{
			Role:    "user",
			Content: content,
		}}, nil, inventory, nil
	}

	var items []responsesInputItem
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return nil, nil, inventory, model.ErrInvalidInput
	}

	msgs := make([]model.StandardMessage, 0, len(items))
	msgInputIndices := make([][]int, 0, len(items))
	dispositions := make([]model.FieldDisposition, 0)
	pendingFunctionCalls := make([]model.ToolCall, 0)
	pendingFunctionCallInputIndices := make([]int, 0)
	flushFunctionCalls := func() {
		if len(pendingFunctionCalls) == 0 {
			return
		}
		toolCalls := append([]model.ToolCall(nil), pendingFunctionCalls...)
		inputIndices := append([]int(nil), pendingFunctionCallInputIndices...)
		msgs = append(msgs, model.StandardMessage{
			Role:      "assistant",
			ToolCalls: toolCalls,
		})
		msgInputIndices = append(msgInputIndices, inputIndices)
		pendingFunctionCalls = pendingFunctionCalls[:0]
		pendingFunctionCallInputIndices = pendingFunctionCallInputIndices[:0]
	}
	for i, item := range items {
		switch typ := strings.TrimSpace(item.Type); typ {
		case "", "message", "text", "input_text":
			flushFunctionCalls()
			role := normalizeResponsesRole(item.Role)
			if role == "" {
				role = "user"
			}

			content, err := parseResponsesContent(item)
			if err != nil {
				return nil, nil, inventory, err
			}
			msgs = append(msgs, model.StandardMessage{
				Role:    role,
				Content: content,
			})
			msgInputIndices = append(msgInputIndices, []int{i})
		case "function_call":
			msg, err := parseResponsesFunctionCall(item, i)
			if err != nil {
				return nil, nil, inventory, err
			}
			pendingFunctionCalls = append(pendingFunctionCalls, msg.ToolCalls...)
			pendingFunctionCallInputIndices = append(pendingFunctionCallInputIndices, i)
		case "function_call_output":
			flushFunctionCalls()
			msg, err := parseResponsesFunctionCallOutput(item, i)
			if err != nil {
				return nil, nil, inventory, err
			}
			msgs = append(msgs, msg)
			msgInputIndices = append(msgInputIndices, []int{i})
		case "reasoning":
			flushFunctionCalls()
			dispositions = append(dispositions, model.FieldDisposition{
				Direction:   model.FieldDirectionRequest,
				FieldPath:   fmt.Sprintf("$.input[%d]", i),
				Action:      model.FieldActionStripped,
				Reason:      "reasoning_item_not_forwardable",
				SourceStage: "client_request",
				TargetStage: "standard_request",
				RawBodyKind: "client_request",
			})
			continue
		default:
			// G6 (design/G6-ingress-raw-first.md §5 commit A/B): register the
			// FACT — FeatureInventory mark + shadow metric — in every mode.
			// The metric quantifies the现网 unknown-item distribution before
			// (and after) any behavior flips.
			if inventory.Add(model.FeatureMark{
				Kind:  model.FeatureKindResponsesItem,
				Value: typ,
				Path:  fmt.Sprintf("$.input[%d]", i),
			}) {
				observe.RecordIngressFeatureMark(model.FeatureKindResponsesItem, typ)
			}
			if rawFirstMode == rawFirstModeRawFirst {
				// Raw-first: the decoder no longer owns semantic rejection.
				// The item is not representable in rc.Std, so it is skipped
				// from the derived messages WITHOUT flushing a pending
				// function_call span (the item is invisible to the std
				// derivation; RawBody remains the forwarding truth). No
				// decode-time disposition is recorded — strip/drop/reject
				// facts belong to the executing layer (design R7): native
				// passthrough carries the item verbatim, the bridge rejects
				// fail-closed, and the transport convert guard rejects any
				// path that would silently lose it.
				continue
			}
			// legacy_reject / shadow: behavior == today, byte-for-byte.
			return nil, nil, inventory, unsupportedResponsesItemTypeError(i, typ)
		}
	}
	flushFunctionCalls()
	if len(msgs) == 0 {
		return nil, nil, inventory, model.ErrInvalidInput
	}
	// Responses input is not Chat messages[]: Codex can interleave reasoning,
	// assistant text, function_call, and function_call_output items. The raw
	// responses->chat bridge canonicalizes tool adjacency before upstream send.
	if err := validateMessagesAllowingInterleavedToolResults(msgs); err != nil {
		return nil, nil, inventory, rewriteResponsesMessagesParam(err, msgInputIndices)
	}
	return msgs, dispositions, inventory, nil
}

func rewriteResponsesMessagesParam(err error, msgInputIndices [][]int) error {
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	param := responsesInputParamForMessagesParam(apiErr.Param, msgInputIndices)
	if param == apiErr.Param {
		return err
	}
	copied := *apiErr
	copied.Param = param
	return &copied
}

func responsesInputParamForMessagesParam(param string, msgInputIndices [][]int) string {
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
	if inputIndex, mappedSuffix, ok := responsesFunctionCallParamForSuffix(indices, suffix); ok {
		return fmt.Sprintf("input[%d]%s", inputIndex, mappedSuffix)
	}
	return fmt.Sprintf("input[%d]%s", indices[0], suffix)
}

func responsesFunctionCallParamForSuffix(inputIndices []int, suffix string) (int, string, bool) {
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

// unsupportedResponsesItemTypeError delegates to the shared model
// constructor so decode-time (legacy/shadow) and post-planner (raw_first)
// rejects stay byte-identical (G6 R1/R5). Commit C relocated the wording
// there: the ingress-layer reject no longer blames the
// "stateless responses_to_chat bridge" for paths that never select it.
func unsupportedResponsesItemTypeError(index int, itemType string) *model.APIError {
	return model.UnsupportedResponsesItemTypeError(fmt.Sprintf("input[%d].type", index), itemType)
}

func parseResponsesContent(item responsesInputItem) (json.RawMessage, error) {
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

	var partsIn []responsesContentItem
	if err := json.Unmarshal(item.Content, &partsIn); err != nil {
		return nil, model.ErrInvalidInput
	}

	parts := make([]model.ContentPart, 0, len(partsIn))
	for _, part := range partsIn {
		switch part.Type {
		case "input_text", "output_text", "text":
			parts = append(parts, model.ContentPart{
				Type: "text",
				Text: part.Text,
			})
		case "input_image", "image_url":
			url, detail := parseResponsesImage(part)
			if url == "" {
				return nil, model.ErrInvalidInput
			}
			parts = append(parts, model.ContentPart{
				Type: "image_url",
				ImageURL: &model.ImageURLDetail{
					URL:    url,
					Detail: detail,
				},
			})
		case "input_video", "video_url":
			url, detail := parseResponsesVideo(part)
			if url == "" {
				return nil, model.ErrInvalidInput
			}
			parts = append(parts, model.ContentPart{
				Type: "video_url",
				VideoURL: &model.VideoURLDetail{
					URL:    url,
					Detail: detail,
				},
			})
		default:
			return nil, model.ErrInvalidInput
		}
	}
	return json.Marshal(parts)
}

func parseResponsesFunctionCall(item responsesInputItem, index int) (model.StandardMessage, error) {
	callID := strings.TrimSpace(item.CallID)
	if callID == "" {
		return model.StandardMessage{}, invalidParam(fmt.Sprintf("input[%d].call_id", index), "call_id is required for function_call items")
	}
	name := strings.TrimSpace(item.Name)
	if name == "" {
		return model.StandardMessage{}, invalidParam(fmt.Sprintf("input[%d].name", index), "name is required for function_call items")
	}
	args, err := responsesFunctionCallArguments(item.Arguments, index)
	if err != nil {
		return model.StandardMessage{}, err
	}
	return model.StandardMessage{
		Role: "assistant",
		ToolCalls: []model.ToolCall{{
			ID:   callID,
			Type: "function",
			Function: model.FunctionCall{
				Name:      name,
				Arguments: args,
			},
		}},
	}, nil
}

func responsesFunctionCallArguments(raw json.RawMessage, index int) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "{}", nil
	}
	var asString string
	if err := json.Unmarshal(trimmed, &asString); err == nil {
		if strings.TrimSpace(asString) == "" {
			return "{}", nil
		}
		return asString, nil
	}
	if !json.Valid(trimmed) {
		return "", invalidParam(fmt.Sprintf("input[%d].arguments", index), "arguments must be a JSON string or JSON value")
	}
	return string(trimmed), nil
}

func parseResponsesFunctionCallOutput(item responsesInputItem, index int) (model.StandardMessage, error) {
	callID := strings.TrimSpace(item.CallID)
	if callID == "" {
		return model.StandardMessage{}, invalidParam(fmt.Sprintf("input[%d].call_id", index), "call_id is required for function_call_output items")
	}
	content, err := responsesFunctionCallOutputContent(item.Output)
	if err != nil {
		return model.StandardMessage{}, err
	}
	return model.StandardMessage{
		Role:       "tool",
		ToolCallID: callID,
		Content:    content,
	}, nil
}

func responsesFunctionCallOutputContent(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return json.Marshal("")
	}
	var asString string
	if err := json.Unmarshal(trimmed, &asString); err == nil {
		return json.Marshal(asString)
	}
	if !json.Valid(trimmed) {
		return nil, model.ErrInvalidInput
	}
	return json.Marshal(string(trimmed))
}

func parseResponsesImage(part responsesContentItem) (string, string) {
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
	var ref responsesImageRef
	if err := json.Unmarshal(part.ImageURL, &ref); err == nil {
		return ref.URL, ref.Detail
	}
	return "", ""
}

func parseResponsesVideo(part responsesContentItem) (string, string) {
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
	var ref responsesVideoRef
	if err := json.Unmarshal(part.VideoURL, &ref); err == nil {
		return ref.URL, ref.Detail
	}
	return "", ""
}

// parseAllResponsesTools maps the Responses-API tools[] payload into the
// gateway's internal StandardTool slice WITHOUT dropping any tool.
//
// Two shapes:
//   - Function tools (type="function" with a name) are structurally
//     decoded into StandardTool.Function — convert/openai.go etc. consume
//     these directly.
//   - Every other type (web_search / web_search_preview / custom /
//     code_interpreter / file_search / ...) preserves the ORIGINAL wire
//     JSON in StandardTool.Raw so Native passthrough / openai_responses
//     convert emits byte-for-byte what the client sent, including any
//     vendor-specific fields the gateway doesn't structurally model.
//
// Returns the deduped type list (first-seen order) for observability —
// callers stash it on rc.Hints.BuiltinTools. Convert adapters that
// cannot honor non-function tools (Chat / Anthropic / Gemini) filter
// them at marshal time and emit their own factual warn there.
//
// Error is reserved for malformed JSON inside an individual tool blob.
// The caller upgrades it to invalid_json.
func parseAllResponsesTools(in []json.RawMessage) ([]model.StandardTool, []string, error) {
	if len(in) == 0 {
		return nil, nil, nil
	}
	out := make([]model.StandardTool, 0, len(in))
	var seenTypes []string
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		if len(raw) == 0 {
			continue
		}
		var head responsesTool
		if err := json.Unmarshal(raw, &head); err != nil {
			return nil, nil, err
		}
		if head.Type == "function" && head.Name != "" {
			out = append(out, model.StandardTool{
				Type: "function",
				Function: model.ToolFunction{
					Name:        head.Name,
					Description: head.Description,
					Parameters:  head.Parameters,
				},
			})
			continue
		}
		// Server-side / built-in tool: preserve full wire payload in
		// Raw so Native passthrough round-trips every field. Type still
		// set on the struct so convert filters can inspect it without
		// parsing Raw.
		toolType := head.Type
		if toolType == "" {
			toolType = "(empty_type)"
		}
		rawCopy := make(json.RawMessage, len(raw))
		copy(rawCopy, raw)
		out = append(out, model.StandardTool{
			Type: toolType,
			Raw:  rawCopy,
		})
		if _, ok := seen[toolType]; ok {
			continue
		}
		seen[toolType] = struct{}{}
		seenTypes = append(seenTypes, toolType)
	}
	if len(out) == 0 {
		out = nil
	}
	return out, seenTypes, nil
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
