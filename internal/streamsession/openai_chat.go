package streamsession

import (
	"encoding/json"

	"github.com/tokenplatform/gateway/internal/model"
)

// OpenAIChatSSESession parses OpenAI-compatible chat-completions SSE data
// payloads. It is intentionally not wired into the existing SSE transport hot
// path; callers opt in by constructing a session explicitly.
type OpenAIChatSSESession struct {
	done  bool
	tools toolCallAccumulator
}

func NewOpenAIChatSSESession() *OpenAIChatSSESession {
	return &OpenAIChatSSESession{}
}

func (s *OpenAIChatSSESession) Feed(data []byte) ([]model.StandardEvent, error) {
	if s.done {
		return nil, nil
	}

	payloads := splitSSEDataPayloads(data)
	if len(payloads) == 0 {
		return nil, nil
	}

	var out []model.StandardEvent
	for _, payload := range payloads {
		if payload == "[DONE]" {
			if !s.done {
				s.done = true
				out = append(out, s.finalizeToolEvents()...)
				out = append(out, model.StandardEvent{Type: model.StandardEventTurnDone})
			}
			break
		}

		events, err := s.parseOpenAIChatPayload([]byte(payload))
		if err != nil {
			return out, err
		}
		out = append(out, events...)
	}
	return out, nil
}

func (s *OpenAIChatSSESession) Finalize() ([]model.StandardEvent, error) {
	if s.done {
		return nil, nil
	}
	s.done = true
	out := s.finalizeToolEvents()
	out = append(out, model.StandardEvent{Type: model.StandardEventTurnDone})
	return out, nil
}

func (s *OpenAIChatSSESession) FinalizeOnError(err error) ([]model.StandardEvent, error) {
	if s.done {
		return nil, nil
	}
	s.done = true
	event := model.StandardEvent{Type: model.StandardEventError}
	if err != nil {
		event.ErrorMessage = err.Error()
	}
	out := s.finalizeToolEvents()
	out = append(out, event)
	return out, nil
}

type openAIChatChunk struct {
	ID      string               `json:"id"`
	Object  string               `json:"object"`
	Model   string               `json:"model"`
	Choices []openAIChatChoice   `json:"choices"`
	Usage   *model.StandardUsage `json:"usage"`
}

type openAIChatChoice struct {
	Index int `json:"index"`
	Delta struct {
		Content          string                `json:"content"`
		ReasoningContent string                `json:"reasoning_content"`
		ToolCalls        []model.ToolCallDelta `json:"tool_calls"`
	} `json:"delta"`
	FinishReason string               `json:"finish_reason"`
	Usage        *model.StandardUsage `json:"usage"`
}

func (s *OpenAIChatSSESession) finalizeToolEvents() []model.StandardEvent {
	completed, invalid := s.tools.finalize()
	if len(completed) == 0 && len(invalid) == 0 {
		return nil
	}
	return []model.StandardEvent{{
		Type:               model.StandardEventTool,
		CompletedToolCalls: completed,
		InvalidToolCalls:   invalid,
	}}
}

func (s *OpenAIChatSSESession) parseOpenAIChatPayload(data []byte) ([]model.StandardEvent, error) {
	var chunk openAIChatChunk
	if err := json.Unmarshal(data, &chunk); err != nil {
		return nil, err
	}

	var out []model.StandardEvent
	var usageAttachedToFinish bool
	for _, choice := range chunk.Choices {
		base := model.StandardEvent{
			ID:          chunk.ID,
			Object:      chunk.Object,
			Model:       chunk.Model,
			OutputIndex: choice.Index,
		}
		if choice.Delta.Content != "" {
			event := base
			event.Type = model.StandardEventText
			event.TextDelta = choice.Delta.Content
			out = append(out, event)
		}
		if choice.Delta.ReasoningContent != "" {
			event := base
			event.Type = model.StandardEventReasoning
			event.ReasoningDelta = choice.Delta.ReasoningContent
			out = append(out, event)
		}
		if len(choice.Delta.ToolCalls) > 0 {
			for _, delta := range choice.Delta.ToolCalls {
				s.tools.add(delta)
			}
			event := base
			event.Type = model.StandardEventTool
			event.ToolCallDeltas = choice.Delta.ToolCalls
			out = append(out, event)
		}
		if choice.FinishReason != "" {
			eventType := model.StandardEventTurnDone
			usage := openAIChatUsageForChoice(&chunk, choice.Usage)
			if usage != nil {
				usage.Normalize()
				eventType = model.StandardEventUsage
				usageAttachedToFinish = true
			}
			event := base
			event.Type = eventType
			event.FinishReason = choice.FinishReason
			event.Usage = usage
			out = append(out, event)
		}
	}
	if usage := openAIChatChunkUsage(&chunk); usage != nil && !usageAttachedToFinish {
		usage.Normalize()
		out = append(out, model.StandardEvent{
			Type:   model.StandardEventUsage,
			ID:     chunk.ID,
			Object: chunk.Object,
			Model:  chunk.Model,
			Usage:  usage,
		})
	}
	if len(out) == 0 && len(chunk.Choices) > 0 {
		choice := chunk.Choices[0]
		out = append(out, model.StandardEvent{
			ID:          chunk.ID,
			Object:      chunk.Object,
			Model:       chunk.Model,
			OutputIndex: choice.Index,
		})
	}
	return out, nil
}

func openAIChatUsageForChoice(chunk *openAIChatChunk, choiceUsage *model.StandardUsage) *model.StandardUsage {
	if chunk == nil {
		return choiceUsage
	}
	if chunk.Usage != nil {
		return chunk.Usage
	}
	return choiceUsage
}

func openAIChatChunkUsage(chunk *openAIChatChunk) *model.StandardUsage {
	if chunk == nil {
		return nil
	}
	if chunk.Usage != nil {
		return chunk.Usage
	}
	for _, choice := range chunk.Choices {
		if choice.Usage != nil {
			return choice.Usage
		}
	}
	return nil
}
