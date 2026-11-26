package response

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// GeminiFormatter formats StandardResponse as Gemini generateContent response format.
// Converts: choices → candidates, usage → usageMetadata, role assistant → model.
// Design ref: 网关接口规范.md — Gemini response format
type GeminiFormatter struct{}

func NewGeminiFormatter() *GeminiFormatter     { return &GeminiFormatter{} }
func (f *GeminiFormatter) Name() string        { return "gemini" }
func (f *GeminiFormatter) ContentType() string { return "application/json" }

type geminiResponse struct {
	Candidates    []geminiCandidate `json:"candidates"`
	UsageMetadata *geminiUsage      `json:"usageMetadata,omitempty"`
}

type geminiCandidate struct {
	Content geminiRespContent `json:"content"`
	// FinishReason has no omitempty — real Gemini emits finishReason on
	// every terminal candidate ("STOP" / "MAX_TOKENS" / "SAFETY" / ...).
	// SDK reads candidate.finish_reason; absence trips strict-mode
	// validation. 2026-05-25 wire-shape conformance fix.
	FinishReason string `json:"finishReason"`
	Index        int    `json:"index"`
}

type geminiRespContent struct {
	Role  string           `json:"role"` // "model"
	Parts []geminiRespPart `json:"parts"`
}

type geminiRespPart struct {
	Text         string          `json:"text,omitempty"`
	FunctionCall *geminiFuncCall `json:"functionCall,omitempty"`
}

type geminiFuncCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type geminiUsage struct {
	PromptTokenCount     int `json:"promptTokenCount"`
	CandidatesTokenCount int `json:"candidatesTokenCount"`
	TotalTokenCount      int `json:"totalTokenCount"`
	// ThoughtsTokenCount 是 Gemini 2.5+ thinking 启用时返回的字段（task #96）。
	// candidatesTokenCount 不含该值；totalTokenCount 已包含。omitempty 让旧模型
	// 的回写不出现该字段，避免给客户端造成误导。
	ThoughtsTokenCount int `json:"thoughtsTokenCount,omitempty"`
	// CachedContentTokenCount: Gemini context-cache hit count (cachedContent
	// API). Treated the same as OpenAI's prompt_tokens_details.cached_tokens
	// — flows into rc.CacheHitTokens for uniform cross-provider cost
	// decomposition. BUG-12 (2026-05-21).
	CachedContentTokenCount int `json:"cachedContentTokenCount,omitempty"`
	// P0 #86 (2026-05-21): Gemini multimodal token breakdown.
	// promptTokensDetails / candidatesTokensDetails are arrays of
	// {modality: TEXT/IMAGE/VIDEO/AUDIO, tokenCount: int} pairs. image
	// tokens cost 2-5× text tokens, missing them silently undercounts.
	// toolUsePromptTokenCount surfaces tool-side input billed separately.
	PromptTokensDetails     []geminiModalityCount `json:"promptTokensDetails,omitempty"`
	CandidatesTokensDetails []geminiModalityCount `json:"candidatesTokensDetails,omitempty"`
	ToolUsePromptTokenCount int                   `json:"toolUsePromptTokenCount,omitempty"`
}

// geminiModalityCount is one entry in promptTokensDetails /
// candidatesTokensDetails. modality ∈ {TEXT, IMAGE, VIDEO, AUDIO}.
type geminiModalityCount struct {
	Modality   string `json:"modality"`
	TokenCount int    `json:"tokenCount"`
}

func (f *GeminiFormatter) FormatResponse(std *model.StandardResponse) ([]byte, error) {
	std.Usage.Normalize()
	resp := geminiResponse{
		UsageMetadata: &geminiUsage{
			PromptTokenCount:     std.Usage.InputTokens,
			CandidatesTokenCount: std.Usage.OutputTokens,
			TotalTokenCount:      std.Usage.TotalTokens,
		},
	}
	// Reverse-project Gemini wire extension fields from TokenExtras.
	// Shared with FormatEvent (streaming half of the same bug fix).
	applyGeminiExtensionFromExtras(resp.UsageMetadata, std.Usage.TokenExtras)

	for _, choice := range std.Choices {
		finish := mapFinishReasonToGemini(choice.FinishReason)
		// Default to STOP on terminal responses when upstream supplied
		// nothing — matches Gemini API behavior. 2026-05-25 conformance fix.
		if finish == "" {
			finish = "STOP"
		}
		candidate := geminiCandidate{
			Index:        choice.Index,
			FinishReason: finish,
			Content: geminiRespContent{
				Role: "model",
			},
		}

		// Tool calls → functionCall parts
		if len(choice.Message.ToolCalls) > 0 {
			for _, tc := range choice.Message.ToolCalls {
				candidate.Content.Parts = append(candidate.Content.Parts, geminiRespPart{
					FunctionCall: &geminiFuncCall{
						Name: tc.Function.Name,
						Args: json.RawMessage(tc.Function.Arguments),
					},
				})
			}
		} else {
			text := extractTextContent(choice.Message.Content)
			candidate.Content.Parts = append(candidate.Content.Parts, geminiRespPart{
				Text: text,
			})
		}

		resp.Candidates = append(resp.Candidates, candidate)
	}

	return json.Marshal(resp)
}

