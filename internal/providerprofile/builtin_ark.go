package providerprofile

// Volcengine Ark native wire (ADR-0017 video generation, Seedance).
//
// api_type="ark" is the native wire protocol identity — NOT a legacy
// vendor-named alias, so it needs no §12 load-time compile rule
// (legacy_protocol_normalize.go): the api_type IS the outbound protocol.
// Deliberately distinct from api_type="doubao", which is Volcengine's
// OpenAI-dialect chat variant (BundleDoubao).
//
// No adapter bundle is registered under "ark" yet — BundleKey falls back to
// UpstreamProtocol ("ark") and dispatch fails closed until the Ark video
// transport lane lands (ADR-0017 T4). Registering the profile now lets the
// planner resolve api_type set-membership for the video ingress endpoint
// (ingress guard: every decoder EndpointApiType must resolve here).
func init() {
	RegisterProfileBuilder("ark", func(id string) Profile {
		return Profile{
			ID:               id,
			UpstreamProtocol: "ark",
			DefaultAuthType:  AuthBearer,
		}
	})
}
