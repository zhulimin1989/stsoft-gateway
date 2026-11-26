package embed

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// OpenAI implements protocol.EmbeddingAdapter for the canonical OpenAI
// `/v1/embeddings` endpoint. Used as the default for every provider
// whose embed wire shape is OpenAI-compatible (which is most of them —
// DeepSeek / Kimi / Hunyuan / Qwen / Cohere / Mistral / Groq / Anthropic
// stub etc. all share this).
//
// Wire shape:
//   - URL: `{baseURL}/v1/embeddings`
//   - Auth: Bearer (default) / x-api-key (when plan.AuthType = "x-api-key")
//   - Body: OpenAI {"model": "...", "input": "..." or [...]} — adapter
//     overwrites the `model` field with plan.UpstreamModel; rest of the
//     body is forwarded verbatim.
type OpenAI struct{}

func NewOpenAI() *OpenAI { return &OpenAI{} }

var _ protocol.EmbeddingAdapter = (*OpenAI)(nil)

func (a *OpenAI) Name() string { return "openai_embed" }

func (a *OpenAI) BuildEmbeddingRequest(plan model.AttemptPlan, rawBody []byte) (*http.Request, error) {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return nil, err
	}
	modelJSON, _ := json.Marshal(plan.UpstreamModel)
	body["model"] = modelJSON

	outBody, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	method, url := openAIRequestTarget(plan)
	req, err := http.NewRequest(method, url, bytes.NewReader(outBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	switch openAIAuthScheme(plan) {
	case "x-api-key":
		req.Header.Set("X-API-Key", plan.APIKey)
	default:
		req.Header.Set("Authorization", "Bearer "+plan.APIKey)
	}
	return req, nil
}

func openAIRequestTarget(plan model.AttemptPlan) (string, string) {
	return protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodPost,
		DefaultPathTemplate: "/v1/embeddings",
	})
}

func openAIAuthScheme(plan model.AttemptPlan) string {
	if plan.OutboundSpec != nil && plan.OutboundSpec.AuthScheme != "" {
		return plan.OutboundSpec.AuthScheme
	}
	return plan.AuthType
}
