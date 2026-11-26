package upstream

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// 2026-05-26 #46 (SSE OOM via oversize event):
//
// readSSEEvent previously used bufio.Reader.ReadBytes('\n') with no cap.
// A malicious or malformed upstream sending a single line with no '\n'
// (or a many-line event block exceeding sane sizes) would grow the
// returned slice unboundedly and OOM the gateway. The new implementation
// uses ReadSlice + a cumulative buf.Len() check against maxBytes,
// returning ErrSSEEventOversize as soon as the cap is exceeded.
//
// Tests below pin the contract: oversize → sentinel error within
// maxBytes of memory pressure; legit large events under the cap still
// work; cap-disabled (maxBytes <= 0) preserves the unbounded behaviour
// for benchmarks.

// TestReadSSEEvent_Oversize_SingleLine simulates the worst-case attack:
// upstream sends a single line of size > cap with no '\n' yet. Should
// return ErrSSEEventOversize, NOT grow the buffer past the cap.
func TestReadSSEEvent_Oversize_SingleLine(t *testing.T) {
	const cap_ = 1024
	// 4 KiB of 'A' followed by '\n\n' — way past the 1 KiB cap.
	payload := strings.Repeat("A", 4096) + "\n\n"
	reader := bufio.NewReader(strings.NewReader(payload))

	_, err := readSSEEvent(reader, cap_)
	if !errors.Is(err, ErrSSEEventOversize) {
		t.Fatalf("expected ErrSSEEventOversize, got %v", err)
	}
}

// TestReadSSEEvent_Oversize_AccumulatedAcrossLines pins that the cap
// applies to the WHOLE event block, not just a single line. Many small
// lines that together exceed the cap must still trip the sentinel.
func TestReadSSEEvent_Oversize_AccumulatedAcrossLines(t *testing.T) {
	const cap_ = 1024
	var b strings.Builder
	// 100 lines of 50 bytes each → ~5 KiB, plus newlines. Way past cap.
	for i := 0; i < 100; i++ {
		b.WriteString("data: ")
		b.WriteString(strings.Repeat("x", 50))
		b.WriteString("\n")
	}
	b.WriteString("\n") // boundary
	reader := bufio.NewReader(strings.NewReader(b.String()))

	_, err := readSSEEvent(reader, cap_)
	if !errors.Is(err, ErrSSEEventOversize) {
		t.Fatalf("expected ErrSSEEventOversize on multi-line accumulation, got %v", err)
	}
}

// TestReadSSEEvent_AtExactCap_Allowed: an event of exactly maxBytes
// bytes must pass — the cap is a "strictly greater than" boundary, not
// "exceeds-or-equals". Edge case worth pinning explicitly so a future
// >=/> swap doesn't silently start rejecting legitimate events.
func TestReadSSEEvent_AtExactCap_Allowed(t *testing.T) {
	const cap_ = 64
	// Construct an event whose total size equals exactly cap_.
	// "data: " (6) + "x"×N + "\n" + "\n" = 6 + N + 2 = cap_  → N = cap_ - 8
	payload := "data: " + strings.Repeat("x", cap_-8) + "\n\n"
	if len(payload) != cap_ {
		t.Fatalf("test setup wrong: payload size %d != cap %d", len(payload), cap_)
	}
	reader := bufio.NewReader(strings.NewReader(payload))

	got, err := readSSEEvent(reader, cap_)
	if err != nil {
		t.Fatalf("event exactly at cap must pass; got err=%v", err)
	}
	if len(got) != cap_ {
		t.Errorf("got len=%d, want %d", len(got), cap_)
	}
}

// TestReadSSEEvent_CapDisabled_Unbounded: maxBytes <= 0 disables the
// cap entirely (benchmarks / fixtures that pump megabytes through).
// 2 MiB single line completes without error.
func TestReadSSEEvent_CapDisabled_Unbounded(t *testing.T) {
	payload := "data: " + strings.Repeat("y", 2*1024*1024) + "\n\n"
	reader := bufio.NewReader(strings.NewReader(payload))

	got, err := readSSEEvent(reader, 0)
	if err != nil {
		t.Fatalf("cap disabled should not error; got %v", err)
	}
	if len(got) != len(payload) {
		t.Errorf("got len=%d, want %d", len(got), len(payload))
	}
}

