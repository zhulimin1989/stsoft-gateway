package upstream

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestBuildUpstreamRequest_AnthropicToOpenAIChatBridgeUsesRawTranslator(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := &requestParamPolicyCountingAdapter{}
	rc := &model.RequestContext{
		InboundProtocol: bindingspec.InboundAnthropic,
		RawBody: []byte(`{
			"model":"claude-3-5-sonnet",
			"max_tokens":32,
			"system":[{"type":"text","text":"system","cache_control":{"type":"ephemeral"}}],
			"messages":[{"role":"user","content":"hi"}]
		}`),
		Hints: model.RoutingHints{Model: "claude-3-5-sonnet"},
		Std:   &model.StandardRequest{Model: "claude-3-5-sonnet"},
	}
	plan := model.AttemptPlan{
		BaseURL:       "https://upstream.example",
		ProviderID:    "p",
		UpstreamModel: "gpt-4o",
		OutboundSpec: &model.OutboundSpec{
			BindingName:      "anthropic-openai",
			OutboundProtocol: bindingspec.OutboundOpenAI,
			TranslatorKey:    bindingspec.TranslatorStandardToOpenAI,
			Bridge:           bindingspec.BridgeAnthropicToOpenAIChat,
		},
	}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if err != nil {
		t.Fatalf("buildUpstreamRequest: %v", err)
	}
	if req == nil {
		t.Fatal("request=nil")
	}
	if adapter.rawCalls != 1 || adapter.buildCalls != 0 {
		t.Fatalf("rawCalls=%d buildCalls=%d, want raw=1 build=0", adapter.rawCalls, adapter.buildCalls)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	bodyText := string(body)
	for _, want := range []string{`"model":"gpt-4o"`, `"max_completion_tokens":32`, `"role":"system"`, `"content":"system"`} {
		if !strings.Contains(bodyText, want) {
			t.Fatalf("upstream body missing %s: %s", want, bodyText)
		}
	}
	if strings.Contains(bodyText, "cache_control") || strings.Contains(bodyText, "max_tokens") {
		t.Fatalf("raw bridge leaked stripped/renamed fields: %s", bodyText)
	}
	if d := dispositionFor(rc, "$.system[0].cache_control"); d == nil {
		t.Fatalf("expected cache_control FieldDisposition, got %+v", rc.FieldDispositions)
	}
}

func TestBuildUpstreamRequest_AnthropicToOpenAIChatBridgeRawRejectBecomesAPIError(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := &requestParamPolicyCountingAdapter{}
	rc := &model.RequestContext{
		InboundProtocol: bindingspec.InboundAnthropic,
		RawBody: []byte(`{
			"model":"claude-3-5-sonnet",
			"max_tokens":32,
			"top_k":4,
			"messages":[{"role":"user","content":"hi"}]
		}`),
		Hints: model.RoutingHints{Model: "claude-3-5-sonnet"},
		Std:   &model.StandardRequest{Model: "claude-3-5-sonnet"},
	}
	plan := model.AttemptPlan{
		BaseURL:       "https://upstream.example",
		ProviderID:    "p",
		UpstreamModel: "gpt-4o",
		OutboundSpec: &model.OutboundSpec{
			BindingName:      "anthropic-openai",
			OutboundProtocol: bindingspec.OutboundOpenAI,
			TranslatorKey:    bindingspec.TranslatorStandardToOpenAI,
			Bridge:           bindingspec.BridgeAnthropicToOpenAIChat,
		},
	}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if req != nil {
		t.Fatalf("request=%+v, want nil", req)
	}
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError, got %T: %v", err, err)
	}
	if apiErr.Code != "unsupported_anthropic_bridge_field" || apiErr.Param != "top_k" || apiErr.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("unexpected API error: %+v", apiErr)
	}
	if adapter.rawCalls != 0 || adapter.buildCalls != 0 {
		t.Fatalf("rawCalls=%d buildCalls=%d, want no upstream build", adapter.rawCalls, adapter.buildCalls)
	}
}
