package providerprofile

func init() {
	// "glm" is the canonical api_type for the Zhipu GLM protocol family.
	// Legacy callers may still send api_type="zhipu" (the old vendor-name
	// convention); we accept both for backward compat.
	glmBuilder := func(id string) Profile {
		p := DirectProtocolProfile(id, ProtocolGLM, AuthBearer)
		// #69: std GLM upstream path root. Explicit so the adapter no
		// longer hardcodes it and glm_coding can diverge below.
		p.OutboundPathPrefix = "/api/paas/v4"
		return p
	}
	RegisterProfileBuilder("glm", glmBuilder)
	// "zhipu" is the legacy vendor-name convention — admin / publisher
	// pre-AN.14 still emit `api_type:"zhipu"` for Zhipu GLM providers.
	// Treated explicitly as an alias so startup log / admindebug UI shows
	// it as `zhipu → glm` rather than listing it as a separate protocol
	// family alongside the canonical "glm" entry.
	RegisterProfileBuilderAlias("zhipu", "glm")

	// "glm_coding" is the Zhipu Coding binding — same wire protocol as
	// "glm" but distinct inbound endpoint (POST /api/coding/paas/v4/...)
	// AND distinct upstream path root. The inbound→api_type association
	// lives on the decoder (zhipuCodingChatDecoder.EndpointApiType()=
	// "glm_coding"), so a multi-binding Zhipu provider
	// (ApiTypes=["glm","glm_coding"]) routes correctly via set membership
	// in planner.resolveBinding.
	//
	// #69 2026-05-27: OutboundPathPrefix now wired so the adapter actually
	// sends glm_coding to /api/coding/paas/v4/chat/completions instead of
	// the std GLM /api/paas/v4 path. Before this the binding was cosmetic
	// — resolved_api_type was stamped but the wire URL was identical to
	// std GLM, so a real GLM Coding upstream would 404.
	RegisterProfileBuilder("glm_coding", func(id string) Profile {
		return Profile{
			ID:                 id,
			UpstreamProtocol:   ProtocolGLM,
			DefaultAuthType:    AuthBearer,
			OutboundPathPrefix: "/api/coding/paas/v4",
		}
	})
}