// TestReadSSEEvent_LargeLineWithinCap: a single line larger than the
// bufio internal buffer (default 4096) but under the cap must succeed.
// Pins the ReadSlice + ErrBufferFull stitching logic — without that,
// the function would mis-trigger boundary detection on partial reads.
func TestReadSSEEvent_LargeLineWithinCap(t *testing.T) {
	const cap_ = 64 * 1024
	// 50 KiB single data line — bigger than default bufio buffer (4 KiB),
	// well under the 64 KiB cap.
	payload := "data: " + strings.Repeat("z", 50*1024) + "\n\n"
	reader := bufio.NewReader(strings.NewReader(payload))

	got, err := readSSEEvent(reader, cap_)
	if err != nil {
		t.Fatalf("legit large line within cap must pass; got %v", err)
	}
	if len(got) != len(payload) {
		t.Errorf("got len=%d, want %d", len(got), len(payload))
	}
}

// TestReadSSEEvent_OversizeMidStream_FirstEventOK_SecondTripped:
// realistic attack — first event is normal-sized, second event is
// oversize. Reader must successfully return the first event and only
// trip the cap on the second read. Confirms the cumulative buf resets
// between calls (each call creates a fresh bytes.Buffer).
func TestReadSSEEvent_OversizeMidStream_FirstEventOK_SecondTripped(t *testing.T) {
	const cap_ = 1024
	var b bytes.Buffer
	b.WriteString("data: small\n\n")
	b.WriteString("data: " + strings.Repeat("Q", 4096) + "\n\n")
	reader := bufio.NewReader(&b)

	// First read: small event must succeed.
	got, err := readSSEEvent(reader, cap_)
	if err != nil {
		t.Fatalf("first event must succeed; got %v", err)
	}
	if string(got) != "data: small\n\n" {
		t.Fatalf("first event content wrong: %q", got)
	}

	// Second read: oversize → sentinel.
	_, err = readSSEEvent(reader, cap_)
	if !errors.Is(err, ErrSSEEventOversize) {
		t.Fatalf("second (oversize) event must trip ErrSSEEventOversize; got %v", err)
	}
}

// TestReadSSEEvent_EOFWithPartialEvent_PreservesPriorBehavior: an
// upstream that closes mid-event (no trailing blank line) used to
// return the partial bytes; preserve that across the ReadBytes →
// ReadSlice refactor. EOF with non-empty buf returns the partial event.
func TestReadSSEEvent_EOFWithPartialEvent_PreservesPriorBehavior(t *testing.T) {
	reader := bufio.NewReader(strings.NewReader("data: partial-no-trailing-blank"))
	got, err := readSSEEvent(reader, 0)
	// First call returns the buffered partial.
	if err != nil {
		t.Fatalf("partial event read should return data on EOF, got err=%v", err)
	}
	if string(got) != "data: partial-no-trailing-blank" {
		t.Errorf("unexpected partial event: %q", got)
	}
	// Second call: clean EOF.
	_, err = readSSEEvent(reader, 0)
	if err != io.EOF {
		t.Errorf("second read must return io.EOF, got %v", err)
	}
}

// TestSSEMaxEventBytes_Default verifies the default-config knob lands
// at the documented 4 MiB. If a future tuning PR moves the default, the
// doc comment in TransportOptions / known-issues-2026-05-26.md need to
// follow — this test is the audit anchor.
func TestSSEMaxEventBytes_Default(t *testing.T) {
	got := normalizeTransportOptions(TransportOptions{}).SSEMaxEventBytes
	const want = 4 * 1024 * 1024 // 4 MiB
	if got != want {
		t.Fatalf("default SSEMaxEventBytes: got %d, want %d (update the doc / known-issues if intentional)", got, want)
	}
}

// TestSSEMaxEventBytes_NegativeDisables: explicit opt-out for
// benchmarks. Negative input normalizes to 0 → readSSEEvent treats 0
// as "disabled".
func TestSSEMaxEventBytes_NegativeDisables(t *testing.T) {
	got := normalizeTransportOptions(TransportOptions{SSEMaxEventBytes: -1}).SSEMaxEventBytes
	if got != 0 {
		t.Fatalf("negative SSEMaxEventBytes must normalize to 0 (disabled); got %d", got)
	}
}
