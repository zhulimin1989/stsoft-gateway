package providerprofile

// Cohere V2 chat protocol — distinct from OpenAI on every layer (URL,
// request body shape, response shape, SSE event types). Speaks at
// /v2/chat with Bearer auth; gateway-side implementation lives at
// internal/upstream/protocol/chat/cohere_v2.go.
//
// Adding the cohere builder unlocks api_type="cohere_v2" in publisher's
// provider config; control-server callers can then write the wire-level
// signal directly instead of squatting on "openai" (which was the bug
// the original "Cohere via OpenAI-compatible endpoint" comment in
// Earlier static provider capability registration made — Cohere V2 isn't OpenAI
// compatible, but we registered it as if it were).
func init() {
	RegisterProfileBuilder("cohere_v2", func(id string) Profile {
		return DirectProtocolProfile(id, ProtocolCohereV2, AuthBearer).
			withAdapterBundle(BundleCohere)
	})
}

// withAdapterBundle is a small helper since DirectProtocolProfile sets
// AdapterBundle = protocol; Cohere wants a distinct bundle key
// (BundleCohere) decoupled from the protocol constant in case future
// variants emerge (Cohere via Bedrock, etc.).
func (p Profile) withAdapterBundle(bundle string) Profile {
	p.AdapterBundle = bundle
	return p
}
