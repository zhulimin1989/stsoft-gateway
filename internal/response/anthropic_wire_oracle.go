package response

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// WireShapeError describes the first structural violation found by
// CheckAnthropicSSEWire. EventIndex is the 0-based position of the
// offending SSE event (or -1 for stream-wide violations such as a
// missing final message_stop).
type WireShapeError struct {
	EventIndex int
	Code       string
	Detail     string
}

func (e *WireShapeError) Error() string {
	if e.EventIndex < 0 {
		return fmt.Sprintf("anthropic wire shape violation [code=%s]: %s", e.Code, e.Detail)
	}
	return fmt.Sprintf("anthropic wire shape violation [event=%d code=%s]: %s",
		e.EventIndex, e.Code, e.Detail)
}

// CheckAnthropicSSEWire walks the SSE byte stream as Anthropic Messages
// streaming events and reports the first structural deviation from what
// real Anthropic always satisfies. Returns nil if the stream conforms.
//
// The check is intentionally strict — looser than the Python / JS
// Anthropic SDKs, which tolerate dup events, missing fields, and orphan
// indices by silently merging or dropping. Real claude CLI (and other
// strict consumers) do not tolerate, so a gateway response that passes
// the Anthropic SDK is not sufficient evidence of correctness. Use this
// oracle alongside SDK-level assertions to catch the gap.
//
// Invariants enforced (representative, not exhaustive):
//   - message_start emitted exactly once at the head; required fields
//     present (id, type=message, role=assistant, model, content array,
//     stop_reason, stop_sequence, usage{input,output,cache_creation,
//     cache_read}_tokens).
//   - At most one content_block_start per index; every later
//     content_block_delta / _stop references an open index.
//   - tool_use content_block_start must carry non-empty id + name + input.
//   - message_stop emitted exactly once at the tail; message_delta at
//     most once between start and stop.
//   - Every opened content_block has a matching content_block_stop.
func CheckAnthropicSSEWire(stream []byte) error {
	events, err := parseSSEEvents(stream)
	if err != nil {
		return &WireShapeError{EventIndex: -1, Code: "sse_parse_error", Detail: err.Error()}
	}
	return checkAnthropicWireEvents(events)
}

type rawSSEEvent struct {
	Name string
	Data []byte
}

func parseSSEEvents(stream []byte) ([]rawSSEEvent, error) {
	var events []rawSSEEvent
	for block := range bytes.SplitSeq(stream, []byte("\n\n")) {
		block = bytes.TrimSpace(block)
		if len(block) == 0 {
			continue
		}
		var ev rawSSEEvent
		for line := range bytes.SplitSeq(block, []byte("\n")) {
			line = bytes.TrimRight(line, "\r")
			switch {
			case bytes.HasPrefix(line, []byte("event: ")):
				ev.Name = string(bytes.TrimPrefix(line, []byte("event: ")))
			case bytes.HasPrefix(line, []byte("data: ")):
				ev.Data = append([]byte{}, bytes.TrimPrefix(line, []byte("data: "))...)
			}
		}
		if ev.Name == "" {
			continue
		}
		if len(ev.Data) > 0 && !json.Valid(ev.Data) {
			return nil, fmt.Errorf("event %s: invalid JSON data %q", ev.Name, ev.Data)
		}
		events = append(events, ev)
	}
	return events, nil
}

type wireBlockState struct {
	Stopped  bool
	Type     string
	StartIdx int
}

