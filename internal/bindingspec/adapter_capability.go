package bindingspec

import "github.com/tokenplatform/gateway/internal/capabilityspec"

// Adapter/Translator capability — the code layer of the four-layer capability
// model (design 2026-06-02 §7.4 / Task 6). It declares which request features
// each translator's converter code can FAITHFULLY transform. This is a fact
// about gateway CODE (what the converter implements), not vendor config, so it
// lives in code — but as a single data table keyed by the canonical translator
// constants, NOT scattered `if translator == "..."` checks.
//
// Server-side features (mcp_tools / web_search / code_interpreter /
// server_side_tools) cannot be produced by a body-level converter; they
// require native passthrough or a dedicated native adapter. So the
// standard_to_* translators deliberately do not list them, and a binding that
// declares such a feature over a converting translator is rejected
// adapter_feature_not_implemented.
var adapterFeatures = map[string]map[string]struct{}{
	TranslatorStandardToOpenAI: {
		capabilityspec.FeatureFunctionTools: {}, capabilityspec.FeatureStreamingTools: {},
		capabilityspec.FeatureJSONMode: {}, capabilityspec.FeatureJSONSchema: {},
		capabilityspec.FeatureReasoning: {}, capabilityspec.FeatureReasoningSplit: {},
		capabilityspec.FeatureStreamingUsage: {},
		capabilityspec.FeatureVision:         {},
	},
	TranslatorStandardToAnthropic: {
		capabilityspec.FeatureFunctionTools: {}, capabilityspec.FeatureStreamingTools: {},
		capabilityspec.FeatureJSONMode: {}, capabilityspec.FeatureJSONSchema: {},
		capabilityspec.FeatureReasoning: {}, capabilityspec.FeatureVision: {},
	},
	TranslatorStandardToGemini: {
		capabilityspec.FeatureFunctionTools: {}, capabilityspec.FeatureStreamingTools: {},
		capabilityspec.FeatureJSONMode: {}, capabilityspec.FeatureJSONSchema: {},
		capabilityspec.FeatureReasoning: {}, capabilityspec.FeatureVision: {},
	},
	TranslatorResponsesToChat: {
		capabilityspec.FeatureFunctionTools: {}, capabilityspec.FeatureStreamingTools: {},
		capabilityspec.FeatureReasoning: {}, capabilityspec.FeatureStreamingUsage: {},
		capabilityspec.FeatureJSONMode: {}, capabilityspec.FeatureJSONSchema: {},
		capabilityspec.FeatureVision: {},
	},
}

// transparentTranslators forward the body without semantic transform (raw
// same-protocol passthrough), so the upstream — not the converter — is
// authoritative for feature support. They are NOT adapter-gated.
var transparentTranslators = map[string]struct{}{
	TranslatorPassthrough: {},
	"":                    {}, // unset = no transform declared
}

// AdapterImplementsFeature reports whether the translator's converter code can
// faithfully handle the feature. Transparent (passthrough / unset) translators
// are permissive; an unknown translator is permissive too (it must have passed
// IsTranslator validation, and an unrecognized key must not regress routes);
// a listed converting translator returns true only for features it implements.
func AdapterImplementsFeature(translator, feature string) bool {
	if _, ok := transparentTranslators[translator]; ok {
		return true
	}
	tbl, ok := adapterFeatures[translator]
	if !ok {
		return true
	}
	_, ok = tbl[feature]
	return ok
}
