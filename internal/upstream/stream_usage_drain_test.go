package upstream

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

func testDrainUnblock() {}

func TestIsSSEBusinessEvent(t *testing.T) {
	cases := []struct {
		name  string
		event string
		want  bool
	}{
		{"data frame", "data: {\"x\":1}\n\n", true},
		{"event message_delta", "event: message_delta\ndata: {}\n\n", true},
		{"comment keepalive", ": keepalive\n\n", false},
		{"ping event", "event: ping\ndata: {}\n\n", false},
		{"empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isSSEBusinessEvent([]byte(tc.event)); got != tc.want {
				t.Fatalf("isSSEBusinessEvent(%q)=%v want %v", tc.event, got, tc.want)
			}
		})
	}
}

func TestEffectiveStreamIdleTimeoutMs(t *testing.T) {
	opts := TransportOptions{
		StreamIdleTimeoutMs:         45000,
		ProviderStreamIdleTimeoutMs: map[string]int{"anthropic": 90000},
	}
	if got := effectiveStreamIdleTimeoutMs(opts, "anthropic"); got != 90000 {
		t.Fatalf("provider override: got %d", got)
	}
	if got := effectiveStreamIdleTimeoutMs(opts, "openai"); got != 45000 {
		t.Fatalf("global fallback: got %d", got)
	}
}

