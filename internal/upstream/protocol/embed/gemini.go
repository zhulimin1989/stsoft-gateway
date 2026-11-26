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

// Gemini implements protocol.EmbeddingAdapter for Google's embedContent
// endpoint. Unlike the other embed protocols, Gemini's wire shape
// differs from OpenAI on BOTH request and response, so this struct also
// implements EmbeddingResponseTranslator.
//
// Wire shape:
//   - Request URL: `{baseURL}/v1beta/models/{model}:embedContent`
//   - Request auth: `x-goog-api-key` header
//   - Request body: Gemini-native {model: "models/<name>", content: {parts:[{text}]}}
//     translated from OpenAI inbound body
//   - Response: {embedding: {values: [...]}} — translated back to OpenAI
//     {object:"list", data:[{embedding}], usage:{}} for client compat
//
// Single-input limitation: Gemini embedContent does NOT support batch.
// Arrays with >1 element get rejected at request build time rather than
// silently returning partial results.
type Gemini struct{}

func NewGemini() *Gemini { return &Gemini{} }

var (
	_ protocol.EmbeddingAdapter            = (*Gemini)(nil)
	_ protocol.EmbeddingResponseTranslator = (*Gemini)(nil)
)

func (a *Gemini) Name() string { return "gemini_embed" }

type geminiEmbedRequest struct {
	Model   string             `json:"model"`
	Content geminiEmbedContent `json:"content"`
}

type geminiEmbedContent struct {
	Parts []geminiEmbedPart `json:"parts"`
}

type geminiEmbedPart struct {
	Text string `json:"text"`
}

type geminiEmbedResponse struct {
	Embedding struct {
		Values []float64 `json:"values"`
	} `json:"embedding"`
}

func (a *Gemini) BuildEmbeddingRequest(plan model.AttemptPlan, rawBody []byte) (*http.Request, error) {
	var openaiReq struct {
		Input any    `json:"input"` // string or []string
		Model string `json:"model"`
	}
	if err := json.Unmarshal(rawBody, &openaiReq); err != nil {
		return nil, fmt.Errorf("gemini embed: parse request: %w", err)
	}

	// Extract text. Gemini embedContent is single-input only — reject
	// batch arrays explicitly instead of silently truncating; a 200 OK
	// with one embedding when the caller sent ten is the worst kind of
	// hidden data loss.
	var text string
	switch v := openaiReq.Input.(type) {
	case string:
		text = v
	case []any:
		if len(v) > 1 {
			return nil, model.ErrEmbeddingBatchNotSupported
		}
		if len(v) == 1 {
			if s, ok := v[0].(string); ok {
				text = s
			}
		}
	}
	if text == "" {
		return nil, fmt.Errorf("gemini embed: empty input")
	}

	upstreamModel := plan.UpstreamModel
	if upstreamModel == "" {
		upstreamModel = openaiReq.Model
	}
	// Gemini's API requires the "models/" prefix in the body model field.
	modelName := upstreamModel
	if !strings.HasPrefix(modelName, "models/") {
		modelName = "models/" + modelName
	}

	geminiReq := geminiEmbedRequest{
		Model: modelName,
		Content: geminiEmbedContent{
			Parts: []geminiEmbedPart{{Text: text}},
		},
	}
	body, err := json.Marshal(geminiReq)
	if err != nil {
		return nil, fmt.Errorf("gemini embed: marshal request: %w", err)
	}

	method, url := geminiRequestTarget(plan, upstreamModel)
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("gemini embed: build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", plan.APIKey)
	return req, nil
}

func geminiRequestTarget(plan model.AttemptPlan, upstreamModel string) (string, string) {
	apiVersion := plan.APIVersion
	if apiVersion == "" {
		apiVersion = "v1beta"
	}
	return protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodPost,
		DefaultPathPrefix:   "/{api_version}",
		DefaultPathTemplate: "/models/{upstream_model}:embedContent",
		StripBaseSuffix:     "/" + apiVersion,
		Vars: map[string]string{
			"api_version":    apiVersion,
			"upstream_model": upstreamModel,
		},
	})
}

// ParseEmbeddingResponse remaps Gemini's {embedding:{values:[...]}} to
// the OpenAI list-shaped {object:"list", data:[{object:"embedding",
// index:0, embedding:[...]}], model, usage}. Without this, clients
// reading OpenAI-shaped responses get nothing they can use.
func (a *Gemini) ParseEmbeddingResponse(respBody []byte, requestedModel string) ([]byte, error) {
	var geminiResp geminiEmbedResponse
	if err := json.Unmarshal(respBody, &geminiResp); err != nil {
		return nil, fmt.Errorf("gemini embed: parse response: %w", err)
	}
	resp := model.StandardEmbeddingResponse{
		Object: "list",
		Data: []model.StandardEmbedding{{
			Object:    "embedding",
			Index:     0,
			Embedding: geminiResp.Embedding.Values,
		}},
		Model: requestedModel,
		Usage: model.StandardEmbeddingUsage{},
	}
	return json.Marshal(resp)
}
