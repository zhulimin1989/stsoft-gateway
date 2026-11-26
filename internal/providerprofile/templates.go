package providerprofile

const (
	ProtocolOpenAI    = "openai"
	ProtocolAnthropic = "anthropic"
	ProtocolGemini    = "gemini"
	ProtocolGLM       = "glm"
	ProtocolCohereV2  = "cohere_v2"
	// ProtocolOpenAIResponses targets OpenAI's /v1/responses endpoint
	// directly (Native-passthrough mode), distinct from ProtocolOpenAI
	// which targets /v1/chat/completions. See
	// docs/2026-05-17-adapter-architecture-refactor.md P1-6.
	ProtocolOpenAIResponses = "openai_responses"

	BundleOpenAI          = "openai"
	BundleAzure           = "azure"
	BundleDoubao          = "doubao"
	BundleAnthropic       = "anthropic"
	BundleGemini          = "gemini"
	BundleGLM             = "glm"
	BundleCohere          = "cohere"
	BundleOpenAIResponses = "openai_responses"

	AuthBearer  = "bearer"
	AuthXAPIKey = "x-api-key"
)

// OpenAICompatibleProfile builds the common provider profile used by vendors
// that speak the OpenAI wire protocol and can share the default OpenAI bundle.
func OpenAICompatibleProfile(id string) Profile {
	return OpenAICompatibleProfileWithBundle(id, BundleOpenAI, AuthBearer)
}

// OpenAICompatibleProfileWithBundle builds an OpenAI-protocol provider profile
// whose request/response quirks require a specific adapter bundle.
func OpenAICompatibleProfileWithBundle(id, bundleKey, authType string) Profile {
	return Profile{
		ID:               id,
		UpstreamProtocol: ProtocolOpenAI,
		AdapterBundle:    bundleKey,
		DefaultAuthType:  authType,
	}
}

// DirectProtocolProfile builds a profile whose bundle matches its upstream
// protocol. Useful for Anthropic / Gemini / GLM style providers.
func DirectProtocolProfile(id, protocol, authType string) Profile {
	return Profile{
		ID:               id,
		UpstreamProtocol: protocol,
		AdapterBundle:    protocol,
		DefaultAuthType:  authType,
	}
}