func TestTryShortTailUsageDrain_RecoversOpenAIUsageFromBuffer(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	usageFrame := "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n\n"
	doneFrame := "data: [DONE]\n\n"
	reader := bufio.NewReader(bytes.NewReader([]byte(usageFrame + doneFrame)))
	rc := &model.RequestContext{
		RequestID:      "req-drain",
		SSEOutputChars: 20,
		SSEOutputText:  []byte("hello from truncated stream"),
		TTFBMs:         12,
	}
	parseChunk := selectStreamParser("openai")
	opts := normalizeTransportOptions(TransportOptions{
		StreamUsageDrainMs:            1000,
		StreamUsageDrainMaxConcurrent: 8,
		SSEMaxEventBytes:              1 << 20,
	})
	sawDone := false
	result := tryShortTailUsageDrain(reader, parseChunk, rc, opts, &sawDone, new(bool), nil, false, "openai", testDrainUnblock)
	if result != drainResultRecovered {
		t.Fatalf("drain result=%s want recovered; token_source=%q tokens=%d/%d/%d",
			result, rc.TokenSource, rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	if rc.TokenSource != "provider" || rc.TotalTokens != 18 {
		t.Fatalf("usage not applied: source=%q in=%d out=%d total=%d",
			rc.TokenSource, rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
	_ = sawDone // may still be false when usage recovers before [DONE] is read
}

func TestTryShortTailUsageDrain_SkippedWhenUnneeded(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	reader := bufio.NewReader(strings.NewReader(""))
	rc := &model.RequestContext{
		TokenSource:  "provider",
		TotalTokens:  10,
		InputTokens:  4,
		OutputTokens: 6,
		ProviderUsage: &model.ProviderUsageSnapshot{
			ProviderUsageComplete: true,
			InputTokensReported:   true,
			OutputTokensReported:  true,
			InputTokens:           4,
			OutputTokens:          6,
			TotalTokens:           10,
		},
	}
	opts := normalizeTransportOptions(TransportOptions{StreamUsageDrainMs: 1000, StreamUsageDrainMaxConcurrent: 8})
	result := tryShortTailUsageDrain(reader, func([]byte, *model.RequestContext) int { return 0 }, rc, opts, nil, nil, nil, false, "openai", testDrainUnblock)
	if result != drainResultSkippedUnneeded {
		t.Fatalf("got %s want skipped_unneeded", result)
	}
}

func TestTryShortTailUsageDrain_ParkedEmptyBufferSkips(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	reader := bufio.NewReader(strings.NewReader(""))
	rc := &model.RequestContext{
		SSEOutputChars:  20,
		TTFBMs:          5,
		StreamEndReason: model.StreamEndParkedAfterFinish,
	}
	opts := normalizeTransportOptions(TransportOptions{StreamUsageDrainMs: 1000, StreamUsageDrainMaxConcurrent: 8})
	result := tryShortTailUsageDrain(reader, func([]byte, *model.RequestContext) int { return 0 }, rc, opts, nil, nil, nil, true, "openai", testDrainUnblock)
	if result != drainResultSkippedParked {
		t.Fatalf("got %s want skipped_parked", result)
	}
}

func TestWaitStreamUsageDrains_ReturnsQuickly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	WaitStreamUsageDrains(ctx)
}

// N1: loose-cap reject must invalidate the still-complete snapshot so
// applyStreamedTokenFallback can estimate instead of leaving TotalTokens=0.
func TestTryShortTailUsageDrain_StripInvalidatesSnapshot(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	// OutputTokens far above loose-cap vs SSEOutputChars=80 → reject.
	usageFrame := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":9000,\"total_tokens\":9010}}\n\n"
	reader := bufio.NewReader(bytes.NewReader([]byte(usageFrame)))
	rc := &model.RequestContext{
		RequestID:      "req-n1",
		SSEOutputChars: 80,
		SSEOutputText:  []byte(strings.Repeat("x", 80)),
		TTFBMs:         5,
		BodySize:       40,
	}
	opts := normalizeTransportOptions(TransportOptions{
		StreamUsageDrainMs:            1000,
		StreamUsageDrainMaxConcurrent: 8,
		SSEMaxEventBytes:              1 << 20,
	})
	result := tryShortTailUsageDrain(reader, selectStreamParser("openai"), rc, opts, nil, nil, nil, false, "openai", testDrainUnblock)
	if result != drainResultRejectedInvalid {
		t.Fatalf("result=%s want rejected_invalid; source=%q snap=%+v", result, rc.TokenSource, rc.ProviderUsage)
	}
	if rc.ProviderUsage != nil && rc.ProviderUsage.IsCompleteAndValid() {
		t.Fatal("snapshot must be invalidated after strip")
	}
	applyStreamedTokenFallback(rc)
	if rc.TotalTokens == 0 || rc.TokenSource == "" || rc.TokenSource == "provider" {
		t.Fatalf("fallback blocked: source=%q total=%d in=%d out=%d",
			rc.TokenSource, rc.TotalTokens, rc.InputTokens, rc.OutputTokens)
	}
}

// H1: Gemini drain recovery must keep provider (needs ProviderUsage snapshot).
func TestTryShortTailUsageDrain_RecoversGeminiUsage(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	usageFrame := "data: {\"candidates\":[{\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":7,\"totalTokenCount\":18}}\n\n"
	reader := bufio.NewReader(bytes.NewReader([]byte(usageFrame)))
	rc := &model.RequestContext{
		RequestID:      "req-gemini-drain",
		SSEOutputChars: 20,
		SSEOutputText:  []byte("hello gemini"),
		TTFBMs:         8,
	}
	opts := normalizeTransportOptions(TransportOptions{
		StreamUsageDrainMs:            1000,
		StreamUsageDrainMaxConcurrent: 8,
		SSEMaxEventBytes:              1 << 20,
	})
	result := tryShortTailUsageDrain(reader, selectStreamParser("gemini"), rc, opts, nil, nil, nil, false, "gemini", testDrainUnblock)
	if result != drainResultRecovered {
		t.Fatalf("result=%s want recovered; source=%q tokens=%d/%d/%d snap=%+v",
			result, rc.TokenSource, rc.InputTokens, rc.OutputTokens, rc.TotalTokens, rc.ProviderUsage)
	}
	if rc.TokenSource != "provider" || rc.TotalTokens != 18 || !rc.ProviderUsage.IsCompleteAndValid() {
		t.Fatalf("gemini usage not authoritative: source=%q total=%d snap=%+v",
			rc.TokenSource, rc.TotalTokens, rc.ProviderUsage)
	}
}

// L1: drain-consumed [DONE] must not set sawDone (client never saw it).
func TestTryShortTailUsageDrain_DoesNotSetSawDoneForClient(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	usageFrame := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}}\n\n"
	doneFrame := "data: [DONE]\n\n"
	reader := bufio.NewReader(bytes.NewReader([]byte(usageFrame + doneFrame)))
	rc := &model.RequestContext{RequestID: "req-l1", SSEOutputChars: 10, TTFBMs: 1}
	opts := normalizeTransportOptions(TransportOptions{
		StreamUsageDrainMs: 1000, StreamUsageDrainMaxConcurrent: 8, SSEMaxEventBytes: 1 << 20,
	})
	sawDone := false
	_ = tryShortTailUsageDrain(reader, selectStreamParser("openai"), rc, opts, &sawDone, nil, nil, false, "openai", testDrainUnblock)
	if sawDone {
		t.Fatal("drain must not set sawDone; client never received [DONE]")
	}
	if !rc.SSETerminalFrameSeen {
		t.Fatal("drain must still seal metering via SSETerminalFrameSeen")
	}
}

// L2: partial event in bufio must still respect wall-clock budget.
func TestReadSSEEventBounded_PartialBufferRespectsBudget(t *testing.T) {
	// Incomplete SSE event (no blank-line terminator) already in the buffer;
	// further Read blocks on the body. Budget must expire.
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pr.Close(); _ = pw.Close() })
	partial := []byte("data: {\"incomplete\":true}\n") // missing trailing \n for event end
	reader := bufio.NewReader(io.MultiReader(bytes.NewReader(partial), pr))
	start := time.Now()
	_, err := readSSEEventBounded(reader, 1<<20, 80*time.Millisecond, func() { _ = pr.Close() })
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected deadline on partial buffered event")
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("budget ignored: elapsed=%v", elapsed)
	}
}

