package tokencount

// Structural token overhead on top of the family-weighted text estimate,
// ported from new-api service/token_counter.go (CountRequestToken) and
// relay/channel/openai/relay-openai.go:
//
//   - OpenAI ChatML framing: 8 tokens per tool definition, 3 per message,
//     3 per named message, plus a 3-token constant. new-api applies this to
//     OpenAI relay format only; we key it off the model family the same way.
//   - Images are priced per part with ImageTokens (image.go) across all
//     families — every vendor publishes a concrete per-image rule.
//   - Tool-call output framing adds 7 tokens per streamed tool call
//     (toolCallOverhead); applied by the SSE fallback, not here.
//
// All of it is still an estimate (TokenSource=estimated / estimated_local);
// reconciliation data calibrates the coefficients after rollout.

import (
	"encoding/json"

	"github.com/tokenplatform/gateway/internal/model"
)

// Per-structural-element token overheads (new-api calibrated values).
const (
	toolDefOverhead   = 8
	messageOverhead   = 3
	namedMsgOverhead  = 3
	baseRequestTokens = 3
	toolCallOverhead  = 7
)

// ToolCallOverhead returns the output-side framing tokens for count tool
// calls. The arguments text itself is already covered by the text estimate
// (SSEOutputText retains it); this is the per-call structural cost only.
func ToolCallOverhead(count int) int {
	if count <= 0 {
		return 0
	}
	return count * toolCallOverhead
}

// StructureOverload returns the ChatML formatting tokens for std when model
// belongs to the OpenAI family, 0 otherwise (no calibrated framing data for
// other families yet — add rows from reconciliation data if those run low).
// Image pricing is separate: RequestImageTokens.
func StructureOverload(model string, std *model.StandardRequest) int {
	if std == nil || ModelFamily(model) != FamilyOpenAI {
		return 0
	}
	n := len(std.Tools)*toolDefOverhead + len(std.Messages)*messageOverhead + baseRequestTokens
	for _, msg := range std.Messages {
		if msg.Name != "" {
			n += namedMsgOverhead
		}
	}
	return n
}

// RequestImageTokens returns the summed per-image prompt tokens across every
// message content of std (including nested tool_result content). Detail is
// honored where the wire carries it (OpenAI image_url.detail).
func RequestImageTokens(model string, std *model.StandardRequest) int {
	if std == nil {
		return 0
	}
	total := 0
	for _, msg := range std.Messages {
		total += countImageTokensInContent(msg.Content, model)
	}
	return total
}

func countImageTokensInContent(raw json.RawMessage, model string) int {
	if len(raw) == 0 {
		return 0
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return 0 // plain string content carries no images
	}
	var parts []textContentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return 0
	}
	total := 0
	for _, part := range parts {
		if detail, ok := imagePartDetail(part); ok {
			total += ImageTokens(model, Image{Detail: detail})
		}
		// Anthropic tool_result nests content parts one level deeper.
		if part.Type == "tool_result" {
			total += countImageTokensInContent(part.Content, model)
		}
	}
	return total
}

// imagePartDetail reports whether the part is an image and extracts the
// detail level when the wire carries one.
//
//	OpenAI:   {"type":"image_url","image_url":{"url":..,"detail":"high"}}
//	Anthropic:{"type":"image","source":{"type":"base64",...}}          (no detail)
//	Gemini:   {"inlineData":{"mimeType":..,"data":..}} / inline_data   (no part-level detail)
func imagePartDetail(part textContentPart) (string, bool) {
	switch {
	case part.Type == "image_url" && part.ImageURL != nil:
		return part.ImageURL.Detail, true
	case part.Type == "image" && len(part.Source) > 0:
		return "", true
	case len(part.InlineData) > 0 || len(part.InlineDataCamel) > 0:
		return "", true
	default:
		return "", false
	}
}
