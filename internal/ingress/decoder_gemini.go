package ingress

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

const codeUnsupportedGeminiPart = "unsupported_gemini_part"

// ingressRawFirstGeminiEnv is the G6 raw-first three-state switch for the
// Gemini decoder (design/G6-ingress-raw-first.md §3 Phase G, commit D).
// Same tri-state parser as GATEWAY_INGRESS_RAWFIRST_RESPONSES (R1),
// resolved per request so live rollback flips without redeploy.
const ingressRawFirstGeminiEnv = "GATEWAY_INGRESS_RAWFIRST_GEMINI"

// geminiRawFirstMode resolves the three-state switch for the gemini
// decoder (shared parser: rawfirst_mode.go). Under raw_first, part fields
// outside the mapping vocabulary (executableCode / codeExecutionResult /
// unknown fields) no longer 400 at decode — they register a
// FeatureInventory mark AND fold into the existing rc.GeminiNativeParts
// marker, so the transport's established post-planner reject
// (gemini_native_parts_require_passthrough, transport.go) fail-closes
// every path that cannot forward the raw bytes, while gemini same-wire
// raw passthrough forwards the client body verbatim.
func geminiRawFirstMode() string {
	return ingressRawFirstModeFromEnv(ingressRawFirstGeminiEnv)
}