func TestReadSSEEventBounded_NilUnblockFailsFast(t *testing.T) {
	reader := bufio.NewReader(strings.NewReader("data: {\"x\":1}\n\n"))
	_, err := readSSEEventBounded(reader, 1<<20, time.Second, nil)
	if !errors.Is(err, errSSEBoundedReadNeedsUnblock) {
		t.Fatalf("err=%v want errSSEBoundedReadNeedsUnblock", err)
	}
}

func TestReadSSEEventBounded_KeepsEventWhenTimerFiresAfterSuccess(t *testing.T) {
	reader := bufio.NewReader(strings.NewReader("data: {\"ok\":true}\n\n"))
	ev, err := readSSEEventBounded(reader, 1<<20, time.Hour, func() {})
	if err != nil || !bytes.Contains(ev, []byte(`"ok":true`)) {
		t.Fatalf("successful bounded read lost: ev=%q err=%v", ev, err)
	}
}

func TestJitteredDrainBudget(t *testing.T) {
	if got := jitteredDrainBudget(0); got != 0 {
		t.Fatalf("zero budget=%v", got)
	}
	for i := 0; i < 32; i++ {
		got := jitteredDrainBudget(1000)
		if got < 800*time.Millisecond || got > 1000*time.Millisecond {
			t.Fatalf("jittered budget %v outside 800–1000ms", got)
		}
	}
}

