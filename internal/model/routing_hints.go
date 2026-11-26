package model

// RoutingHints carries the minimal request information needed for routing,
// rate limiting, and observability — derived without performing a full decode
// into StandardRequest. Populated at ingress and read by routing, rate
// limiting, and event emission.
//
// All fields are best-effort: an extractor that cannot determine HasVision
// from the raw body returns false rather than failing the request.
type RoutingHints struct {
	// Model is the requested logical model (e.g. "gpt-4o", "claude-3-5-sonnet").
	// For protocols that carry the model in the URL (Gemini), the URL value
	// is used.
	Model string

	// Stream signals that the client expects a server-sent-events response.
	Stream bool

	// MsgCount is the number of messages / contents in the request.
	MsgCount int

	// HasTools indicates that a tools / functionDeclarations array is present.
	HasTools bool

	// HasVision indicates that any message contains an image-shaped content
	// block.
	HasVision bool

	// PreviousResponseID, when non-empty, is the OpenAI Responses
	// previous_response_id sent by the client. Routing.Planner uses it to
	// collapse the plan list to the upstream deployment that served the prior
	// turn (session affinity), avoiding upstream invalid_encrypted_content.
	// task #103.
	PreviousResponseID string

	// DegradeTarget is set by the unified policy gate when a quota policy with
	// enforcement_mode=degrade matches the request. Routing.Planner /
	// Dispatcher consume this to swap the upstream model or route group, per
	// design §7.4 (degrade evaluator output).
	DegradeTarget string

	// BuiltinTools lists Responses API non-function tool types the client
	// included in the request — web_search / web_search_preview / custom /
	// code_interpreter / file_search etc. Decoder records the fact that
	// these were present; it does NOT decide whether they're forwarded.
	// Set once at decode time, read-only afterward.
	//
	// Order: first-seen, deduped. Empty when only function tools (or no
	// tools at all) were present.
	BuiltinTools []string

	// DroppedBuiltinTools is filled by the convert layer (or dispatch
	// when it confirms Compatible path) once a non-function tool is
	// actually dropped en route to the upstream. Distinct from
	// BuiltinTools so observability can tell apart:
	//   - "client asked for X" (BuiltinTools, factual)
	//   - "we actually couldn't deliver Y" (DroppedBuiltinTools, action)
	//
	// Native passthrough (api_type=openai_responses) keeps this empty
	// because the byte-level forwarder doesn't drop anything; Compatible
	// adapters (Chat / Anthropic / Gemini) populate it at convert time
	// alongside a fact-based slog.Warn.
	//
	// Response headers / events read this field, NOT BuiltinTools, so
	// the X-Gateway-Dropped-Tools header reflects truth not prediction.
	DroppedBuiltinTools []string
}
