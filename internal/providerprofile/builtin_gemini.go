package providerprofile

func init() {
	RegisterProfileBuilder("gemini", func(id string) Profile {
		return DirectProtocolProfile(id, ProtocolGemini, AuthXAPIKey)
	})
}
