// Package embed hosts embedding-capability protocol adapters. Each file
// is one wire-level embedding protocol implementation. Embedding is
// strictly request/response (no streaming), so the per-protocol adapter
// is smaller than ChatAdapter.
//
// Design ref: docs/2026-05-17-adapter-architecture-refactor.md.
package embed

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol"
)

// DoubaoArk implements protocol.EmbeddingAdapter for ByteDance Volcano
// (豆包/Doubao) embedding API.
//
// The wire shape differs from OpenAI in ONE place: the URL is
// `{baseURL}/api/v3/embeddings`, not `/v1/embeddings`. Body and response
// are OpenAI-compatible — Doubao deliberately mirrors OpenAI's schema for
// drop-in compatibility, but only at the `/api/v3/` path. Sending an
// embedding request to `/v1/embeddings` on Doubao's gateway returns 404,
// which is the production bug this adapter fixes (the legacy embed code
// path silently routed Doubao via the OpenAI default).
//
// Issue ref: docs/2026-05-17-adapter-architecture-refactor.md P0-2.
type DoubaoArk struct{}

func NewDoubaoArk() *DoubaoArk { return &DoubaoArk{} }

var _ protocol.EmbeddingAdapter = (*DoubaoArk)(nil)

func (a *DoubaoArk) Name() string { return "doubao_ark_embed" }

func (a *DoubaoArk) BuildEmbeddingRequest(plan model.AttemptPlan, rawBody []byte) (*http.Request, error) {
	// Patch the model field with plan.UpstreamModel — same surgery the
	// legacy EmbeddingAdapter does. Doubao mirrors OpenAI's body schema
	// exactly, so we don't need to do anything else with the payload.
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

	method, url := doubaoArkRequestTarget(plan)
	req, err := http.NewRequest(method, url, bytes.NewReader(outBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	// Doubao uses Bearer auth like OpenAI (no x-api-key variant in their
	// official SDK), but honor plan.AuthType for the rare proxy setup.
	switch plan.AuthType {
	case "x-api-key":
		req.Header.Set("X-API-Key", plan.APIKey)
	default:
		req.Header.Set("Authorization", "Bearer "+plan.APIKey)
	}
	return req, nil
}

func doubaoArkRequestTarget(plan model.AttemptPlan) (string, string) {
	return protocol.BuildRequestTarget(plan, protocol.RequestTargetOptions{
		DefaultMethod:       http.MethodPost,
		DefaultPathTemplate: "/api/v3/embeddings",
	})
}
