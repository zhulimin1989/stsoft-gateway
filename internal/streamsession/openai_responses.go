package streamsession

import (
	"encoding/json"

	"github.com/tokenplatform/gateway/internal/model"
)

// OpenAIResponsesSSESession parses native /v1/responses SSE frames. Native
// frames intentionally keep NativeEventType so the response layer can preserve
// byte-passthrough for Responses->Responses streams while still using the
// session layer as the parser of record.
type OpenAIResponsesSSESession struct {
	done bool
}

func NewOpenAIResponsesSSESession() *OpenAIResponsesSSESession {
	return &OpenAIResponsesSSESession{}
}

func (s *OpenAIResponsesSSESession) Feed(data []byte) ([]model.StandardEvent, error) {
	if s.done {
		return nil, nil
	}
	frames := splitSSEFrames(data)
	if len(frames) == 0 {
		return nil, nil
	}
	var out []model.StandardEvent
	for _, frame := range frames {
		events, err := s.parseFrame(frame)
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

func (s *OpenAIResponsesSSESession) Finalize() ([]model.StandardEvent, error) {
	if s.done {
		return nil, nil
	}
	s.done = true
	return []model.StandardEvent{{Type: model.StandardEventTurnDone, NativeEventType: "response.completed"}}, nil
}

func (s *OpenAIResponsesSSESession) FinalizeOnError(err error) ([]model.StandardEvent, error) {
	if s.done {
		return nil, nil
	}
	s.done = true
	event := model.StandardEvent{Type: model.StandardEventError, NativeEventType: "response.failed"}
	if err != nil {
		event.ErrorMessage = err.Error()
	}
	return []model.StandardEvent{event}, nil
}

type openAIResponsesStreamFrame struct {
	Type         string `json:"type"`
	Delta        string `json:"delta,omitempty"`
	ItemID       string `json:"item_id,omitempty"`
	ContentIndex int    `json:"content_index,omitempty"`
	Response     *struct {
		ID     string `json:"id"`
		Model  string `json:"model"`
		Status string `json:"status"`
		Usage  struct {
			InputTokens         int `json:"input_tokens"`
			OutputTokens        int `json:"output_tokens"`
			TotalTokens         int `json:"total_tokens"`
			OutputTokensDetails *struct {
				ReasoningTokens int `json:"reasoning_tokens"`
			} `json:"output_tokens_details,omitempty"`
		} `json:"usage"`
	} `json:"response,omitempty"`
}

func (s *OpenAIResponsesSSESession) parseFrame(frame sseFrame) ([]model.StandardEvent, error) {
	var payload openAIResponsesStreamFrame
	if err := json.Unmarshal([]byte(frame.Data), &payload); err != nil {
		return nil, err
	}
	eventType := payload.Type
	if eventType == "" {
		eventType = frame.Event
	}
	base := model.StandardEvent{
		Object:          "chat.completion.chunk",
		NativeEventType: eventType,
	}
	if payload.Response != nil {
		base.ID = payload.Response.ID
		base.Model = payload.Response.Model
	}

	switch eventType {
	case "response.created", "response.in_progress":
		return []model.StandardEvent{base}, nil
	case "response.output_text.delta":
		base.Type = model.StandardEventText
		base.TextDelta = payload.Delta
		base.OutputIndex = payload.ContentIndex
		return []model.StandardEvent{base}, nil
	case "response.completed":
		base.Type = model.StandardEventTurnDone
		base.FinishReason = mapOpenAIResponsesStatus(payload.responseStatus())
		base.Usage = openAIResponsesUsage(payload.Response)
		s.done = true
		return []model.StandardEvent{base}, nil
	case "response.failed":
		base.Type = model.StandardEventTurnDone
		base.FinishReason = "error"
		s.done = true
		return []model.StandardEvent{base}, nil
	case "response.incomplete":
		base.Type = model.StandardEventTurnDone
		base.FinishReason = "length"
		s.done = true
		return []model.StandardEvent{base}, nil
	default:
		return nil, nil
	}
}

func (f openAIResponsesStreamFrame) responseStatus() string {
	if f.Response == nil {
		return ""
	}
	return f.Response.Status
}

func openAIResponsesUsage(resp *struct {
	ID     string `json:"id"`
	Model  string `json:"model"`
	Status string `json:"status"`
	Usage  struct {
		InputTokens         int `json:"input_tokens"`
		OutputTokens        int `json:"output_tokens"`
		TotalTokens         int `json:"total_tokens"`
		OutputTokensDetails *struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		} `json:"output_tokens_details,omitempty"`
	} `json:"usage"`
}) *model.StandardUsage {
	if resp == nil {
		return nil
	}
	if resp.Usage.InputTokens == 0 && resp.Usage.OutputTokens == 0 && resp.Usage.TotalTokens == 0 {
		return nil
	}
	usage := &model.StandardUsage{
		InputTokens:      resp.Usage.InputTokens,
		OutputTokens:     resp.Usage.OutputTokens,
		PromptTokens:     resp.Usage.InputTokens,
		CompletionTokens: resp.Usage.OutputTokens,
		TotalTokens:      resp.Usage.TotalTokens,
	}
	if d := resp.Usage.OutputTokensDetails; d != nil {
		usage.CompletionTokensDetails = &model.StandardCompletionTokenDetails{ReasoningTokens: d.ReasoningTokens}
	}
	usage.Normalize()
	return usage
}

func mapOpenAIResponsesStatus(status string) string {
	switch status {
	case "completed":
		return "stop"
	case "incomplete":
		return "length"
	case "failed", "cancelled":
		return "error"
	default:
		return status
	}
}
