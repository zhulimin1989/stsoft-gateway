package embed

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// Zhipu implements protocol.EmbeddingAdapter for 智谱 GLM /api/paas/v4/embeddings.
//
// Wire shape:
//   - URL: `{baseURL}/api/paas/v4/embeddings`
//   - Auth: dual mode like chat (P1-4 fix applied here too — the legacy
//     embed adapter only accepted id.secret/JWT)
//   - APIKey with exactly one "." → HS256 JWT via protocol.ZhipuJWT
//   - any other shape (no dot / multiple dots) → plain Bearer
//   - Body: OpenAI-compatible {model, input}; model overwritten with
//     plan.UpstreamModel
//
// Issue ref: docs/2026-05-17-adapter-architecture-refactor.md P1-4
// (extends the chat-side fix to embed — they share the bug).
type Zhipu struct{}

func NewZhipu() *Zhipu { return &Zhipu{} }

var _ protocol.EmbeddingAdapter = (*Zhipu)(nil)

func (a *Zhipu) Name() string { return "zhipu_v4_embed" }

func (a *Zhipu) BuildEmbeddingRequest(plan model.AttemptPlan, rawBody []byte) (*http.Request, error) {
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

	method, url := zhipuRequestTarget(plan)
	req, err := http.NewRequest(method, url, bytes.NewReader(outBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	// P1-4: dual auth. See chat/zhipu.go for the symmetric implementation.
	token := plan.APIKey
	if strings.Count(plan.APIKey, ".") == 1 {
		jwt, err := protocol.ZhipuJWT(plan.APIKey)
		if err != nil {
			return nil, fmt.Errorf("zhipu JWT generation failed: %w", err)
		}
		token = jwt
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return req, nil
}

func zhipuRequestTarget(plan model.AttemptPlan) (string, string) {
	return protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodPost,
		DefaultPathTemplate: "/api/paas/v4/embeddings",
	})
}
