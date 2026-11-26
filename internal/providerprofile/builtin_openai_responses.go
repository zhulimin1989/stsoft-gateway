package providerprofile

// builtin_openai_responses registers the profile builder for OpenAI's
// stateful Responses API (POST /v1/responses), reached via api_type
// "openai_responses". Distinct from "openai" which targets the Chat
// Completions endpoint.
//
// Status (2026-05-17): infrastructure scaffold. No control-server config
// declares api_type="openai_responses" today; the builder exists so
// follow-up wiring (header trigger + dispatch branch) can flip a provider
// to this profile without changing builder code.
//
// Issue ref: docs/2026-05-17-adapter-architecture-refactor.md P1-6.
func init() {
	RegisterProfileBuilder("openai_responses", func(id string) Profile {
		return Profile{
			ID:               id,
			UpstreamProtocol: ProtocolOpenAIResponses,
			AdapterBundle:    BundleOpenAIResponses,
			DefaultAuthType:  AuthBearer,
		}
	})
}
