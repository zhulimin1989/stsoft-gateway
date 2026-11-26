package ingress

import (
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// InboundDecoder turns a raw HTTP request from the client into an internal
// RequestContext. Implementations are mounted onto the HTTP mux via a
// DecoderRegistry so adding a new client protocol no longer requires
// hand-written cases in setupRoutes.
//
// The same instance is shared across all incoming requests for the route, so
// implementations must be goroutine-safe (typically stateless).
type InboundDecoder interface {
	// Pattern returns the mux pattern this decoder is mounted on, e.g.
	// "POST /v1/messages" or "POST /v1beta/models/" (prefix). The string
	// must be a valid Go 1.22+ ServeMux pattern; the registry passes it
	// verbatim to mux.HandleFunc.
	Pattern() string

	// InboundProtocol returns the protocol identifier the decoder produces
	// (e.g. "openai", "responses", "anthropic", "gemini", "glm"). Used
	// purely for diagnostics — the actual rc.InboundProtocol is set inside
	// Decode.
	InboundProtocol() string

	// EndpointApiType returns the upstream api_type this endpoint maps to —
	// the binding the planner should pick when this provider declares it.
	// Set once per decoder; planner does set-membership against
	// provider.ApiTypes rather than path/prefix matching at routing time.
	//
	// One inbound decoder → one api_type. If a single path needs to fan
	// out to multiple upstream bindings (rare), register two decoders.
	EndpointApiType() string

	// Capability returns the coarse business capability this endpoint serves
	// (bindingspec.Capability* — chat / embeddings / rerank / count_tokens).
	// Static per decoder, like EndpointApiType. PR3.2: declared here;
	// handleViaDecoder writes it to rc.Capability in PR3.3. Until then it is
	// metadata with no effect on dispatch (legacy sentinels stay authoritative).
	Capability() string

	// RequestContract returns the inbound API contract this endpoint serves
	// (bindingspec.Contract* — chat_completions / responses /
	// anthropic_messages / gemini_generate / embeddings / rerank /
	// anthropic_count_tokens). Distinguishes API semantics under one
	// protocol+capability (e.g. openai chat: chat_completions vs responses).
	RequestContract() string

	// Decode parses the request and returns a populated RequestContext.
	// timeoutMs is the server-wide default request timeout; decoders may
	// honour or override it. On error the returned rc may be nil.
	Decode(r *http.Request, timeoutMs int) (*model.RequestContext, error)
}

// DecoderRegistry holds InboundDecoders keyed by their mux pattern.
//
// Patterns are unique per registry — Register panics on duplicates so
// route conflicts surface during init() rather than at the first matching
// request. Order is preserved (registration order) so callers iterating
// via Each see decoders in a deterministic sequence — useful for tests
// and observability.
type DecoderRegistry struct {
	patterns []string
	items    map[string]InboundDecoder
}

// NewDecoderRegistry returns an empty registry.
func NewDecoderRegistry() *DecoderRegistry {
	return &DecoderRegistry{items: make(map[string]InboundDecoder)}
}

// Register adds a decoder. Panics if Pattern() is empty or already
// registered — duplicate routes are programming errors that should fail
// loudly at startup.
func (r *DecoderRegistry) Register(d InboundDecoder) {
	if d == nil {
		return
	}
	pat := strings.TrimSpace(d.Pattern())
	if pat == "" {
		panic("ingress: decoder Pattern() must not be empty")
	}
	if _, exists := r.items[pat]; exists {
		panic("ingress: duplicate decoder pattern: " + pat)
	}
	r.items[pat] = d
	r.patterns = append(r.patterns, pat)
}

// Each calls fn in registration order. Used by Server.setupRoutes to mount
// every decoder onto mux.
func (r *DecoderRegistry) Each(fn func(InboundDecoder)) {
	for _, pat := range r.patterns {
		fn(r.items[pat])
	}
}

// Patterns returns the registered patterns in registration order. Useful
// for diagnostics and tests asserting registry contents.
func (r *DecoderRegistry) Patterns() []string {
	out := make([]string, len(r.patterns))
	copy(out, r.patterns)
	return out
}

// ----------------------------------------------------------------------
// Concrete decoders — thin adapters that wrap the existing Decode<X>Request
// functions. Kept in this file so the wiring is visible at a glance; if
// they grow non-trivial logic they should move to per-protocol files.
// ----------------------------------------------------------------------

// chatCompletionDecoder mounts the OpenAI Chat Completions protocol.
type chatCompletionDecoder struct{}

func (chatCompletionDecoder) Pattern() string         { return "POST /v1/chat/completions" }
func (chatCompletionDecoder) InboundProtocol() string { return "openai" }
func (chatCompletionDecoder) EndpointApiType() string { return "openai" }
func (chatCompletionDecoder) Capability() string      { return bindingspec.CapabilityChat }
func (chatCompletionDecoder) RequestContract() string { return bindingspec.ContractChatCompletions }
func (chatCompletionDecoder) Decode(r *http.Request, timeoutMs int) (*model.RequestContext, error) {
	return DecodeCompletionRequest(r, timeoutMs)
}

// responsesDecoder mounts OpenAI's Responses-compatible protocol.
type responsesDecoder struct{}

func (responsesDecoder) Pattern() string         { return "POST /v1/responses" }
func (responsesDecoder) InboundProtocol() string { return "responses" }
func (responsesDecoder) EndpointApiType() string { return "openai_responses" }
func (responsesDecoder) Capability() string      { return bindingspec.CapabilityChat }
func (responsesDecoder) RequestContract() string { return bindingspec.ContractResponses }
func (responsesDecoder) Decode(r *http.Request, timeoutMs int) (*model.RequestContext, error) {
	return DecodeResponsesRequest(r, timeoutMs)
}

// anthropicDecoder mounts Anthropic Messages.
type anthropicDecoder struct{}

func (anthropicDecoder) Pattern() string         { return "POST /v1/messages" }
func (anthropicDecoder) InboundProtocol() string { return "anthropic" }
func (anthropicDecoder) EndpointApiType() string { return "anthropic" }
func (anthropicDecoder) Capability() string      { return bindingspec.CapabilityChat }
func (anthropicDecoder) RequestContract() string { return bindingspec.ContractAnthropicMessages }
func (anthropicDecoder) Decode(r *http.Request, timeoutMs int) (*model.RequestContext, error) {
	return DecodeAnthropicRequest(r, timeoutMs)
}

// geminiDecoder mounts Google Gemini's generateContent / streamGenerateContent.
// Both stream and non-stream variants live under the same prefix; the
// decoder picks the right inner function based on the URL suffix.
type geminiDecoder struct{}

func (geminiDecoder) Pattern() string         { return "POST /v1beta/models/" }
func (geminiDecoder) InboundProtocol() string { return "gemini" }
func (geminiDecoder) EndpointApiType() string { return "gemini" }
func (geminiDecoder) Capability() string      { return bindingspec.CapabilityChat }
func (geminiDecoder) RequestContract() string { return bindingspec.ContractGeminiGenerate }
func (geminiDecoder) Decode(r *http.Request, timeoutMs int) (*model.RequestContext, error) {
	modelName := extractGeminiModel(r.URL.Path)
	if modelName == "" {
		return nil, model.ErrMissingModel
	}
	if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
		return DecodeGeminiStreamRequest(r, modelName, timeoutMs)
	}
	return DecodeGeminiRequest(r, modelName, timeoutMs)
}

