package ingress

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestDecodeGeminiRequest_Valid(t *testing.T) {
	body := `{
		"contents": [{"role": "user", "parts": [{"text": "hello"}]}]
	}`
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeGeminiRequest(r, "gemini-1.5-pro")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if rc.Model != "gemini-1.5-pro" {
		t.Errorf("expected model=gemini-1.5-pro, got %s", rc.Model)
	}
	if rc.InboundProtocol != "gemini" {
		t.Errorf("expected InboundProtocol=gemini, got %s", rc.InboundProtocol)
	}
}

func TestDecodeGeminiRequest_SystemInstruction(t *testing.T) {
	body := `{
		"contents": [{"role": "user", "parts": [{"text": "hello"}]}],
		"systemInstruction": {"role": "user", "parts": [{"text": "You are helpful"}]}
	}`
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeGeminiRequest(r, "gemini-1.5-pro")
	if err != nil {
		t.Fatal(err)
	}

	// System instruction → first system message
	if len(rc.Std.Messages) != 2 {
		t.Fatalf("expected 2 messages (system + user), got %d", len(rc.Std.Messages))
	}
	if rc.Std.Messages[0].Role != "system" {
		t.Errorf("expected first message role=system, got %s", rc.Std.Messages[0].Role)
	}
}

// GW-4 regression: systemInstruction text containing JSON-special chars
// (quotes, backslashes, newlines, control characters) must NOT corrupt
// the standard message. The old string-concat path emitted invalid JSON
// that downstream decoding or upstream conversion would either reject
// or silently truncate.
func TestDecodeGeminiRequest_SystemInstruction_JSONEscapesQuotes(t *testing.T) {
	// Body JSON literal has \" \n \\ which decode to a quote, a newline,
	// and a single backslash respectively. The old hand-rolled
	// `"`+text+`"` path produced invalid JSON the moment any of these
	// appeared in user input.
	body := `{
		"contents": [{"role": "user", "parts": [{"text": "hi"}]}],
		"systemInstruction": {"role": "user", "parts": [{"text": "You said \"hello\".\nUse backslash \\ carefully."}]}
	}`
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeGeminiRequest(r, "gemini-1.5-pro")
	if err != nil {
		t.Fatalf("decode with quoted system instruction: %v", err)
	}
	if rc.Std.Messages[0].Role != "system" {
		t.Fatalf("expected system message at index 0, got %s", rc.Std.Messages[0].Role)
	}
	// Round-trip — the message content must unmarshal back to the
	// original text including the literal quote and backslash.
	var got string
	if err := json.Unmarshal(rc.Std.Messages[0].Content, &got); err != nil {
		t.Fatalf("system content not valid JSON string: %v\nraw=%q", err, string(rc.Std.Messages[0].Content))
	}
	want := "You said \"hello\".\nUse backslash \\ carefully."
	if got != want {
		t.Fatalf("system instruction round-trip lost characters\n got:  %q\n want: %q", got, want)
	}
}

// GW-5 regression: when a Gemini Content has multiple text parts, the
// decoder must concatenate them, not just return the first one.
func TestDecodeGeminiRequest_MultipleTextParts_AreConcatenated(t *testing.T) {
	body := `{
		"contents": [{
			"role": "user",
			"parts": [
				{"text": "Hello "},
				{"text": "world"},
				{"text": "!"}
			]
		}]
	}`
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeGeminiRequest(r, "gemini-1.5-pro")
	if err != nil {
		t.Fatal(err)
	}
	if len(rc.Std.Messages) != 1 {
		t.Fatalf("expected 1 message, got %d", len(rc.Std.Messages))
	}
	var got string
	if err := json.Unmarshal(rc.Std.Messages[0].Content, &got); err != nil {
		t.Fatalf("content not a JSON string: %v\nraw=%q", err, string(rc.Std.Messages[0].Content))
	}
	if got != "Hello world!" {
		t.Fatalf("expected concatenation of all 3 text parts, got %q", got)
	}
}

func TestDecodeGeminiRequest_RoleMapping(t *testing.T) {
	body := `{
		"contents": [
			{"role": "user", "parts": [{"text": "question"}]},
			{"role": "model", "parts": [{"text": "answer"}]},
			{"role": "user", "parts": [{"text": "followup"}]}
		]
	}`
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeGeminiRequest(r, "gemini-1.5-pro")
	if err != nil {
		t.Fatal(err)
	}

	if len(rc.Std.Messages) != 3 {
		t.Fatalf("expected 3 messages, got %d", len(rc.Std.Messages))
	}
	// Gemini "model" → standard "assistant"
	if rc.Std.Messages[1].Role != "assistant" {
		t.Errorf("expected role=assistant (mapped from model), got %s", rc.Std.Messages[1].Role)
	}
}

