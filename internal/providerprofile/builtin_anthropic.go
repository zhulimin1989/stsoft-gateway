package providerprofile

func init() {
	RegisterProfileBuilder("anthropic", func(id string) Profile {
		return DirectProtocolProfile(id, ProtocolAnthropic, AuthXAPIKey)
	})
}
