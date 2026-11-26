// Package fieldpolicy is the central per-provider, per-field forwarding-policy
// registry consulted by the convert layer (StandardRequest → upstream body)
// and the ingress decoder (rc.RequiresUpstreamBodyRewrite computation).
//
// # Why this package
//
// Historically, "does field X get forwarded to provider Y?" answers were
// scattered across convert/openai.go, convert/anthropic.go, convert/gemini.go,
// upstream/adapter_*.go, and ingress/decoder.go. The same field could be
// stripped in one converter, adapted in another, and used as a fast-path
// bailout signal in yet a third — with each decision documented (or not)
// inline.
//
// This package consolidates those decisions into one explicit data structure
// so:
//
//   - new provider integration only adds a row to the registry; convert code
//     is provider-agnostic
//   - new fields only add a column; we don't sprinkle if-stmts in N files
//   - the ingress decoder can ask "would this field cause a rewrite for the
//     chosen provider?" — a real question, not a substring scan
//   - PRs that change forwarding semantics are reviewable by diffing one file
//
// # Policy semantics
//
// Each (provider, field) pair maps to one of five policies:
//
//   - Preserve  — emit the field verbatim to upstream
//   - Adapt     — convert layer reshapes / renames to a provider-native
//                 equivalent (e.g., StandardRequest.MaxTokens →
//                 OpenAI max_completion_tokens; reasoning struct →
//                 reasoning_effort)
//   - Drop      — silently strip from upstream payload (user's field is
//                 ignored). Default for cross-protocol fields that have no
//                 equivalent on the target provider.
//   - Reject    — return 400 to the client. Used when a field is sensitive
//                 enough that silent dropping would mask user intent (e.g.,
//                 a strict gateway profile rejecting tool_choice on
//                 providers without function calling).
//   - Downgrade — fall back to a less-capable equivalent (e.g., a stateful
//                 Responses field downgraded to stateless behavior).
//
// # Current state
//
// V1 only encodes the policies — convert layer still ships with its own
// hard-coded behavior. Future work migrates each converter to consult
// PolicyFor(provider, field) instead of inline if-stmts, at which point
// this registry becomes the single source of truth.
package fieldpolicy

// Policy is the per-field forwarding decision.
type Policy int

const (
	// Preserve forwards the user-supplied field to upstream as-is.
	Preserve Policy = iota
	// Adapt reshapes the field into a provider-native equivalent.
	Adapt
	// Drop silently strips the field before forwarding.
	Drop
	// Reject fails the request at the gateway with 400 Bad Request.
	Reject
	// Downgrade replaces the field with a less-capable equivalent.
	Downgrade
)

func (p Policy) String() string {
	switch p {
	case Preserve:
		return "preserve"
	case Adapt:
		return "adapt"
	case Drop:
		return "drop"
	case Reject:
		return "reject"
	case Downgrade:
		return "downgrade"
	default:
		return "unknown"
	}
}

// Field is the stable identifier for a known StandardRequest / Responses
// field that has cross-provider policy implications. New fields added to
// StandardRequest do NOT automatically have a policy — registering them
// here is the integration point.
type Field string

const (
	// FieldMetadata — user-supplied freeform key/value labels (OpenAI's
	// `metadata` field shape). Today stripped by every provider; future
	// policy may forward to OpenAI natively.
	FieldMetadata Field = "metadata"

	// FieldTags — user-supplied freeform string labels. No provider has a
	// native equivalent; stripped today.
	FieldTags Field = "tags"

	// FieldReasoning — the unified Reasoning struct (effort+budget).
	// OpenAI Adapt → `reasoning_effort`; Anthropic Adapt → `thinking`;
	// Gemini Adapt → `thinking_budget`. Drop on providers without native
	// reasoning support.
	FieldReasoning Field = "reasoning"

	// FieldResponsesStateful — server-managed conversation state of the
	// OpenAI Responses API (response_id beyond trivial echo, tool-state
	// continuation). Today Downgrade everywhere — we run in compatible
	// mode (see model.ResponsesModeCompatible). Future Native passthrough
	// switches this to Preserve.
	FieldResponsesStateful Field = "responses_stateful"

	// FieldGeminiNativeTools — Gemini built-in tools (googleSearchRetrieval,
	// codeExecution, etc.). Preserve on Gemini; Drop elsewhere.
	FieldGeminiNativeTools Field = "gemini_native_tools"

	// FieldSafetySettings — Gemini safety threshold list.
	// Preserve on Gemini; Drop elsewhere.
	FieldSafetySettings Field = "safety_settings"

	// FieldTopK — Anthropic / Gemini integer top-k sampling.
	// Preserve on Anthropic+Gemini; Drop on OpenAI (no equivalent).
	FieldTopK Field = "top_k"

	// FieldThinking — Anthropic-native `thinking` opt-in.
	// Preserve on Anthropic; Drop elsewhere.
	FieldThinking Field = "thinking"

	// FieldThinkingBudget — Gemini-native thinking budget int.
	// Preserve on Gemini; Drop elsewhere.
	FieldThinkingBudget Field = "thinking_budget"
)

