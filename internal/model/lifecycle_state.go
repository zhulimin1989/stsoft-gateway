package model

// LifecycleState marks where in the 8-state request lifecycle the request
// currently sits. Set by the various pipeline stages (ingress / auth /
// planner / executor / sse_transport / finalizer) at transition points.
//
// Design ref: docs/2026-05-15-stream-lifecycle-and-exit-reason-design.md §2.
//
// M1 (this commit): defines the constants and a sentinel field on
// RequestContext. The actual transition setter calls are M2 — for now
// the field is just available for finalize-time DeriveExitReason logic
// that prefers a populated value but falls back to the legacy 4-field
// derivation when LifecycleState is empty.
type LifecycleState string

const (
	// LifecycleCreated — HTTP request parsed; no decisions made yet.
	LifecycleCreated LifecycleState = "created"

	// LifecyclePreAuthGated — IP / abuse / pre-auth rate / platform
	// limiter passed.
	LifecyclePreAuthGated LifecycleState = "pre_auth_gated"

	// LifecycleAuthed — KeyMeta resolved, RoutePolicy merged, all auth
	// chain checkers passed.
	LifecycleAuthed LifecycleState = "authed"

	// LifecycleRouted — Planner produced a non-empty attempt plan list.
	LifecycleRouted LifecycleState = "routed"

	// LifecycleProbing — Currently establishing TCP / TLS / sending
	// request body for an attempt. No client bytes written.
	LifecycleProbing LifecycleState = "probing"

	// LifecycleUpstreamHeadersIn — Received 200 OK headers from upstream.
	// Still no client bytes written; cross-provider fallback remains
	// possible.
	LifecycleUpstreamHeadersIn LifecycleState = "upstream_headers_in"

	// LifecycleClientHeadersSent — WriteHeader called on the response.
	// Status line + initial headers committed; client has at minimum a
	// status code.
	LifecycleClientHeadersSent LifecycleState = "client_headers_sent"

	// LifecycleStreamingBody — At least one SSE chunk / response byte
	// already written to the client. Mid-stream failure is irrecoverable
	// (StreamMidAbort).
	LifecycleStreamingBody LifecycleState = "streaming_body"

	// LifecycleTerminated — Terminal state. The exit_reason field carries
	// the categorical reason. Set by finalizer.
	LifecycleTerminated LifecycleState = "terminated"
)

// lifecycleOrder maps a state to its position in the forward progression.
// Used by SetLifecycleState (M2) to reject backward transitions; in M1
// callers may set states directly without validation.
var lifecycleOrder = map[LifecycleState]int{
	LifecycleCreated:           0,
	LifecyclePreAuthGated:      1,
	LifecycleAuthed:            2,
	LifecycleRouted:            3,
	LifecycleProbing:           4,
	LifecycleUpstreamHeadersIn: 5,
	LifecycleClientHeadersSent: 6,
	LifecycleStreamingBody:     7,
	LifecycleTerminated:        8,
}

// At reports whether the request has progressed to at least `target`.
// Empty current state is treated as Created (order 0) so old code paths
// that never set the field don't crash callers.
//
// Intended consumer: fallback matrix and observability — they ask
// "are we past the point where client bytes have been sent?" without
// caring about the exact intermediate state.
func (s LifecycleState) At(target LifecycleState) bool {
	cur, ok := lifecycleOrder[s]
	if !ok {
		cur = 0
	}
	tgt, ok := lifecycleOrder[target]
	if !ok {
		return false
	}
	return cur >= tgt
}
