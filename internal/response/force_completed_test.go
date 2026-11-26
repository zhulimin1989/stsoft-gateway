package response

import (
	"bytes"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func buildStreamEventWithUsage(id, modelID string, in, out int) *model.StandardStreamEvent {
	return &model.StandardStreamEvent{
		ID:         id,
		Object:     "response",
		Model:      modelID,
		OutputText: "hello",
		Usage: &model.StandardUsage{
			InputTokens:  in,
			OutputTokens: out,
			TotalTokens:  in + out,
		},
	}
}

// PR-RM-C: ForceCompletedFrame is the EOF safety-net that fires when
// the normal usage-driven path failed to emit a terminal
// response.completed. Sniff log 20260526T1044*: upstream emitted
// Responses-style envelopes but no terminal frame, AND fallback usage
// synthesis returned nil (rc counters all zero), so Codex retried 4×.
// This test pins:
//   1. Bare-bones state (no message envelope, no usage) — still produces
//      a valid response.completed.
//   2. Half-open message envelope is properly closed (output_text.done
//      → content_part.done → output_item.done → response.completed) in
//      the wire-correct order.
//   3. Idempotency — second call returns nothing when CompletedSent set.
//   4. nil usage produces an envelope with empty usage object, not crash.
func TestResponsesFormatter_ForceCompletedFrame_BareBones(t *testing.T) {
	f := &ResponsesFormatter{}
	state := &ResponsesSSEState{}

	out, err := f.ForceCompletedFrame(state, "resp_test", "gpt-test", nil)
	if err != nil {
		t.Fatalf("ForceCompletedFrame: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("expected at least one frame for bare-bones close")
	}
	if !bytes.Contains(out, []byte(`"type":"response.completed"`)) {
		t.Fatalf("output missing response.completed:\n%s", out)
	}
	if !state.CompletedSent {
		t.Fatal("CompletedSent must be set after force-emit")
	}
}

func TestResponsesFormatter_ForceCompletedFrame_ClosesHalfOpenMessage(t *testing.T) {
	f := &ResponsesFormatter{}
	state := &ResponsesSSEState{
		MessageItemID:  "msg_test",
		MessageStarted: true,
	}
	state.TextBuf.WriteString("hello world")

	out, err := f.ForceCompletedFrame(state, "resp_test", "gpt-test", nil)
	if err != nil {
		t.Fatalf("ForceCompletedFrame: %v", err)
	}

	// Wire order: output_text.done → content_part.done →
	// output_item.done → response.completed. Each must precede the next.
	body := string(out)
	idxText := strings.Index(body, `"type":"response.output_text.done"`)
	idxPart := strings.Index(body, `"type":"response.content_part.done"`)
	idxItem := strings.Index(body, `"type":"response.output_item.done"`)
	idxDone := strings.Index(body, `"type":"response.completed"`)

	if idxText < 0 {
		t.Fatal("missing output_text.done")
	}
	if idxPart < 0 {
		t.Fatal("missing content_part.done")
	}
	if idxItem < 0 {
		t.Fatal("missing output_item.done")
	}
	if idxDone < 0 {
		t.Fatal("missing response.completed")
	}
	if !(idxText < idxPart && idxPart < idxItem && idxItem < idxDone) {
		t.Fatalf("wire order violated: text=%d part=%d item=%d done=%d", idxText, idxPart, idxItem, idxDone)
	}
	// The accumulated text must round-trip into the close frames.
	if !strings.Contains(body, `"text":"hello world"`) {
		t.Fatalf("output missing accumulated text:\n%s", body)
	}
}

func TestResponsesFormatter_ForceCompletedFrame_Idempotent(t *testing.T) {
	f := &ResponsesFormatter{}
	state := &ResponsesSSEState{CompletedSent: true}

	out, err := f.ForceCompletedFrame(state, "resp_test", "gpt-test", nil)
	if err != nil {
		t.Fatalf("ForceCompletedFrame: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("expected no frames when CompletedSent already set, got %d bytes", len(out))
	}
}

// When the inline usage-driven path runs (FormatEventWithState sees
// event.Usage with HasValues=true), it must mark CompletedSent so the
// EOF fallback (ForceCompletedFrame) does NOT double-emit. Pin this
// cross-path invariant directly.
func TestResponsesFormatter_InlineUsagePath_MarksCompletedSent(t *testing.T) {
	f := &ResponsesFormatter{}
	state := &ResponsesSSEState{}

	// Build a stream event carrying usage — triggers the inline
	// completed path in FormatEventWithState.
	event := buildStreamEventWithUsage("resp_test", "gpt-test", 10, 5)
	out, err := f.FormatEventWithState(event, state)
	if err != nil {
		t.Fatalf("FormatEventWithState: %v", err)
	}
	if len(out) == 0 || !bytes.Contains(out, []byte(`"type":"response.completed"`)) {
		t.Fatalf("expected response.completed inline-path emit, body=%s", out)
	}
	if !state.CompletedSent {
		t.Fatal("inline usage-driven completed path must set CompletedSent for idempotency with ForceCompletedFrame")
	}

	// Now ForceCompletedFrame must be a no-op.
	out2, err := f.ForceCompletedFrame(state, "resp_test", "gpt-test", nil)
	if err != nil {
		t.Fatalf("ForceCompletedFrame after inline emit: %v", err)
	}
	if len(out2) != 0 {
		t.Fatalf("expected ForceCompletedFrame no-op after inline emit, got %d bytes", len(out2))
	}
}
