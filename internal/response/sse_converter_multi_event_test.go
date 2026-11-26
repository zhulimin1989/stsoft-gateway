package response

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Test-Audit-Findings #29: SSEConverter.parseChunk routes to ParseEvents
// when the parser implements SSEMultiEventParser (OpenAI n>1 multi-choice
// is the canonical case). Without coverage, a parser implementing the
// interface could regress to "only first event handled" or "state
// stitched in wrong order" while every existing test (single-event
// fakeParser path) still passes.

// fakeMultiEventSession returns a whole batch from one Feed call so
// SSEConverter state stitching across multiple StandardEvents remains covered
// after the legacy ParseEvents fallback was removed.
type fakeMultiEventSession struct {
	events     []*model.StandardStreamEvent
	parseCount int
}

func (p *fakeMultiEventSession) Feed([]byte) ([]model.StandardEvent, error) {
	p.parseCount++
	out := make([]model.StandardEvent, 0, len(p.events))
	for _, ev := range p.events {
		if ev == nil {
			out = append(out, model.StandardEvent{})
			continue
		}
		out = append(out, streamEventToStandardEvent(ev))
	}
	return out, nil
}

func (p *fakeMultiEventSession) Finalize() ([]model.StandardEvent, error) { return nil, nil }

func (p *fakeMultiEventSession) FinalizeOnError(error) ([]model.StandardEvent, error) {
	return nil, nil
}

func TestSSEConverter_MultiEvent_StitchesStateAcrossBatch(t *testing.T) {
	// One chunk → 3 events with text deltas in order. The converter must
	// concatenate them into state.OutputText in the input order, not
	// drop later events.
	session := &fakeMultiEventSession{events: []*model.StandardStreamEvent{
		{TextDelta: "hello ", OutputIndex: 0, ID: "id-0"},
		{TextDelta: "world ", OutputIndex: 1, ID: "id-1"},
		{TextDelta: "!", OutputIndex: 2, ID: "id-2"},
	}}
	conv := NewSSEConverterFromSession(session, nil, SSEUsageBaseline{})
	state := &SSEState{}

	out, err := conv.Convert([]byte("dummy"), state)
	if err != nil {
		t.Fatalf("convert error: %v", err)
	}
	if len(out) != 3 {
		t.Fatalf("expected 3 emitted events (one per input), got %d: %+v", len(out), out)
	}
	if state.OutputText.String() != "hello world !" {
		t.Fatalf("OutputText must concatenate batch in order, got %q", state.OutputText.String())
	}
	if state.LastID != "id-2" {
		t.Fatalf("LastID should track the final event in the batch, got %q", state.LastID)
	}
}

// When the upstream batch contains a Done event in the middle of a
// stream-flush, state.SawDone must be set even though further events
// (or nil sentinels) follow.
func TestSSEConverter_MultiEvent_SawDoneTrueIfAnyEventDone(t *testing.T) {
	session := &fakeMultiEventSession{events: []*model.StandardStreamEvent{
		{TextDelta: "before"},
		{Done: true},
		nil, // mid-batch nil → must skip, not break the loop
	}}
	conv := NewSSEConverterFromSession(session, nil, SSEUsageBaseline{})
	state := &SSEState{}

	if _, err := conv.Convert([]byte("dummy"), state); err != nil {
		t.Fatalf("convert error: %v", err)
	}
	if !state.SawDone {
		t.Fatal("SawDone must be true when any event in the batch carries Done=true")
	}
}

// When the batch carries Usage on a later event, state.SawUsage must
// transition and the event must be emitted (not silently dropped).
func TestSSEConverter_MultiEvent_SawUsageOnTrailingEvent(t *testing.T) {
	session := &fakeMultiEventSession{events: []*model.StandardStreamEvent{
		{TextDelta: "chunk"},
		{Usage: &model.StandardUsage{PromptTokens: 10, CompletionTokens: 5}, FinishReason: "stop"},
	}}
	conv := NewSSEConverterFromSession(session, nil, SSEUsageBaseline{})
	state := &SSEState{}

	out, err := conv.Convert([]byte("dummy"), state)
	if err != nil {
		t.Fatalf("convert error: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("expected 2 events emitted (both must reach output), got %d", len(out))
	}
	if !state.SawUsage {
		t.Fatal("SawUsage must be true after a batch event with Usage")
	}
	// The Usage event's OutputText is populated from accumulated state so
	// downstream formatters see the full string in the final event.
	if out[1].OutputText == "" {
		t.Fatal("Usage-carrying event must have OutputText populated from accumulated state")
	}
}

// Single-event multi-batch (slice of len 1) — must behave equivalently
// to the single-event interface. This pins the contract that
// SSEMultiEventParser is a strict superset.
func TestSSEConverter_MultiEvent_SingleElementBatch(t *testing.T) {
	session := &fakeMultiEventSession{events: []*model.StandardStreamEvent{
		{TextDelta: "solo"},
	}}
	conv := NewSSEConverterFromSession(session, nil, SSEUsageBaseline{})
	state := &SSEState{}

	out, err := conv.Convert([]byte("dummy"), state)
	if err != nil {
		t.Fatalf("convert error: %v", err)
	}
	if len(out) != 1 || out[0].TextDelta != "solo" {
		t.Fatalf("single-event batch must pass through unchanged, got %+v", out)
	}
	if state.OutputText.String() != "solo" {
		t.Fatalf("single-event state should equal first delta, got %q", state.OutputText.String())
	}
}
