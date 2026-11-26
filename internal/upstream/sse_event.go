package upstream

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const default429Cooldown = 60 * time.Second

// ErrSSEEventOversize signals that one logical SSE event block exceeded the
// configured maxBytes cap. Upstream code (sse_transport.go) translates this
// into a 502 with disconnect=upstream_oversize_frame so the gateway tears
// the stream down before unbounded buffer growth OOMs the process.
//
// 2026-05-26 #46: the prior implementation used bufio.Reader.ReadBytes('\n')
// which grows the returned slice unboundedly; a single 100 MB line with no
// '\n' (malicious or malformed upstream) would balloon a per-request buffer
// and tip the gateway over. The new code reads via ReadSlice (capped to the
// bufio internal buffer per call) and checks the cumulative event size
// after every chunk.
var ErrSSEEventOversize = errors.New("sse event exceeded maxBytes")

// readSSEEvent reads one logical SSE event block, including the trailing
// blank line. Returns io.EOF only when no event data was read.
// Returns ErrSSEEventOversize when the cumulative event size would exceed
// maxBytes; the caller MUST treat this as a fatal stream-level error and
// tear the connection down.
//
// maxBytes <= 0 disables the cap (NOT recommended outside benchmarks /
// tests that need to exercise the cap-disabled path).
func readSSEEvent(r *bufio.Reader, maxBytes int) ([]byte, error) {
	var buf bytes.Buffer

	for {
		// ReadSlice returns the underlying bufio buffer (zero-alloc on the
		// happy path) and surfaces bufio.ErrBufferFull when a single
		// physical line exceeds the bufio buffer. We stitch the partial
		// reads back together via buf so legitimate large lines work, but
		// the explicit size check below stops cumulative growth before
		// unbounded heap pressure.
		line, err := r.ReadSlice('\n')
		if len(line) > 0 {
			if maxBytes > 0 && buf.Len()+len(line) > maxBytes {
				return nil, ErrSSEEventOversize
			}
			buf.Write(line)
			// Event boundary only when this WAS a complete line (no
			// ErrBufferFull); a partial line is not a boundary line by
			// definition (no trailing '\n' yet).
			if err == nil && isSSEEventBoundary(line) {
				return buf.Bytes(), nil
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			// Partial line; keep reading. Cap is enforced cumulatively
			// via buf.Len() check above, so even a 100 MB no-'\n' line
			// can't survive past maxBytes.
			continue
		}
		if err != nil {
			if err == io.EOF && buf.Len() > 0 {
				return buf.Bytes(), nil
			}
			return nil, err
		}
	}
}

func isSSEEventBoundary(line []byte) bool {
	trimmed := bytes.TrimRight(line, "\r\n")
	return len(trimmed) == 0
}

// extractSSEDataPayload joins all data lines in a single SSE event per the SSE spec.
// Multiple data lines are joined with "\n".
func extractSSEDataPayload(event []byte) ([]byte, bool) {
	lines := bytes.Split(event, []byte("\n"))
	var payload bytes.Buffer
	found := false

	for _, rawLine := range lines {
		line := bytes.TrimRight(rawLine, "\r")
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		data := line[len("data:"):]
		if len(data) > 0 && data[0] == ' ' {
			data = data[1:]
		}
		if found {
			payload.WriteByte('\n')
		}
		payload.Write(data)
		found = true
	}

	if !found {
		return nil, false
	}
	return payload.Bytes(), true
}

func extractRetryAfterMs(headers http.Header) int64 {
	value := strings.TrimSpace(headers.Get("Retry-After"))
	if value == "" {
		return 0
	}
	if secs, err := strconv.ParseFloat(value, 64); err == nil && secs > 0 {
		return int64(secs * 1000)
	}
	if ts, err := http.ParseTime(value); err == nil {
		ms := time.Until(ts).Milliseconds()
		if ms > 0 {
			return ms
		}
	}
	return 0
}

func CooldownFromRetryAfterMs(retryAfterMs int64) time.Duration {
	return CooldownFromRetryAfterMsOr(retryAfterMs, default429Cooldown)
}

// CooldownFromRetryAfterMsOr is CooldownFromRetryAfterMs with a caller-chosen
// fallback. The upstream Retry-After always wins; fallback only applies when
// the 429 carried none (e.g. Tencent ADP). fallback <= 0 means the built-in
// default.
func CooldownFromRetryAfterMsOr(retryAfterMs int64, fallback time.Duration) time.Duration {
	if retryAfterMs > 0 {
		return time.Duration(retryAfterMs) * time.Millisecond
	}
	if fallback <= 0 {
		return default429Cooldown
	}
	return fallback
}