// embeddingDecoder mounts the OpenAI-compatible embeddings endpoint.
// callType lets the same decoder serve native /v1/embeddings and Zhipu's
// /api/paas/v4/embeddings while distinguishing them in observability.
// endpointApiType lets the same decoder fan into different upstream
// bindings: the OpenAI /v1/embeddings instance maps to api_type=openai,
// the Zhipu /api/paas/v4/embeddings instance maps to api_type=glm so
// multi-binding Zhipu providers route correctly.
type embeddingDecoder struct {
	pattern         string
	callType        string
	endpointApiType string
}

func newEmbeddingDecoder(pattern, callType, endpointApiType string) embeddingDecoder {
	return embeddingDecoder{pattern: pattern, callType: callType, endpointApiType: endpointApiType}
}

func (e embeddingDecoder) Pattern() string         { return e.pattern }
func (e embeddingDecoder) InboundProtocol() string { return "openai" }
func (e embeddingDecoder) EndpointApiType() string { return e.endpointApiType }
func (e embeddingDecoder) Capability() string      { return bindingspec.CapabilityEmbeddings }
func (e embeddingDecoder) RequestContract() string { return bindingspec.ContractEmbeddings }
func (e embeddingDecoder) Decode(r *http.Request, timeoutMs int) (*model.RequestContext, error) {
	rc, rawBody, err := DecodeEmbeddingRequest(r, timeoutMs)
	if err != nil {
		return nil, err
	}
	rc.EmbeddingBody = rawBody
	if e.callType != "" {
		rc.CallType = e.callType
	}
	return rc, nil
}

