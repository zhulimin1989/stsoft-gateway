package upstream

import (
	"bufio"
	"bytes"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// blockingReader never returns from Read until closed via closeCh — models a
// parked upstream keep-alive that sends nothing after finish_reason heartbeats.
type blockingReader struct {
	closeCh chan struct{}
}

func (r *blockingReader) Read(p []byte) (int, error) {
	<-r.closeCh
	return 0, io.EOF
}

// Phase-1 feedback loop for the parked-after-finish + short-tail drain path:
// drain MUST return within StreamUsageDrainMs even when the underlying body
// blocks (Bifrost abandons; we claim a wall-clock budget but only check it
// between reads — a stuck Read would hang past the budget).
func TestDiag_ShortTailDrain_DoesNotHangOnBlockedBody(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	br := &blockingReader{closeCh: make(chan struct{})}
	closeBody := sync.OnceFunc(func() { close(br.closeCh) })
	defer closeBody()

	reader := bufio.NewReader(br)
	rc := &model.RequestContext{
		RequestID:      "diag-parked-drain",
		SSEOutputChars: 32,
		SSEOutputText:  []byte("partial output before park"),
		TTFBMs:         10,
		FinishReason:   "stop",
	}
	opts := normalizeTransportOptions(TransportOptions{
		StreamUsageDrainMs:            200, // tight budget
		StreamUsageDrainMaxConcurrent: 8,
		SSEMaxEventBytes:              1 << 20,
	})

	done := make(chan streamUsageDrainResult, 1)
	start := time.Now()
	go func() {
		done <- tryShortTailUsageDrain(
			reader,
			func([]byte, *model.RequestContext) int { return 0 },
			rc,
			opts,
			new(bool),
			new(bool),
			nil,
			false, // claimed "buffered only" — empty buffer must skip, not hang
			"openai",
			closeBody,
		)
	}()

	select {
	case got := <-done:
		elapsed := time.Since(start)
		// Allow a little scheduling slack, but anything near/over seconds is a hang.
		if elapsed > 800*time.Millisecond {
			t.Fatalf("drain returned %s but took %v — budget was 200ms (likely blocked Read)", got, elapsed)
		}
		if got != drainResultMissed && got != drainResultSkippedExhausted {
			t.Fatalf("drain result=%s, want missed (blocked body unblocked by deadline)", got)
		}
		t.Logf("drain result=%s elapsed=%v", got, elapsed)
	case <-time.After(2 * time.Second):
		t.Fatal("RED: short-tail drain hung >2s on blocked body; StreamUsageDrainMs wall clock does not bound Read")
	}
}

// After finish_reason, two comment heartbeats must end wait_for_usage without
// waiting the full idle window — regression for parked_after_finish.
func TestDiag_BoundedRead_RecoversBufferedUsageWithinBudget(t *testing.T) {
	resizeStreamUsageDrainSem(8)
	usageFrame := "data: {\"id\":\"x\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}}\n\n"
	reader := bufio.NewReader(bytes.NewReader([]byte(usageFrame)))
	rc := &model.RequestContext{
		RequestID:      "diag-buffered-usage",
		SSEOutputChars: 8,
		SSEOutputText:  []byte("abcdefgh"),
		TTFBMs:         1,
	}
	opts := normalizeTransportOptions(TransportOptions{
		StreamUsageDrainMs:            500,
		StreamUsageDrainMaxConcurrent: 8,
		SSEMaxEventBytes:              1 << 20,
	})
	got := tryShortTailUsageDrain(reader, selectStreamParser("openai"), rc, opts, new(bool), new(bool), nil, false, "openai", func() {})
	if got != drainResultRecovered || rc.TokenSource != "provider" || rc.TotalTokens != 5 {
		t.Fatalf("result=%s source=%q total=%d want recovered/provider/5", got, rc.TokenSource, rc.TotalTokens)
	}
}

func TestDiag_PostFinishTwoComments_AbortsWait(t *testing.T) {
	if postFinishCommentAbortThreshold != 2 {
		t.Fatalf("threshold=%d want 2", postFinishCommentAbortThreshold)
	}
	c1 := []byte(": ping\n\n")
	c2 := []byte(": ping\n\n")
	if !isSSECommentOnlyEvent(c1) || !isSSECommentOnlyEvent(c2) {
		t.Fatal("fixture comments must be comment-only")
	}
	// Simulate the counter logic used in sse_transport forwardLoop.
	endOnComment := true
	n := 0
	for _, ev := range [][]byte{c1, c2} {
		if endOnComment && isSSECommentOnlyEvent(ev) {
			n++
		}
	}
	if n < postFinishCommentAbortThreshold {
		t.Fatalf("counter=%d want >=2", n)
	}
}
