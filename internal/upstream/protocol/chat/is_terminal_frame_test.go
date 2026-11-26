package chat

import (
	"testing"
)

// M-7 C1: per-adapter IsTerminalFrame coverage. Each adapter is responsible
// for recognising the protocol's own logical-end-of-stream marker. This
// suite pins the contract per vendor:
//   - terminal frames return true
//   - intermediate / unrelated frames return false
//   - malformed / empty input is non-crashing
// The detection is the input to sse_transport's sawTerminal flag (M-7 C2)
// which feeds rc.DisconnectStage="stream_mid" + UpstreamResult.Success=false
// on EOF-without-terminator. Strict policy is decoupled in the transport
// layer — adapters only answer "is this the end marker?".

func TestOpenAI_IsTerminalFrame(t *testing.T) {
	a := NewOpenAI()
	cases := []struct {
		name  string
		event []byte
		want  bool
	}{
		{"done_canonical", []byte("data: [DONE]\n\n"), true},
		{"done_no_space", []byte("data:[DONE]\n\n"), true},
		{"done_with_trailing_whitespace", []byte("data: [DONE]   \n\n"), true},
		{"chat_completion_chunk", []byte(`data: {"id":"x","choices":[{"delta":{"content":"hi"}}]}` + "\n\n"), false},
		{"comment_only", []byte(": ping\n\n"), false},
		{"empty", []byte(""), false},
		{"no_data_line", []byte("event: foo\n\n"), false},
		// The literal "[DONE]" inside a content delta MUST NOT trip detection.
		{"done_inside_content", []byte(`data: {"choices":[{"delta":{"content":"[DONE]"}}]}` + "\n\n"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := a.IsTerminalFrame(c.event); got != c.want {
				t.Errorf("IsTerminalFrame(%q) = %v; want %v", c.event, got, c.want)
			}
		})
	}
}

func TestAnthropic_IsTerminalFrame(t *testing.T) {
	a := NewAnthropic()
	cases := []struct {
		name  string
		event []byte
		want  bool
	}{
		{"message_stop_event_header", []byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"), true},
		{"message_stop_data_only", []byte("data: {\"type\":\"message_stop\"}\n\n"), true},
		{"message_start", []byte("event: message_start\ndata: {\"type\":\"message_start\"}\n\n"), false},
		{"content_block_delta", []byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"hi\"}}\n\n"), false},
		{"message_delta", []byte("event: message_delta\ndata: {\"type\":\"message_delta\"}\n\n"), false},
		{"ping", []byte("event: ping\n\n"), false},
		{"empty", []byte(""), false},
		// "message_stop" inside content text MUST NOT trip detection.
		{"message_stop_in_content", []byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"see message_stop docs\"}}\n\n"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := a.IsTerminalFrame(c.event); got != c.want {
				t.Errorf("IsTerminalFrame(%q) = %v; want %v", c.event, got, c.want)
			}
		})
	}
}

func TestGemini_IsTerminalFrame(t *testing.T) {
	a := NewGemini()
	cases := []struct {
		name  string
		event []byte
		want  bool
	}{
		{"candidate_with_finishReason_STOP", []byte(`data: {"candidates":[{"content":{"parts":[{"text":"final"}]},"finishReason":"STOP"}]}` + "\n\n"), true},
		{"candidate_with_finishReason_SAFETY", []byte(`data: {"candidates":[{"finishReason":"SAFETY"}]}` + "\n\n"), true},
		{"candidate_with_finishReason_MAX_TOKENS", []byte(`data: {"candidates":[{"finishReason":"MAX_TOKENS"}]}` + "\n\n"), true},
		{"content_only_no_finishReason", []byte(`data: {"candidates":[{"content":{"parts":[{"text":"streaming"}]}}]}` + "\n\n"), false},
		{"empty_finishReason_field", []byte(`data: {"candidates":[{"finishReason":""}]}` + "\n\n"), false},
		{"empty_finishReason_with_space", []byte(`data: {"candidates":[{"finishReason": ""}]}` + "\n\n"), false},
		{"empty", []byte(""), false},
		{"no_data_line", []byte("event: foo\n\n"), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := a.IsTerminalFrame(c.event); got != c.want {
				t.Errorf("IsTerminalFrame(%q) = %v; want %v", c.event, got, c.want)
			}
		})
	}
}

func TestCohereV2_IsTerminalFrame(t *testing.T) {
	a := NewCohereV2()
	cases := []struct {
		name  string
		event []byte
		want  bool
	}{
		{"message_end_event_header", []byte("event: message-end\ndata: {\"type\":\"message-end\"}\n\n"), true},
		{"message_end_data_only", []byte("data: {\"type\":\"message-end\"}\n\n"), true},
		{"message_start", []byte("event: message-start\ndata: {\"type\":\"message-start\"}\n\n"), false},
		{"content_delta", []byte("event: content-delta\ndata: {\"type\":\"content-delta\"}\n\n"), false},
		{"tool_call_end", []byte("event: tool-call-end\ndata: {\"type\":\"tool-call-end\"}\n\n"), false},
		{"empty", []byte(""), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := a.IsTerminalFrame(c.event); got != c.want {
				t.Errorf("IsTerminalFrame(%q) = %v; want %v", c.event, got, c.want)
			}
		})
	}
}

func TestOpenAIResponses_IsTerminalFrame(t *testing.T) {
	a := NewOpenAIResponses()
	cases := []struct {
		name  string
		event []byte
		want  bool
	}{
		{"response_completed", []byte("event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n"), true},
		{"response_failed", []byte("event: response.failed\ndata: {\"type\":\"response.failed\"}\n\n"), true},
		{"response_incomplete", []byte("event: response.incomplete\ndata: {\"type\":\"response.incomplete\"}\n\n"), true},
		{"response_created", []byte("event: response.created\ndata: {\"type\":\"response.created\"}\n\n"), false},
		{"response_in_progress", []byte("event: response.in_progress\ndata: {\"type\":\"response.in_progress\"}\n\n"), false},
		{"response_output_text_delta", []byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\"}\n\n"), false},
		{"output_item_added", []byte("event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\"}\n\n"), false},
		{"empty", []byte(""), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := a.IsTerminalFrame(c.event); got != c.want {
				t.Errorf("IsTerminalFrame(%q) = %v; want %v", c.event, got, c.want)
			}
		})
	}
}