// M2: tool-call argument deltas must contribute to SSEOutputText / chars.
func TestParseChunk_ToolCallArgsCountedInSSEOutput(t *testing.T) {
	t.Run("openai", func(t *testing.T) {
		rc := &model.RequestContext{}
		n := parseOpenAIStreamChunk([]byte(
			`{"choices":[{"delta":{"tool_calls":[{"function":{"name":"lookup","arguments":"{\"q\":\"sf\"}"}}]}}]}`), rc)
		if n == 0 || !bytes.Contains(rc.SSEOutputText, []byte("sf")) {
			t.Fatalf("openai tool args not counted: n=%d text=%q", n, rc.SSEOutputText)
		}
		if bytes.Contains(rc.SSEOutputText, []byte("lookup")) {
			t.Fatalf("openai tool name must not enter the text sample (framing is +7): text=%q", rc.SSEOutputText)
		}
		if rc.SSEToolCallCount != 1 {
			t.Fatalf("openai tool call count=%d, want 1", rc.SSEToolCallCount)
		}
	})
	t.Run("anthropic", func(t *testing.T) {
		rc := &model.RequestContext{}
		parseAnthropicStreamChunk([]byte(
			`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tu_1","name":"lookup"}}`), rc)
		n := parseAnthropicStreamChunk([]byte(
			`{"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{\"city\":\"NYC\"}"}}`), rc)
		if n == 0 || !bytes.Contains(rc.SSEOutputText, []byte("NYC")) {
			t.Fatalf("anthropic partial_json not counted: n=%d text=%q", n, rc.SSEOutputText)
		}
		if bytes.Contains(rc.SSEOutputText, []byte("lookup")) {
			t.Fatalf("anthropic tool name must not enter the text sample: text=%q", rc.SSEOutputText)
		}
		if rc.SSEToolCallCount != 1 {
			t.Fatalf("anthropic tool call count=%d, want 1", rc.SSEToolCallCount)
		}
	})
	t.Run("gemini", func(t *testing.T) {
		rc := &model.RequestContext{}
		n := parseGeminiStreamChunk([]byte(
			`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"get_weather","args":{"city":"NYC"}}}]},"finishReason":"STOP"}]}`), rc)
		if n == 0 || !bytes.Contains(rc.SSEOutputText, []byte("NYC")) {
			t.Fatalf("gemini functionCall args not counted: n=%d text=%q", n, rc.SSEOutputText)
		}
		if bytes.Contains(rc.SSEOutputText, []byte("get_weather")) {
			t.Fatalf("gemini functionCall name must not enter the text sample: text=%q", rc.SSEOutputText)
		}
		if rc.SSEToolCallCount != 1 {
			t.Fatalf("gemini tool call count=%d, want 1", rc.SSEToolCallCount)
		}
	})
	t.Run("responses", func(t *testing.T) {
		rc := &model.RequestContext{}
		parseOpenAIResponsesStreamChunk([]byte(
			`{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","name":"lookup"}}`), rc)
		n := parseOpenAIResponsesStreamChunk([]byte(
			`{"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{\"q\":\"sf\"}"}`), rc)
		if n == 0 || !bytes.Contains(rc.SSEOutputText, []byte("sf")) {
			t.Fatalf("responses function_call_arguments.delta not counted: n=%d text=%q", n, rc.SSEOutputText)
		}
		if bytes.Contains(rc.SSEOutputText, []byte("lookup")) {
			t.Fatalf("responses function_call name must not enter the text sample: text=%q", rc.SSEOutputText)
		}
		if rc.SSEToolCallCount != 1 {
			t.Fatalf("responses tool call count=%d, want 1 (item.added + args delta deduped)", rc.SSEToolCallCount)
		}
	})
}

func TestTryShortTailUsageDrain_RecoversResponsesUsage(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	frame := "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"usage\":{\"input_tokens\":9,\"output_tokens\":4,\"total_tokens\":13}}}\n\n"
	reader := bufio.NewReader(bytes.NewReader([]byte(frame)))
	rc := model.NewRequestContext(30000)
	rc.SSEOutputChars = 12
	rc.TTFBMs = 3
	opts := normalizeTransportOptions(TransportOptions{
		StreamUsageDrainMs: 1000, StreamUsageDrainMaxConcurrent: 8, SSEMaxEventBytes: 1 << 20,
	})
	result := tryShortTailUsageDrain(reader, selectStreamParser("openai_responses"), rc, opts, nil, nil, nil, false, "openai", testDrainUnblock)
	if result != drainResultRecovered {
		t.Fatalf("result=%s want recovered; source=%q total=%d snap=%+v",
			result, rc.TokenSource, rc.TotalTokens, rc.ProviderUsage)
	}
	if rc.TokenSource != "provider" || !rc.ProviderUsage.IsCompleteAndValid() {
		t.Fatalf("responses drain must keep provider: source=%q snap=%+v", rc.TokenSource, rc.ProviderUsage)
	}
}

