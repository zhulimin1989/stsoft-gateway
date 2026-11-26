package upstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
	"time"
)

// 2026-05-26 #48: IsConnectionPhaseError is the safety predicate for
// cross-provider retry. These tests pin both sides — what counts as
// "definitely body never sent" (safe to retry elsewhere) and what
// does NOT (unsafe, must be NoRetry on the UpstreamResult). The
// pre-fix transport.go behaviour treated ALL network errors as
// retryable, double-executing the request when the body had been
// fully flushed and only the response was lost.

func TestIsConnectionPhaseError_SafeToRetry(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{
			"DNSError",
			&net.DNSError{Err: "no such host", Name: "missing.example", IsNotFound: true},
		},
		{
			"OpError_dial",
			&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
		},
		{
			"OpError_dial_with_DNSError_inner",
			&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host"}},
		},
		{
			"ECONNREFUSED_unwrapped",
			fmt.Errorf("wrap: %w", syscall.ECONNREFUSED),
		},
		{
			"no_such_host_via_string",
			errors.New("Post \"http://missing/v1\": dial tcp: lookup missing: no such host"),
		},
		{
			"tls_handshake_failure_via_string",
			errors.New("remote error: tls: handshake failure"),
		},
		{
			"x509_via_string",
			errors.New("x509: certificate signed by unknown authority"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !IsConnectionPhaseError(tc.err) {
				t.Errorf("must classify as connection-phase (safe to retry); got false for %v", tc.err)
			}
		})
	}
}

func TestIsConnectionPhaseError_UnsafeRequiresNoRetry(t *testing.T) {
	// All these errors MAY occur AFTER the request body was at least
	// partially flushed to the upstream. Conservative: classify as
	// non-connection-phase → caller marks NoRetry → executor won't
	// fall back to a different provider.
	cases := []struct {
		name string
		err  error
	}{
		{"nil_error", nil},
		{"plain_EOF", io.EOF},
		{
			"connection_reset_via_OpError_read",
			&net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")},
		},
		{
			"write_error_after_partial_body",
			&net.OpError{Op: "write", Net: "tcp", Err: errors.New("broken pipe")},
		},
		{
			"context_deadline_exceeded",
			context.DeadlineExceeded,
		},
		{
			"http2_stream_error_string",
			errors.New("http2: stream closed"),
		},
		{
			"generic_unwrapped_error",
			errors.New("something went wrong"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if IsConnectionPhaseError(tc.err) {
				t.Errorf("must classify as NOT connection-phase (unsafe → NoRetry); got true for %v", tc.err)
			}
		})
	}
}

// Boundary: a net.OpError with Op="dial" wrapping a TIMEOUT must still
// count as connection-phase. Dial timeouts happen before any HTTP
// bytes are written.
func TestIsConnectionPhaseError_DialTimeout_Safe(t *testing.T) {
	dialTimeout := &net.OpError{
		Op:  "dial",
		Net: "tcp",
		Err: &timeoutError{},
	}
	if !IsConnectionPhaseError(dialTimeout) {
		t.Fatal("dial-phase timeout must classify as connection-phase (no body sent)")
	}
}

// Boundary: a net.OpError with Op="read" (i.e. response read after
// request was sent) must NOT be classified as connection-phase even
// if it carries a timeout. The body was already on the wire.
func TestIsConnectionPhaseError_ReadTimeout_Unsafe(t *testing.T) {
	readTimeout := &net.OpError{
		Op:  "read",
		Net: "tcp",
		Err: &timeoutError{},
	}
	if IsConnectionPhaseError(readTimeout) {
		t.Fatal("read-phase timeout means body was sent — must NOT classify as safe-to-retry")
	}
}

// timeoutError implements net.Error.Timeout() == true so OpError
// thinks it's a timeout. Used to construct synthetic typed errors
// without spinning up a real network stack.
type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

// Sanity: time.Duration usage to silence "unused import" if we
// ever switch implementations.
var _ = time.Second
