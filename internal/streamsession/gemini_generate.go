package streamsession

import (
	"encoding/json"
	"strconv"

	"github.com/tokenplatform/gateway/internal/model"
)

// GeminiGenerateSSESession parses Gemini generateContent stream chunks into
// StandardEvent. It handles both bare JSON chunks and SSE `data:` frames.
type GeminiGenerateSSESession struct {
	done bool
}

func NewGeminiGenerateSSESession() *GeminiGenerateSSESession {
	return &GeminiGenerateSSESession{}
}

func (s *GeminiGenerateSSESession) Feed(data []byte) ([]model.StandardEvent, error) {
	if s.done {
		return nil, nil
	}
	payloads := splitSSEDataPayloads(data)
	if len(payloads) == 0 {
		return nil, nil
	}
	var out []model.StandardEvent
	for _, payload := range payloads {
		events, err := s.parsePayload([]byte(payload))
		if err != nil {
			return out, err
		}
		out = append(out, events...)
		if s.done {
			break
		}
	}
	return out, nil
}

func (s *GeminiGenerateSSESession) Finalize() ([]model.StandardEvent, error) {
	if s.done {
		return nil, nil
	}
	s.done = true
	return []model.StandardEvent{{Type: model.StandardEventTurnDone}}, nil
}

func (s *GeminiGenerateSSESession) FinalizeOnError(err error) ([]model.StandardEvent, error) {
	if s.done {
		return nil, nil
	}
	s.done = true
	event := model.StandardEvent{Type: model.StandardEventError}
	if err != nil {
		event.ErrorMessage = err.Error()
	}
	return []model.StandardEvent{event}, nil
}

type geminiStreamChunk struct {
	Candidates []struct {
		Content struct {
			Parts []struct {
				Text         string `json:"text"`
				Thought      bool   `json:"thought"`
				FunctionCall *struct {
					Name string         `json:"name"`
					Args map[string]any `json:"args"`
				} `json:"functionCall"`
			} `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata *struct {
		PromptTokenCount          int `json:"promptTokenCount"`
		CandidatesTokenCount      int `json:"candidatesTokenCount"`
		TotalTokenCount           int `json:"totalTokenCount"`
		ThoughtsTokenCount        int `json:"thoughtsTokenCount"`
		CachedContentTokenCount   int `json:"cachedContentTokenCount"`
		ToolUsePromptTokenCount   int `json:"toolUsePromptTokenCount"`
		PromptTokensDetails       any `json:"promptTokensDetails"`
		CandidatesTokensDetails   any `json:"candidatesTokensDetails"`
		ToolUsePromptTokensDetail any `json:"toolUsePromptTokensDetail"`
	} `json:"usageMetadata"`
}

func (s *GeminiGenerateSSESession) parsePayload(data []byte) ([]model.StandardEvent, error) {
	var chunk geminiStreamChunk
	if err := json.Unmarshal(data, &chunk); err != nil {
		return nil, err
	}
	var out []model.StandardEvent
	var finishReason string
	hasFunctionCall := false
	var usage *model.StandardUsage
	for _, candidate := range chunk.Candidates {
		for i, part := range candidate.Content.Parts {
			if part.Text != "" && part.Thought {
				out = append(out, model.StandardEvent{Type: model.StandardEventReasoning, ReasoningDelta: part.Text})
				continue
			}
			if part.Text != "" {
				out = append(out, model.StandardEvent{Type: model.StandardEventText, TextDelta: part.Text})
			}
			if part.FunctionCall != nil {
				hasFunctionCall = true
				args, err := json.Marshal(part.FunctionCall.Args)
				if err != nil {
					return out, err
				}
				out = append(out, model.StandardEvent{
					Type: model.StandardEventTool,
					ToolCallDeltas: []model.ToolCallDelta{{
						// Safe only while Gemini generate streams are formatted
						// back to Gemini same-wire clients. Response bridge
						// admission currently rejects gemini->openai/responses;
						// any future Gemini cross-protocol bridge must carry
						// candidate identity here before enabling that path.
						Index: i,
						ID:    "gemini_tool_" + strconv.Itoa(i),
						Type:  "function",
						Function: model.FunctionCallDelta{
							Name:      part.FunctionCall.Name,
							Arguments: string(args),
						},
					}},
				})
			}
		}
		if candidate.FinishReason != "" {
			finishReason = mapGeminiFinishReason(candidate.FinishReason, hasFunctionCall)
		}
	}
	if chunk.UsageMetadata != nil {
		usage = &model.StandardUsage{
			InputTokens:     chunk.UsageMetadata.PromptTokenCount,
			OutputTokens:    chunk.UsageMetadata.CandidatesTokenCount + chunk.UsageMetadata.ThoughtsTokenCount,
			TotalTokens:     chunk.UsageMetadata.TotalTokenCount,
			ReasoningTokens: chunk.UsageMetadata.ThoughtsTokenCount,
			CacheHitTokens:  chunk.UsageMetadata.CachedContentTokenCount,
		}
		usage.Normalize()
	}
	if usage != nil && finishReason == "" {
		out = append(out, model.StandardEvent{Type: model.StandardEventUsage, Usage: usage})
	}
	if finishReason != "" {
		out = append(out, model.StandardEvent{Type: model.StandardEventTurnDone, NativeEventType: "gemini.finish", FinishReason: finishReason, Usage: usage})
		s.done = true
	}
	return out, nil
}

func mapGeminiFinishReason(reason string, hasFunctionCall bool) string {
	if hasFunctionCall && reason == "STOP" {
		return "tool_calls"
	}
	switch reason {
	case "STOP", "LANGUAGE", "OTHER", "FINISH_REASON_UNSPECIFIED":
		return "stop"
	case "MAX_TOKENS":
		return "length"
	case "FUNCTION_CALL":
		return "tool_calls"
	case "MALFORMED_FUNCTION_CALL":
		return "malformed_function_call"
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII":
		return "content_filter"
	default:
		return reason
	}
}
