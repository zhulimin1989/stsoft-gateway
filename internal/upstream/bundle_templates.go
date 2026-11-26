package upstream

import (
	"github.com/tokenplatform/gateway/internal/providerprofile"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/rerank"
)

// NamedBundle pairs a stable bundle key with its request/response adapter
// bundle. Useful both for built-ins and for tests or future custom provider
// wiring.
type NamedBundle struct {
	Key    string
	Bundle ProtocolAdapterBundle
}

// RegisterProtocolBundles registers a batch of named bundles.
func RegisterProtocolBundles(reg *AdapterRegistry, bundles ...NamedBundle) {
	if reg == nil {
		panic("upstream: adapter registry must not be nil")
	}
	for _, item := range bundles {
		reg.RegisterProtocolBundle(item.Key, item.Bundle)
	}
}

// BuiltinProtocolBundles returns the gateway's built-in transport bundles.
// Callers can reuse this as a scaffold when composing a registry that extends
// the built-ins with custom providers or protocol quirks.
//
// M1 PR-4 swap: OpenAI / Anthropic / Doubao / GLM / Azure response halves
// are now served by chat.OpenAI / chat.Anthropic (the new protocol/chat
// implementations). The legacy adapter_openai.go / adapter_anthropic.go
// remain in this package as orphaned implementations until a cleanup PR
// retires them (M2/M3 protocols will be registered directly under
// protocol.Registry and never funnel through these legacy bundles).
func BuiltinProtocolBundles() []NamedBundle {
	openaiChat := chat.NewOpenAI()
	anthropicChat := chat.NewAnthropic()

	return []NamedBundle{
		{
			Key: providerprofile.BundleOpenAI,
			Bundle: ProtocolAdapterBundle{
				Request:  openaiChat,
				Response: openaiChat,
			},
		},
		{
			Key: providerprofile.BundleDoubao,
			// chat.Doubao owns request (URL = /api/v3/chat/completions,
			// Bearer auth) and embeds chat.OpenAI for response/SSE parsing
			// (Doubao's response wire shape is byte-for-byte OpenAI).
			// Wiring both halves to the same struct keeps "one adapter
			// per protocol" invariant.
			Bundle: ProtocolAdapterBundle{
				Request:  chat.NewDoubao(),
				Response: chat.NewDoubao(),
			},
		},
		{
			Key: providerprofile.BundleGLM,
			// chat.Zhipu owns request (URL /api/paas/v4/, JWT/Bearer dual
			// auth via key-format detection) and embeds chat.OpenAI for
			// response/SSE parsing (Zhipu V4 response wire shape is
			// OpenAI-compatible today; P1-3 will introduce a true native
			// body — but that's separate from response parsing).
			Bundle: ProtocolAdapterBundle{
				Request:  chat.NewZhipu(),
				Response: chat.NewZhipu(),
			},
		},
		{
			Key: providerprofile.BundleAzure,
			// chat.Azure embeds chat.OpenAI for response/SSE (Azure
			// response IS OpenAI-shaped). Request half handles the
			// Azure-only URL form (deployment in path + ?api-version=),
			// the api-key header, and the max_completion_tokens → max_tokens
			// remap.
			Bundle: ProtocolAdapterBundle{
				Request:  chat.NewAzure(),
				Response: chat.NewAzure(),
			},
		},
		{
			Key: providerprofile.BundleAnthropic,
			Bundle: ProtocolAdapterBundle{
				Request:  anthropicChat,
				Response: anthropicChat,
			},
		},
		{
			Key: providerprofile.BundleGemini,
			// chat.Gemini stands alone (no embedding) because Gemini's
			// response/SSE shape is fundamentally different from OpenAI —
			// candidates / parts / functionCall instead of choices /
			// message.content / tool_calls. The single struct handles
			// both request and response halves.
			Bundle: ProtocolAdapterBundle{
				Request:  chat.NewGemini(),
				Response: chat.NewGemini(),
			},
		},
		{
			Key: providerprofile.BundleCohere,
			// chat.CohereV2 stands alone like Gemini — Cohere V2's
			// response uses message.content[] blocks + UPPER_CASE
			// finish_reason, and the SSE stream is event-typed
			// (message-start / content-delta / message-end / ...). No
			// surface to share with chat.OpenAI.
			Bundle: ProtocolAdapterBundle{
				Request:  chat.NewCohereV2(),
				Response: chat.NewCohereV2(),
				Rerank:   rerank.NewCohereV2(),
			},
		},
		{
			Key: providerprofile.BundleOpenAIResponses,
			// chat.OpenAIResponses embeds chat.OpenAI for response/SSE
			// parsing (same shape) and overrides the request URL to
			// /v1/responses for Native-passthrough mode. Currently
			// scaffolded only — no provider config declares api_type=
			// "openai_responses" yet. Follow-up PR wires the
			// X-Gateway-Responses-Mode: native header trigger and a
			// dispatch branch.
			Bundle: ProtocolAdapterBundle{
				Request:  chat.NewOpenAIResponses(),
				Response: chat.NewOpenAIResponses(),
			},
		},
	}
}
