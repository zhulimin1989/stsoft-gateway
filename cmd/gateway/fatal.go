package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"
)

// fatalStderr is the writer used by fatalWithFields for the
// pipeline-bypassing direct write. Package-level var (not os.Stderr inlined)
// so tests can capture the output without spawning a subprocess; the
// subprocess test in fatal_test.go covers the real os.Exit path end-to-end.
var fatalStderr io.Writer = os.Stderr

// fatalExit is the process-exit hook used by fatalWithFields. Same rationale
// as fatalStderr: testable in-process while the subprocess test still covers
// the real os.Exit(1) behavior.
var fatalExit = os.Exit

// fatalWithFields logs an error with structured fields then exits 1.
//
// Double-writes to BOTH the configured slog handler AND directly to the
// fatalStderr writer (bypassing diode / zap async pipeline) so the fatal
// reason never gets lost to a ring buffer drop or zap sampler suppression
// when os.Exit short-circuits deferred Sync.
//
// Why double-write:
//   - slog.Error(msg, fields...) keeps the fatal record in the same JSON
//     stream as the rest of the gateway log line (CloudWatch filters keep
//     working) — but the diode is a lock-free ring buffer that drops on
//     saturation and the zap Sampler can suppress repeated lines; either
//     hazard can silently eat a fatal record when the process is about to
//     exit and the buffer hasn't drained.
//   - Direct stderr write of the same JSON record survives os.Exit
//     unconditionally — the bytes are gone before the syscall returns.
//
// fields follow slog conventions (key1, value1, key2, value2, ...). An odd
// trailing key without a value is emitted with a null JSON value (so
// programmer error is still visible, never silently dropped).
func fatalWithFields(msg string, fields ...any) {
	// 1. Normal slog pipeline (zap + diode). Best-effort; may be lost.
	slog.Error(msg, fields...)

	// 2. Direct stderr write. Same JSON shape as parse.go::fatal so log
	//    aggregators can apply one filter to both paths.
	rec := map[string]any{
		"level":   "fatal",
		"time":    time.Now().UTC().Format(time.RFC3339Nano),
		"msg":     msg,
		"service": "gateway",
	}
	if f := fieldsToMap(fields); len(f) > 0 {
		rec["fields"] = f
	}
	b, err := json.Marshal(rec)
	if err != nil {
		// Fallback to a hand-crafted line so we never lose the fatal
		// signal entirely. json.Marshal failing on a map of primitives
		// is effectively impossible, but the cost of being defensive
		// here is one printf.
		fmt.Fprintf(fatalStderr, "{\"level\":\"fatal\",\"msg\":%q,\"service\":\"gateway\",\"marshal_err\":%q}\n", msg, err.Error())
	} else {
		fmt.Fprintln(fatalStderr, string(b))
	}

	// 3. Exit. fatalExit is overridable in-process; the subprocess test
	//    still exercises the real os.Exit(1).
	fatalExit(1)
}

// fieldsToMap converts a slog-style (key, value) sequence into a flat map.
// Non-string keys are stringified via fmt.Sprintf so a programmer mistake
// doesn't panic the fatal path. Odd-length input drops the last item to a
// null value entry rather than silently truncating.
func fieldsToMap(fields []any) map[string]any {
	if len(fields) == 0 {
		return nil
	}
	out := make(map[string]any, len(fields)/2)
	for i := 0; i < len(fields); i += 2 {
		var key string
		switch k := fields[i].(type) {
		case string:
			key = k
		default:
			key = fmt.Sprintf("%v", fields[i])
		}
		var val any
		if i+1 < len(fields) {
			val = fields[i+1]
			// errors don't marshal to anything useful via the default
			// encoder — turn them into strings so the fatal log shows
			// the actual message instead of "{}".
			if e, ok := val.(error); ok {
				val = e.Error()
			}
		}
		out[key] = val
	}
	return out
}
