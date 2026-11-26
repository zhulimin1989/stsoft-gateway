// Package protocol holds the wire-level adapter implementations grouped by
// capability. Each subpackage (chat / embed / rerank / ...) owns the per-
// protocol structs that translate between gateway's StandardRequest and the
// upstream's actual HTTP contract.
//
// Design ref: docs/2026-05-17-adapter-architecture-refactor.md §2 二维矩阵
// (capability × protocol). The old internal/upstream/adapter_*.go files are
// the source of the M1 platforming and will be progressively relocated into
// these subpackages without behavior change.
//
// This file defines only the per-capability adapter interfaces and the
// shared Registry contract. Implementations live in the per-capability
// subpackages.
package protocol

import (
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
)

// Capability is the gateway-facing operation kind a request maps to.
// Provider configuration declares which protocol implements each capability
// it claims to support (e.g. doubao.capabilities.embed = doubao_ark_embed).
type Capability string

const (
	CapabilityChat   Capability = "chat"
	CapabilityEmbed  Capability = "embed"
	CapabilityRerank Capability = "rerank"
	// Future: image / tts / stt / batch / count_tokens — each gets a per-
	// capability adapter interface and its own subpackage under protocol/.
)

// ChatAdapter is the wire-level contract for one chat protocol — e.g.
// openai_chat, anthropic_messages, gemini_generate, cohere_v2_chat. A
// concrete implementation owns ALL parts of the wire contract for that
// protocol: URL shape, auth header, body serialization, response parsing,
// SSE event parsing.
//
// Why not separate Request/Response adapters (as the legacy adapter.go
// does): for a wire-level protocol the request and response halves are
// always co-versioned and the per-protocol struct can keep them in one
// place. Cross-protocol composition (e.g. "speak OpenAI Chat URL but parse
// Anthropic-style stream events") is not a real use case and the legacy
// split obscured that.
type ChatAdapter interface {
	// Name returns the protocol identifier — e.g. "openai_chat",
	// "anthropic_messages". Used as the key in Registry lookups and as a
	// stable label in observability events. Must match the provider config
	// capability mapping exactly.
	Name() string

	// BuildRequest produces the upstream HTTP request from gateway's
	// StandardRequest. The adapter owns URL composition, auth header
	// placement, and body serialization.
	BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error)

	// ParseResponse parses a non-streaming response body. SSE responses
	// flow through ParseSSEEvent instead.
	ParseResponse(body []byte) (*model.StandardResponse, error)

	// ParseSSEEvent parses one SSE event frame (the bytes between
	// double-newline boundaries, with leading "data:" / "event:" lines
	// intact). Adapters that don't speak SSE can return ErrStreamUnsupported.
	ParseSSEEvent(event []byte) (*model.StandardStreamEvent, error)

	// IsTerminalFrame returns true if this SSE event carries the
	// protocol's logical-end-of-stream marker. Examples (V1 implementations):
	//   OpenAI:     `data: [DONE]`
	//   Anthropic:  `event: message_stop` (or data carrying type=message_stop)
	//   Gemini:     candidate with finishReason set (last chunk)
	//   Cohere V2:  `event: message-end`
	//
	// Implementation contract:
	//   - Byte-level fast-path preferred (avoid full re-parse of each frame).
	//   - Idempotent: same input → same output.
	//   - Conservative: return true ONLY when the protocol unambiguously
	//     signals "upstream considers this stream complete". Error frames
	//     followed by separate end markers should NOT count as terminator
	//     themselves — the END marker that follows them does.
	//
	// Used by sse_transport.go to detect EOF-without-terminator (== upstream
	// truncated mid-stream). Feeds rc.DisconnectStage="stream_mid" and
	// UpstreamResult.Success=false in strict mode, which the existing
	// ClassifyError → ErrClassStreamMidAbort chain routes correctly (CB
	// no-op, no fallback retry, finalizer rollback when token_source
	// equals "estimated").
	//
	// Non-SSE protocols (gRPC streaming, websocket) should return false
	// unconditionally — they need a separate transport-level termination
	// model.
	IsTerminalFrame(event []byte) bool
}

