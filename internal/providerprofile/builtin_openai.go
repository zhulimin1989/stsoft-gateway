package providerprofile

// Profile builders for every OpenAI-protocol-family bundle. One builder
// per `api_type` value; provider load wires the right builder by reading
// provider.ApiType from the data plane (no hardcoded provider list).
//
// Adding a new OpenAI-compatible vendor:
//   - Zero code change. Admin PUTs the provider with api_type="openai"
//     (or "doubao"/"azure" if it speaks one of the URL/auth variants).
//
// Adding a new sub-bundle (e.g. an OpenAI-compatible vendor whose URL or
// auth differs from these three):
//   - Drop a new builtin_<variant>.go that RegisterProfileBuilder("<variant>", …)
//   - Register the bundle in upstream/bundle_templates.go BuiltinProtocolBundles.
//   - No central list to edit.
func init() {
	RegisterProfileBuilder("openai", func(id string) Profile {
		return OpenAICompatibleProfile(id)
	})
	RegisterProfileBuilder("doubao", func(id string) Profile {
		return OpenAICompatibleProfileWithBundle(id, BundleDoubao, AuthBearer)
	})
	RegisterProfileBuilder("azure", func(id string) Profile {
		return OpenAICompatibleProfileWithBundle(id, BundleAzure, AuthXAPIKey)
	})
}
