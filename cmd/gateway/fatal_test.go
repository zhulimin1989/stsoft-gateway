package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestFatalWithFields_DirectStderr verifies that the helper writes a JSON
// record to the direct-stderr writer containing both msg AND fields, even
// when the slog pipeline is the only other path. Runs in-process by
// swapping the fatalStderr / fatalExit hooks — the os.Exit path is covered
// by TestFatalWithFields_Subprocess below.
func TestFatalWithFields_DirectStderr(t *testing.T) {
	origStderr := fatalStderr
	origExit := fatalExit
	t.Cleanup(func() {
		fatalStderr = origStderr
		fatalExit = origExit
	})

	var buf bytes.Buffer
	fatalStderr = &buf
	exited := 0
	fatalExit = func(code int) { exited = code }

	fatalWithFields("redis load failed on startup",
		"error", errors.New("dial tcp: connection refused"),
		"hint", "redis unreachable",
		"attempts", 3,
	)

	if exited != 1 {
		t.Errorf("exit code: got %d, want 1", exited)
	}

	line := strings.TrimSpace(buf.String())
	if line == "" {
		t.Fatalf("no stderr output captured")
	}

	var rec map[string]any
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		t.Fatalf("stderr line is not valid JSON: %v\nline: %s", err, line)
	}

	if rec["level"] != "fatal" {
		t.Errorf("level: got %v, want fatal", rec["level"])
	}
	if rec["msg"] != "redis load failed on startup" {
		t.Errorf("msg: got %v", rec["msg"])
	}
	if rec["service"] != "gateway" {
		t.Errorf("service: got %v, want gateway", rec["service"])
	}

	fields, ok := rec["fields"].(map[string]any)
	if !ok {
		t.Fatalf("fields missing or wrong type: %#v", rec["fields"])
	}
	if fields["error"] != "dial tcp: connection refused" {
		t.Errorf("fields.error: got %v, want the error message string", fields["error"])
	}
	if fields["hint"] != "redis unreachable" {
		t.Errorf("fields.hint: got %v", fields["hint"])
	}
	// JSON numbers come back as float64.
	if got, want := fields["attempts"], float64(3); got != want {
		t.Errorf("fields.attempts: got %v, want %v", got, want)
	}
}

// TestFatalWithFields_Subprocess exercises the real os.Exit(1) path by
// re-running this test binary with FATAL_WITH_FIELDS_CHILD=1; the child
// invokes fatalWithFields for real, the parent asserts on exit code +
// captured stderr. This is the canonical Go pattern for testing functions
// that call os.Exit.
func TestFatalWithFields_Subprocess(t *testing.T) {
	if os.Getenv("FATAL_WITH_FIELDS_CHILD") == "1" {
		fatalWithFields("startup config load failed",
			"error", "redis: nil",
			"hint", "control-plane seed missing",
		)
		// Should never reach here — os.Exit(1) fired.
		os.Exit(0)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestFatalWithFields_Subprocess$", "-test.v")
	cmd.Env = append(os.Environ(), "FATAL_WITH_FIELDS_CHILD=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdout = io.Discard

	err := cmd.Run()
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("child did not exit with ExitError; err=%v stderr=%q", err, stderr.String())
	}
	if code := exitErr.ExitCode(); code != 1 {
		t.Errorf("child exit code: got %d, want 1", code)
	}

	out := stderr.String()
	if out == "" {
		t.Fatalf("child stderr was empty (fatal log lost)")
	}

	// Find the fatal JSON line — child also writes other things (test
	// framework PASS/FAIL banners go to stdout, but lifecycle warns may
	// land on stderr if the logger spins up). Scan lines for the one
	// shaped like a fatal record.
	var fatalLine string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "{") {
			continue
		}
		var rec map[string]any
		if json.Unmarshal([]byte(l), &rec) != nil {
			continue
		}
		if rec["level"] == "fatal" {
			fatalLine = l
			break
		}
	}
	if fatalLine == "" {
		t.Fatalf("no fatal JSON line in child stderr:\n%s", out)
	}

	var rec map[string]any
	if err := json.Unmarshal([]byte(fatalLine), &rec); err != nil {
		t.Fatalf("fatal line not JSON: %v\nline: %s", err, fatalLine)
	}
	if rec["msg"] != "startup config load failed" {
		t.Errorf("msg: got %v", rec["msg"])
	}
	fields, ok := rec["fields"].(map[string]any)
	if !ok {
		t.Fatalf("fields missing in child fatal line: %s", fatalLine)
	}
	if fields["error"] != "redis: nil" {
		t.Errorf("fields.error: got %v", fields["error"])
	}
	if fields["hint"] != "control-plane seed missing" {
		t.Errorf("fields.hint: got %v", fields["hint"])
	}
}
