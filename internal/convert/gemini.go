package convert

import (
	"encoding/json"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// geminiBody is the wire format for Gemini's generateContent endpoint.
type geminiBody struct {
	Contents          []geminiContent  `json:"contents"`
	SystemInstruction *geminiContent   `json:"systemInstruction,omitempty"`
	GenerationConfig  *geminiGenConfig `json:"generationConfig,omitempty"`
	Tools             json.RawMessage  `json:"tools,omitempty"`
	ToolConfig        json.RawMessage  `json:"toolConfig,omitempty"`
	SafetySettings    json.RawMessage  `json:"safetySettings,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role"`
	Parts []geminiPart `json:"parts"`
}

type geminiPart struct {
	Text             string                  `json:"text,omitempty"`
	InlineData       *geminiInlineData       `json:"inlineData,omitempty"`
	FileData         *geminiFileData         `json:"fileData,omitempty"`
	FunctionCall     *geminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiFunctionResponse `json:"functionResponse,omitempty"`
}

type geminiFunctionCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type geminiFunctionResponse struct {
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response,omitempty"`
}

type geminiFileData struct {
	MIMEType string `json:"mimeType"`
	FileUri  string `json:"fileUri"`
}

type geminiInlineData struct {
	MIMEType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiGenConfig struct {
	Temperature     *float64              `json:"temperature,omitempty"`
	TopP            *float64              `json:"topP,omitempty"`
	TopK            *int                  `json:"topK,omitempty"`
	CandidateCount  *int                  `json:"candidateCount,omitempty"`
	MaxOutputTokens *int                  `json:"maxOutputTokens,omitempty"`
	StopSequences   []string              `json:"stopSequences,omitempty"`
	Seed            *int                  `json:"seed,omitempty"`
	ThinkingConfig  *geminiThinkingConfig `json:"thinkingConfig,omitempty"`
	// task #95: structured output（Gemini→Gemini 透传字段）
	ResponseMimeType string          `json:"responseMimeType,omitempty"`
	ResponseSchema   json.RawMessage `json:"responseSchema,omitempty"`
}

type geminiThinkingConfig struct {
	ThinkingBudget int `json:"thinkingBudget"`
}

// StandardToGemini converts a StandardRequest into a Gemini generateContent
// JSON body. Roles are remapped (assistant→model), system messages become a
// systemInstruction with role "user", parameters are renamed to camelCase,
// and OpenAI-style tools become functionDeclarations.
func StandardToGemini(std *model.StandardRequest, opts Options) ([]byte, error) {
	if std == nil {
		return nil, errNilStandardRequest
	}
	if err := rejectOpenAIToolHistory(std.Messages); err != nil {
		return nil, err
	}

	body := geminiBody{}
	for _, msg := range std.Messages {
		if msg.Role == "system" {
			body.SystemInstruction = &geminiContent{Role: "user", Parts: buildGeminiParts(msg.Content)}
			continue
		}

		role := msg.Role
		if role == "assistant" {
			role = "model"
		}
		body.Contents = append(body.Contents, geminiContent{Role: role, Parts: buildGeminiParts(msg.Content)})
	}

	genConfig := &geminiGenConfig{
		Temperature:    std.Temperature,
		TopP:           std.TopP,
		TopK:           std.TopK,
		CandidateCount: std.N,
		Seed:           std.Seed,
	}
	if std.MaxTokens > 0 {
		genConfig.MaxOutputTokens = &std.MaxTokens
	}
	if len(std.Stop) > 0 {
		genConfig.StopSequences = []string(std.Stop)
	}
	if budget := resolveGeminiThinkingBudget(std); budget > 0 {
		genConfig.ThinkingConfig = &geminiThinkingConfig{ThinkingBudget: budget}
	}
	if mimeType, schema, ok := normalizeGeminiResponseFormat(std.ResponseFormat); ok {
		genConfig.ResponseMimeType = mimeType
		genConfig.ResponseSchema = schema
	}
	// task #95: 透传 responseMimeType / responseSchema（仅在 Gemini→Gemini 路径生效）
	if std.GeminiResponseMimeType != "" {
		genConfig.ResponseMimeType = std.GeminiResponseMimeType
	}
	if len(std.GeminiResponseSchema) > 0 {
		genConfig.ResponseSchema = std.GeminiResponseSchema
	}
	body.GenerationConfig = genConfig

	if len(std.SafetySettings) > 0 {
		body.SafetySettings = std.SafetySettings
	}
	// task #95: tools 数组 = functionDeclarations + GeminiNativeTools 合并。
	// 跨协议入站（OpenAI/Anthropic 客户端）只有 functionDeclarations；Gemini 入站
	// 客户端可同时发 native 工具，原样透传。
	// Drop non-function tools (web_search / web_search_preview / custom /
	// code_interpreter / file_search ...) — Gemini's functionDeclarations
	// only models function-typed tools; GeminiNativeTools is its own
	// separate channel for Gemini-native server-side tools that the
	// gateway is intentionally agnostic about. OpenAI Responses-style
	// builtins have no Gemini analogue, so convert layer is the place
	// to drop + warn.
	functionTools, dropped := filterFunctionTools(std.Tools)
	if len(dropped) > 0 {
		warnNonFunctionToolsDropped("gemini", std, dropped)
	}
	if len(functionTools) > 0 || len(std.GeminiNativeTools) > 0 {
		body.Tools = mergeGeminiTools(functionTools, std.GeminiNativeTools)
	}
	if len(std.ToolChoice) > 0 {
		body.ToolConfig = buildGeminiToolConfig(std.ToolChoice)
	}

	_ = opts // upstream model is encoded in the URL, not the body
	return json.Marshal(body)
}

// resolveGeminiThinkingBudget folds unified Reasoning + the legacy
// ThinkingBudget into a single token count for thinkingConfig.
func resolveGeminiThinkingBudget(std *model.StandardRequest) int {
	resolved := std.ResolveReasoning()
	if resolved == nil {
		return 0
	}
	if resolved.BudgetTokens > 0 {
		return resolved.BudgetTokens
	}
	if resolved.Effort != "" {
		return EffortToBudget(resolved.Effort)
	}
	return 0
}

func normalizeGeminiResponseFormat(raw json.RawMessage) (string, json.RawMessage, bool) {
	if len(raw) == 0 {
		return "", nil, false
	}

	var openAI struct {
		Type       string          `json:"type"`
		Schema     json.RawMessage `json:"schema,omitempty"`
		JSONSchema *struct {
			Name   string          `json:"name,omitempty"`
			Schema json.RawMessage `json:"schema,omitempty"`
		} `json:"json_schema,omitempty"`
	}
	if err := json.Unmarshal(raw, &openAI); err == nil {
		switch openAI.Type {
		case "text":
			return "", nil, false
		case "json_object":
			return "application/json", mustMarshalJSON(map[string]any{
				"type":                 "object",
				"additionalProperties": true,
			}), true
		case "json_schema":
			if openAI.JSONSchema != nil && len(openAI.JSONSchema.Schema) > 0 {
				return "application/json", openAI.JSONSchema.Schema, true
			}
			if len(openAI.Schema) > 0 {
				return "application/json", openAI.Schema, true
			}
		}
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
			return "", nil, false
		case "json_schema":
			return "application/json", anthropic.Format.Schema, true
		}
	}

	return "", nil, false
}

// buildGeminiParts converts StandardMessage content (string or []ContentPart)
// into Gemini parts. Image data URIs become inlineData; HTTP(S) image URLs
// become fileData; plain text becomes text parts.
func buildGeminiParts(content json.RawMessage) []geminiPart {
	if len(content) == 0 {
		return []geminiPart{{Text: ""}}
	}

	var parts []model.ContentPart
	if err := json.Unmarshal(content, &parts); err == nil && len(parts) > 0 {
		var out []geminiPart
		for _, p := range parts {
			switch p.Type {
			case "text":
				if p.Text != "" {
					out = append(out, geminiPart{Text: p.Text})
				}
			case "image_url":
				if p.ImageURL == nil {
					continue
				}
				if inline := parseDataURL(p.ImageURL.URL); inline != nil {
					out = append(out, geminiPart{InlineData: inline})
				} else if strings.HasPrefix(p.ImageURL.URL, "http://") || strings.HasPrefix(p.ImageURL.URL, "https://") {
					out = append(out, geminiPart{FileData: &geminiFileData{
						MIMEType: inferMIMETypeFromURL(p.ImageURL.URL),
						FileUri:  p.ImageURL.URL,
					}})
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}

	var text string
	_ = json.Unmarshal(content, &text)
	return []geminiPart{{Text: text}}
}

// parseDataURL extracts the MIME type and base64 data from a data URI of the
// form "data:<mime>;base64,<data>". Returns nil if the URL is not a base64
// data URI.
func parseDataURL(url string) *geminiInlineData {
	const prefix = "data:"
	if !strings.HasPrefix(url, prefix) {
		return nil
	}
	mime, data, ok := strings.Cut(url[len(prefix):], ";base64,")
	if !ok {
		return nil
	}
	return &geminiInlineData{MIMEType: mime, Data: data}
}

// inferMIMETypeFromURL guesses the image MIME type from URL extension.
// Defaults to image/jpeg for unknown extensions.
func inferMIMETypeFromURL(url string) string {
	lower := strings.ToLower(url)
	switch {
	case strings.Contains(lower, ".png"):
		return "image/png"
	case strings.Contains(lower, ".gif"):
		return "image/gif"
	case strings.Contains(lower, ".webp"):
		return "image/webp"
	case strings.Contains(lower, ".jpg"), strings.Contains(lower, ".jpeg"):
		return "image/jpeg"
	default:
		return "image/jpeg"
	}
}

// mergeGeminiTools 把 functionDeclarations（来自 std.Tools）和 native 工具组
// （来自 std.GeminiNativeTools，如 googleSearchRetrieval / codeExecution）
// 合并为 Gemini 接受的 tools 数组形态。
//
// 实现策略：直接生成 []map[string]json.RawMessage 然后 marshal，避免类型蔓生。
func mergeGeminiTools(stdTools []model.StandardTool, native json.RawMessage) json.RawMessage {
	var groups []map[string]json.RawMessage

	// functionDeclarations 组（如果有 function 类型的 std tools）
	var fnDecls []map[string]any
	for _, t := range stdTools {
		if t.Type != "function" {
			continue
		}
		fn := map[string]any{"name": t.Function.Name}
		if t.Function.Description != "" {
			fn["description"] = t.Function.Description
		}
		if len(t.Function.Parameters) > 0 {
			fn["parameters"] = sanitizeGeminiSchema(t.Function.Parameters)
		}
		fnDecls = append(fnDecls, fn)
	}
	if len(fnDecls) > 0 {
		raw, _ := json.Marshal(fnDecls)
		groups = append(groups, map[string]json.RawMessage{"functionDeclarations": raw})
	}

	// 合并 native 工具组（googleSearchRetrieval / codeExecution / 等）
	if len(native) > 0 {
		var nativeGroups []map[string]json.RawMessage
		if json.Unmarshal(native, &nativeGroups) == nil {
			groups = append(groups, nativeGroups...)
		}
	}

	if len(groups) == 0 {
		return nil
	}
	out, _ := json.Marshal(groups)
	return out
}

// buildGeminiToolConfig maps StandardRequest.ToolChoice into Gemini's
// toolConfig.functionCallingConfig.
//
//	"auto"     → AUTO
//	"none"     → NONE
//	"required" → ANY
//	object     → ANY, with allowedFunctionNames for named function choices
func buildGeminiToolConfig(toolChoice json.RawMessage) json.RawMessage {
	mode := "AUTO"
	var allowed []string

	var s string
	if json.Unmarshal(toolChoice, &s) == nil {
		switch s {
		case "none":
			mode = "NONE"
		case "required":
			mode = "ANY"
		default:
			mode = "AUTO"
		}
	} else {
		mode = "ANY"
		var obj struct {
			Type     string `json:"type"`
			Function *struct {
				Name string `json:"name"`
			} `json:"function,omitempty"`
		}
		if json.Unmarshal(toolChoice, &obj) == nil {
			switch obj.Type {
			case "auto":
				mode = "AUTO"
			case "none":
				mode = "NONE"
			case "required", "any":
				mode = "ANY"
			case "function":
				mode = "ANY"
				if obj.Function != nil && obj.Function.Name != "" {
					allowed = []string{obj.Function.Name}
				}
			}
		}
	}

	type fcConfig struct {
		Mode                 string   `json:"mode"`
		AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
	}
	type tConfig struct {
		FunctionCallingConfig fcConfig `json:"functionCallingConfig"`
	}
	out, _ := json.Marshal(tConfig{FunctionCallingConfig: fcConfig{Mode: mode, AllowedFunctionNames: allowed}})
	return out
}

func sanitizeGeminiSchema(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return raw
	}
	cleanGeminiSchemaValue(value)
	out, err := json.Marshal(value)
	if err != nil {
		return raw
	}
	return out
}

func cleanGeminiSchemaValue(value any) {
	switch v := value.(type) {
	case map[string]any:
		delete(v, "$schema")
		delete(v, "additionalProperties")
		delete(v, "strict")
		for _, child := range v {
			cleanGeminiSchemaValue(child)
		}
	case []any:
		for _, child := range v {
			cleanGeminiSchemaValue(child)
		}
	}
}
