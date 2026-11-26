package upstream

import (
	"errors"
	"net/http"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// G6 commit B (design/G6-ingress-raw-first.md §2.4/§2.5 R2): the convert
// fallback (adapter.BuildRequest over rc.Std) is the ONLY main path that
// could silently drop a decoder-admitted unknown item — rc.Std never
// contained it. The guard generalizes the gemini_native_parts_reject
// pattern: FeatureInventory non-empty + convert fallback → deterministic
// reject, landed in the SAME commit as the decoder admit (R2: 顺序不可拆).

func TestBuildUpstreamRequest_FeatureInventoryConvertGuardRejects(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := &translatorGuardCountingAdapter{}
	plan := model.AttemptPlan{
		BaseURL: "https://upstream.example",
		OutboundSpec: &model.OutboundSpec{
			OutboundProtocol: bindingspec.OutboundOpenAI,
			TranslatorKey:    bindingspec.TranslatorStandardToOpenAI,
		},
	}
	rc := &model.RequestContext{
		InboundProtocol: "responses",
		Std:             &model.StandardRequest{Model: "gpt-4o"},
	}
	rc.FeatureInventory.Add(model.FeatureMark{
		Kind:  model.FeatureKindResponsesItem,
		Value: "web_search_call",
		Path:  "$.input[1]",
	})

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if err == nil {
		t.Fatal("convert fallback with non-empty FeatureInventory must reject")
	}
	if req != nil {
		t.Fatalf("request=%+v, want nil", req)
	}
	if adapter.called {
		t.Fatal("adapter.BuildRequest must never run — that is the silent-drop hole the guard closes")
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err type=%T, want *model.APIError", err)
	}
	if apiErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("HTTPStatus=%d, want 400", apiErr.HTTPStatus)
	}
	if apiErr.Code != "unsupported_responses_item_type" {
		t.Fatalf("Code=%q, want unsupported_responses_item_type", apiErr.Code)
	}
	if apiErr.Param != "input[1].type" {
		t.Fatalf("Param=%q, want input[1].type", apiErr.Param)
	}
	// Commit C four-path consistency: the convert guard emits the same
	// shared-constructor bytes as decode-time / planner-error / L2 rejects.
	wantMsg := `unsupported_responses_item_type: Responses input item type "web_search_call" is not yet supported by gateway request parsing, and the responses_to_chat bridge cannot map it`
	if apiErr.Message != wantMsg {
		t.Fatalf("Message drifted from commit C bytes:\n got: %q\nwant: %q", apiErr.Message, wantMsg)
	}

	foundRejectDisposition := false
	for _, d := range rc.FieldDispositions {
		if d.Action == model.FieldActionRejected && d.Reason == "unsupported_responses_item_type" {
			foundRejectDisposition = true
		}
	}
	if !foundRejectDisposition {
		t.Fatalf("expected a rejected FieldDisposition, got %+v", rc.FieldDispositions)
	}
}

func TestBuildUpstreamRequest_EmptyInventoryConvertPathUnchanged(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := &translatorGuardCountingAdapter{}
	plan := model.AttemptPlan{
		BaseURL: "https://upstream.example",
		OutboundSpec: &model.OutboundSpec{
			OutboundProtocol: bindingspec.OutboundOpenAI,
			TranslatorKey:    bindingspec.TranslatorStandardToOpenAI,
		},
	}
	rc := &model.RequestContext{
		InboundProtocol: "responses",
		Std:             &model.StandardRequest{Model: "gpt-4o"},
	}
	if _, err := tr.buildUpstreamRequest(adapter, plan, rc); err != nil {
		t.Fatalf("empty inventory must leave the convert path untouched: %v", err)
	}
	if !adapter.called {
		t.Fatal("adapter.BuildRequest must have been invoked on the plain convert path")
	}
}
