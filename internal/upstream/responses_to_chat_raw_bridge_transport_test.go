package upstream

import (
	"io"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestBuildUpstreamRequest_ResponsesToOpenAIChatBridgeUsesRawTranslator(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := &requestParamPolicyCountingAdapter{}
	rc := &model.RequestContext{
		InboundProtocol: bindingspec.InboundResponses,
		ResponsesMode:   model.ResponsesModeEmulated,
		RawBody: []byte(`{
			"model":"gpt-4o",
			"input":"hi",
			"max_output_tokens":32,
			"stream":true,
			"store":false
		}`),
		Hints: model.RoutingHints{Model: "gpt-4o"},
		Std: &model.StandardRequest{
			Model:     "gpt-4o",
			Messages:  []model.StandardMessage{{Role: "user"}},
			MaxTokens: 32,
			Stream:    true,
		},
	}
	plan := model.AttemptPlan{
		BaseURL:       "https://upstream.example",
		ProviderID:    "p",
		UpstreamModel: "glm-4.7",
		OutboundSpec: &model.OutboundSpec{
			BindingName:      "responses-openai-chat",
			OutboundProtocol: bindingspec.OutboundOpenAI,
			TranslatorKey:    bindingspec.TranslatorResponsesToChat,
			Bridge:           bindingspec.BridgeResponsesToChat,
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
	t.Logf("responses_to_chat raw bridge upstream body: %s", bodyText)
	for _, want := range []string{`"model":"glm-4.7"`, `"max_tokens":32`, `"stream":true`, `"include_usage":true`, `"messages"`} {
		if !strings.Contains(bodyText, want) {
			t.Fatalf("upstream body missing %s: %s", want, bodyText)
		}
	}
	for _, forbidden := range []string{`"input"`, `"store"`, `"max_completion_tokens"`} {
		if strings.Contains(bodyText, forbidden) {
			t.Fatalf("responses raw bridge leaked %s in body: %s", forbidden, bodyText)
		}
	}

	step := findDecisionStep(rc, "upstream", "build_path")
	if step == nil {
		t.Fatalf("missing upstream build_path decision step")
	}
	if step.Attributes["path"] != "responses_to_chat_raw_bridge" {
		t.Fatalf("path: got %v want responses_to_chat_raw_bridge attrs=%+v", step.Attributes["path"], step.Attributes)
	}
	t.Logf("responses_to_chat raw bridge build path: %s", step.Attributes["path"])
}

func TestBuildUpstreamRequest_ResponsesToOpenAIChatBridgeForwardsVideoContentPart(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := &requestParamPolicyCountingAdapter{}
	rc := &model.RequestContext{
		InboundProtocol: bindingspec.InboundResponses,
		ResponsesMode:   model.ResponsesModeEmulated,
		RawBody: []byte(`{
			"model":"kimi-k2.5",
			"input":[{"type":"message","role":"user","content":[
				{"type":"input_video","video_url":{"url":"data:video/mp4;base64,AAAA","detail":"high"}}
			]}]
		}`),
		Hints: model.RoutingHints{Model: "kimi-k2.5"},
		Std: &model.StandardRequest{
			Model:    "kimi-k2.5",
			Messages: []model.StandardMessage{{Role: "user", Content: []byte(`"std path must not be used"`)}},
		},
	}
	plan := model.AttemptPlan{
		BaseURL:       "https://upstream.example",
		ProviderID:    "p",
		UpstreamModel: "kimi-k2.5",
		OutboundSpec: &model.OutboundSpec{
			BindingName:      "responses-openai-chat",
			OutboundProtocol: bindingspec.OutboundOpenAI,
			TranslatorKey:    bindingspec.TranslatorResponsesToChat,
			Bridge:           bindingspec.BridgeResponsesToChat,
		},
	}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if err != nil {
		t.Fatalf("buildUpstreamRequest: %v", err)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	bodyText := string(body)
	wantVideoPart := `"content":[{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AAAA","detail":"high"}}]`
	if !strings.Contains(bodyText, wantVideoPart) {
		t.Fatalf("upstream body missing translated video_url part %s: %s", wantVideoPart, bodyText)
	}
	for _, forbidden := range []string{`"input_video"`, `"std path must not be used"`} {
		if strings.Contains(bodyText, forbidden) {
			t.Fatalf("raw bridge upstream body leaked %s: %s", forbidden, bodyText)
		}
	}
	if adapter.rawCalls != 1 || adapter.buildCalls != 0 {
		t.Fatalf("rawCalls=%d buildCalls=%d, want raw=1 build=0", adapter.rawCalls, adapter.buildCalls)
	}
	step := findDecisionStep(rc, "upstream", "build_path")
	if step == nil || step.Attributes["path"] != "responses_to_chat_raw_bridge" {
		t.Fatalf("build path step=%+v, want responses_to_chat_raw_bridge", step)
	}
	t.Logf("responses_to_chat video upstream body: %s", bodyText)
}

func TestBuildUpstreamRequest_ResponsesToOpenAIChatBridgeRawRejectBecomesAPIError(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := &requestParamPolicyCountingAdapter{}
	rc := &model.RequestContext{
		InboundProtocol: bindingspec.InboundResponses,
		ResponsesMode:   model.ResponsesModeEmulated,
		RawBody:         []byte(`{"model":"gpt-4o","input":[{"type":"agentic_magic","content":"hidden"}]}`),
		Hints:           model.RoutingHints{Model: "gpt-4o"},
		Std:             &model.StandardRequest{Model: "gpt-4o"},
	}
	plan := model.AttemptPlan{
		BaseURL:       "https://upstream.example",
		ProviderID:    "p",
		UpstreamModel: "gpt-4o",
		OutboundSpec: &model.OutboundSpec{
			BindingName:      "responses-openai-chat",
			OutboundProtocol: bindingspec.OutboundOpenAI,
			TranslatorKey:    bindingspec.TranslatorResponsesToChat,
			Bridge:           bindingspec.BridgeResponsesToChat,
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
	if apiErr.Code != "unsupported_responses_item_type" || apiErr.Param != "input[0].type" {
		t.Fatalf("unexpected API error: %+v", apiErr)
	}
	if adapter.rawCalls != 0 || adapter.buildCalls != 0 {
		t.Fatalf("rawCalls=%d buildCalls=%d, want no upstream build", adapter.rawCalls, adapter.buildCalls)
	}
}