// geminiRequest is the Gemini generateContent request format.
// Design ref: 网关接口规范.md — Gemini /v1beta/models/{model}:generateContent
type geminiRequest struct {
	Contents          []geminiContent  `json:"contents"`
	SystemInstruction *geminiContent   `json:"systemInstruction,omitempty"`
	GenerationConfig  *geminiGenConfig `json:"generationConfig,omitempty"`
	Tools             json.RawMessage  `json:"tools,omitempty"`
	SafetySettings    json.RawMessage  `json:"safetySettings,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text                string                     `json:"text,omitempty"`
	InlineData          *geminiInlineData          `json:"inlineData,omitempty"`
	FunctionCall        json.RawMessage            `json:"functionCall,omitempty"`
	FunctionResponse    json.RawMessage            `json:"functionResponse,omitempty"`
	FileData            json.RawMessage            `json:"fileData,omitempty"`
	ExecutableCode      json.RawMessage            `json:"executableCode,omitempty"`
	CodeExecutionResult json.RawMessage            `json:"codeExecutionResult,omitempty"`
	UnknownFields       map[string]json.RawMessage `json:"-"`
}

type geminiInlineData struct {
	MIMEType string `json:"mimeType"`
	Data     string `json:"data"` // base64
}

func (p *geminiPart) UnmarshalJSON(data []byte) error {
	type geminiPartWire struct {
		Text                string            `json:"text,omitempty"`
		InlineData          *geminiInlineData `json:"inlineData,omitempty"`
		FunctionCall        json.RawMessage   `json:"functionCall,omitempty"`
		FunctionResponse    json.RawMessage   `json:"functionResponse,omitempty"`
		FileData            json.RawMessage   `json:"fileData,omitempty"`
		ExecutableCode      json.RawMessage   `json:"executableCode,omitempty"`
		CodeExecutionResult json.RawMessage   `json:"codeExecutionResult,omitempty"`
	}

	var wire geminiPartWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}

	*p = geminiPart{
		Text:                wire.Text,
		InlineData:          wire.InlineData,
		FunctionCall:        wire.FunctionCall,
		FunctionResponse:    wire.FunctionResponse,
		FileData:            wire.FileData,
		ExecutableCode:      wire.ExecutableCode,
		CodeExecutionResult: wire.CodeExecutionResult,
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, key := range []string{
		"text",
		"inlineData",
		"functionCall",
		"functionResponse",
		"fileData",
		"executableCode",
		"codeExecutionResult",
	} {
		delete(fields, key)
	}
	if len(fields) > 0 {
		p.UnknownFields = fields
	}
	return nil
}

type geminiGenConfig struct {
	Temperature     *float64           `json:"temperature,omitempty"`
	TopP            *float64           `json:"topP,omitempty"`
	TopK            *int               `json:"topK,omitempty"`
	MaxOutputTokens *int               `json:"maxOutputTokens,omitempty"`
	StopSequences   []string           `json:"stopSequences,omitempty"`
	CandidateCount  *int               `json:"candidateCount,omitempty"`
	Seed            *int               `json:"seed,omitempty"`
	ThinkingConfig  *geminiThinkingCfg `json:"thinkingConfig,omitempty"` // Gemini 2.5+ thinking budget
	// task #95: structured output 字段
	ResponseMimeType string          `json:"responseMimeType,omitempty"` // 通常是 "application/json"
	ResponseSchema   json.RawMessage `json:"responseSchema,omitempty"`   // JSON Schema raw
}

type geminiThinkingCfg struct {
	ThinkingBudget *int `json:"thinkingBudget,omitempty"`
}

func normalizeGeminiStructuredOutputToStandard(gc *geminiGenConfig) json.RawMessage {
	if gc == nil {
		return nil
	}
	mimeType := strings.ToLower(strings.TrimSpace(gc.ResponseMimeType))
	if mimeType == "" && len(gc.ResponseSchema) == 0 {
		return nil
	}
	if mimeType != "" && mimeType != "application/json" {
		return nil
	}
	if len(gc.ResponseSchema) > 0 {
		payload, err := json.Marshal(map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   "response",
				"schema": json.RawMessage(gc.ResponseSchema),
			},
		})
		if err == nil {
			return payload
		}
		return nil
	}
	return json.RawMessage(`{"type":"json_object"}`)
}

// DecodeGeminiRequest parses a Gemini generateContent request into StandardRequest.
// The model name comes from the URL path: /v1beta/models/{model}:generateContent
// Design ref: 网关接口规范.md — Gemini protocol entry point
func DecodeGeminiRequest(r *http.Request, modelFromPath string, timeoutMs ...int) (*model.RequestContext, error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			return nil, model.ErrPayloadTooLarge
		}
		return nil, model.ErrInvalidJSON
	}

	var req geminiRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return nil, model.ErrInvalidJSON
	}

	if len(req.Contents) == 0 {
		return nil, model.ErrMissingMessages
	}

	// Model from URL path (not in body for Gemini)
	modelName := modelFromPath
	if modelName == "" {
		return nil, model.ErrMissingModel
	}

	// Convert Gemini contents → StandardMessage
	var stdMsgs []model.StandardMessage
	var hasVision bool
	nativePartTypes := map[string]struct{}{}

	// G6 commit D (design §3 Phase G): part fields outside the mapping
	// vocabulary register a FeatureInventory fact in EVERY mode; whether
	// they still hard-reject at decode is the three-state switch's call.
	rawFirstMode := geminiRawFirstMode()
	var inventory model.FeatureInventory

	// System instruction → system message. Use json.Marshal instead of
	// hand-rolled `"`+text+`"` concatenation — bare-string fabrication
	// produces invalid JSON the moment the text contains a quote,
	// backslash, control char or non-BMP rune, and downstream
	// normalization / upstream conversion would either error or
	// silently corrupt the prompt. GW-4.
	if req.SystemInstruction != nil {
		for partIndex, part := range req.SystemInstruction.Parts {
			collectGeminiPassthroughPartTypes(part, nativePartTypes)
			if geminiPartFieldPresent(part.FileData) {
				hasVision = true
			}
			if err := scanUnsupportedGeminiPart(part, fmt.Sprintf("systemInstruction.parts[%d]", partIndex), rawFirstMode, &inventory, nativePartTypes); err != nil {
				return nil, err
			}
		}
		text := extractGeminiText(req.SystemInstruction.Parts)
		if text != "" {
			encoded, err := json.Marshal(text)
			if err != nil {
				return nil, err
			}
			stdMsgs = append(stdMsgs, model.StandardMessage{
				Role:    "system",
				Content: encoded,
			})
		}
	}

	// Contents → messages (Gemini role "model" → standard "assistant")
	for contentIndex, content := range req.Contents {
		for partIndex, part := range content.Parts {
			collectGeminiPassthroughPartTypes(part, nativePartTypes)
			if geminiPartFieldPresent(part.FileData) {
				hasVision = true
			}
			if err := scanUnsupportedGeminiPart(part, fmt.Sprintf("contents[%d].parts[%d]", contentIndex, partIndex), rawFirstMode, &inventory, nativePartTypes); err != nil {
				return nil, err
			}
		}
		role := content.Role
		if role == "model" {
			role = "assistant"
		}
		msgContent, vision := convertGeminiParts(content.Parts)
		if vision {
			hasVision = true
		}
		stdMsgs = append(stdMsgs, model.StandardMessage{
			Role:    role,
			Content: msgContent,
		})
	}

	if len(stdMsgs) == 0 {
		return nil, model.ErrEmptyMessages
	}

	// Build StandardRequest
	std := &model.StandardRequest{
		Model:    modelName,
		Messages: stdMsgs,
		Stream:   false, // Gemini streaming uses different URL path
	}

	// Generation config → standard params
	if gc := req.GenerationConfig; gc != nil {
		std.Temperature = gc.Temperature
		std.TopP = gc.TopP
		std.TopK = gc.TopK
		std.Stop = model.StopSequences(gc.StopSequences)
		std.Seed = gc.Seed
		if gc.MaxOutputTokens != nil {
			std.MaxTokens = *gc.MaxOutputTokens
		}
		if gc.CandidateCount != nil {
			std.N = gc.CandidateCount
		}
		if gc.ThinkingConfig != nil && gc.ThinkingConfig.ThinkingBudget != nil {
			std.ThinkingBudget = gc.ThinkingConfig.ThinkingBudget
		}
		// Gemini native structured output is also normalized into the unified
		// response_format field so routing / capability inference sees the same
		// json_mode semantics across OpenAI, Anthropic, and Gemini clients.
		if responseFormat := normalizeGeminiStructuredOutputToStandard(gc); len(responseFormat) > 0 {
			std.ResponseFormat = responseFormat
		}
		if gc.ResponseMimeType != "" {
			std.GeminiResponseMimeType = gc.ResponseMimeType
		}
		if len(gc.ResponseSchema) > 0 {
			std.GeminiResponseSchema = gc.ResponseSchema
		}
	}

	// Safety settings — pass through opaque JSON to preserve exact Gemini format
	if len(req.SafetySettings) > 0 {
		std.SafetySettings = req.SafetySettings
	}

	// Tools — Gemini 的 tools 是数组，每个元素可能是：
	//   - {functionDeclarations: [...]}            // 用户自定义函数
	//   - {googleSearchRetrieval: {...}}           // task #95: 内置搜索（Gemini 1.5+）
	//   - {codeExecution: {}}                       // task #95: 内置代码执行
	// 拆分两个数据流：function declarations → std.Tools（跨协议可用），其他原生
	// 工具透传到 std.GeminiNativeTools（仅 Gemini→Gemini 路径合并回 tools 数组）。
	if len(req.Tools) > 0 {
		var toolGroups []map[string]json.RawMessage
		if err := json.Unmarshal(req.Tools, &toolGroups); err != nil {
			return nil, invalidParam("tools", "tools must be an array")
		}
		var nativeGroups []map[string]json.RawMessage
		for i, group := range toolGroups {
			nativeGroup := make(map[string]json.RawMessage)
			for key, raw := range group {
				if key == "functionDeclarations" {
					var fns []struct {
						Name        string          `json:"name"`
						Description string          `json:"description,omitempty"`
						Parameters  json.RawMessage `json:"parameters,omitempty"`
					}
					if err := json.Unmarshal(raw, &fns); err != nil {
						return nil, invalidParam(
							fmt.Sprintf("tools[%d].functionDeclarations", i),
							"functionDeclarations must be an array",
						)
					}
					for j, fn := range fns {
						if strings.TrimSpace(fn.Name) == "" {
							return nil, invalidParam(
								fmt.Sprintf("tools[%d].functionDeclarations[%d].name", i, j),
								"function declaration name is required",
							)
						}
						std.Tools = append(std.Tools, model.StandardTool{
							Type: "function",
							Function: model.ToolFunction{
								Name:        fn.Name,
								Description: fn.Description,
								Parameters:  fn.Parameters,
							},
						})
					}
					continue
				}
				// 其他 keys（googleSearchRetrieval / codeExecution / 等）原样保留
				nativeGroup[key] = raw
			}
			if len(nativeGroup) > 0 {
				nativeGroups = append(nativeGroups, nativeGroup)
			}
		}
		if len(nativeGroups) > 0 {
			if raw, err := json.Marshal(nativeGroups); err == nil {
				std.GeminiNativeTools = raw
			}
		}
	}

	timeout := 60000
	if len(timeoutMs) > 0 && timeoutMs[0] > 0 {
		timeout = timeoutMs[0]
	}
	rc := model.NewRequestContext(timeout)
	applyHTTPMetadata(rc, r)
	rc.InboundProtocol = "gemini"
	rc.ResponseContract = model.ResponseContractGemini
	rc.Model = modelName
	rc.Stream = std.Stream
	rc.MaxTokens = std.MaxTokens
	rc.BodySize = len(data)
	rc.RawBody = data
	rc.Std = std
	rc.HasVision = hasVision
	rc.GeminiAltSSE = strings.EqualFold(r.URL.Query().Get("alt"), "sse")
	if len(nativePartTypes) > 0 {
		rc.GeminiNativeParts = model.GeminiNativeParts{
			RequiresPassthrough: true,
			Types:               sortedGeminiNativePartTypes(nativePartTypes),
		}
	}
	// G6 commit D: decoder-registered request facts (unmodeled part fields).
	// Non-empty only under raw_first — legacy/shadow rejected at decode.
	// The kind=gemini_part marks are observability-side; behavior is owned
	// by the GeminiNativeParts fold above (raw passthrough or the
	// transport's established post-planner reject).
	rc.FeatureInventory = inventory

	rc.Hints = BuildGeminiHintsFromDecoded(std, modelName, std.Stream, hasVision)

	rc.CallType = "chat"
	populateClientContext(r, rc)
	populateStdContext(rc)

	// BUG-2: range-check numeric parameters. Gemini profile mirrors OpenAI
	// for temperature [0, 2] but lives in its own enum so future drift is
	// one-line.
	if err := ValidateStandardRequest(std, NumericProfileGemini); err != nil {
		return nil, err
	}

	// Divergence accounting (design §3/§4, mirrors the R1 responses
	// decoder): raw_first counts "legacy would have rejected this request"
	// only when the request is actually admitted — hence recorded after
	// every remaining decode-time reject. Shadow's counterpart lives at the
	// reject site in scanUnsupportedGeminiPart (decode aborts there);
	// legacy_reject records no divergence — there is no configured new
	// behavior to diverge from.
	if rawFirstMode == rawFirstModeRawFirst && !inventory.Empty() {
		observe.RecordIngressRawFirstDivergence("gemini", rawFirstModeRawFirst)
	}

	return rc, nil
}

// unsupportedGeminiPartMarks returns the part's fields outside the mapping
// vocabulary as FeatureMarks, in the LEGACY reject order (executableCode,
// codeExecutionResult, then sorted unknown fields) — marks[0] is exactly
// what the legacy 400 blamed, so the legacy/shadow reject stays
// byte-identical to today.
func unsupportedGeminiPartMarks(part geminiPart, baseParam string) []model.FeatureMark {
	var marks []model.FeatureMark
	add := func(name string) {
		marks = append(marks, model.FeatureMark{
			Kind:  model.FeatureKindGeminiPart,
			Value: name,
			Path:  baseParam + "." + name,
		})
	}
	for _, field := range []struct {
		name string
		raw  json.RawMessage
	}{
		{name: "executableCode", raw: part.ExecutableCode},
		{name: "codeExecutionResult", raw: part.CodeExecutionResult},
	} {
		if geminiPartFieldPresent(field.raw) {
			add(field.name)
		}
	}

	if len(part.UnknownFields) == 0 {
		return marks
	}
	fieldNames := make([]string, 0, len(part.UnknownFields))
	for name := range part.UnknownFields {
		fieldNames = append(fieldNames, name)
	}
	sort.Strings(fieldNames)
	for _, name := range fieldNames {
		if geminiPartFieldPresent(part.UnknownFields[name]) {
			add(name)
		}
	}
	return marks
}

// scanUnsupportedGeminiPart is the commit D replacement for the legacy
// rejectUnsupportedGeminiPartAt: it registers the FACT (FeatureInventory
// mark + shadow metric) in every mode, then lets the three-state switch
// decide whether the decoder still owns the reject.
//
//   - legacy_reject / shadow: return today's exact 400 for the first
//     offending field (shadow additionally counts the divergence — an
//     upper bound, decode aborts at the first offending part).
//   - raw_first: fold the field names into nativePartTypes so the request
//     joins the EXISTING GeminiNativeParts flow — gemini same-wire raw
//     passthrough forwards the client bytes verbatim; every path that
//     would re-encode the body hits the transport's established
//     gemini_native_parts_require_passthrough reject. No decode-time
//     disposition is recorded — strip/drop/reject facts belong to the
//     executing layer (design R7).
func scanUnsupportedGeminiPart(part geminiPart, baseParam, rawFirstMode string, inventory *model.FeatureInventory, nativePartTypes map[string]struct{}) error {
	marks := unsupportedGeminiPartMarks(part, baseParam)
	if len(marks) == 0 {
		return nil
	}
	for _, mark := range marks {
		if inventory.Add(mark) {
			observe.RecordIngressFeatureMark(mark.Kind, mark.Value)
		}
	}
	if rawFirstMode == rawFirstModeRawFirst {
		for _, mark := range marks {
			nativePartTypes[mark.Value] = struct{}{}
		}
		return nil
	}
	if rawFirstMode == rawFirstModeShadow {
		observe.RecordIngressRawFirstDivergence("gemini", rawFirstModeShadow)
	}
	// legacy_reject / shadow: behavior == today, byte-for-byte.
	return unsupportedGeminiPartError(marks[0].Path, marks[0].Value)
}

func collectGeminiPassthroughPartTypes(part geminiPart, out map[string]struct{}) {
	for _, field := range []struct {
		name string
		raw  json.RawMessage
	}{
		{name: "functionCall", raw: part.FunctionCall},
		{name: "functionResponse", raw: part.FunctionResponse},
		{name: "fileData", raw: part.FileData},
	} {
		if geminiPartFieldPresent(field.raw) {
			out[field.name] = struct{}{}
		}
	}
}

func sortedGeminiNativePartTypes(types map[string]struct{}) []string {
	out := make([]string, 0, len(types))
	for name := range types {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func geminiPartFieldPresent(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null"
}

func unsupportedGeminiPartError(param, partType string) *model.APIError {
	return &model.APIError{
		HTTPStatus: http.StatusBadRequest,
		Type:       "invalid_request_error",
		Code:       codeUnsupportedGeminiPart,
		Param:      param,
		Message:    fmt.Sprintf("%s: Gemini part %s is not yet modeled by the gateway", codeUnsupportedGeminiPart, partType),
	}
}

// DecodeGeminiStreamRequest is the same as DecodeGeminiRequest but sets Stream=true.
func DecodeGeminiStreamRequest(r *http.Request, modelFromPath string, timeoutMs ...int) (*model.RequestContext, error) {
	rc, err := DecodeGeminiRequest(r, modelFromPath, timeoutMs...)
	if err != nil {
		return nil, err
	}
	rc.Stream = true
	rc.Std.Stream = true
	return rc, nil
}

// extractGeminiText concatenates every Text part in order. Gemini lets
// clients split a single logical message into several text parts (e.g. a
// SDK that buffers tokens before joining); returning only the first part
// silently truncated the prompt at standardization time. GW-5.
//
// No separator is inserted between parts — the caller already controls
// whitespace by including it in their part strings; adding our own
// would surprise users whose parts already end with the exact separator
// they meant.
func extractGeminiText(parts []geminiPart) string {
	var sb strings.Builder
	for _, p := range parts {
		if p.Text != "" {
			sb.WriteString(p.Text)
		}
	}
	return sb.String()
}

// convertGeminiParts converts a slice of geminiPart to a StandardMessage Content
// (json.RawMessage). Returns the content and whether any vision (InlineData) parts
// were found.
//
// Rules:
//   - Text-only: serialize as a plain JSON string (backward compatible).
//   - Mixed or image-only: serialize as []model.ContentPart JSON array.
func convertGeminiParts(parts []geminiPart) (json.RawMessage, bool) {
	hasVision := false
	for _, p := range parts {
		if p.InlineData != nil {
			hasVision = true
			break
		}
	}

	if !hasVision {
		// Text-only path — keep existing string serialization.
		text := extractGeminiText(parts)
		b, _ := json.Marshal(text)
		return b, false
	}

	// Multi-modal path — build a ContentPart array.
	var contentParts []model.ContentPart
	for _, p := range parts {
		if p.InlineData != nil {
			dataURL := "data:" + p.InlineData.MIMEType + ";base64," + p.InlineData.Data
			contentParts = append(contentParts, model.ContentPart{
				Type: "image_url",
				ImageURL: &model.ImageURLDetail{
					URL: dataURL,
				},
			})
		} else if p.Text != "" {
			contentParts = append(contentParts, model.ContentPart{
				Type: "text",
				Text: p.Text,
			})
		}
	}

	b, _ := json.Marshal(contentParts)
	return b, true
}
