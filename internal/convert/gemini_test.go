package convert

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestStandardToGemini_NilReturnsError(t *testing.T) {
	if _, err := StandardToGemini(nil, Options{}); err == nil {
		t.Fatal("expected error for nil StandardRequest")
	}
}

func TestStandardToGemini_RemapsAssistantToModel(t *testing.T) {
	std := &model.StandardRequest{
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"hi"`)},
			{Role: "assistant", Content: json.RawMessage(`"hello"`)},
		},
	}
	body, _ := StandardToGemini(std, Options{UpstreamModel: "gemini-2.5-pro"})
	type content struct {
		Role  string `json:"role"`
		Parts []any  `json:"parts"`
	}
	type wire struct {
		Contents []content `json:"contents"`
	}
	var w wire
	if err := json.Unmarshal(body, &w); err != nil {
		t.Fatal(err)
	}
	if len(w.Contents) != 2 {
		t.Fatalf("expected 2 contents, got %d", len(w.Contents))
	}
	if w.Contents[0].Role != "user" {
		t.Errorf("expected user role preserved, got %s", w.Contents[0].Role)
	}
	if w.Contents[1].Role != "model" {
		t.Errorf("expected assistant→model remap, got %s", w.Contents[1].Role)
	}
}

func TestStandardToGemini_HoistsSystemToSystemInstruction(t *testing.T) {
	std := &model.StandardRequest{
		Messages: []model.StandardMessage{
			{Role: "system", Content: json.RawMessage(`"you are helpful"`)},
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
	body, _ := StandardToGemini(std, Options{})
	if !strings.Contains(string(body), `"systemInstruction"`) {
		t.Errorf("expected systemInstruction to be present, got %s", body)
	}
	// system message must NOT appear in contents
	type wire struct {
		Contents []model.StandardMessage `json:"contents"`
	}
	var w wire
	if err := json.Unmarshal(body, &w); err != nil {
		t.Fatal(err)
	}
	for _, c := range w.Contents {
		if c.Role == "system" {
			t.Error("system role should not appear in contents")
		}
	}
}

func TestStandardToGemini_GenerationConfigCamelCase(t *testing.T) {
	temp := 0.7
	topP := 0.9
	std := &model.StandardRequest{
		MaxTokens:   512,
		Temperature: &temp,
		TopP:        &topP,
		Stop:        []string{"END"},
	}
	body, _ := StandardToGemini(std, Options{})
	s := string(body)
	for _, want := range []string{
		`"generationConfig"`,
		`"temperature":0.7`,
		`"topP":0.9`,
		`"maxOutputTokens":512`,
		`"stopSequences":["END"]`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("expected %s in body, got %s", want, s)
		}
	}
}

func TestStandardToGemini_ImageDataURLBecomesInlineData(t *testing.T) {
	parts := []model.ContentPart{
		{Type: "text", Text: "look at this"},
		{Type: "image_url", ImageURL: &model.ImageURLDetail{URL: "data:image/png;base64,iVBORw0KGgo="}},
	}
	partsJSON, _ := json.Marshal(parts)
	std := &model.StandardRequest{
		Messages: []model.StandardMessage{
			{Role: "user", Content: partsJSON},
		},
	}
	body, _ := StandardToGemini(std, Options{})
	s := string(body)
	if !strings.Contains(s, `"inlineData"`) {
		t.Errorf("expected inlineData for data URI, got %s", s)
	}
	if !strings.Contains(s, `"mimeType":"image/png"`) {
		t.Errorf("expected mimeType=image/png, got %s", s)
	}
}

func TestStandardToGemini_ImageHTTPURLBecomesFileData(t *testing.T) {
	parts := []model.ContentPart{
		{Type: "image_url", ImageURL: &model.ImageURLDetail{URL: "https://example.com/cat.jpg"}},
	}
	partsJSON, _ := json.Marshal(parts)
	std := &model.StandardRequest{
		Messages: []model.StandardMessage{{Role: "user", Content: partsJSON}},
	}
	body, _ := StandardToGemini(std, Options{})
	s := string(body)
	if !strings.Contains(s, `"fileData"`) {
		t.Errorf("expected fileData for http URL, got %s", s)
	}
	if !strings.Contains(s, `"fileUri":"https://example.com/cat.jpg"`) {
		t.Errorf("expected fileUri preserved, got %s", s)
	}
}

func TestStandardToGemini_ToolsBecomeFunctionDeclarations(t *testing.T) {
	std := &model.StandardRequest{
		Tools: []model.StandardTool{{
			Type: "function",
			Function: model.ToolFunction{
				Name:        "get_weather",
				Description: "lookup weather",
				Parameters:  json.RawMessage(`{"type":"object"}`),
			},
		}},
	}
	body, _ := StandardToGemini(std, Options{})
	if !strings.Contains(string(body), `"functionDeclarations"`) {
		t.Errorf("expected functionDeclarations, got %s", body)
	}
}

func TestStandardToGemini_ToolChoiceMapping(t *testing.T) {
	tests := []struct {
		input    string
		wantMode string
	}{
		{`"auto"`, "AUTO"},
		{`"none"`, "NONE"},
		{`"required"`, "ANY"},
		{`{"type":"function","function":{"name":"x"}}`, "ANY"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			std := &model.StandardRequest{ToolChoice: json.RawMessage(tt.input)}
			body, _ := StandardToGemini(std, Options{})
			want := `"mode":"` + tt.wantMode + `"`
			if !strings.Contains(string(body), want) {
				t.Errorf("expected %s for input %s, got %s", want, tt.input, body)
			}
		})
	}
}

func TestStandardToGemini_NamedToolChoiceSetsAllowedFunctionNames(t *testing.T) {
	std := &model.StandardRequest{ToolChoice: json.RawMessage(`{"type":"function","function":{"name":"lookup"}}`)}
	body, err := StandardToGemini(std, Options{})
	if err != nil {
		t.Fatalf("StandardToGemini: %v", err)
	}
	var got struct {
		ToolConfig struct {
			FunctionCallingConfig struct {
				Mode                 string   `json:"mode"`
				AllowedFunctionNames []string `json:"allowedFunctionNames"`
			} `json:"functionCallingConfig"`
		} `json:"toolConfig"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	fc := got.ToolConfig.FunctionCallingConfig
	if fc.Mode != "ANY" || len(fc.AllowedFunctionNames) != 1 || fc.AllowedFunctionNames[0] != "lookup" {
		t.Fatalf("functionCallingConfig = %+v, want mode ANY allowed lookup; body=%s", fc, body)
	}
}

func TestStandardToGemini_CleansUnsupportedToolSchemaFields(t *testing.T) {
	std := &model.StandardRequest{
		Tools: []model.StandardTool{{
			Type: "function",
			Function: model.ToolFunction{
				Name: "lookup",
				Parameters: json.RawMessage(`{
					"type":"object",
					"additionalProperties":false,
					"properties":{"city":{"type":"string","strict":true}}
				}`),
			},
		}},
	}
	body, err := StandardToGemini(std, Options{})
	if err != nil {
		t.Fatalf("StandardToGemini: %v", err)
	}
	s := string(body)
	if strings.Contains(s, "additionalProperties") || strings.Contains(s, `"strict"`) {
		t.Fatalf("Gemini tool schema should remove unsupported fields, got %s", s)
	}
	if !strings.Contains(s, `"city"`) {
		t.Fatalf("expected schema properties preserved, got %s", s)
	}
}

func TestStandardToGemini_ThinkingBudget(t *testing.T) {
	budget := 1024
	std := &model.StandardRequest{ThinkingBudget: &budget}
	body, _ := StandardToGemini(std, Options{})
	if !strings.Contains(string(body), `"thinkingConfig":{"thinkingBudget":1024}`) {
		t.Errorf("expected thinkingConfig, got %s", body)
	}
}

func TestParseDataURL(t *testing.T) {
	tests := []struct {
		input    string
		wantNil  bool
		wantMime string
		wantData string
	}{
		{"data:image/png;base64,abc", false, "image/png", "abc"},
		{"https://example.com/x.png", true, "", ""},
		{"data:image/png,abc", true, "", ""}, // missing ;base64,
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := parseDataURL(tt.input)
			if tt.wantNil {
				if got != nil {
					t.Errorf("expected nil, got %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatal("expected non-nil")
			}
			if got.MIMEType != tt.wantMime {
				t.Errorf("mime: got %q, want %q", got.MIMEType, tt.wantMime)
			}
			if got.Data != tt.wantData {
				t.Errorf("data: got %q, want %q", got.Data, tt.wantData)
			}
		})
	}
}

func TestInferMIMETypeFromURL(t *testing.T) {
	tests := []struct {
		url  string
		want string
	}{
		{"https://x.com/cat.jpg", "image/jpeg"},
		{"https://x.com/cat.JPEG", "image/jpeg"},
		{"https://x.com/cat.png", "image/png"},
		{"https://x.com/cat.gif", "image/gif"},
		{"https://x.com/cat.webp", "image/webp"},
		{"https://x.com/no-extension", "image/jpeg"},
	}
	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			if got := inferMIMETypeFromURL(tt.url); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
}

// task #95: Gemini responseSchema + responseMimeType 透传到 generationConfig
func TestStandardToGemini_StructuredOutput(t *testing.T) {
	std := &model.StandardRequest{
		Model:                  "gemini-2.5-pro",
		MaxTokens:              1024,
		GeminiResponseMimeType: "application/json",
		GeminiResponseSchema: json.RawMessage(`{
			"type": "OBJECT",
			"properties": {"name":{"type":"STRING"},"age":{"type":"INTEGER"}}
		}`),
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
	body, err := StandardToGemini(std, Options{UpstreamModel: "gemini-2.5-pro"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	gc, ok := got["generationConfig"].(map[string]any)
	if !ok {
		t.Fatalf("expected generationConfig, got %v", got)
	}
	if gc["responseMimeType"] != "application/json" {
		t.Errorf("responseMimeType lost: %+v", gc)
	}
	schema, ok := gc["responseSchema"].(map[string]any)
	if !ok || schema["type"] != "OBJECT" {
		t.Errorf("responseSchema lost or malformed: %+v", gc["responseSchema"])
	}
}

// task #95: Gemini googleSearchRetrieval / codeExecution 等 native 工具透传
func TestStandardToGemini_NativeTools(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gemini-2.5-pro",
		// 已有 function tool（来自 OpenAI 入站或客户端 declarations）
		Tools: []model.StandardTool{
			{Type: "function", Function: model.ToolFunction{
				Name: "lookup", Description: "lookup something",
			}},
		},
		// 同时带 native 工具组（来自 Gemini 入站）
		GeminiNativeTools: json.RawMessage(`[
			{"googleSearchRetrieval":{}},
			{"codeExecution":{}}
		]`),
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
	body, err := StandardToGemini(std, Options{UpstreamModel: "gemini-2.5-pro"})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	tools, ok := got["tools"].([]any)
	if !ok {
		t.Fatalf("expected tools array, got %v", got["tools"])
	}
	// 期望至少有 functionDeclarations 组 + 2 个 native 组
	if len(tools) < 3 {
		t.Fatalf("expected 3 tool groups (function + googleSearch + codeExec), got %d: %v", len(tools), tools)
	}

	hasFunc, hasSearch, hasCodeExec := false, false, false
	for _, g := range tools {
		group, _ := g.(map[string]any)
		if _, ok := group["functionDeclarations"]; ok {
			hasFunc = true
		}
		if _, ok := group["googleSearchRetrieval"]; ok {
			hasSearch = true
		}
		if _, ok := group["codeExecution"]; ok {
			hasCodeExec = true
		}
	}
	if !hasFunc || !hasSearch || !hasCodeExec {
		t.Errorf("expected all 3 groups present, got func=%v search=%v code=%v", hasFunc, hasSearch, hasCodeExec)
	}
}

// task #95: 没有 native 工具时不应输出空数组（保持向后兼容）
func TestStandardToGemini_OnlyFunctionTools(t *testing.T) {
	std := &model.StandardRequest{
		Model: "gemini-2.5-pro",
		Tools: []model.StandardTool{
			{Type: "function", Function: model.ToolFunction{Name: "calc"}},
		},
		Messages: []model.StandardMessage{
			{Role: "user", Content: json.RawMessage(`"hi"`)},
		},
	}
	body, _ := StandardToGemini(std, Options{UpstreamModel: "gemini-2.5-pro"})
	var got map[string]any
	_ = json.Unmarshal(body, &got)
	tools, _ := got["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("expected 1 group (functionDeclarations only), got %d", len(tools))
	}
}
