package bindingspec

// TranslationEntry declares WHICH request-body translator applies to an
// (inbound protocol, outbound protocol, capability, request contract) tuple.
// Mirrors docs §9 TranslationMatrix. This is data, not behavior: the actual
// conversion stays in convert.StandardToX functions; this table only records
// the selection. An absent entry means "no explicit cross-protocol translator"
// — the resolver layer (later PR) decides same-family passthrough.
type TranslationEntry struct {
	From       string // inbound protocol (IsInboundProtocol)
	To         string // outbound protocol (IsOutboundProtocol)
	Capability string // coarse capability (IsCapability)
	Contract   string // request contract (IsRequestContract)
	Translator string // IsTranslator
	Bridge     string // IsBridge; required for cross-protocol entries
}

// DefaultTranslationMatrix returns the explicit cross-protocol bridge
// whitelist. Same-wire paths (OpenAI Chat endpoint -> OpenAI Chat-family
// outbound, Anthropic -> Anthropic, Gemini -> Gemini, native Responses ->
// Responses) are intentionally absent. Any cross-protocol rewrite not listed
// here must fail closed unless a future PR adds a named bridge.
func DefaultTranslationMatrix() []TranslationEntry {
	return []TranslationEntry{
		{From: InboundAnthropic, To: OutboundOpenAI, Capability: CapabilityChat, Contract: ContractAnthropicMessages, Translator: TranslatorStandardToOpenAI, Bridge: BridgeAnthropicToOpenAIChat},
		{From: InboundResponses, To: OutboundOpenAI, Capability: CapabilityChat, Contract: ContractResponses, Translator: TranslatorResponsesToChat, Bridge: BridgeResponsesToChat},
	}
}

// LookupTranslator returns the translator for the routing tuple and whether
// an explicit entry exists. ok=false means the caller (resolver, later PR)
// decides same-family passthrough or rejects translation_unsupported.
func LookupTranslator(from, to, capability, contract string) (string, bool) {
	for _, e := range DefaultTranslationMatrix() {
		if e.From == from && e.To == to && e.Capability == capability && e.Contract == contract {
			return e.Translator, true
		}
	}
	return "", false
}