// Mid-stream flat/cumulative usage (every Gemini streamGenerateContent chunk
// carries running usageMetadata totals; any vendor shipping cumulative
// counters mid-stream hits the same path via applyFlatProviderUsageSnapshot)
// must NOT mint provider authority: a truncated stream would otherwise
// settle on an under-counted intermediate value marked complete=true — a
// silent under-billing window now that the eofSeal undercount alert is gone.
// Only a finishReason-bearing (terminal) frame's usage is authoritative.
func TestParseGeminiStreamChunk_MidFrameUsageDoesNotMintProviderAuthority(t *testing.T) {
	rc := &model.RequestContext{}
	n := parseGeminiStreamChunk([]byte(
		`{"candidates":[{"content":{"parts":[{"text":"hi"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":3,"totalTokenCount":13}}`), rc)
	if n == 0 {
		t.Fatal("mid-frame text must still count toward SSEOutputChars")
	}
	if rc.TokenSource == "provider" || rc.ProviderUsage != nil {
		t.Fatalf("mid-frame cumulative usage must not mint provider authority: source=%q snapshot=%v",
			rc.TokenSource, rc.ProviderUsage != nil)
	}
	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 {
		t.Fatalf("mid-frame usage must not pollute rc counters: %d/%d/%d",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

// Terminal Gemini frame (finishReason + final usageMetadata on the same
// chunk, per streamGenerateContent contract) keeps full provider authority.
func TestParseGeminiStreamChunk_TerminalFrameUsageMintsProviderAuthority(t *testing.T) {
	rc := &model.RequestContext{}
	n := parseGeminiStreamChunk([]byte(
		`{"candidates":[{"content":{"parts":[{"text":"done"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":3,"totalTokenCount":13}}`), rc)
	if n == 0 {
		t.Fatal("terminal frame text must count")
	}
	if rc.TokenSource != "provider" || rc.ProviderUsage == nil || !rc.ProviderUsage.ProviderUsageComplete {
		t.Fatalf("terminal frame usage must mint provider authority: source=%q snap=%v",
			rc.TokenSource, rc.ProviderUsage)
	}
	if rc.TotalTokens != 13 || rc.InputTokens != 10 || rc.OutputTokens != 3 {
		t.Fatalf("terminal usage counters: %d/%d/%d want 10/3/13", rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

// Defense in depth at the shared flat-snapshot helper: any vendor protocol
// routed through applyFlatProviderUsageSnapshot with terminal=false keeps a
// non-authoritative snapshot (drain/finalize will strip it) and never writes
// rc counters or TokenSource.
func TestApplyFlatProviderUsageSnapshot_NonTerminalKeepsEvidenceWithoutAuthority(t *testing.T) {
	rc := &model.RequestContext{}
	applyFlatProviderUsageSnapshot(rc, bindingspec.OutboundGemini, 10, 3, 13, false)
	if rc.TokenSource == "provider" {
		t.Fatal("non-terminal snapshot must not set TokenSource=provider")
	}
	if rc.ProviderUsage == nil {
		t.Fatal("non-terminal snapshot should retain the evidence snapshot")
	}
	if rc.ProviderUsage.ProviderUsageComplete {
		t.Fatal("non-terminal snapshot must not be complete")
	}
	if rc.InputTokens != 0 || rc.OutputTokens != 0 || rc.TotalTokens != 0 {
		t.Fatalf("non-terminal snapshot must not write rc counters: %d/%d/%d",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens)
	}
}

// P1-a: for OpenAI-wire streams a complete provider snapshot without the
// [DONE] terminator is NOT yet sealed authority — finalizeOpenAIStreamUsageAuthority
// strips it unless a buffered drain can find [DONE], so the drain must still run.
func TestStreamNeedsUsageDrain_OpenAIWireWithoutTerminalStillNeedsDrain(t *testing.T) {
	rc := &model.RequestContext{
		ExecutedOutboundProtocol: bindingspec.OutboundOpenAI,
		TokenSource:              "provider",
		TotalTokens:              18,
		InputTokens:              11,
		OutputTokens:             7,
		ProviderUsage: &model.ProviderUsageSnapshot{
			ProviderUsageComplete: true,
			InputTokensReported:   true,
			OutputTokensReported:  true,
			InputTokens:           11,
			OutputTokens:          7,
			TotalTokens:           18,
		},
	}
	if !streamNeedsUsageDrain(rc) {
		t.Fatal("OpenAI wire: provider usage without [DONE] still needs drain (finalize requires SSETerminalFrameSeen)")
	}
	rc.SSETerminalFrameSeen = true
	if streamNeedsUsageDrain(rc) {
		t.Fatal("OpenAI wire: provider usage sealed by [DONE] no longer needs drain")
	}
}

// P1-a regression: non-OpenAI wires (Gemini cumulative usageMetadata /
// Responses response.completed / Anthropic message_delta) seal authority
// with the snapshot itself and must keep skipping the drain.
func TestStreamNeedsUsageDrain_NonOpenAIWireCompleteSnapshotSkips(t *testing.T) {
	rc := &model.RequestContext{
		ExecutedOutboundProtocol: bindingspec.OutboundGemini,
		TokenSource:              "provider",
		TotalTokens:              18,
		InputTokens:              11,
		OutputTokens:             7,
		ProviderUsage: &model.ProviderUsageSnapshot{
			ProviderUsageComplete: true,
			InputTokensReported:   true,
			OutputTokensReported:  true,
			InputTokens:           11,
			OutputTokens:          7,
			TotalTokens:           18,
		},
	}
	if streamNeedsUsageDrain(rc) {
		t.Fatal("gemini wire: complete provider snapshot must skip drain")
	}
}

// P1-c: on the OpenAI wire, usage recovered from the buffer without [DONE]
// cannot retain provider authority (finalize strips it) — the drain must
// report it distinctly instead of counting a plain recovered, otherwise the
// recovered metric overstates how many drains actually sealed billing facts.
func TestTryShortTailUsageDrain_OpenAIUsageWithoutDoneIsUnconfirmed(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	usageFrame := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7,\"total_tokens\":18}}\n\n"
	reader := bufio.NewReader(bytes.NewReader([]byte(usageFrame)))
	rc := &model.RequestContext{
		RequestID:                "req-p1c",
		ExecutedOutboundProtocol: bindingspec.OutboundOpenAI,
		SSEOutputChars:           20,
		SSEOutputText:            []byte("hello truncated"),
		TTFBMs:                   5,
	}
	opts := normalizeTransportOptions(TransportOptions{
		StreamUsageDrainMs: 1000, StreamUsageDrainMaxConcurrent: 8, SSEMaxEventBytes: 1 << 20,
	})
	result := tryShortTailUsageDrain(reader, selectStreamParser("openai"), rc, opts, nil, nil, nil, false, "openai", testDrainUnblock)
	if result != drainResultRecoveredUnconfirmed {
		t.Fatalf("result=%s want recovered_unconfirmed (usage without [DONE] on OpenAI wire)", result)
	}
	if rc.TokenSource != "provider" || rc.TotalTokens != 18 {
		t.Fatalf("usage itself must still be applied for finalize/fallback: source=%q total=%d", rc.TokenSource, rc.TotalTokens)
	}
}

func TestIsSSECommentOnlyEvent(t *testing.T) {
	if !isSSECommentOnlyEvent([]byte(": keepalive\n\n")) {
		t.Fatal("expected comment-only keepalive")
	}
	if isSSECommentOnlyEvent([]byte("data: {}\n\n")) {
		t.Fatal("data frame must not count as comment-only")
	}
	if isSSECommentOnlyEvent([]byte(": a\ndata: x\n\n")) {
		t.Fatal("mixed event must not count as comment-only")
	}
}

func TestPostFinishCommentAbortThreshold_MatchesBifrost(t *testing.T) {
	if postFinishCommentAbortThreshold != 2 {
		t.Fatalf("Bifrost requires two post-finish heartbeats; got %d", postFinishCommentAbortThreshold)
	}
}

func TestIsSSECommentOnly_DoesNotCountAsBusiness(t *testing.T) {
	// Mid-generation keepalives are comment-only (idle may still reset them
	// when endOnCommentAfterFinish is false) but must not look like business
	// frames — mirrors Bifrost IdleTimeoutReader vs SSEEndOnCommentAfterFinish.
	ev := []byte(": keepalive\n\n")
	if isSSEBusinessEvent(ev) {
		t.Fatal("comment keepalive must not be a business event")
	}
	if !isSSECommentOnlyEvent(ev) {
		t.Fatal("comment keepalive must be comment-only")
	}
}
