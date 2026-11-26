package providerprofile

// Profile declares transport-facing provider wiring. It intentionally stays
// narrower than binding capability contracts: those drive routing policy,
// while Profile answers "which adapter bundle should transport/responder use
// for this provider?".
type Profile struct {
	ID string
	// UpstreamProtocol is the semantic wire protocol spoken by the provider,
	// e.g. "openai", "anthropic", "gemini", "glm".
	UpstreamProtocol string
	// AdapterBundle selects the request/response adapter bundle used for this
	// provider. Empty means "same as UpstreamProtocol".
	AdapterBundle string
	// DefaultAuthType / DefaultAPIVersion are transport-facing defaults kept
	// here so future wiring can move provider-specific defaults out of cmd/.
	DefaultAuthType   string
	DefaultAPIVersion string
	// OutboundPathPrefix is the api_type-specific upstream URL path root
	// (everything before the verb segment like "/chat/completions").
	// Lets a single provider serve multiple bindings that live at distinct
	// upstream paths — e.g. Zhipu glm at "/api/paas/v4" vs glm_coding at
	// "/api/coding/paas/v4". Empty means the adapter uses its own legacy
	// hardcoded path (back-compat for single-binding providers and the
	// probe path that bypasses the planner). #69 2026-05-27.
	OutboundPathPrefix string
}

func (p Profile) BundleKey() string {
	if p.AdapterBundle != "" {
		return p.AdapterBundle
	}
	return p.UpstreamProtocol
}
