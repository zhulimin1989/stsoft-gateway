package capabilityprofile

// CompatibilityMode controls whether gateway may apply client-compatibility
// actions such as omit_with_warning / normalize_with_warning for OpenAI-
// compatible default parameters.
type CompatibilityMode struct {
	OpenAIClientDefaults         *bool `json:"openai_client_defaults,omitempty"`
	DropUnsupportedDefaultParams *bool `json:"drop_unsupported_default_params,omitempty"`
	RejectSemanticParams         *bool `json:"reject_semantic_params,omitempty"`
}

func CompatibilityOpenAIClientDefaultsEnabled(mode *CompatibilityMode) bool {
	return mode == nil || mode.OpenAIClientDefaults == nil || *mode.OpenAIClientDefaults
}

func CloneCompatibilityMode(in *CompatibilityMode) *CompatibilityMode {
	if in == nil {
		return nil
	}
	out := *in
	if in.OpenAIClientDefaults != nil {
		v := *in.OpenAIClientDefaults
		out.OpenAIClientDefaults = &v
	}
	if in.DropUnsupportedDefaultParams != nil {
		v := *in.DropUnsupportedDefaultParams
		out.DropUnsupportedDefaultParams = &v
	}
	if in.RejectSemanticParams != nil {
		v := *in.RejectSemanticParams
		out.RejectSemanticParams = &v
	}
	return &out
}
