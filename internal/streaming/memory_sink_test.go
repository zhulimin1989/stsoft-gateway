package streaming

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

// PR-2: MemorySink core contract:
//   - Seq is monotonic and never has gaps
//   - Snapshot returns frames in seq order (oldest first)
//   - Finalize is exactly-once (via onceCAS), second call is no-op
//   - Capacity overflow drops oldest (FIFO), not newest
//   - Defensive body copy: caller can reuse buffer
func TestMemorySink_AppendFrame_MonotonicSeqNoGaps(t *testing.T) {
	s := NewMemorySink(100)
	ctx := context.Background()

	for i := 1; i <= 50; i++ {
		entry, err := s.AppendFrame(ctx, FrameKindData, []byte(fmt.Sprintf("body-%d", i)))
		if err != nil {
			t.Fatalf("AppendFrame %d: %v", i, err)
		}
		if entry.Seq != int64(i) {
			t.Errorf("entry %d Seq mismatch: got %d want %d", i, entry.Seq, i)
		}
	}

	frames, _, _ := s.Snapshot()
	if len(frames) != 50 {
		t.Fatalf("snapshot length: got %d want 50", len(frames))
	}
	for i, f := range frames {
		if f.Seq != int64(i+1) {
			t.Errorf("Snapshot[%d].Seq: got %d want %d", i, f.Seq, i+1)
		}
		if string(f.Body) != fmt.Sprintf("body-%d", i+1) {
			t.Errorf("Snapshot[%d].Body: got %q want body-%d", i, f.Body, i+1)
		}
	}
}

// PR-2: concurrent contract — a single writer + multiple readers must
// see no torn entries. Note: sse_transport always has ONE writer per
// request (the generation goroutine), so we don't test concurrent
// writers here.
func TestMemorySink_AppendFrame_ConcurrentNoGap(t *testing.T) {
	s := NewMemorySink(10000)
	ctx := context.Background()

	const writes = 1000
	var wg sync.WaitGroup
	var readerSeen atomic.Int64

	// Reader goroutine: continuously snapshots and observes seq
	// monotonicity / no duplicates.
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			frames, _, _ := s.Snapshot()
			if len(frames) == 0 {
				continue
			}
			// Within one snapshot, seqs must be strictly monotonic.
			for i := 1; i < len(frames); i++ {
				if frames[i].Seq <= frames[i-1].Seq {
					t.Errorf("torn snapshot: Seq %d <= prev %d at index %d", frames[i].Seq, frames[i-1].Seq, i)
					return
				}
			}
			readerSeen.Store(int64(len(frames)))
		}
	}()

	// Writer: 1000 sequential appends.
	for i := 1; i <= writes; i++ {
		_, err := s.AppendFrame(ctx, FrameKindData, []byte("x"))
		if err != nil {
			t.Fatalf("AppendFrame %d: %v", i, err)
		}
	}
	close(stop)
	wg.Wait()

	if s.SeqHigh() != writes {
		t.Errorf("SeqHigh: got %d want %d", s.SeqHigh(), writes)
	}
	if s.FrameCount() != writes {
		t.Errorf("FrameCount: got %d want %d", s.FrameCount(), writes)
	}

	// Final snapshot: must have all writes seqs 1..1000 in order.
	frames, _, _ := s.Snapshot()
	if len(frames) != writes {
		t.Fatalf("final snapshot length: got %d want %d", len(frames), writes)
	}
	for i, f := range frames {
		if f.Seq != int64(i+1) {
			t.Errorf("final Snapshot[%d].Seq: got %d want %d", i, f.Seq, i+1)
		}
	}
}

// PR-2: ring overflow drops oldest (FIFO), preserves the most-recent
// `cap` frames in seq order.
func TestMemorySink_RingOverflow_DropsOldestFIFO(t *testing.T) {
	const cap = 10
	const writes = 25
	s := NewMemorySink(cap)
	ctx := context.Background()

	for i := 1; i <= writes; i++ {
		_, err := s.AppendFrame(ctx, FrameKindData, []byte(fmt.Sprintf("body-%d", i)))
		if err != nil {
			t.Fatalf("AppendFrame %d: %v", i, err)
		}
	}

	frames, _, _ := s.Snapshot()
	if len(frames) != cap {
		t.Fatalf("snapshot length: got %d want %d (cap)", len(frames), cap)
	}
	// Should contain seq 16..25 (last 10).
	for i, f := range frames {
		wantSeq := int64(writes - cap + 1 + i) // 16, 17, ..., 25
		if f.Seq != wantSeq {
			t.Errorf("post-overflow Snapshot[%d].Seq: got %d want %d", i, f.Seq, wantSeq)
		}
	}
	if s.SeqHigh() != writes {
		t.Errorf("SeqHigh must reflect total writes, got %d want %d", s.SeqHigh(), writes)
	}
	if s.FrameCount() != cap {
		t.Errorf("FrameCount after overflow: got %d want %d", s.FrameCount(), cap)
	}
}

// PR-2: defensive copy — modifying the caller's body buffer AFTER
// AppendFrame must NOT corrupt the stored frame.
func TestMemorySink_AppendFrame_DefensiveBodyCopy(t *testing.T) {
	s := NewMemorySink(10)
	ctx := context.Background()

	buf := []byte("original")
	_, err := s.AppendFrame(ctx, FrameKindData, buf)
	if err != nil {
		t.Fatal(err)
	}
	// Mutate caller buffer.
	copy(buf, []byte("MUTATED!"))

	frames, _, _ := s.Snapshot()
	if string(frames[0].Body) != "original" {
		t.Fatalf("body must be defensively copied; got %q want %q", frames[0].Body, "original")
	}
}

// PR-2: Finalize is exactly-once. Second call must be a no-op.
func TestMemorySink_Finalize_ExactlyOnce(t *testing.T) {
	s := NewMemorySink(10)
	ctx := context.Background()

	t1 := TerminalState{FinishReason: "stop", Ts: 1}
	if err := s.Finalize(ctx, t1, GenEndNormal); err != nil {
		t.Fatal(err)
	}
	if !s.Finalized() {
		t.Fatal("Finalized() must be true after first call")
	}

	// Second call with DIFFERENT terminal MUST be ignored.
	t2 := TerminalState{FinishReason: "length", Ts: 2}
	if err := s.Finalize(ctx, t2, GenEndProviderError); err != nil {
		t.Fatal(err)
	}

	_, terminal, genEnd := s.Snapshot()
	if terminal == nil {
		t.Fatal("terminal must be set after Finalize")
	}
	if terminal.FinishReason != "stop" || terminal.Ts != 1 {
		t.Errorf("second Finalize must NOT overwrite; got %+v want %+v", terminal, t1)
	}
	if genEnd != GenEndNormal {
		t.Errorf("genEnd must remain first call value, got %q", genEnd)
	}
}

// PR-2: MemorySink satisfies StreamSink — compile-time check.
func TestMemorySink_SatisfiesStreamSink(t *testing.T) {
	var _ StreamSink = (*MemorySink)(nil)
}
