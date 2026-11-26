// Package bindingspec is the single source of truth for the "code-bound"
// enum values used by the protocol-bindings routing model
// (docs/2026-05-27-binding-based-routing-redesign.md, §21.4.1 / §23.11 PR0).
//
// "Code-bound" means gateway code produces or consumes these exact strings
// (ingress decoders, upstream adapters, convert translators, providerprofile).
// admin / publisher REFERENCE these values; they must never invent new ones.
// Any value outside these sets is a configuration error that the gateway
// validator rejects — never a silent fallback (the core invariant in §1.0).
//
// Canonical naming decisions (locked 2026-05-30, see review record):
//   - Responses inbound protocol is "responses", NOT "openai_responses"
//     ("openai_responses" is the outbound api_type, not the inbound protocol).
//   - The coarse embeddings capability is "embeddings" (not "embed" /
//     "embedding") — value-locked to the routing layer's model.Capability*.
//   - auth_scheme uses §10 naming (bearer / x-api-key / azure-key /
//     google-key / jwt-or-bearer).
//   - translator uses §9 directional naming (standard_to_*), mirroring the
//     existing convert.StandardToX functions, plus passthrough.
package bindingspec

import (
	"sort"

	"github.com/tokenplatform/gateway/internal/model"
)

// InboundProtocol values mirror InboundDecoder.InboundProtocol() returns in
// internal/ingress/decoder_registry.go.
const (
	InboundOpenAI    = "openai"
	InboundResponses = "responses"
	InboundAnthropic = "anthropic"
	InboundGemini    = "gemini"
	InboundGLM       = "glm"
	InboundGLMCoding = "glm_coding"
	InboundArk       = "ark"
)

var inboundProtocols = map[string]struct{}{
	InboundOpenAI:    {},
	InboundResponses: {},
	InboundAnthropic: {},
	InboundGemini:    {},
	InboundGLM:       {},
	InboundGLMCoding: {},
	InboundArk:       {},
}

// Capability is the single coarse business capability of a request. It is
// distinct from RequestFeatures (stream / tools / vision / reasoning / ...),
// which describe HOW a chat request is shaped. The chat/embeddings/rerank
// values are locked to model.Capability* so binding-layer and routing-layer
// capability checks can never silently diverge; count_tokens has no
// routing-layer equivalent and is defined here.
const (
	CapabilityChat            = model.CapabilityChat
	CapabilityEmbeddings      = model.CapabilityEmbeddings
	CapabilityRerank          = model.CapabilityRerank
	CapabilityImageGeneration = model.CapabilityImageGeneration
	CapabilityVideoGeneration = model.CapabilityVideoGeneration
	CapabilityCountTokens     = "count_tokens"
)

var capabilities = map[string]struct{}{
	CapabilityChat:            {},
	CapabilityEmbeddings:      {},
	CapabilityRerank:          {},
	CapabilityImageGeneration: {},
	CapabilityVideoGeneration: {},
	CapabilityCountTokens:     {},
}

// RequestContract distinguishes API semantics under one protocol+capability —
// e.g. OpenAI Chat Completions vs Responses are both protocol=openai
// capability=chat but different contracts.
const (
	ContractChatCompletions      = "chat_completions"
	ContractResponses            = "responses"
	ContractAnthropicMessages    = "anthropic_messages"
	ContractAnthropicCountTokens = "anthropic_count_tokens"
	ContractGeminiGenerate       = "gemini_generate"
	ContractEmbeddings           = "embeddings"
	ContractRerank               = "rerank"
	ContractImageGenerations     = "image_generations"
	ContractArkVideoTaskCreate   = "ark_video_task_create"
)

var requestContracts = map[string]struct{}{
	ContractChatCompletions:      {},
	ContractResponses:            {},
	ContractAnthropicMessages:    {},
	ContractAnthropicCountTokens: {},
	ContractGeminiGenerate:       {},
	ContractEmbeddings:           {},
	ContractRerank:               {},
	ContractImageGenerations:     {},
	ContractArkVideoTaskCreate:   {},
}

// OutboundProtocol is the wire protocol the chosen upstream speaks. Each must
// have a registered adapter (internal/upstream/protocol/registry.go).
const (
	OutboundOpenAI          = "openai"
	OutboundOpenAIResponses = "openai_responses"
	OutboundAnthropic       = "anthropic"
	OutboundGemini          = "gemini"
	OutboundGLM             = "glm"
	OutboundGLMCoding       = "glm_coding"
	// OutboundArk is the native Volcengine Ark wire protocol (ADR-0017 video
	// job subsystem). It is an independent wire family and is NOT the legacy
	// OutboundDoubaoArk chat alias below, which collapses to the openai
	// dialect.
	OutboundArk         = "ark"
	OutboundDoubaoArk   = "doubao_ark"
	OutboundAzureOpenAI = "azure_openai"
	OutboundCohereV2    = "cohere_v2"
)