func checkAnthropicWireEvents(events []rawSSEEvent) error {
	var sawStart, sawStop bool
	deltaCount := 0
	blocks := map[int]*wireBlockState{}

	for i, ev := range events {
		switch ev.Name {
		case "message_start":
			if sawStart {
				return &WireShapeError{i, "dup_message_start", "message_start emitted more than once"}
			}
			sawStart = true
			if err := checkMessageStartFields(ev.Data); err != nil {
				return &WireShapeError{i, "message_start_field_missing", err.Error()}
			}
		case "content_block_start":
			payload := struct {
				Index        int `json:"index"`
				ContentBlock struct {
					Type  string          `json:"type"`
					ID    string          `json:"id"`
					Name  string          `json:"name"`
					Input json.RawMessage `json:"input"`
				} `json:"content_block"`
			}{}
			if err := json.Unmarshal(ev.Data, &payload); err != nil {
				return &WireShapeError{i, "content_block_start_unmarshal", err.Error()}
			}
			if existing, ok := blocks[payload.Index]; ok {
				return &WireShapeError{i, "dup_content_block_start",
					fmt.Sprintf("index %d already started at event %d", payload.Index, existing.StartIdx)}
			}
			blocks[payload.Index] = &wireBlockState{Type: payload.ContentBlock.Type, StartIdx: i}
			if payload.ContentBlock.Type == "tool_use" {
				if payload.ContentBlock.ID == "" {
					return &WireShapeError{i, "tool_use_missing_id",
						fmt.Sprintf("tool_use content_block_start at index %d has empty id", payload.Index)}
				}
				if payload.ContentBlock.Name == "" {
					return &WireShapeError{i, "tool_use_missing_name",
						fmt.Sprintf("tool_use content_block_start at index %d has empty name", payload.Index)}
				}
				if len(payload.ContentBlock.Input) == 0 {
					return &WireShapeError{i, "tool_use_missing_input",
						"tool_use content_block_start missing input field (real Anthropic emits input: {})"}
				}
			}
		case "content_block_delta":
			payload := struct {
				Index int `json:"index"`
			}{}
			if err := json.Unmarshal(ev.Data, &payload); err != nil {
				return &WireShapeError{i, "content_block_delta_unmarshal", err.Error()}
			}
			bs, ok := blocks[payload.Index]
			if !ok {
				return &WireShapeError{i, "orphan_delta_index",
					fmt.Sprintf("content_block_delta references index %d with no prior content_block_start", payload.Index)}
			}
			if bs.Stopped {
				return &WireShapeError{i, "delta_after_stop",
					fmt.Sprintf("content_block_delta at index %d after content_block_stop", payload.Index)}
			}
		case "content_block_stop":
			payload := struct {
				Index int `json:"index"`
			}{}
			if err := json.Unmarshal(ev.Data, &payload); err != nil {
				return &WireShapeError{i, "content_block_stop_unmarshal", err.Error()}
			}
			bs, ok := blocks[payload.Index]
			if !ok {
				return &WireShapeError{i, "stop_without_start",
					fmt.Sprintf("content_block_stop at index %d with no prior _start", payload.Index)}
			}
			if bs.Stopped {
				return &WireShapeError{i, "dup_content_block_stop",
					fmt.Sprintf("content_block_stop at index %d emitted twice", payload.Index)}
			}
			bs.Stopped = true
		case "message_delta":
			deltaCount++
			if deltaCount > 1 {
				return &WireShapeError{i, "dup_message_delta",
					fmt.Sprintf("message_delta emitted %d times; Anthropic spec emits exactly 1 per stream", deltaCount)}
			}
		case "message_stop":
			if sawStop {
				return &WireShapeError{i, "dup_message_stop", "message_stop emitted more than once"}
			}
			sawStop = true
		case "ping", "error":
			// ping is informational; error events are terminal but not
			// part of the success-shape contract — skip.
		default:
			// Forward-compat: unknown event types pass through without
			// failing the oracle.
		}
	}

	for idx, bs := range blocks {
		if !bs.Stopped {
			return &WireShapeError{EventIndex: -1, Code: "block_not_stopped",
				Detail: fmt.Sprintf("content_block at index %d started but never stopped", idx)}
		}
	}
	if sawStart && !sawStop {
		return &WireShapeError{EventIndex: -1, Code: "missing_message_stop",
			Detail: "message_start emitted but stream ended without message_stop"}
	}
	return nil
}

func checkMessageStartFields(data []byte) error {
	envelope := struct {
		Message map[string]json.RawMessage `json:"message"`
	}{}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return err
	}
	if envelope.Message == nil {
		return fmt.Errorf("message field missing")
	}
	required := []string{"id", "type", "role", "model", "content", "stop_reason", "stop_sequence", "usage"}
	for _, k := range required {
		if _, ok := envelope.Message[k]; !ok {
			return fmt.Errorf("message.%s missing", k)
		}
	}
	var typed struct {
		ID      string
		Type    string
		Role    string
		Model   string
		Content json.RawMessage
	}
	_ = json.Unmarshal(envelope.Message["id"], &typed.ID)
	_ = json.Unmarshal(envelope.Message["type"], &typed.Type)
	_ = json.Unmarshal(envelope.Message["role"], &typed.Role)
	_ = json.Unmarshal(envelope.Message["model"], &typed.Model)
	typed.Content = envelope.Message["content"]
	if typed.ID == "" {
		return fmt.Errorf("message.id empty")
	}
	if typed.Type != "message" {
		return fmt.Errorf("message.type=%q (want 'message')", typed.Type)
	}
	if typed.Role != "assistant" {
		return fmt.Errorf("message.role=%q (want 'assistant')", typed.Role)
	}
	if typed.Model == "" {
		return fmt.Errorf("message.model empty")
	}
	if len(typed.Content) == 0 || typed.Content[0] != '[' {
		return fmt.Errorf("message.content must be a JSON array (real Anthropic emits [])")
	}
	usage := map[string]json.RawMessage{}
	if err := json.Unmarshal(envelope.Message["usage"], &usage); err != nil {
		return fmt.Errorf("message.usage not an object: %w", err)
	}
	for _, k := range []string{"input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
		if _, ok := usage[k]; !ok {
			return fmt.Errorf("message.usage.%s missing", k)
		}
	}
	return nil
}
