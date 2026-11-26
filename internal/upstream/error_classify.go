package upstream

import (
	"errors"
	"net"
	"strings"
	"syscall"
)

// IsConnectionPhaseError returns true ONLY when the error proves the
// HTTP request body was never sent to the upstream — i.e. the failure
// happened during DNS lookup, TCP dial, TLS handshake, or any other
// pre-write phase. Used by transport classification to decide whether
// cross-provider retry is idempotency-safe.
//
// Why: LLM completion endpoints have no protocol-level idempotency-key
// support (OpenAI's idempotency-key is RPC-shaped, not honoured by
// /v1/chat/completions). Once the request body is on the wire, the
// upstream MAY have already started generating + decremented its own
// quota — retrying the same request to a DIFFERENT provider then
// double-executes (and double-bills) the customer. The conservative
// safety contract is: only retry across providers when we can PROVE
// the body wasn't sent.
//
// Conservative semantics: any unrecognised error returns false (i.e.
// the caller should mark NoRetry). Adding new "definitely safe to
// retry" patterns to this helper is the only way to expand the
// retry surface — default-deny.
//
// #48 2026-05-26.
func IsConnectionPhaseError(err error) bool {
	if err == nil {
		return false
	}
	// Typed: net.DNSError — name resolution failed, no connection
	// attempted.
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	// Typed: net.OpError with Op="dial" — TCP/TLS dial phase
	// (includes TLS handshake under crypto/tls). Op="read"/"write"/
	// "close" indicate the connection was established and bytes
	// flowed both ways → unsafe.
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		switch opErr.Op {
		case "dial":
			return true
		case "read", "write", "close":
			return false
		}
	}
	// Syscall-level: ECONNREFUSED means no TCP handshake completed.
	// Cross-platform via the syscall normalizer.
	if errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	// String fallbacks for errors that aren't typed at the Go layer
	// (e.g. wrapped TLS errors before HandshakeError became public).
	// Strictly limited — every entry here must describe a phase
	// before any HTTP request bytes hit the wire.
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "no such host"):
		return true
	case strings.Contains(msg, "connection refused"):
		return true
	case strings.Contains(msg, "tls: handshake failure"),
		strings.Contains(msg, "tls: bad certificate"),
		strings.HasPrefix(msg, "x509:"),
		strings.Contains(msg, ": x509:"):
		return true
	}
	// Everything else: timeouts (could fire mid-write), EOF
	// (connection lost AFTER request sent), connection reset
	// (during or after request), context cancelled (when in Do?),
	// HTTP/2-specific stream errors (transport already wrote
	// frames). All ambiguous → caller marks NoRetry.
	return false
}