func (f *GeminiFormatter) FormatEvent(event *model.StandardStreamEvent) ([]byte, error) {
	if event.Done {
		return nil, nil // Gemini doesn't use [DONE], last chunk has finishReason
	}

	// Convert chunk to Gemini streaming format
	resp := geminiResponse{}
	if event != nil {
		candidate := geminiCandidate{
			Index: event.OutputIndex,
			Content: geminiRespContent{
				Role: "model",
			},
		}
		if len(event.ToolCallDeltas) > 0 {
			for _, tc := range event.ToolCallDeltas {
				candidate.Content.Parts = append(candidate.Content.Parts, geminiRespPart{
					FunctionCall: &geminiFuncCall{
						Name: tc.Function.Name,
						Args: json.RawMessage(tc.Function.Arguments),
					},
				})
			}
		} else {
			candidate.Content.Parts = []geminiRespPart{{Text: event.TextDelta}}
		}
		if event.FinishReason != "" {
			candidate.FinishReason = mapFinishReasonToGemini(event.FinishReason)
		}
		resp.Candidates = append(resp.Candidates, candidate)
	}

	// Add usage if present (last chunk)
	if event != nil && event.Usage != nil {
		event.Usage.Normalize()
		resp.UsageMetadata = &geminiUsage{
			PromptTokenCount:     event.Usage.InputTokens,
			CandidatesTokenCount: event.Usage.OutputTokens,
			TotalTokenCount:      event.Usage.TotalTokens,
		}
		// Reverse-project Gemini wire extension fields from TokenExtras.
		// Mirrors FormatResponse (the non-streaming half of the same bug
		// fix). Without this, Gemini SDK streaming clients see only the
		// 3 base counts and miss thoughtsTokenCount / cachedContentTokenCount
		// / modality breakdowns the upstream actually returned.
		applyGeminiExtensionFromExtras(resp.UsageMetadata, event.Usage.TokenExtras)
	}

	data, err := json.Marshal(resp)
	if err != nil {
		return nil, err
	}
	return []byte(fmt.Sprintf("data: %s\n\n", data)), nil
}

// applyGeminiExtensionFromExtras reverse-projects Gemini wire extension
// fields (thoughtsTokenCount / cachedContentTokenCount / toolUsePromptTokenCount
// / promptTokensDetails / candidatesTokensDetails) from
// StandardUsage.TokenExtras into the geminiUsage envelope sent to the
// client. Used by both FormatResponse (non-streaming) and FormatEvent
// (streaming) — see the duplicate logic in FormatResponse for the
// non-streaming version this mirrors.
func applyGeminiExtensionFromExtras(u *geminiUsage, extras map[string]int64) {
	if u == nil || len(extras) == 0 {
		return
	}
	if v, ok := extras["thoughtsTokenCount"]; ok && v > 0 {
		u.ThoughtsTokenCount = int(v)
	}
	if v, ok := extras["cachedContentTokenCount"]; ok && v > 0 {
		u.CachedContentTokenCount = int(v)
	}
	if v, ok := extras["toolUsePromptTokenCount"]; ok && v > 0 {
		u.ToolUsePromptTokenCount = int(v)
	}
	for _, modality := range []string{"text", "image", "video", "audio"} {
		if v, ok := extras["gemini_modality_"+modality+"_tokens"]; ok && v > 0 {
			u.PromptTokensDetails = append(u.PromptTokensDetails, geminiModalityCount{
				Modality:   strings.ToUpper(modality),
				TokenCount: int(v),
			})
		}
		if v, ok := extras["gemini_candidate_modality_"+modality+"_tokens"]; ok && v > 0 {
			u.CandidatesTokensDetails = append(u.CandidatesTokensDetails, geminiModalityCount{
				Modality:   strings.ToUpper(modality),
				TokenCount: int(v),
			})
		}
	}
}

func mapFinishReasonToGemini(reason string) string {
	switch reason {
	case "stop":
		return "STOP"
	case "length":
		return "MAX_TOKENS"
	case "tool_calls":
		// Gemini signals successful tool use through parts[].functionCall;
		// finishReason remains STOP.
		return "STOP"
	default:
		return reason
	}
}
