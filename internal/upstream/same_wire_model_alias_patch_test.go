package upstream

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

func TestBuildUpstreamRequest_SameWireModelAliasPatchPreservesRawBodyShape(t *testing.T) {
	cases := []struct {
		name     string
		adapter  RequestAdapter
		plan     model.AttemptPlan
		rc       *model.RequestContext
		wantBody string
		wantURL  string
	}{
		{
			name:    "anthropic",
			adapter: chat.NewAnthropic(),
			plan: withAnthropicOutboundSpec(model.AttemptPlan{
				BaseURL:       "https://api.anthropic.test",
				UpstreamModel: "kimi-k2.7-code",
				APIKey:        "sk-ant-test",
			}),
			rc: &model.RequestContext{
				InboundProtocol:             "anthropic",
				RawBody:                     []byte(`{"system":[{"type":"text","text":"Claude Code","cache_control":{"type":"ephemeral"}}],"model":"alias-kimi","max_tokens":128,"thinking":{"type":"enabled"},"tools":[{"name":"lookup","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`),
				Hints:                       model.RoutingHints{Model: "alias-kimi"},
				RequiresUpstreamBodyRewrite: true,
				Std: &model.StandardRequest{
					Model:     "alias-kimi",
					MaxTokens: 128,
					Thinking:  json.RawMessage(`{"type":"enabled"}`),
				},
			},
			wantBody: `{"system":[{"type":"text","text":"Claude Code","cache_control":{"type":"ephemeral"}}],"model":"kimi-k2.7-code","max_tokens":128,"thinking":{"type":"enabled"},"tools":[{"name":"lookup","input_schema":{"type":"object"},"cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`,
		},
		{
			name:    "openai_chat",
			adapter: chat.NewOpenAI(),
			plan: withOpenAIOutboundSpec(model.AttemptPlan{
				BaseURL:       "https://api.openai.test",
				UpstreamModel: "gpt-real",
				APIKey:        "sk-test",
			}),
			rc: &model.RequestContext{
				InboundProtocol: "openai",
				RawBody:         []byte(`{"messages":[{"role":"user","content":"hi"}],"model":"gpt-alias","stream_options":{"include_usage":true},"future_field":{"nested":true}}`),
				Hints:           model.RoutingHints{Model: "gpt-alias"},
				Std:             &model.StandardRequest{Model: "gpt-alias"},
			},
			wantBody: `{"messages":[{"role":"user","content":"hi"}],"model":"gpt-real","stream_options":{"include_usage":true},"future_field":{"nested":true}}`,
		},
		{
			name:    "responses",
			adapter: chat.NewOpenAIResponses(),
			plan: withResponsesOutboundSpec(model.AttemptPlan{
				BaseURL:       "https://api.openai.test",
				UpstreamModel: "gpt-real",
				APIKey:        "sk-test",
			}),
			rc: &model.RequestContext{
				InboundProtocol: "responses",
				ResponsesMode:   model.ResponsesModeNativePassthrough,
				RawBody:         []byte(`{"input":"hi","model":"gpt-alias","previous_response_id":"resp_123","store":true,"reasoning":{"effort":"high"}}`),
				Hints:           model.RoutingHints{Model: "gpt-alias"},
				Std:             &model.StandardRequest{Model: "gpt-alias", PreviousResponseID: "resp_123"},
			},
			wantBody: `{"input":"hi","model":"gpt-real","previous_response_id":"resp_123","store":true,"reasoning":{"effort":"high"}}`,
		},
		{
			name:    "gemini",
			adapter: chat.NewGemini(),
			plan: withGeminiOutboundSpec(model.AttemptPlan{
				BaseURL:       "https://generativelanguage.googleapis.test",
				UpstreamModel: "gemini-real",
				APIKey:        "gemini-secret",
			}),
			rc: &model.RequestContext{
				InboundProtocol: "gemini",
				RawBody:         []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":1024}}}`),
				Hints:           model.RoutingHints{Model: "gemini-alias"},
				Std:             &model.StandardRequest{Model: "gemini-alias"},
			},
			wantBody: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":{"thinkingBudget":1024}}}`,
			wantURL:  "https://generativelanguage.googleapis.test/v1beta/models/gemini-real:generateContent",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
			req, err := tr.buildUpstreamRequest(tc.adapter, tc.plan, tc.rc)
			if err != nil {
				t.Fatalf("buildUpstreamRequest: %v", err)
			}
			body, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if string(body) != tc.wantBody {
				t.Fatalf("same-wire alias patch must preserve every byte except model value.\n got: %s\nwant: %s", body, tc.wantBody)
			}
			if tc.wantURL != "" && req.URL.String() != tc.wantURL {
				t.Fatalf("URL=%q want %q", req.URL.String(), tc.wantURL)
			}
		})
	}
}

func TestBuildUpstreamRequest_OpenAISameWireMaxTokensStillConverts(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := chat.NewOpenAI()
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://api.openai.test",
		UpstreamModel: "gpt-real",
		APIKey:        "sk-test",
	})
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         []byte(`{"model":"gpt-alias","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"future_field":{"must":"not-raw-pass"}}`),
		Hints:           model.RoutingHints{Model: "gpt-alias"},
		Std: &model.StandardRequest{
			Model:     "gpt-alias",
			MaxTokens: 20,
			Messages:  []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		},
	}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if err != nil {
		if apiErr, ok := err.(*model.APIError); ok && apiErr.Code == "unsupported_anthropic_bridge_field" {
			return
		}
		t.Fatalf("buildUpstreamRequest: %v", err)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	bodyText := string(body)
	if !strings.Contains(bodyText, `"model":"gpt-real"`) {
		t.Fatalf("convert path must still substitute upstream model, got %s", body)
	}
	if !strings.Contains(bodyText, `"max_completion_tokens":20`) {
		t.Fatalf("OpenAI max_tokens must be rewritten to max_completion_tokens, got %s", body)
	}
	if strings.Contains(bodyText, `"max_tokens"`) {
		t.Fatalf("raw max_tokens must not be sent to OpenAI same-wire upstream, got %s", body)
	}
	if strings.Contains(bodyText, `"future_field"`) {
		t.Fatalf("body was raw-passed despite rewrite trigger, got %s", body)
	}
}

func TestSameWireModelAliasPatchDoesNotApplyToCrossProtocolBridge(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := chat.NewOpenAI()
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://api.openai.test",
		UpstreamModel: "gpt-real",
		APIKey:        "sk-test",
	})
	plan.OutboundSpec.Bridge = bindingspec.BridgeAnthropicToOpenAIChat
	plan.OutboundSpec.TranslatorKey = bindingspec.TranslatorStandardToOpenAI
	rc := &model.RequestContext{
		InboundProtocol: "anthropic",
		RawBody:         []byte(`{"model":"claude-alias","max_tokens":128,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled"}}`),
		Hints:           model.RoutingHints{Model: "claude-alias"},
		Std: &model.StandardRequest{
			Model:     "claude-alias",
			MaxTokens: 128,
			Messages:  []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
			Thinking:  json.RawMessage(`{"type":"enabled"}`),
		},
	}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if err != nil {
		if apiErr, ok := err.(*model.APIError); ok && apiErr.Code == "unsupported_anthropic_bridge_field" {
			return
		}
		t.Fatalf("buildUpstreamRequest: %v", err)
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	bodyText := string(body)
	if strings.Contains(bodyText, `"thinking"`) || strings.Contains(bodyText, `"claude-alias"`) {
		t.Fatalf("cross-protocol bridge must convert instead of same-wire raw patch, got %s", body)
	}
}
