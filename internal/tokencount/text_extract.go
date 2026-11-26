package tokencount

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// EstimateRequestInput returns a byte/4 prompt-token estimate for admission.
// Parsed request text length is preferred; BodySize/4 is a floor so large or
// partially decoded requests cannot estimate to zero.
func EstimateRequestInput(ctx context.Context, rc *model.RequestContext, opts BoundedOptions) int {
	if rc == nil {
		return 1
	}
	text := StandardRequestText(rc.Std)
	if text == "" {
		if images := RequestImageTokens(rc.Model, rc.Std); images > 0 {
			return StructureOverload(rc.Model, rc.Std) + images
		}
		return requestInputByteFloor(rc, 0)
	}
	// 2026-10-15: family-weighted count replaces the byte/4 estimate so
	// admission pre-deduction matches CountText exactly (auth tests lock
	// estimateInputTokens == CountText). BodySize is a floor only when
	// there are no image parts — base64 bodies must not dwarf tile prices.
	res := shared.CountTextBounded(ctx, rc.Model, text, opts.MaxBytes, opts.ChunkBytes)
	n := ConservativeEstimate(res)
	// Structural overhead (2026-10-15, new-api token_counter.go port): ChatML
	// framing plus per-image pricing on top of the text estimate.
	images := RequestImageTokens(rc.Model, rc.Std)
	n += StructureOverload(rc.Model, rc.Std)
	n += images
	return applyBodySizeFloor(n, rc, images)
}

func requestInputByteFloor(rc *model.RequestContext, textBytes int) int {
	n := ByteEstimate(textBytes)
	if rc == nil {
		return n
	}
	images := RequestImageTokens(rc.Model, rc.Std)
	if images > 0 {
		// Vision payloads are mostly base64; BodySize/4 would dwarf the
		// per-image tile price. Use the structured image estimate only.
		return StructureOverload(rc.Model, rc.Std) + images
	}
	if body := ByteEstimate(rc.BodySize); body > n {
		return body
	}
	return n
}

// applyBodySizeFloor raises n to BodySize/4 only when the request has no
// image parts. Inline images make BodySize a base64 blob, not tokenizable
// text; combining it with RequestImageTokens overcounts by 10-100x.
func applyBodySizeFloor(n int, rc *model.RequestContext, images int) int {
	if images > 0 || rc == nil {
		return n
	}
	if body := ByteEstimate(rc.BodySize); body > n {
		return body
	}
	return n
}

// StandardRequestText flattens tokenizable request text plus tool schemas into
// one string for admission and response-fallback byte/4 estimation.
func StandardRequestText(std *model.StandardRequest) string {
	if std == nil {
		return ""
	}
	var b strings.Builder
	for _, msg := range std.Messages {
		appendContentText(&b, msg.Content)
	}
	for _, tool := range std.Tools {
		if tool.Function.Name != "" {
			appendLine(&b, tool.Function.Name)
		}
		if tool.Function.Description != "" {
			appendLine(&b, tool.Function.Description)
		}
		if len(tool.Function.Parameters) > 0 {
			appendRawJSON(&b, tool.Function.Parameters)
		}
	}
	return b.String()
}

// StandardMessageContentText flattens a single message content blob.
func StandardMessageContentText(raw json.RawMessage) string {
	var b strings.Builder
	appendContentText(&b, raw)
	return b.String()
}

type textContentPart struct {
	Type                string          `json:"type"`
	Text                string          `json:"text,omitempty"`
	Thinking            string          `json:"thinking,omitempty"`
	Name                string          `json:"name,omitempty"`
	Input               json.RawMessage `json:"input,omitempty"`
	Content             json.RawMessage `json:"content,omitempty"`
	FunctionCall        json.RawMessage `json:"functionCall,omitempty"`
	FunctionResponse    json.RawMessage `json:"functionResponse,omitempty"`
	ExecutableCode      json.RawMessage `json:"executableCode,omitempty"`
	CodeExecutionResult json.RawMessage `json:"codeExecutionResult,omitempty"`
	FileData            json.RawMessage `json:"fileData,omitempty"`
	// Image parts are counted by ImageTokens (structure.go), never flattened
	// into the text estimate — base64 payloads must not pollute text tokens.
	ImageURL        *imageURLPart `json:"image_url,omitempty"`  // OpenAI
	Source          json.RawMessage `json:"source,omitempty"`     // Anthropic image
	InlineData      json.RawMessage `json:"inline_data,omitempty"` // Gemini
	InlineDataCamel json.RawMessage `json:"inlineData,omitempty"`  // Gemini (camel)
}

