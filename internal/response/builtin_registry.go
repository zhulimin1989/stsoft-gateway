package response

import "github.com/tokenplatform/gateway/internal/model"

// RegisterBuiltinFormatters installs every response formatter shipped by the
// gateway. Formatter registration is keyed by inbound response contract, not by
// upstream provider, so one formatter serves all providers that return the same
// client-facing wire shape.
func RegisterBuiltinFormatters(reg *FormatterRegistry) {
	if reg == nil {
		panic("response: formatter registry must not be nil")
	}
	reg.Register(model.ResponseContractChatCompletions, NewOpenAIFormatter())
	reg.Register(model.ResponseContractResponses, NewResponsesFormatter())
	reg.Register(model.ResponseContractAnthropic, NewAnthropicFormatter())
	reg.Register(model.ResponseContractGemini, NewGeminiFormatter())
}

// NewDefaultFormatterRegistry returns a formatter registry preloaded with the
// gateway's built-in client-facing response contracts.
func NewDefaultFormatterRegistry() *FormatterRegistry {
	reg := NewFormatterRegistry()
	RegisterBuiltinFormatters(reg)
	return reg
}