// RawChatPassthrough is an optional capability for ChatAdapter implementations
// that support the same-protocol fast path: the inbound body is already in
// the upstream's wire format and can be forwarded with only URL+auth
// wrapping, skipping the StandardRequest decode/encode roundtrip.
//
// Adapters that don't implement this stay fully functional — the dispatcher
// falls back to the BuildRequest path for them.
type RawChatPassthrough interface {
	BuildRequestRaw(plan model.AttemptPlan, body []byte) (*http.Request, error)
}

// MultiChat is the optional extension for chat protocols whose ONE wire-level
// SSE frame can legitimately carry multiple internal events. The canonical
// case is OpenAI's `n>1` / parallel outputs / parallel tool calls — the wire
// frame is one JSON chunk with an array of `choices`, each of which is a
// separate parallel stream the formatter needs to render individually.
//
// Adapters whose protocol is strictly 1-frame-per-event (Anthropic Messages,
// most native protocols) skip this interface; the dispatcher takes the
// single-event path via ParseSSEEvent.
//
// Mirror: internal/response.SSEMultiEventParser. Spec: GW-6.
type MultiChat interface {
	ParseSSEEvents(event []byte) ([]*model.StandardStreamEvent, error)
}

// EmbeddingAdapter is the embed-capability counterpart of ChatAdapter.
// Embeddings have no streaming variant so the interface is smaller, and
// the request body is passed raw because gateway's embed pipeline never
// fully decodes/encodes — it just patches the `model` field and forwards
// the OpenAI-shaped payload (cf. legacy upstream.EmbeddingAdapter).
//
// Protocols whose response shape differs from OpenAI (e.g. Gemini's
// embedContent) additionally implement EmbeddingResponseTranslator
// to remap response bytes back to OpenAI shape for the client.
type EmbeddingAdapter interface {
	Name() string
	// BuildEmbeddingRequest takes the inbound raw body (OpenAI-shaped:
	// {"model":"...","input":...}) and produces the upstream HTTP request.
	// Adapters MUST overwrite the body's `model` field with
	// plan.UpstreamModel.
	BuildEmbeddingRequest(plan model.AttemptPlan, rawBody []byte) (*http.Request, error)
}

// EmbeddingResponseTranslator is the optional extension for embed adapters
// whose upstream response shape differs from OpenAI's. The dispatcher calls
// ParseEmbeddingResponse to remap the upstream body before forwarding to
// the client. Adapters whose upstream IS OpenAI-shaped (most cases) skip
// this interface — the raw response is passed through unchanged.
type EmbeddingResponseTranslator interface {
	ParseEmbeddingResponse(respBody []byte, requestedModel string) ([]byte, error)
}

// RerankAdapter is the wire-level contract for one rerank protocol —
// e.g. cohere_v2_rerank, jina_rerank, voyage_rerank, dashscope_rerank.
// Reranking takes a `query` + a list of `documents` and returns a sorted
// list of (original_index, relevance_score) pairs.
//
// Like Embedding, rerank has no streaming variant so the interface is
// small. Unlike Embedding (which transparently mirrors the OpenAI shape),
// rerank protocols diverge enough that we use a structured RerankRequest
// model type and let the adapter own request/response serialisation.
//
// Inbound at gateway: `POST /v1/rerank` (OpenAI doesn't ship a rerank
// endpoint of its own; we adopt the Cohere V2 shape as the canonical
// gateway-side wire format and translate per-provider).
type RerankAdapter interface {
	Name() string
	// BuildRerankRequest serialises a RerankRequest into the provider's
	// wire format and returns the upstream HTTP request.
	BuildRerankRequest(plan model.AttemptPlan, req *model.RerankRequest) (*http.Request, error)
	// ParseRerankResponse decodes the upstream response body back into
	// the gateway-side RerankResponse shape (sorted results + usage).
	ParseRerankResponse(body []byte) (*model.RerankResponse, error)
}