type imageURLPart struct {
	URL    string `json:"url,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func appendContentText(b *strings.Builder, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		appendLine(b, s)
		return
	}

	var parts []textContentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return
	}
	for _, part := range parts {
		appendPartText(b, part)
	}
}

func appendPartText(b *strings.Builder, part textContentPart) {
	appendLine(b, part.Text)
	appendLine(b, part.Thinking)

	if part.Type == "tool_use" {
		appendLine(b, part.Name)
		appendRawJSON(b, part.Input)
	}
	if part.Type == "tool_result" {
		appendNestedContentText(b, part.Content)
	}

	appendGeminiFunctionCallText(b, part.FunctionCall)
	appendGeminiFunctionResponseText(b, part.FunctionResponse)
	appendGeminiExecutableCodeText(b, part.ExecutableCode)
	appendGeminiCodeExecutionResultText(b, part.CodeExecutionResult)
	appendGeminiFileDataText(b, part.FileData)
}

func appendNestedContentText(b *strings.Builder, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		appendLine(b, s)
		return
	}
	var parts []textContentPart
	if err := json.Unmarshal(raw, &parts); err == nil {
		for _, part := range parts {
			appendPartText(b, part)
		}
		return
	}
	appendRawJSON(b, raw)
}

func appendGeminiFunctionCallText(b *strings.Builder, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var call struct {
		Name string          `json:"name,omitempty"`
		Args json.RawMessage `json:"args,omitempty"`
	}
	if err := json.Unmarshal(raw, &call); err != nil {
		appendRawJSON(b, raw)
		return
	}
	appendLine(b, call.Name)
	appendRawJSON(b, call.Args)
}

func appendGeminiFunctionResponseText(b *strings.Builder, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var resp struct {
		Name     string          `json:"name,omitempty"`
		Response json.RawMessage `json:"response,omitempty"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		appendRawJSON(b, raw)
		return
	}
	appendLine(b, resp.Name)
	appendRawJSON(b, resp.Response)
}

func appendGeminiExecutableCodeText(b *strings.Builder, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var code struct {
		Language string `json:"language,omitempty"`
		Code     string `json:"code,omitempty"`
	}
	if err := json.Unmarshal(raw, &code); err != nil {
		appendRawJSON(b, raw)
		return
	}
	appendLine(b, code.Language)
	appendLine(b, code.Code)
}

func appendGeminiCodeExecutionResultText(b *strings.Builder, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var result struct {
		Outcome string `json:"outcome,omitempty"`
		Output  string `json:"output,omitempty"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		appendRawJSON(b, raw)
		return
	}
	appendLine(b, result.Outcome)
	appendLine(b, result.Output)
}

func appendGeminiFileDataText(b *strings.Builder, raw json.RawMessage) {
	if len(raw) == 0 {
		return
	}
	var file struct {
		FileURI  string `json:"fileUri,omitempty"`
		MIMEType string `json:"mimeType,omitempty"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		appendRawJSON(b, raw)
		return
	}
	appendLine(b, file.FileURI)
	appendLine(b, file.MIMEType)
}

func appendRawJSON(b *strings.Builder, raw json.RawMessage) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		appendLine(b, s)
		return
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err == nil {
		appendLine(b, compact.String())
		return
	}
	appendLine(b, string(trimmed))
}

func appendLine(b *strings.Builder, s string) {
	if s == "" {
		return
	}
	b.WriteString(s)
	b.WriteByte('\n')
}
