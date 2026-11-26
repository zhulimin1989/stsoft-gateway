package convert

import "github.com/tokenplatform/gateway/internal/capabilityprofile"

// Options carries the parameters needed to convert a StandardRequest into a
// provider-specific JSON body. UpstreamModel is the model name to send to the
// upstream (after logical→upstream substitution). Other fields are
// provider-specific and may be ignored by converters that do not need them.
//
// Options is constructed per-call by the adapter layer; do NOT cache or share
// instances across requests. Carrying request-scoped values (UpstreamMaxOutput,
// future per-call hints) in a shared struct would re-introduce the LiteLLM
// #22249 cross-protocol state pollution bug.
type Options struct {
	// UpstreamModel is the provider-side model identifier.
	UpstreamModel string

	// UpstreamMaxOutput is the upstream model's advertised max_output_tokens,
	// sourced from ModelCatalog (via AttemptPlan.MaxOutput) by the adapter.
	// Currently consumed only by StandardToAnthropic as the per-model cap
	// when the client did not supply max_tokens — Anthropic's API requires
	// the field, so a value MUST be filled; using the model's own max here
	// avoids silently truncating long outputs at a hard-coded 4096.
	// Zero = unknown; converters fall back to their transitional constant.
	UpstreamMaxOutput int

	// RequestFieldDisposition is the binding-scoped request field policy after
	// protocol profile composition. OpenAI-compatible vendor extensions use it
	// to preserve fields such as MiniMax thinking/reasoning_split while the
	// default OpenAI path continues to drop non-OpenAI fields.
	RequestFieldDisposition map[string]string
	// RequestParamPolicy applies model/binding-scoped compatibility actions
	// such as omitting fixed Kimi sampling params in OpenAI-client mode.
	RequestParamPolicy map[string]capabilityprofile.RequestParamPolicy
	CompatibilityMode  *capabilityprofile.CompatibilityMode
}
