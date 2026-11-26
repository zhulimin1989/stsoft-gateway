package model

// ErrorClass categorizes a single upstream attempt's failure mode.
//
// Drives the fallback strategy matrix: each ErrorClass maps to a row in the
// (error_class × allowed_next_dimension) table — see
// docs/2026-05-15-fallback-strategy-matrix-design.md §4.1.
//
// Distinct from ExitReason: ErrorClass is the per-attempt decision input
// (consumed by executor / fallback matrix); ExitReason is the per-request
// audit/analytics output (consumed by control-server SQL aggregation).
// See exit_reason.go and design doc §3.4 for the relationship.
//
// M1 (this commit): pure data model + classify function. The legacy
// UpstreamResult.ShouldFallback bool is now a thin wrapper over
// ClassifyError so behavior is byte-identical until M2 swaps in the
// matrix-driven path.
type ErrorClass string

const (
	// ErrClassNone is the success / no-failure sentinel. Returned when
	// UpstreamResult.Success == true.
	ErrClassNone ErrorClass = ""

	// ErrClassTerminalClient covers genuine 4xx client errors (400 / 422
	// — malformed payload, schema mismatch). Retrying won't change the
	// outcome; the caller's request is broken.
	ErrClassTerminalClient ErrorClass = "terminal_client"

	// ErrClassTerminalContent covers content-policy / safety blocks
	// from upstream (400 + content_policy / safety keyword). A different
	// provider may have different policies but the fallback design
	// chooses not to cycle through providers hoping for a permissive one.
	ErrClassTerminalContent ErrorClass = "terminal_content"

	// ErrClassTerminalBudget is reserved for the case where pre-dispatch
	// budget checks fired and reserved quota cannot be retried elsewhere.
	// Not currently emitted by ClassifyError (admission rejection happens
	// upstream of the executor); kept here so the taxonomy stays complete
	// for exit_reason derivation.
	ErrClassTerminalBudget ErrorClass = "terminal_budget"

	// ErrClassTransientServer covers upstream 5xx (500 / 502 / 503 / 504)
	// — likely temporary. The matrix allows retrying same key once, then
	// escalating to other keys / accounts / providers.
	ErrClassTransientServer ErrorClass = "transient_server"

	// ErrClassTransientNetwork covers TLS / DNS / connection errors and
	// pre-headers timeouts. Same retry posture as TransientServer.
	ErrClassTransientNetwork ErrorClass = "transient_network"

	// ErrClassRateLimitKey is the 429 case scoped to a single upstream
	// key (typical OpenAI per-key TPM). Retry with a different key is
	// productive.
	ErrClassRateLimitKey ErrorClass = "rate_limit_key"

	// ErrClassRateLimitProvider is the 429 case where the whole provider
	// reports quota / global TPM exhaustion — or an org/account-scoped
	// throttle (the two were folded together in PR-22AU+AW+AY since no
	// per-account fallback layer exists). Skip the provider entirely.
	ErrClassRateLimitProvider ErrorClass = "rate_limit_provider"

	// ErrClassAuthInvalidKey covers 401 / 403 — this key can't proceed,
	// for any reason: revoked, geo-blocked, billing failure, org disabled.
	// All of those used to fork into a separate AuthAccountDisabled class
	// (PR-22AU+AW+AY removed it). Try another key for the same logical
	// model on this or another provider.
	ErrClassAuthInvalidKey ErrorClass = "auth_invalid_key"

	// ErrClassContextExceeded covers the upstream-reported "your context
	// is too long" failure. Fallback target should be a model with a
	// longer context window, not the same model on a different provider.
	ErrClassContextExceeded ErrorClass = "context_exceeded"

	// ErrClassModelUnavailable covers 404 / "model_not_found" — this
	// model isn't reachable via this provider. Try another provider for
	// the same logical model, or fall back to an equivalent model.
	ErrClassModelUnavailable ErrorClass = "model_unavailable"

	// ErrClassStreamMidAbort covers any failure that occurs after the
	// gateway has started writing SSE chunks to the client. Cannot be
	// retried — bytes are already on the wire. The matrix forces this
	// to a terminal exit regardless of HTTP status.
	ErrClassStreamMidAbort ErrorClass = "stream_mid_abort"
)

// IsTerminal reports whether the class should NOT trigger any fallback
// (vs. a transient class where some next-hop dimension is allowed).
// Convenience for callers that don't yet need the full matrix; equivalent
// to checking the matrix row's "all ✗" condition.
func (c ErrorClass) IsTerminal() bool {
	switch c {
	case ErrClassNone,
		ErrClassTerminalClient,
		ErrClassTerminalContent,
		ErrClassTerminalBudget,
		ErrClassStreamMidAbort:
		return true
	}
	return false
}