// anthropicCountTokensDecoder mounts POST /v1/messages/count_tokens.
// Body shape matches /v1/messages but the upstream owns canonical token
// counting; gateway forwards raw bytes (no StandardRequest conversion).
type anthropicCountTokensDecoder struct{}

func (anthropicCountTokensDecoder) Pattern() string         { return "POST /v1/messages/count_tokens" }
func (anthropicCountTokensDecoder) InboundProtocol() string { return "anthropic" }
func (anthropicCountTokensDecoder) EndpointApiType() string { return "anthropic" }
func (anthropicCountTokensDecoder) Capability() string      { return bindingspec.CapabilityCountTokens }
func (anthropicCountTokensDecoder) RequestContract() string {
	return bindingspec.ContractAnthropicCountTokens
}
func (anthropicCountTokensDecoder) Decode(r *http.Request, timeoutMs int) (*model.RequestContext, error) {
	rc, _, err := DecodeAnthropicCountTokensRequest(r, timeoutMs)
	if err != nil {
		return nil, err
	}
	return rc, nil
}

// rerankDecoder mounts POST /v1/rerank — gateway's canonical entry point
// for rerank requests. Wire body matches Cohere V2's rerank shape
// (the 2026 de-facto reference); other providers translate per-protocol.
type rerankDecoder struct{}

func (rerankDecoder) Pattern() string         { return "POST /v1/rerank" }
func (rerankDecoder) InboundProtocol() string { return "openai" }
func (rerankDecoder) EndpointApiType() string { return "openai" }
func (rerankDecoder) Capability() string      { return bindingspec.CapabilityRerank }
func (rerankDecoder) RequestContract() string { return bindingspec.ContractRerank }
func (rerankDecoder) Decode(r *http.Request, timeoutMs int) (*model.RequestContext, error) {
	rc, _, err := DecodeRerankRequest(r, timeoutMs)
	if err != nil {
		return nil, err
	}
	return rc, nil
}

// imageGenerationDecoder mounts POST /v1/images/generations — OpenAI's
// Images generations endpoint. Per ADR-0013 it's pure same-wire zero-copy
// passthrough: the decoder parses `model` for routing and stores the raw
// body on rc.RawBody, never reshaping the payload.
type imageGenerationDecoder struct{}

func (imageGenerationDecoder) Pattern() string         { return "POST /v1/images/generations" }
func (imageGenerationDecoder) InboundProtocol() string { return "openai" }
func (imageGenerationDecoder) EndpointApiType() string { return "openai" }
func (imageGenerationDecoder) Capability() string      { return bindingspec.CapabilityImageGeneration }
func (imageGenerationDecoder) RequestContract() string { return bindingspec.ContractImageGenerations }
func (imageGenerationDecoder) Decode(r *http.Request, timeoutMs int) (*model.RequestContext, error) {
	rc, _, err := DecodeImageGenerationRequest(r, timeoutMs)
	if err != nil {
		return nil, err
	}
	return rc, nil
}

// videoTaskCreateDecoder mounts POST /api/v3/contents/generations/tasks —
// Volcengine Ark's native video-generation task-create endpoint (Seedance,
// ADR-0017). The external path matches Ark's official URL so clients keep
// their SDK base-path conventions; like the Zhipu /api/paas/v4 endpoints the
// mux mounts non-/v1 patterns verbatim (Go 1.22 ServeMux, no prefix magic).
// Same-wire zero-copy passthrough on the independent "ark" wire protocol:
// the decoder parses `model` for routing, rejects callback_url (§8 managed
// job mode), and stores the raw body on rc.RawBody.
type videoTaskCreateDecoder struct{}

func (videoTaskCreateDecoder) Pattern() string         { return "POST /api/v3/contents/generations/tasks" }
func (videoTaskCreateDecoder) InboundProtocol() string { return "ark" }
func (videoTaskCreateDecoder) EndpointApiType() string { return "ark" }
func (videoTaskCreateDecoder) Capability() string      { return bindingspec.CapabilityVideoGeneration }
func (videoTaskCreateDecoder) RequestContract() string { return bindingspec.ContractArkVideoTaskCreate }
func (videoTaskCreateDecoder) Decode(r *http.Request, timeoutMs int) (*model.RequestContext, error) {
	rc, _, err := DecodeVideoTaskCreateRequest(r, timeoutMs)
	if err != nil {
		return nil, err
	}
	return rc, nil
}

