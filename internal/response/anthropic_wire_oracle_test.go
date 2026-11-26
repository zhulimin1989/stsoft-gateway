package response

import (
	"errors"
	"strings"
	"testing"
)

// shaped streams used across positive / negative cases. Trailing blank
// line matters — SSE terminates events with \n\n.
const goodTextStream = `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-4-7","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}

event: content_block_start
data: {"index":0,"type":"content_block_start","content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"index":0,"type":"content_block_delta","delta":{"type":"text_delta","text":"hi"}}

event: content_block_stop
data: {"index":0,"type":"content_block_stop"}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}

event: message_stop
data: {"type":"message_stop"}

`

const goodToolUseStream = `event: message_start
data: {"type":"message_start","message":{"id":"msg_2","type":"message","role":"assistant","model":"claude-opus-4-7","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}

event: content_block_start
data: {"index":0,"type":"content_block_start","content_block":{"type":"tool_use","id":"toolu_abc","name":"Bash","input":{}}}

event: content_block_delta
data: {"index":0,"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{\"command\":\"ls\"}"}}

event: content_block_stop
data: {"index":0,"type":"content_block_stop"}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":3}}

event: message_stop
data: {"type":"message_stop"}

`

func mustWireErr(t *testing.T, err error, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected wire violation code=%s, got nil", wantCode)
	}
	var wse *WireShapeError
	if !errors.As(err, &wse) {
		t.Fatalf("expected *WireShapeError, got %T: %v", err, err)
	}
	if wse.Code != wantCode {
		t.Fatalf("expected code=%s, got code=%s detail=%s", wantCode, wse.Code, wse.Detail)
	}
}

func TestWireOracle_GoodTextStream_NoViolation(t *testing.T) {
	if err := CheckAnthropicSSEWire([]byte(goodTextStream)); err != nil {
		t.Fatalf("good text stream rejected: %v", err)
	}
}

func TestWireOracle_GoodToolUseStream_NoViolation(t *testing.T) {
	if err := CheckAnthropicSSEWire([]byte(goodToolUseStream)); err != nil {
		t.Fatalf("good tool_use stream rejected: %v", err)
	}
}

// Sentinel for the actual crash that hit user 2026-05-25: gateway emitted
// two `content_block_start` events for one logical tool_call, the second
// at a new index without id / name, with all input_json_delta then
// attached to the orphan block. The oracle must reject this on the
// orphan-shape signature alone (real claude CLI's `block.id.slice()`
// crash trigger).
func TestWireOracle_RejectsToolUseStartMissingID(t *testing.T) {
	stream := `event: message_start
data: {"type":"message_start","message":{"id":"msg_3","type":"message","role":"assistant","model":"claude-opus-4-7","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}

event: content_block_start
data: {"index":1,"type":"content_block_start","content_block":{"id":"fc_toolu_x","input":{},"name":"Bash","type":"tool_use"}}

event: content_block_start
data: {"index":2,"type":"content_block_start","content_block":{"input":{},"type":"tool_use"}}

event: content_block_stop
data: {"index":1,"type":"content_block_stop"}

event: content_block_stop
data: {"index":2,"type":"content_block_stop"}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":1}}

event: message_stop
data: {"type":"message_stop"}

`
	mustWireErr(t, CheckAnthropicSSEWire([]byte(stream)), "tool_use_missing_id")
}

func TestWireOracle_RejectsDupContentBlockStart(t *testing.T) {
	stream := `event: message_start
data: {"type":"message_start","message":{"id":"msg_4","type":"message","role":"assistant","model":"x","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}

event: content_block_start
data: {"index":0,"type":"content_block_start","content_block":{"type":"text","text":""}}

event: content_block_start
data: {"index":0,"type":"content_block_start","content_block":{"type":"text","text":""}}

event: message_stop
data: {"type":"message_stop"}

`
	mustWireErr(t, CheckAnthropicSSEWire([]byte(stream)), "dup_content_block_start")
}

func TestWireOracle_RejectsOrphanDeltaIndex(t *testing.T) {
	stream := `event: message_start
data: {"type":"message_start","message":{"id":"msg_5","type":"message","role":"assistant","model":"x","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}

event: content_block_delta
data: {"index":7,"type":"content_block_delta","delta":{"type":"text_delta","text":"oops"}}

event: message_stop
data: {"type":"message_stop"}

`
	mustWireErr(t, CheckAnthropicSSEWire([]byte(stream)), "orphan_delta_index")
}

func TestWireOracle_RejectsMissingUsageField(t *testing.T) {
	// missing cache_read_input_tokens — real Anthropic always emits 0.
	stream := `event: message_start
data: {"type":"message_start","message":{"id":"msg_6","type":"message","role":"assistant","model":"x","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0}}}

event: message_stop
data: {"type":"message_stop"}

`
	mustWireErr(t, CheckAnthropicSSEWire([]byte(stream)), "message_start_field_missing")
}

func TestWireOracle_RejectsDupMessageDelta(t *testing.T) {
	stream := `event: message_start
data: {"type":"message_start","message":{"id":"msg_7","type":"message","role":"assistant","model":"x","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}

event: message_stop
data: {"type":"message_stop"}

`
	mustWireErr(t, CheckAnthropicSSEWire([]byte(stream)), "dup_message_delta")
}

func TestWireOracle_RejectsBlockNotStopped(t *testing.T) {
	stream := `event: message_start
data: {"type":"message_start","message":{"id":"msg_8","type":"message","role":"assistant","model":"x","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":0,"cache_read_input_tokens":0}}}

event: content_block_start
data: {"index":0,"type":"content_block_start","content_block":{"type":"text","text":""}}

event: message_stop
data: {"type":"message_stop"}

`
	mustWireErr(t, CheckAnthropicSSEWire([]byte(stream)), "block_not_stopped")
}

func TestWireOracle_RejectsParseError(t *testing.T) {
	stream := `event: message_start
data: {not valid json

`
	err := CheckAnthropicSSEWire([]byte(stream))
	if err == nil {
		t.Fatal("expected parse error, got nil")
	}
	if !strings.Contains(err.Error(), "sse_parse_error") {
		t.Fatalf("expected sse_parse_error in: %v", err)
	}
}
