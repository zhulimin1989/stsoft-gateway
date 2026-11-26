package upstream

import (
	"encoding/json"
	"io"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

// 2026-05-26 #53 reproducer: Native Responses raw passthrough doesn't
// rewrite upstream model alias.
//
// transport.go:489-496 takes the raw-passthrough fast lane any time
// rc.ResponsesMode == NativePassthrough && len(RawBody) > 0, without
// checking rc.Hints.Model == plan.UpstreamModel. Result: when the
// client requests model="gpt-5.5-alias" but the catalog resolves the
// route to UpstreamModel="gpt-5.5-real", the upstream receives the
// alias name and rejects with "unknown model".
//
// The non-Native fast_path (CanZeroCopyPassthrough at fast_path.go:94)
// DOES check this — Native is the only branch that skipped it.

// TestBuildUpstreamRequest_NativeResponses_ModelAlias_MustBeRewritten
// is the canary. Body has alias, plan has real upstream model; after
// fix the body sent to upstream must contain the real name.
func TestBuildUpstreamRequest_NativeResponses_ModelAlias_MustBeRewritten(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := chat.NewOpenAIResponses()
	plan := withResponsesOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://api.openai.com",
		UpstreamModel: "gpt-5.5-real",
		APIKey:        "sk-test",
	})
	rawBody := []byte(`{"model":"gpt-5.5-alias","input":"hi","previous_response_id":"resp_abc","store":true,"reasoning":{"effort":"high"}}`)
	rc := &model.RequestContext{
		InboundProtocol: "responses",
		ResponsesMode:   model.ResponsesModeNativePassthrough,
		RawBody:         rawBody,
		Hints:           model.RoutingHints{Model: "gpt-5.5-alias"},
		Std: &model.StandardRequest{
			Model:              "gpt-5.5-alias",
			PreviousResponseID: "resp_abc",
		},
	}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if err != nil {
		t.Fatalf("buildUpstreamRequest: %v", err)
	}
	body, _ := io.ReadAll(req.Body)

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("response body must remain valid JSON; got %q (err=%v)", body, err)
	}

	// Pin the model rewrite.
	if got := payload["model"]; got != "gpt-5.5-real" {
		t.Errorf("model alias must be rewritten to upstream name; got %v, want gpt-5.5-real (body=%s)",
			got, body)
	}

	// Stateful fields MUST be preserved through the rewrite — that's the
	// whole reason raw passthrough exists for Native. Any rewrite strategy
	// that loses these breaks #47/#52's contract.
	if got := payload["previous_response_id"]; got != "resp_abc" {
		t.Errorf("previous_response_id lost during model rewrite; got %v", got)
	}
	if got, ok := payload["store"].(bool); !ok || !got {
		t.Errorf("store flag lost; got %v", payload["store"])
	}
	reasoning, ok := payload["reasoning"].(map[string]any)
	if !ok || reasoning["effort"] != "high" {
		t.Errorf("reasoning object lost during rewrite; got %v", payload["reasoning"])
	}
	// Input message intact.
	if got := payload["input"]; got != "hi" {
		t.Errorf("input lost during rewrite; got %v", got)
	}
}

// TestBuildUpstreamRequest_NativeResponses_ModelMatches_NoRewriteNeeded
// is the regression: when the alias and upstream name are identical
// (the common case), the body MUST flow through byte-for-byte without
// re-marshaling (no key reorder, no whitespace change). This pins
// the perf-sensitive zero-copy path.
func TestBuildUpstreamRequest_NativeResponses_ModelMatches_NoRewriteNeeded(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := chat.NewOpenAIResponses()
	plan := withResponsesOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://api.openai.com",
		UpstreamModel: "gpt-4o",
		APIKey:        "sk-test",
	})
	rawBody := []byte(`{"model":"gpt-4o","input":"hi","reasoning":{"effort":"high"}}`)
	rc := &model.RequestContext{
		InboundProtocol: "responses",
		ResponsesMode:   model.ResponsesModeNativePassthrough,
		RawBody:         rawBody,
		Hints:           model.RoutingHints{Model: "gpt-4o"},
		Std: &model.StandardRequest{
			Model:     "gpt-4o",
			Reasoning: &model.Reasoning{Effort: "high"},
		},
	}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if err != nil {
		t.Fatalf("buildUpstreamRequest: %v", err)
	}
	body, _ := io.ReadAll(req.Body)
	if string(body) != string(rawBody) {
		t.Fatalf("model-match native path must zero-copy.\n got: %s\nwant: %s", body, rawBody)
	}
}