func TestDecodeGeminiRequest_GenerationConfig(t *testing.T) {
	body := `{
		"contents": [{"role": "user", "parts": [{"text": "hi"}]}],
		"generationConfig": {
			"temperature": 0.8,
			"topP": 0.95,
			"maxOutputTokens": 500,
			"stopSequences": ["STOP"],
			"seed": 42
		}
	}`
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeGeminiRequest(r, "gemini-1.5-pro")
	if err != nil {
		t.Fatal(err)
	}

	if rc.Std.Temperature == nil || *rc.Std.Temperature != 0.8 {
		t.Error("expected temperature=0.8")
	}
	if rc.Std.TopP == nil || *rc.Std.TopP != 0.95 {
		t.Error("expected top_p=0.95")
	}
	if rc.MaxTokens != 500 {
		t.Errorf("expected max_tokens=500, got %d", rc.MaxTokens)
	}
	if len(rc.Std.Stop) != 1 || rc.Std.Stop[0] != "STOP" {
		t.Errorf("expected stop=[STOP], got %v", rc.Std.Stop)
	}
	if rc.Std.Seed == nil || *rc.Std.Seed != 42 {
		t.Error("expected seed=42")
	}
}

func TestDecodeGeminiRequest_InvalidToolsFailClosed(t *testing.T) {
	cases := []struct {
		name      string
		tools     string
		wantParam string
	}{
		{
			name:      "tools is not array",
			tools:     `{"functionDeclarations":[]}`,
			wantParam: "tools",
		},
		{
			name:      "functionDeclarations is not array",
			tools:     `[{"functionDeclarations":{"name":"lookup"}}]`,
			wantParam: "tools[0].functionDeclarations",
		},
		{
			name:      "function declaration missing name",
			tools:     `[{"functionDeclarations":[{"description":"Lookup"}]}]`,
			wantParam: "tools[0].functionDeclarations[0].name",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{
				"contents": [{"role": "user", "parts": [{"text": "hello"}]}],
				"tools": ` + tc.tools + `
			}`
			_, err := DecodeGeminiRequest(
				httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body)),
				"gemini-1.5-pro",
			)
			var apiErr *model.APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("expected *model.APIError, got %T: %v", err, err)
			}
			if apiErr.HTTPStatus != http.StatusBadRequest || apiErr.Type != "invalid_request_error" || apiErr.Code != "invalid_param" || apiErr.Param != tc.wantParam {
				t.Fatalf("unexpected API error: %+v", apiErr)
			}
		})
	}
}

func TestDecodeGeminiRequest_StructuredOutputNormalizedToResponseFormat(t *testing.T) {
	body := `{
		"contents": [{"role": "user", "parts": [{"text": "hi"}]}],
		"generationConfig": {
			"responseMimeType": "application/json",
			"responseSchema": {
				"type": "object",
				"properties": {
					"city": {"type": "string"}
				}
			}
		}
	}`
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeGeminiRequest(r, "gemini-1.5-pro")
	if err != nil {
		t.Fatal(err)
	}
	if rc.Std.GeminiResponseMimeType != "application/json" {
		t.Fatalf("expected native Gemini responseMimeType preserved, got %q", rc.Std.GeminiResponseMimeType)
	}
	if len(rc.Std.ResponseFormat) == 0 {
		t.Fatal("expected unified response_format to be populated")
	}

	var payload struct {
		Type       string `json:"type"`
		JSONSchema struct {
			Name   string `json:"name"`
			Schema struct {
				Type string `json:"type"`
			} `json:"schema"`
		} `json:"json_schema"`
	}
	if err := json.Unmarshal(rc.Std.ResponseFormat, &payload); err != nil {
		t.Fatalf("response_format should be valid JSON: %v", err)
	}
	if payload.Type != "json_schema" {
		t.Fatalf("expected response_format.type=json_schema, got %q", payload.Type)
	}
	if payload.JSONSchema.Name != "response" {
		t.Fatalf("expected json_schema.name=response, got %q", payload.JSONSchema.Name)
	}
	if payload.JSONSchema.Schema.Type != "object" {
		t.Fatalf("expected json_schema.schema.type=object, got %q", payload.JSONSchema.Schema.Type)
	}
}

func TestDecodeGeminiRequest_JSONMimeWithoutSchemaBecomesJSONObject(t *testing.T) {
	body := `{
		"contents": [{"role": "user", "parts": [{"text": "hi"}]}],
		"generationConfig": {
			"responseMimeType": "application/json"
		}
	}`
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeGeminiRequest(r, "gemini-1.5-pro")
	if err != nil {
		t.Fatal(err)
	}
	if string(rc.Std.ResponseFormat) != `{"type":"json_object"}` {
		t.Fatalf("expected json_object response_format, got %s", rc.Std.ResponseFormat)
	}
}

func TestDecodeGeminiRequest_MissingModel(t *testing.T) {
	body := `{"contents": [{"role": "user", "parts": [{"text": "hi"}]}]}`
	r := httptest.NewRequest("POST", "/v1beta/models/:generateContent", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	_, err := DecodeGeminiRequest(r, "") // empty model from path
	if err == nil {
		t.Error("expected error for missing model")
	}
}

func TestDecodeGeminiRequest_MissingContents(t *testing.T) {
	body := `{}`
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	_, err := DecodeGeminiRequest(r, "gemini-1.5-pro")
	if err == nil {
		t.Error("expected error for missing contents")
	}
}

func TestDecodeGeminiRequest_InvalidJSON(t *testing.T) {
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader("{invalid"))
	r.Header.Set("Content-Type", "application/json")

	_, err := DecodeGeminiRequest(r, "gemini-1.5-pro")
	if err == nil {
		t.Error("expected error for invalid JSON")
	}
}

func TestDecodeGeminiRequest_InlineData(t *testing.T) {
	body := `{
		"contents": [{
			"role": "user",
			"parts": [
				{"text": "What is in this image?"},
				{"inlineData": {"mimeType": "image/jpeg", "data": "abc123"}}
			]
		}]
	}`
	rc, err := DecodeGeminiRequest(
		httptest.NewRequest("POST", "/", strings.NewReader(body)),
		"gemini-2.0-flash",
		60000,
	)
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if !rc.HasVision {
		t.Error("expected HasVision=true for inlineData request")
	}
	if len(rc.Std.Messages) != 1 {
		t.Fatalf("expected 1 message, got %d", len(rc.Std.Messages))
	}
	// Content should be a JSON array with 2 parts.
	var parts []model.ContentPart
	if err := json.Unmarshal(rc.Std.Messages[0].Content, &parts); err != nil {
		t.Fatalf("content not a parts array: %v", err)
	}
	if len(parts) != 2 {
		t.Errorf("expected 2 parts, got %d", len(parts))
	}
	if parts[0].Type != "text" || parts[0].Text != "What is in this image?" {
		t.Errorf("unexpected text part: %+v", parts[0])
	}
	if parts[1].Type != "image_url" || parts[1].ImageURL == nil {
		t.Errorf("unexpected image part: %+v", parts[1])
	}
	if parts[1].ImageURL.URL != "data:image/jpeg;base64,abc123" {
		t.Errorf("unexpected image URL: %s", parts[1].ImageURL.URL)
	}
}

func TestDecodeGeminiRequest_FunctionCallPartMarkedForPassthrough(t *testing.T) {
	assertDecodeGeminiNativePartMarked(t,
		`{"contents":[{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"city":"SF"}}}]}]}`,
		"functionCall",
		false,
	)
}

func TestDecodeGeminiRequest_FunctionResponsePartMarkedForPassthrough(t *testing.T) {
	assertDecodeGeminiNativePartMarked(t,
		`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"get_weather","response":{"temp":65}}}]}]}`,
		"functionResponse",
		false,
	)
}

func TestDecodeGeminiRequest_FileDataPartMarkedForPassthrough(t *testing.T) {
	assertDecodeGeminiNativePartMarked(t,
		`{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"application/pdf","fileUri":"gs://bucket/file.pdf"}}]}]}`,
		"fileData",
		true,
	)
}

func TestDecodeGeminiRequest_ExecutableCodePartRejected(t *testing.T) {
	assertDecodeGeminiUnsupportedPart(t,
		`{"contents":[{"role":"model","parts":[{"executableCode":{"language":"PYTHON","code":"print(1)"}}]}]}`,
		"contents[0].parts[0].executableCode",
		"executableCode",
	)
}

func TestDecodeGeminiRequest_CodeExecutionResultPartRejected(t *testing.T) {
	assertDecodeGeminiUnsupportedPart(t,
		`{"contents":[{"role":"model","parts":[{"codeExecutionResult":{"outcome":"OUTCOME_OK","output":"1\n"}}]}]}`,
		"contents[0].parts[0].codeExecutionResult",
		"codeExecutionResult",
	)
}

func TestDecodeGeminiRequest_TextAndInlineDataStillAllowed(t *testing.T) {
	body := `{"contents":[{"role":"user","parts":[{"text":"describe this"},{"inlineData":{"mimeType":"image/png","data":"abc123"}}]}]}`
	rc, err := DecodeGeminiRequest(
		httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body)),
		"gemini-1.5-pro",
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !rc.HasVision {
		t.Fatal("expected HasVision=true")
	}
	var parts []model.ContentPart
	if err := json.Unmarshal(rc.Std.Messages[0].Content, &parts); err != nil {
		t.Fatalf("content not a parts array: %v", err)
	}
	if len(parts) != 2 {
		t.Fatalf("expected text and image parts, got %+v", parts)
	}
	if parts[0].Type != "text" || parts[0].Text != "describe this" {
		t.Fatalf("unexpected text part: %+v", parts[0])
	}
	if parts[1].Type != "image_url" || parts[1].ImageURL == nil || parts[1].ImageURL.URL != "data:image/png;base64,abc123" {
		t.Fatalf("unexpected image part: %+v", parts[1])
	}
}

func TestDecodeGeminiRequest_UnsupportedPartDoesNotCreateEmptyContent(t *testing.T) {
	assertDecodeGeminiUnsupportedPart(t,
		`{"contents":[{"role":"user","parts":[{"unexpectedNativePart":{"value":"must not be dropped"}}]}]}`,
		"contents[0].parts[0].unexpectedNativePart",
		"unexpectedNativePart",
	)
}

func assertDecodeGeminiNativePartMarked(t *testing.T, body, wantPartType string, wantVision bool) {
	t.Helper()
	rc, err := DecodeGeminiRequest(
		httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body)),
		"gemini-1.5-pro",
	)
	if err != nil {
		t.Fatalf("unexpected decode error: %v", err)
	}
	if !rc.GeminiNativeParts.RequiresPassthrough {
		t.Fatalf("GeminiNativeParts.RequiresPassthrough=false, want true")
	}
	if len(rc.GeminiNativeParts.Types) != 1 || rc.GeminiNativeParts.Types[0] != wantPartType {
		t.Fatalf("GeminiNativeParts.Types=%v, want [%s]", rc.GeminiNativeParts.Types, wantPartType)
	}
	if rc.HasVision != wantVision {
		t.Fatalf("HasVision=%v, want %v", rc.HasVision, wantVision)
	}
}

func assertDecodeGeminiUnsupportedPart(t *testing.T, body, wantParam, wantPartType string) {
	t.Helper()
	rc, err := DecodeGeminiRequest(
		httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:generateContent", strings.NewReader(body)),
		"gemini-1.5-pro",
	)
	if err == nil {
		t.Fatalf("expected unsupported_gemini_part error, got rc=%+v", rc)
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *model.APIError, got %T", err)
	}
	if apiErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("HTTPStatus=%d, want 400", apiErr.HTTPStatus)
	}
	if apiErr.Type != "invalid_request_error" {
		t.Fatalf("Type=%q, want invalid_request_error", apiErr.Type)
	}
	if apiErr.Code != "unsupported_gemini_part" {
		t.Fatalf("Code=%q, want unsupported_gemini_part", apiErr.Code)
	}
	if apiErr.Param != wantParam {
		t.Fatalf("Param=%q, want %q", apiErr.Param, wantParam)
	}
	if !strings.Contains(apiErr.Message, "unsupported_gemini_part") || !strings.Contains(apiErr.Message, wantPartType) {
		t.Fatalf("message %q must include unsupported_gemini_part and %s", apiErr.Message, wantPartType)
	}
}

func TestDecodeGeminiRequest_TextOnlyNotArray(t *testing.T) {
	body := `{
		"contents": [{"role": "user", "parts": [{"text": "hello"}]}]
	}`
	rc, err := DecodeGeminiRequest(
		httptest.NewRequest("POST", "/", strings.NewReader(body)),
		"gemini-1.5-pro",
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.HasVision {
		t.Error("expected HasVision=false for text-only request")
	}
	// Text-only content must remain a plain JSON string, not an array.
	var text string
	if err := json.Unmarshal(rc.Std.Messages[0].Content, &text); err != nil {
		t.Fatalf("text-only content should be a plain string, got: %s", rc.Std.Messages[0].Content)
	}
	if text != "hello" {
		t.Errorf("expected 'hello', got %q", text)
	}
}

func TestDecodeGeminiStreamRequest(t *testing.T) {
	body := `{"contents": [{"role": "user", "parts": [{"text": "hello"}]}]}`
	r := httptest.NewRequest("POST", "/v1beta/models/gemini-1.5-pro:streamGenerateContent", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")

	rc, err := DecodeGeminiStreamRequest(r, "gemini-1.5-pro")
	if err != nil {
		t.Fatal(err)
	}
	if !rc.Stream {
		t.Error("expected stream=true for stream request")
	}
	if !rc.Std.Stream {
		t.Error("expected Std.Stream=true")
	}
}
