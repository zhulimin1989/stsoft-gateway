package dispatch

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/ingress"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// post-planner Native vs Compatible enforcement.
//
// Native binding (api_type=openai_responses) → mode flips, stateful
//   fields are honored. No 400.
//
// Compatible binding (any other api_type) → stateful fields trigger
//   400 with code responses_native_required. Without stateful fields,
//   Compatible passes through.
//
// 2026-05-26: env-gated strict mode (GATEWAY_RESPONSES_COMPATIBLE_STRICT)
// removed. Reject is the only behavior — silent strip was misleading
// clients into thinking server-side state resumed when it didn't.

func TestEnforceResponsesContract_NativeBinding_FlipsMode_NoError(t *testing.T) {
	rc := &model.RequestContext{
		RequestID:        "req-1",
		ResponseContract: model.ResponseContractResponses,
		ResponsesMode:    model.ResponsesModeCompatible, // decoder default
		Std: &model.StandardRequest{
			PreviousResponseID: "resp_abc",
			Reasoning:          &model.Reasoning{Effort: "high"},
		},
	}
	plan := model.AttemptPlan{ResolvedApiType: "openai_responses", ResponsesMode: model.ResponsesModeForApiType("openai_responses")}

	err := enforceResponsesContract(rc, plan)
	if err != nil {
		t.Fatalf("native binding must accept stateful fields; got %v", err)
	}
	if rc.ResponsesMode != model.ResponsesModeNativePassthrough {
		t.Errorf("ResponsesMode: want native_passthrough, got %q", rc.ResponsesMode)
	}
}

func TestEnforceResponsesContract_CompatibleBinding_StatefulFields_Rejects(t *testing.T) {
	cases := []struct {
		name string
		std  *model.StandardRequest
	}{
		{
			"previous_response_id present",
			&model.StandardRequest{PreviousResponseID: "resp_abc"},
		},
		{
			"store flag set",
			func() *model.StandardRequest { b := true; return &model.StandardRequest{Store: &b} }(),
		},
		{
			"truncation set",
			&model.StandardRequest{Truncation: "auto"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc := &model.RequestContext{
				RequestID:        "req-1",
				ResponseContract: model.ResponseContractResponses,
				ResponsesMode:    model.ResponsesModeCompatible,
				Std:              tc.std,
			}
			plan := model.AttemptPlan{ResolvedApiType: "openai", ResponsesMode: model.ResponsesModeForApiType("openai")} // not native

			err := enforceResponsesContract(rc, plan)
			if err == nil {
				t.Fatal("Compatible mode with stateful field must 400")
			}
			if err.Code != "responses_native_required" {
				t.Errorf("error code: got %q want responses_native_required", err.Code)
			}
			if err.HTTPStatus != 400 {
				t.Errorf("http status: got %d want 400", err.HTTPStatus)
			}
			if err.RequestID != "req-1" {
				t.Errorf("request_id propagation broken: %q", err.RequestID)
			}
		})
	}
}

// Reasoning alone is NOT stateful (reasoning_effort is chat-completions
// compatible). Compatible binding must accept reasoning-only requests.
func TestEnforceResponsesContract_CompatibleBinding_ReasoningOnly_Passes(t *testing.T) {
	rc := &model.RequestContext{
		RequestID:        "req-1",
		ResponseContract: model.ResponseContractResponses,
		ResponsesMode:    model.ResponsesModeCompatible,
		Std:              &model.StandardRequest{Reasoning: &model.Reasoning{Effort: "high"}},
	}
	plan := model.AttemptPlan{ResolvedApiType: "openai", ResponsesMode: model.ResponsesModeForApiType("openai")}

	err := enforceResponsesContract(rc, plan)
	if err != nil {
		t.Errorf("reasoning-only Compatible request must pass; got %v", err)
	}
}