// zhipuChatDecoder mounts Zhipu's GLM native /api/paas/v4/chat/completions
// endpoint. Body shape is OpenAI-compatible so the decoder reuses the
// existing OpenAI parser.
//
// G4 P1 (design/G4-wire-purity-migration.md §1.1): the protocol identity is
// stamped "openai" — the client on this URL speaks the openai
// chat_completions dialect; the URL is a vendor-branded ingress whose
// product identity moves to ADR-0010. configsync load normalization
// rewrites glm accepts rows to openai in the same release, so
// request-to-binding matching stays lockstep for any redis shape (risk R1).
// CallType ("zhipu_chat") and EndpointApiType ("glm") are unchanged for
// observability continuity.
type zhipuChatDecoder struct{}

func (zhipuChatDecoder) Pattern() string         { return "POST /api/paas/v4/chat/completions" }
func (zhipuChatDecoder) InboundProtocol() string { return "openai" }
func (zhipuChatDecoder) EndpointApiType() string { return "glm" }
func (zhipuChatDecoder) Capability() string      { return bindingspec.CapabilityChat }
func (zhipuChatDecoder) RequestContract() string { return bindingspec.ContractChatCompletions }
func (zhipuChatDecoder) Decode(r *http.Request, timeoutMs int) (*model.RequestContext, error) {
	rc, err := DecodeCompletionRequest(r, timeoutMs)
	if err != nil {
		return nil, err
	}
	rc.InboundProtocol = "openai"
	rc.CallType = "zhipu_chat"
	return rc, nil
}

// zhipuCodingChatDecoder mounts Zhipu's GLM Coding inbound prefix
// (`/api/coding/paas/v4/chat/completions`). Body shape mirrors the standard
// glm path (OpenAI-compatible) so the decoder reuses DecodeCompletionRequest.
//
// G4 P1 (design §1.1): rc.InboundProtocol is stamped "openai" — the wire
// dialect on this URL was always openai chat_completions; "glm_coding" was
// a URL-borne product identity squatting in the protocol enum. Which
// inbound endpoint served the request stays visible through CallType
// ("zhipu_coding_chat") and EndpointApiType ("glm_coding"), both unchanged.
// Adapter selection on the outbound side is driven by the planner's
// OutboundSpec (AdapterBundle), not by this InboundProtocol value.
type zhipuCodingChatDecoder struct{}

func (zhipuCodingChatDecoder) Pattern() string         { return "POST /api/coding/paas/v4/chat/completions" }
func (zhipuCodingChatDecoder) InboundProtocol() string { return "openai" }
func (zhipuCodingChatDecoder) EndpointApiType() string { return "glm_coding" }
func (zhipuCodingChatDecoder) Capability() string      { return bindingspec.CapabilityChat }
func (zhipuCodingChatDecoder) RequestContract() string { return bindingspec.ContractChatCompletions }
func (zhipuCodingChatDecoder) Decode(r *http.Request, timeoutMs int) (*model.RequestContext, error) {
	rc, err := DecodeCompletionRequest(r, timeoutMs)
	if err != nil {
		return nil, err
	}
	rc.InboundProtocol = "openai"
	rc.CallType = "zhipu_coding_chat"
	return rc, nil
}

// DefaultDecoderRegistry returns the registry pre-populated with every
// inbound protocol the gateway ships with. Wire code should use this and
// then optionally Register additional decoders before passing it to the
// Server.
func DefaultDecoderRegistry() *DecoderRegistry {
	r := NewDecoderRegistry()
	r.Register(chatCompletionDecoder{})
	r.Register(responsesDecoder{})
	r.Register(anthropicDecoder{})
	r.Register(geminiDecoder{})
	r.Register(newEmbeddingDecoder("POST /v1/embeddings", "", "openai"))
	r.Register(rerankDecoder{})
	r.Register(imageGenerationDecoder{})
	r.Register(videoTaskCreateDecoder{})
	r.Register(anthropicCountTokensDecoder{})
	r.Register(zhipuChatDecoder{})
	r.Register(zhipuCodingChatDecoder{})
	r.Register(newEmbeddingDecoder("POST /api/paas/v4/embeddings", "zhipu_embedding", "glm"))
	return r
}
