package model

// StandardEventType classifies normalized stream-session events. It is a
// smaller event vocabulary than StandardStreamEvent and is intended for parser
// sessions before any client-contract formatter is attached.
type StandardEventType string

const (
	StandardEventText      StandardEventType = "text"
	StandardEventReasoning StandardEventType = "reasoning"
	StandardEventTool      StandardEventType = "tool"
	StandardEventUsage     StandardEventType = "usage"
	StandardEventTurnDone  StandardEventType = "turn_done"
	StandardEventError     StandardEventType = "error"
)

// StandardEvent is the normalized output of a StreamParserSession.
type StandardEvent struct {
	Type                 StandardEventType `json:"type"`
	ID                   string            `json:"id,omitempty"`
	Object               string            `json:"object,omitempty"`
	Model                string            `json:"model,omitempty"`
	OutputIndex          int               `json:"output_index,omitempty"`
	NativeEventType      string            `json:"native_event_type,omitempty"`
	ContentBlockType     string            `json:"content_block_type,omitempty"`
	TextDelta            string            `json:"text_delta,omitempty"`
	ReasoningDelta       string            `json:"reasoning_delta,omitempty"`
	ToolCallDeltas       []ToolCallDelta   `json:"tool_call_deltas,omitempty"`
	CompletedToolCalls   []ToolCall        `json:"completed_tool_calls,omitempty"`
	InvalidToolCalls     []InvalidToolCall `json:"invalid_tool_calls,omitempty"`
	Usage                *StandardUsage    `json:"usage,omitempty"`
	FinishReason         string            `json:"finish_reason,omitempty"`
	RedactedThinkingData string            `json:"redacted_thinking_data,omitempty"`
	SignatureDelta       string            `json:"signature_delta,omitempty"`
	ErrorMessage         string            `json:"error_message,omitempty"`
	ErrorCode            string            `json:"error_code,omitempty"`
}

// InvalidToolCall isolates a malformed tool call assembled from streaming
// deltas. The stream turn can still finish and emit text/usage events.
type InvalidToolCall struct {
	Index     int    `json:"index,omitempty"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	Reason    string `json:"reason,omitempty"`
}