func TestEnforceResponsesContract_CompatibleBinding_NoStatefulFields_Passes(t *testing.T) {
	rc := &model.RequestContext{
		RequestID:        "req-1",
		ResponseContract: model.ResponseContractResponses,
		ResponsesMode:    model.ResponsesModeCompatible,
		Std:              &model.StandardRequest{Model: "gpt-4o"},
	}
	plan := model.AttemptPlan{ResolvedApiType: "openai", ResponsesMode: model.ResponsesModeForApiType("openai")}

	err := enforceResponsesContract(rc, plan)
	if err != nil {
		t.Fatalf("stateless Compatible request must pass; got %v", err)
	}
	if rc.ResponsesMode != model.ResponsesModeCompatible {
		t.Errorf("ResponsesMode: stayed %q (expected compatible)", rc.ResponsesMode)
	}
}

func TestPR0ResponsesFailureMatrix_CurrentAdmissionResults(t *testing.T) {
	upstreamHits := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl-pr0",
			"object":"chat.completion",
			"created":1710000000,
			"model":"gpt-4o",
			"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}
		}`))
	}))
	defer up.Close()

	d := newPR0ResponsesMatrixDispatcher(up.URL)

	tests := []struct {
		name            string
		rc              *model.RequestContext
		wantStatus      int
		wantErrorCode   string
		wantRejectStage string
		wantMissing     string
	}{
		{
			name:       "responses_basic_200",
			rc:         decodePR0ResponsesContext(t, `{"model":"gpt-4o","input":"hello"}`),
			wantStatus: http.StatusOK,
		},
		{
			name: "responses_function_tools_passthrough_200",
			rc: decodePR0ResponsesContext(t, `{
					"model":"gpt-4o",
					"input":"hello",
					"tools":[{"type":"function","name":"lookup_order","parameters":{"type":"object","properties":{"order_id":{"type":"string"}},"required":["order_id"]}}]
				}`),
			wantStatus: http.StatusOK,
		},
		{
			name: "responses_reasoning_emulated_200",
			rc: decodePR0ResponsesContext(t, `{
						"model":"gpt-4o",
						"input":"hello",
						"reasoning":{"effort":"medium"}
					}`),
			wantStatus: http.StatusOK,
		},
		{
			name: "responses_store_emulated_200",
			rc: decodePR0ResponsesContext(t, `{
						"model":"gpt-4o",
						"input":"hello",
					"store":true
				}`),
			wantStatus: http.StatusOK,
		},
		{
			name: "chat_tools_control_200",
			rc: decodePR0ChatContext(t, `{
				"model":"gpt-4o",
				"messages":[{"role":"user","content":"hello"}],
				"tools":[{"type":"function","function":{"name":"lookup_order","parameters":{"type":"object","properties":{"order_id":{"type":"string"}},"required":["order_id"]}}}]
			}`),
			wantStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest("POST", "/", nil)

			d.Dispatch(w, r, tt.rc)

			if tt.wantStatus == http.StatusOK {
				if w.Code != http.StatusOK {
					t.Fatalf("status: got %d want 200; body=%s", w.Code, w.Body.String())
				}
				return
			}

			assertPR0ErrorBody(t, w, tt.wantStatus, tt.wantErrorCode, tt.wantRejectStage, tt.wantMissing)
		})
	}

	if upstreamHits != 5 {
		t.Fatalf("expected responses_basic, responses_tools, responses_reasoning, responses_store, and chat_tools_control to reach upstream, got %d hits", upstreamHits)
	}
}

type pr0ErrorEnvelope struct {
	Error struct {
		Type     string         `json:"type"`
		Code     string         `json:"code"`
		Metadata map[string]any `json:"metadata"`
	} `json:"error"`
}

func assertPR0ErrorBody(t *testing.T, w *httptest.ResponseRecorder, wantStatus int, wantCode, wantRejectStage, wantMissing string) pr0ErrorEnvelope {
	t.Helper()
	if w.Code != wantStatus {
		t.Fatalf("status: got %d want %d; body=%s", w.Code, wantStatus, w.Body.String())
	}
	var got pr0ErrorEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode error body: %v body=%s", err, w.Body.String())
	}
	if got.Error.Type != "invalid_request_error" {
		t.Fatalf("error.type: got %q want invalid_request_error; body=%s", got.Error.Type, w.Body.String())
	}
	if got.Error.Code != wantCode {
		t.Fatalf("error.code: got %q want %q; body=%s", got.Error.Code, wantCode, w.Body.String())
	}
	if wantRejectStage != "" {
		if got.Error.Metadata["reject_stage"] != wantRejectStage {
			t.Fatalf("metadata.reject_stage: got %v want %q; body=%s", got.Error.Metadata["reject_stage"], wantRejectStage, w.Body.String())
		}
	}
	if wantMissing != "" {
		if got.Error.Metadata["missing_capability"] != wantMissing {
			t.Fatalf("metadata.missing_capability: got %v want %q; body=%s", got.Error.Metadata["missing_capability"], wantMissing, w.Body.String())
		}
	}
	return got
}

func newPR0ResponsesMatrixDispatcher(upstreamURL string) *Dispatcher {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: upstreamURL, Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{{
		ID: "k1", ProviderID: "openai", Plaintext: "secret", Status: "enabled", Priority: 1,
	}})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot{
		"openai": {
			ID:      "openai",
			Status:  "active",
			BaseURL: upstreamURL,
			ProtocolBindings: []configsync.ProtocolBinding{
				{
					Name:               "responses-to-chat-base",
					Priority:           100,
					OutboundProtocol:   bindingspec.OutboundOpenAI,
					AuthScheme:         bindingspec.AuthBearer,
					TranslatorKey:      bindingspec.TranslatorResponsesToChat,
					Bridge:             bindingspec.BridgeResponsesToChat,
					CapabilityProfiles: []string{"openai.chat_completions.full"},
					Accepts: []configsync.BindingAccept{{
						Protocol:        bindingspec.InboundResponses,
						Capabilities:    []string{bindingspec.CapabilityChat},
						RequestContract: bindingspec.ContractResponses,
					}},
				},
				{
					Name:               "openai-chat-base",
					Priority:           100,
					OutboundProtocol:   bindingspec.OutboundOpenAI,
					AuthScheme:         bindingspec.AuthBearer,
					TranslatorKey:      bindingspec.TranslatorPassthrough,
					CapabilityProfiles: []string{"openai.chat_completions.base"},
					Accepts: []configsync.BindingAccept{{
						Protocol:        bindingspec.InboundOpenAI,
						Capabilities:    []string{bindingspec.CapabilityChat},
						RequestContract: bindingspec.ContractChatCompletions,
					}},
				},
			},
		},
	})

	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 5000, StreamTimeoutMs: 5000}, adapters)
	return NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, nil, adapters, nil)
}

func decodePR0ResponsesContext(t *testing.T, body string) *model.RequestContext {
	t.Helper()
	rc, err := ingress.DecodeResponsesRequest(httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body)))
	if err != nil {
		t.Fatalf("DecodeResponsesRequest: %v", err)
	}
	rc.EndpointApiType = bindingspec.OutboundOpenAIResponses
	rc.Capability = bindingspec.CapabilityChat
	rc.RequestContract = bindingspec.ContractResponses
	rc.RequestRequirement = model.BuildRequestRequirement(rc)
	return rc
}

func decodePR0ChatContext(t *testing.T, body string) *model.RequestContext {
	t.Helper()
	rc, err := ingress.DecodeCompletionRequest(httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body)))
	if err != nil {
		t.Fatalf("DecodeCompletionRequest: %v", err)
	}
	rc.EndpointApiType = bindingspec.OutboundOpenAI
	rc.Capability = bindingspec.CapabilityChat
	rc.RequestContract = bindingspec.ContractChatCompletions
	rc.RequestRequirement = model.BuildRequestRequirement(rc)
	return rc
}