var outboundProtocols = map[string]struct{}{
	OutboundOpenAI:          {},
	OutboundOpenAIResponses: {},
	OutboundAnthropic:       {},
	OutboundGemini:          {},
	OutboundGLM:             {},
	OutboundGLMCoding:       {},
	OutboundArk:             {},
	OutboundDoubaoArk:       {},
	OutboundAzureOpenAI:     {},
	OutboundCohereV2:        {},
}

// AuthScheme names the upstream auth header/query construction (§10 naming).
const (
	AuthBearer      = "bearer"
	AuthXAPIKey     = "x-api-key"
	AuthAzureKey    = "azure-key"
	AuthGoogleKey   = "google-key"
	AuthJWTOrBearer = "jwt-or-bearer"
)

var authSchemes = map[string]struct{}{
	AuthBearer:      {},
	AuthXAPIKey:     {},
	AuthAzureKey:    {},
	AuthGoogleKey:   {},
	AuthJWTOrBearer: {},
}

// Translator names the request/response body transform (§9 directional
// naming). The standard_to_* values mirror convert.StandardToX functions;
// passthrough means no body transform.
const (
	TranslatorPassthrough               = "passthrough"
	TranslatorStandardToOpenAI          = "standard_to_openai"
	TranslatorStandardToAnthropic       = "standard_to_anthropic"
	TranslatorStandardToGemini          = "standard_to_gemini"
	TranslatorStandardToOpenAIResponses = "standard_to_openai_responses"
	TranslatorResponsesToChat           = "responses_to_chat_synthesis"
)

var translators = map[string]struct{}{
	TranslatorPassthrough:               {},
	TranslatorStandardToOpenAI:          {},
	TranslatorStandardToAnthropic:       {},
	TranslatorStandardToGemini:          {},
	TranslatorStandardToOpenAIResponses: {},
	TranslatorResponsesToChat:           {},
}

// Bridge names an explicitly whitelisted cross-protocol semantic bridge.
// Same-wire bindings do not set this field. Cross-protocol bindings must
// declare one of these values so protocol-shape rewrites are never inferred
// from provider identity, model name, or converter side effects.
const (
	BridgeResponsesToChat       = "responses_to_chat"
	BridgeAnthropicToOpenAIChat = "anthropic_to_openai_chat"
)

var bridges = map[string]struct{}{
	BridgeResponsesToChat:       {},
	BridgeAnthropicToOpenAIChat: {},
}

const (
	CrossProtocolBridgeRequired     = "cross_protocol_bridge_required"
	CrossProtocolBridgeUnknown      = "cross_protocol_bridge_unknown"
	CrossProtocolBridgeKindMismatch = "cross_protocol_bridge_kind_mismatch"
)

// IsInboundProtocol reports whether s is a registered inbound protocol.
func IsInboundProtocol(s string) bool { _, ok := inboundProtocols[s]; return ok }

// IsCapability reports whether s is a registered coarse capability.
func IsCapability(s string) bool { _, ok := capabilities[s]; return ok }

// IsRequestContract reports whether s is a registered request contract.
func IsRequestContract(s string) bool { _, ok := requestContracts[s]; return ok }

// IsOutboundProtocol reports whether s is a registered outbound protocol.
func IsOutboundProtocol(s string) bool { _, ok := outboundProtocols[s]; return ok }

// IsAuthScheme reports whether s is a registered auth scheme.
func IsAuthScheme(s string) bool { _, ok := authSchemes[s]; return ok }

// IsTranslator reports whether s is a registered translator.
func IsTranslator(s string) bool { _, ok := translators[s]; return ok }

// IsBridge reports whether s is a registered explicit bridge.
func IsBridge(s string) bool { _, ok := bridges[s]; return ok }

// RegisteredInboundProtocols returns the canonical inbound protocol enum set.
func RegisteredInboundProtocols() []string { return sortedStringKeys(inboundProtocols) }

// RegisteredCapabilities returns the canonical capability enum set.
func RegisteredCapabilities() []string { return sortedStringKeys(capabilities) }

// RegisteredRequestContracts returns the canonical request contract enum set.
func RegisteredRequestContracts() []string { return sortedStringKeys(requestContracts) }

// RegisteredOutboundProtocols returns the canonical outbound protocol enum set.
func RegisteredOutboundProtocols() []string { return sortedStringKeys(outboundProtocols) }

// RegisteredAuthSchemes returns the canonical auth scheme enum set.
func RegisteredAuthSchemes() []string { return sortedStringKeys(authSchemes) }

// RegisteredTranslators returns the canonical translator enum set.
func RegisteredTranslators() []string { return sortedStringKeys(translators) }

// RegisteredBridges returns the canonical bridge enum set.
func RegisteredBridges() []string { return sortedStringKeys(bridges) }

func sortedStringKeys(values map[string]struct{}) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
