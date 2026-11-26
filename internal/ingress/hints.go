package ingress

import (
	"bytes"
	"encoding/json"

	"github.com/tokenplatform/gateway/internal/model"
)

// ExtractOpenAIHints performs a minimal decode of an OpenAI /v1/chat/completions
// or /v1/completions request body. It targets only the fields needed for
// routing decisions and observability.
//
// The function ignores fields it does not understand; it does NOT validate
// that the request is well-formed. Callers must still validate downstream.
func ExtractOpenAIHints(rawBody []byte) (model.RoutingHints, error) {
	if len(rawBody) == 0 {
		return model.RoutingHints{}, nil
	}
	var shape struct {
		Model    string            `json:"model"`
		Stream   bool              `json:"stream"`
		Messages []json.RawMessage `json:"messages"`
		Tools    []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(rawBody, &shape); err != nil {
		return model.RoutingHints{}, err
	}
	hints := model.RoutingHints{
		Model:    shape.Model,
		Stream:   shape.Stream,
		MsgCount: len(shape.Messages),
		HasTools: len(shape.Tools) > 0,
	}
	for _, m := range shape.Messages {
		if hasVisionMarker(m) {
			hints.HasVision = true
			break
		}
	}
	return hints, nil
}

// ExtractAnthropicHints performs a minimal decode of an Anthropic /v1/messages
// request body. Anthropic carries the model in the body, like OpenAI.
func ExtractAnthropicHints(rawBody []byte) (model.RoutingHints, error) {
	if len(rawBody) == 0 {
		return model.RoutingHints{}, nil
	}
	var shape struct {
		Model    string            `json:"model"`
		Stream   bool              `json:"stream"`
		Messages []json.RawMessage `json:"messages"`
		Tools    []json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(rawBody, &shape); err != nil {
		return model.RoutingHints{}, err
	}
	hints := model.RoutingHints{
		Model:    shape.Model,
		Stream:   shape.Stream,
		MsgCount: len(shape.Messages),
		HasTools: len(shape.Tools) > 0,
	}
	for _, m := range shape.Messages {
		if hasAnthropicVisionMarker(m) {
			hints.HasVision = true
			break
		}
	}
	return hints, nil
}

// ExtractGeminiHints performs a minimal decode of a Gemini generateContent
// request body. The model name lives in the URL path on Gemini, not the
// body, so callers pass it in via modelFromURL. The :streamGenerateContent
// action implies streaming; that signal also comes from the URL via the
// streamFromURL flag.
func ExtractGeminiHints(rawBody []byte, modelFromURL string, streamFromURL bool) (model.RoutingHints, error) {
	hints := model.RoutingHints{
		Model:  modelFromURL,
		Stream: streamFromURL,
	}
	if len(rawBody) == 0 {
		return hints, nil
	}
	var shape struct {
		Contents []json.RawMessage `json:"contents"`
		Tools    json.RawMessage   `json:"tools"`
	}
	if err := json.Unmarshal(rawBody, &shape); err != nil {
		return hints, err
	}
	hints.MsgCount = len(shape.Contents)
	hints.HasTools = len(shape.Tools) > 0 && !bytes.Equal(bytes.TrimSpace(shape.Tools), []byte("null"))
	for _, c := range shape.Contents {
		if hasGeminiVisionMarker(c) {
			hints.HasVision = true
			break
		}
	}
	return hints, nil
}

// hasVisionMarker checks an OpenAI message content for an image marker.
// OpenAI vision messages embed `{"type":"image_url",...}` content parts.
func hasVisionMarker(messageJSON []byte) bool {
	return bytes.Contains(messageJSON, []byte(`"image_url"`)) ||
		bytes.Contains(messageJSON, []byte(`"image"`))
}

// hasAnthropicVisionMarker checks an Anthropic message content for an image
// block. Anthropic uses `{"type":"image","source":{...}}` blocks.
func hasAnthropicVisionMarker(messageJSON []byte) bool {
	return bytes.Contains(messageJSON, []byte(`"image"`))
}

// hasGeminiVisionMarker checks Gemini content parts for inline image data.
// Gemini uses `inlineData.mimeType` or `fileData.mimeType` fields.
func hasGeminiVisionMarker(contentJSON []byte) bool {
	return bytes.Contains(contentJSON, []byte(`"inlineData"`)) ||
		bytes.Contains(contentJSON, []byte(`"fileData"`))
}

// ============================================================================
// Build*HintsFromDecoded — derive RoutingHints from an already-parsed
// StandardRequest, avoiding the second JSON parse pass on the raw body.
//
// The decoders parse the request body into model.StandardRequest, then used
// to call Extract*Hints(rawBody) which re-parsed the same body to populate a
// minimal subset. With these helpers the same hints can be built directly
// from the parsed struct — single-pass, zero re-allocation for the JSON
// tokenizer / map machinery.
//
// Vision detection still runs on each message's RawMessage Content slice
// (which is what the decoded StandardRequest carries), so behavior matches
// the byte-level Extract* path.
// ============================================================================

// BuildOpenAIHintsFromDecoded constructs RoutingHints from a decoded
// StandardRequest. Equivalent to ExtractOpenAIHints(rawBody) but cheaper.
// std must be non-nil.
func BuildOpenAIHintsFromDecoded(std *model.StandardRequest) model.RoutingHints {
	if std == nil {
		return model.RoutingHints{}
	}
	hints := model.RoutingHints{
		Model:        std.Model,
		Stream:       std.Stream,
		MsgCount:     len(std.Messages),
		HasTools:     len(std.Tools) > 0,
		BuiltinTools: nonFunctionToolTypes(std.Tools),
	}
	for _, m := range std.Messages {
		if hasVisionMarker(m.Content) {
			hints.HasVision = true
			break
		}
	}
	return hints
}

// BuildAnthropicHintsFromDecoded constructs RoutingHints from a decoded
// StandardRequest. Decoder preserves Anthropic message blocks inside
// StandardMessage, so vision detection looks for Anthropic-native image
// markers as well as any image_url blocks accepted by explicit bridges.
func BuildAnthropicHintsFromDecoded(std *model.StandardRequest) model.RoutingHints {
	if std == nil {
		return model.RoutingHints{}
	}
	hints := model.RoutingHints{
		Model:        std.Model,
		Stream:       std.Stream,
		MsgCount:     len(std.Messages),
		HasTools:     len(std.Tools) > 0,
		BuiltinTools: nonFunctionToolTypes(std.Tools),
	}
	for _, m := range std.Messages {
		if hasAnthropicVisionMarker(m.Content) {
			hints.HasVision = true
			break
		}
	}
	return hints
}

// BuildGeminiHintsFromDecoded constructs RoutingHints from a decoded
// StandardRequest plus the (model, stream) signals that originated from the
// URL path (Gemini does not carry them in the body).
//
// Decoder has already converted Gemini contents → StandardMessage and set
// rc.HasVision based on inlineData/fileData detection during conversion;
// pass that through via hasVision rather than scanning the converted bytes
// (the inline image bytes may already have been canonicalized).
func BuildGeminiHintsFromDecoded(std *model.StandardRequest, modelFromURL string, streamFromURL bool, hasVision bool) model.RoutingHints {
	hints := model.RoutingHints{
		Model:     modelFromURL,
		Stream:    streamFromURL,
		HasVision: hasVision,
	}
	if std != nil {
		hints.MsgCount = len(std.Messages)
		hints.HasTools = len(std.Tools) > 0 || len(std.GeminiNativeTools) > 0
		hints.BuiltinTools = nonFunctionToolTypes(std.Tools)
	}
	return hints
}

func nonFunctionToolTypes(tools []model.StandardTool) []string {
	if len(tools) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tools))
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		if tool.IsFunction() {
			continue
		}
		toolType := tool.Type
		if toolType == "" {
			toolType = "(empty_type)"
		}
		if _, ok := seen[toolType]; ok {
			continue
		}
		seen[toolType] = struct{}{}
		out = append(out, toolType)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
