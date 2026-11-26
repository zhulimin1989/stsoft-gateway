package streamsession

import (
	"encoding/json"

	"github.com/tokenplatform/gateway/internal/model"
)

// AnthropicMessagesSSESession parses Anthropic Messages SSE frames into the
// StandardEvent vocabulary. It is a shadow parser; existing hot-path SSE
// conversion remains unchanged until the session layer is promoted.
type AnthropicMessagesSSESession struct {
	done  bool
	tools toolCallAccumulator
}

func NewAnthropicMessagesSSESession() *AnthropicMessagesSSESession {
	return &AnthropicMessagesSSESession{}
}

func (s *AnthropicMessagesSSESession) Feed(data []byte) ([]model.StandardEvent, error) {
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

func (s *AnthropicMessagesSSESession) Finalize() ([]model.StandardEvent, error) {
	if s.done {
		return nil, nil
	}
	s.done = true
	out := s.finalizeToolEvents()
	out = append(out, model.StandardEvent{Type: model.StandardEventTurnDone})
	return out, nil
}

func (s *AnthropicMessagesSSESession) FinalizeOnError(err error) ([]model.StandardEvent, error) {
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

type anthropicStreamFrame struct {
	Type         string `json:"type"`
	Index        int    `json:"index"`
	ContentBlock *struct {
		Type  string         `json:"type"`
		ID    string         `json:"id"`
		Name  string         `json:"name"`
		Input map[string]any `json:"input"`
	} `json:"content_block"`
	Delta *struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *struct {
		InputTokens              int `json:"input_tokens"`
		OutputTokens             int `json:"output_tokens"`
		CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	} `json:"usage"`
}

func (s *AnthropicMessagesSSESession) parseFrame(frame sseFrame) ([]model.StandardEvent, error) {
	var payload anthropicStreamFrame
	if err := json.Unmarshal([]byte(frame.Data), &payload); err != nil {
		return nil, err
	}
	eventType := payload.Type
	if eventType == "" {
		eventType = frame.Event
	}

	var out []model.StandardEvent
	switch eventType {
	case "message_start":
		if payload.Usage != nil {
			usage := &model.StandardUsage{
				InputTokens:      payload.Usage.InputTokens,
				OutputTokens:     payload.Usage.OutputTokens,
				CacheWriteTokens: payload.Usage.CacheCreationInputTokens,
				CacheHitTokens:   payload.Usage.CacheReadInputTokens,
			}
			usage.Normalize()
			out = append(out, model.StandardEvent{Type: model.StandardEventUsage, NativeEventType: "message_start", Usage: usage})
		}
	case "content_block_start":
		if payload.ContentBlock != nil && payload.ContentBlock.Type == "tool_use" {
			delta := model.ToolCallDelta{
				Index: payload.Index,
				ID:    payload.ContentBlock.ID,
				Type:  "function",
				Function: model.FunctionCallDelta{
					Name: payload.ContentBlock.Name,
				},
			}
			s.tools.add(delta)
			out = append(out, model.StandardEvent{Type: model.StandardEventTool, ToolCallDeltas: []model.ToolCallDelta{delta}})
		}
	case "content_block_delta":
		if payload.Delta == nil {
			return nil, nil
		}
		switch payload.Delta.Type {
		case "text_delta":
			if payload.Delta.Text != "" {
				out = append(out, model.StandardEvent{Type: model.StandardEventText, TextDelta: payload.Delta.Text})
			}
		case "thinking_delta":
			if payload.Delta.Thinking != "" {
				out = append(out, model.StandardEvent{Type: model.StandardEventReasoning, ReasoningDelta: payload.Delta.Thinking})
			}
		case "input_json_delta":
			if payload.Delta.PartialJSON != "" {
				delta := model.ToolCallDelta{
					Index: payload.Index,
					Function: model.FunctionCallDelta{
						Arguments: payload.Delta.PartialJSON,
					},
				}
				s.tools.add(delta)
				out = append(out, model.StandardEvent{Type: model.StandardEventTool, ToolCallDeltas: []model.ToolCallDelta{delta}})
			}
		}
	case "message_delta":
		if payload.Usage != nil {
			usage := &model.StandardUsage{
				InputTokens:      payload.Usage.InputTokens,
				OutputTokens:     payload.Usage.OutputTokens,
				CacheWriteTokens: payload.Usage.CacheCreationInputTokens,
				CacheHitTokens:   payload.Usage.CacheReadInputTokens,
			}
			usage.Normalize()
			out = append(out, model.StandardEvent{Type: model.StandardEventUsage, Usage: usage})
		}
		if payload.Delta != nil && payload.Delta.StopReason != "" {
			out = append(out, model.StandardEvent{Type: model.StandardEventTurnDone, FinishReason: mapAnthropicStopReason(payload.Delta.StopReason)})
		}
	case "message_stop":
		s.done = true
		out = append(out, s.finalizeToolEvents()...)
		out = append(out, model.StandardEvent{Type: model.StandardEventTurnDone})
	}
	return out, nil
}

func mapAnthropicStopReason(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence", "pause_turn":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	case "refusal":
		return "content_filter"
	default:
		return reason
	}
}

func (s *AnthropicMessagesSSESession) finalizeToolEvents() []model.StandardEvent {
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
