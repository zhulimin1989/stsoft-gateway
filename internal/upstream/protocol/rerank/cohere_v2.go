// Package rerank hosts rerank-capability protocol adapters. Reranking
// scores a list of documents against a query and returns the documents
// sorted by relevance — the canonical RAG pipeline second-stage filter
// after a vector-search recall.
//
// Each file implements one wire-level rerank protocol. The gateway-side
// canonical request/response shape (model.RerankRequest /
// model.RerankResponse) mirrors Cohere V2's wire form, since Cohere is
// the de-facto reference for rerank APIs in 2026; other providers
// (Jina / Voyage / DashScope) get translated by their adapters.
//
// Design ref: docs/2026-05-17-adapter-architecture-refactor.md §2.
package rerank

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// CohereV2 implements protocol.RerankAdapter for Cohere's V2 Rerank API
// (POST /v2/rerank). The gateway-side RerankRequest/Response shape was
// modelled after this wire so the adapter is a thin pass-through.
//
// Wire:
//   - URL: `{baseURL}/v2/rerank`
//   - Auth: `Authorization: Bearer <token>`
//   - Body: `{model, query, documents:[string], top_n?, max_tokens_per_doc?,
//     return_documents?}`
//   - Response: `{id, results:[{index, relevance_score, document?}],
//     meta:{api_version, billed_units:{search_units}}}`
//
// Sources (researched 2026-05-17):
//   - https://docs.cohere.com/reference/rerank
//   - https://docs.cohere.com/docs/rerank-overview
type CohereV2 struct{}

func NewCohereV2() *CohereV2 { return &CohereV2{} }

var _ protocol.RerankAdapter = (*CohereV2)(nil)

func (a *CohereV2) Name() string { return "cohere_v2_rerank" }

// cohereV2RerankRequest is the wire form. Cohere accepts `documents` as
// `[]string` (the common case) or `[]{text}` (structured); gateway only
// emits the string form here — clients shipping pre-structured docs can
// go through the BuildRequestRaw path on a future enhancement.
type cohereV2RerankRequest struct {
	Model           string   `json:"model"`
	Query           string   `json:"query"`
	Documents       []string `json:"documents"`
	TopN            *int     `json:"top_n,omitempty"`
	MaxTokensPerDoc *int     `json:"max_tokens_per_doc,omitempty"`
	ReturnDocuments *bool    `json:"return_documents,omitempty"`
}

func (a *CohereV2) BuildRerankRequest(plan model.AttemptPlan, req *model.RerankRequest) (*http.Request, error) {
	body := cohereV2RerankRequest{
		Model:           plan.UpstreamModel,
		Query:           req.Query,
		Documents:       req.Documents,
		TopN:            req.TopN,
		MaxTokensPerDoc: req.MaxTokensPerDoc,
		ReturnDocuments: req.ReturnDocuments,
	}
	if body.Model == "" {
		body.Model = req.Model
	}
	bytesBody, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	method, url := requestTarget(plan)
	httpReq, err := http.NewRequest(method, url, bytes.NewReader(bytesBody))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+plan.APIKey)
	return httpReq, nil
}

func requestTarget(plan model.AttemptPlan) (string, string) {
	return protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodPost,
		DefaultPathTemplate: "/v2/rerank",
	})
}

// cohereV2RerankResponse is the wire response shape.
type cohereV2RerankResponse struct {
	ID      string                 `json:"id"`
	Results []cohereV2RerankResult `json:"results"`
	Meta    cohereV2RerankMeta     `json:"meta"`
}

type cohereV2RerankResult struct {
	Index          int     `json:"index"`
	RelevanceScore float64 `json:"relevance_score"`
	Document       *struct {
		Text string `json:"text"`
	} `json:"document,omitempty"`
}

type cohereV2RerankMeta struct {
	APIVersion struct {
		Version string `json:"version"`
	} `json:"api_version"`
	BilledUnits struct {
		SearchUnits int `json:"search_units"`
	} `json:"billed_units"`
}

func (a *CohereV2) ParseRerankResponse(body []byte) (*model.RerankResponse, error) {
	var resp cohereV2RerankResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}
	out := &model.RerankResponse{
		ID:    resp.ID,
		Usage: model.RerankUsage{SearchUnits: resp.Meta.BilledUnits.SearchUnits},
	}
	for _, r := range resp.Results {
		entry := model.RerankResult{
			Index:          r.Index,
			RelevanceScore: r.RelevanceScore,
		}
		if r.Document != nil {
			entry.Document = r.Document.Text
		}
		out.Results = append(out.Results, entry)
	}
	return out, nil
}
