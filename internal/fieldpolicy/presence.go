package fieldpolicy

import "github.com/tokenplatform/gateway/internal/model"

// IsFieldSet reports whether a StandardRequest carries a value for the
// given field. Used by the ingress decoder to compute
// rc.RequiresUpstreamBodyRewrite without provider knowledge: a request is
// "rewrite-required" iff at least one set field has a non-Preserve policy
// on some known provider (see AnyProviderRewrites).
//
// PR-22V: lives here (not in model/) so that adding a new tracked field
// is a single-file change — register it in PolicyFor + AllFields + here.
//
// Unknown fields (compile-time enums that haven't been wired) return
// false; the caller treats that as "no presence to flag" which matches
// the conservative default the registry already uses for PolicyFor.
func IsFieldSet(std *model.StandardRequest, field Field) bool {
	if std == nil {
		return false
	}
	switch field {
	case FieldMetadata:
		return len(std.Metadata) > 0
	case FieldTags:
		return len(std.Tags) > 0
	case FieldReasoning:
		// Resolve catches the unified Reasoning + the protocol-native
		// legacy fields (reasoning_effort / thinking_budget / thinking).
		// A request that only set thinking still counts as having
		// reasoning intent for fast-path purposes.
		return std.ResolveReasoning() != nil
	case FieldResponsesStateful:
		// Stateful Responses payload presence is signalled by any of the
		// three transport-level fields; convert/openai will downgrade
		// them on non-OpenAI upstream, which means rewrite.
		return std.PreviousResponseID != "" || std.Store != nil || std.Truncation != ""
	case FieldGeminiNativeTools:
		return len(std.GeminiNativeTools) > 0
	case FieldSafetySettings:
		return len(std.SafetySettings) > 0
	case FieldTopK:
		return std.TopK != nil
	case FieldThinking:
		return len(std.Thinking) > 0
	case FieldThinkingBudget:
		return std.ThinkingBudget != nil
	}
	return false
}
