package model

// RequestFeatures are lightweight, decoder-extracted request signals consumed
// by the binding resolver (docs/2026-05-27-binding-based-routing-redesign.md
// §7.2). They MUST stay small flags — never hold raw request-body objects —
// so they are cheap to copy onto an AttemptPlan and safe to log in a
// DecisionTrace.
//
// PR3.1: type defined, fields added to RequestContext. Decoders populate it
// in PR3.3; the binding resolver reads it in a later PR. Until then it is
// shadow data with no effect on dispatch.
type RequestFeatures struct {
	// Stream is true when the client requested a streaming response.
	Stream bool
	// HasTools is true when the request declares tools / functions.
	HasTools bool
	// HasVision is true when the request carries image input.
	HasVision bool
	// Reasoning is true when the request asks for reasoning / thinking
	// (reasoning_effort, thinking budget, etc.).
	Reasoning bool
	// JSONMode is true when the request asks for structured / JSON output.
	JSONMode bool
	// ResponsesStateful is true when a /v1/responses request carries true
	// stateful fields (previous_response_id / store / truncation). Used to
	// force a native Responses binding instead of compatible synthesis.
	ResponsesStateful bool
}