// Provider is the canonical provider code (matches dataplane.ProviderInfo.Code).
type Provider string

const (
	ProviderOpenAI    Provider = "openai"
	ProviderAnthropic Provider = "anthropic"
	ProviderGemini    Provider = "gemini"
)

// defaultPolicy encodes the current production behavior. Each (Provider, Field)
// answers: "what happens when this field is in the incoming StandardRequest
// and the dispatch picks this provider?". Pre-existing convert code is the
// source of truth today; future migrations move logic out of convert/* and
// have those packages consult PolicyFor instead.
var defaultPolicy = map[Provider]map[Field]Policy{
	ProviderOpenAI: {
		FieldMetadata:          Drop, // policy: don't surface user labels upstream
		FieldTags:              Drop, // OpenAI has no `tags` field shape
		FieldReasoning:         Adapt,
		FieldResponsesStateful: Downgrade, // compatible mode, see model.ResponsesMode*
		FieldGeminiNativeTools: Drop,
		FieldSafetySettings:    Drop,
		FieldTopK:              Drop,
		FieldThinking:          Drop,
		FieldThinkingBudget:    Drop,
	},
	ProviderAnthropic: {
		FieldMetadata:          Drop, // Anthropic accepts only {user_id: string}, shape mismatch
		FieldTags:              Drop,
		FieldReasoning:         Adapt,
		FieldResponsesStateful: Downgrade, // Anthropic has no Responses API
		FieldGeminiNativeTools: Drop,
		FieldSafetySettings:    Drop,
		FieldTopK:              Preserve,
		FieldThinking:          Preserve,
		FieldThinkingBudget:    Drop,
	},
	ProviderGemini: {
		FieldMetadata:          Drop, // Gemini doesn't have a metadata field
		FieldTags:              Drop,
		FieldReasoning:         Adapt,
		FieldResponsesStateful: Downgrade,
		FieldGeminiNativeTools: Preserve,
		FieldSafetySettings:    Preserve,
		FieldTopK:              Preserve,
		FieldThinking:          Drop,
		FieldThinkingBudget:    Preserve,
	},
}

// PolicyFor returns the forwarding policy for a given (provider, field).
// Unknown (provider, field) defaults to Drop — conservative: we'd rather
// silently lose an unknown field than ship it and discover at upstream
// rejection. Callers that need a strict mode can wrap and turn unknown
// lookups into Reject.
func PolicyFor(provider Provider, field Field) Policy {
	if m, ok := defaultPolicy[provider]; ok {
		if p, ok := m[field]; ok {
			return p
		}
	}
	return Drop
}

// AllFields lists every Field registered in this package. Useful for
// schema-contract tests and for the ingress decoder to compute
// rc.RequiresUpstreamBodyRewrite by checking all known fields.
func AllFields() []Field {
	return []Field{
		FieldMetadata,
		FieldTags,
		FieldReasoning,
		FieldResponsesStateful,
		FieldGeminiNativeTools,
		FieldSafetySettings,
		FieldTopK,
		FieldThinking,
		FieldThinkingBudget,
	}
}

// AllProviders lists every Provider registered. Same uses as AllFields.
func AllProviders() []Provider {
	return []Provider{
		ProviderOpenAI,
		ProviderAnthropic,
		ProviderGemini,
	}
}

// AnyProviderRewrites reports whether at least one known provider has a
// non-Preserve policy for the field. The ingress decoder calls this BEFORE
// provider selection (when it can't ask the provider-specific question) to
// compute rc.RequiresUpstreamBodyRewrite; if no provider would preserve the
// field, the zero-copy fast path is unsafe and we must rebuild the body.
//
// PR-22V: replaces the hand-rolled set of "fields that force a rewrite"
// previously hard-coded in ingress/decoder.go. New fields only need a
// PolicyFor row + an IsFieldSet case to participate.
func AnyProviderRewrites(field Field) bool {
	for _, p := range AllProviders() {
		if PolicyFor(p, field) != Preserve {
			return true
		}
	}
	return false
}
