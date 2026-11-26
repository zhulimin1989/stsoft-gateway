package upstream

import (
	"bytes"
	"errors"
	"net/http"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/model"
)

type requestParamPolicyCountingAdapter struct {
	buildCalls int
	rawCalls   int
}

func (a *requestParamPolicyCountingAdapter) BuildRequest(plan model.AttemptPlan, _ *model.StandardRequest) (*http.Request, error) {
	a.buildCalls++
	return http.NewRequest(http.MethodPost, plan.BaseURL, http.NoBody)
}

func (a *requestParamPolicyCountingAdapter) BuildRequestRaw(plan model.AttemptPlan, body []byte) (*http.Request, error) {
	a.rawCalls++
	return http.NewRequest(http.MethodPost, plan.BaseURL, bytes.NewReader(body))
}

func (a *requestParamPolicyCountingAdapter) Name() string { return "request_param_policy_counting" }

func TestBuildUpstreamRequest_RequestParamPolicyRejectBlocksRawPath(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	n := 2
	cases := []struct {
		name string
		plan model.AttemptPlan
		rc   *model.RequestContext
	}{
		{
			name: "zero_copy_fast_path",
			plan: requestParamPolicyRejectPlan(withOpenAIOutboundSpec(model.AttemptPlan{
				BaseURL:       "https://upstream.example",
				UpstreamModel: "gpt-4o",
			}), "n", rejectNPolicy()),
			rc: &model.RequestContext{
				InboundProtocol: "openai",
				RawBody:         []byte(`{"model":"gpt-4o","messages":[],"n":2}`),
				Hints:           model.RoutingHints{Model: "gpt-4o"},
				Std:             &model.StandardRequest{Model: "gpt-4o", N: &n},
			},
		},
		{
			name: "responses_native_passthrough",
			plan: requestParamPolicyRejectPlan(withResponsesOutboundSpec(model.AttemptPlan{
				BaseURL:       "https://upstream.example",
				UpstreamModel: "gpt-4o",
			}), "n", rejectNPolicy()),
			rc: &model.RequestContext{
				InboundProtocol: "responses",
				ResponsesMode:   model.ResponsesModeNativePassthrough,
				RawBody:         []byte(`{"model":"gpt-4o","input":"hi","n":2}`),
				Hints:           model.RoutingHints{Model: "gpt-4o"},
				Std:             &model.StandardRequest{Model: "gpt-4o", N: &n},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
			adapter := &requestParamPolicyCountingAdapter{}

			req, err := tr.buildUpstreamRequest(adapter, tc.plan, tc.rc)
			if req != nil {
				t.Fatalf("request = %+v, want nil", req)
			}
			assertUnsupportedParamError(t, err, "n")
			if adapter.rawCalls != 0 {
				t.Fatalf("raw adapter called %d time(s), want 0", adapter.rawCalls)
			}
			if adapter.buildCalls != 0 {
				t.Fatalf("BuildRequest called %d time(s), want 0", adapter.buildCalls)
			}
			assertRejectedDisposition(t, tc.rc, "n", "request_param_policy")
			if tc.rc.RequiresUpstreamBodyRewrite {
				t.Fatal("reject action must not be converted into a rewriteable request")
			}
		})
	}
}

func TestBuildUpstreamRequest_SameWireDefaultSkipsRequestParamPolicyReject(t *testing.T) {
	n := 2
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := &requestParamPolicyCountingAdapter{}
	plan := requestParamPolicyRejectPlan(withOpenAIOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://upstream.example",
		UpstreamModel: "gpt-4o",
	}), "n", rejectNPolicy())
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         []byte(`{"model":"gpt-4o","messages":[],"n":2}`),
		Hints:           model.RoutingHints{Model: "gpt-4o"},
		Std:             &model.StandardRequest{Model: "gpt-4o", N: &n},
	}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if err != nil {
		t.Fatalf("same-wire default must skip request_param_policy reject, got: %v", err)
	}
	if req == nil {
		t.Fatal("request = nil, want raw upstream request")
	}
	if adapter.rawCalls != 1 {
		t.Fatalf("raw adapter called %d time(s), want 1", adapter.rawCalls)
	}
	if adapter.buildCalls != 0 {
		t.Fatalf("BuildRequest called %d time(s), want 0", adapter.buildCalls)
	}
	if len(rc.FieldDispositions) != 0 {
		t.Fatalf("same-wire default must not record local param-policy disposition, got %+v", rc.FieldDispositions)
	}
	if rc.RequiresUpstreamBodyRewrite {
		t.Fatal("same-wire default must not force local rewrite")
	}
}

func TestBuildUpstreamRequest_RequestParamPolicyRejectBlocksConvertPath(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	n := 2
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := &requestParamPolicyCountingAdapter{}
	plan := requestParamPolicyRejectPlan(withOpenAIOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://upstream.example",
		UpstreamModel: "gpt-4o",
	}), "n", rejectNPolicy())
	plan.OutboundSpec.TranslatorKey = bindingspec.TranslatorStandardToOpenAI
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		Hints:           model.RoutingHints{Model: "gpt-4o"},
		Std:             &model.StandardRequest{Model: "gpt-4o", N: &n},
	}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if req != nil {
		t.Fatalf("request = %+v, want nil", req)
	}
	assertUnsupportedParamError(t, err, "n")
	if adapter.buildCalls != 0 {
		t.Fatalf("BuildRequest called %d time(s), want 0", adapter.buildCalls)
	}
	if adapter.rawCalls != 0 {
		t.Fatalf("raw adapter called %d time(s), want 0", adapter.rawCalls)
	}
}

func TestBuildUpstreamRequest_GeminiRawEligibleWithRejectPolicyStillRejects(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	n := 2
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := &requestParamPolicyCountingAdapter{}
	plan := requestParamPolicyRejectPlan(withGeminiOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://generativelanguage.googleapis.com",
		UpstreamModel: "gemini-1.5-pro",
	}), "n", rejectNPolicy())
	rc := &model.RequestContext{
		InboundProtocol: "gemini",
		RawBody:         []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"candidateCount":2}}`),
		Hints:           model.RoutingHints{Model: "gemini-1.5-pro"},
		Std:             &model.StandardRequest{Model: "gemini-1.5-pro", N: &n},
	}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if req != nil {
		t.Fatalf("request = %+v, want nil", req)
	}
	assertUnsupportedParamError(t, err, "n")
	if adapter.rawCalls != 0 {
		t.Fatalf("raw adapter called %d time(s), want 0", adapter.rawCalls)
	}
	if adapter.buildCalls != 0 {
		t.Fatalf("BuildRequest called %d time(s), want 0", adapter.buildCalls)
	}
	assertRejectedDisposition(t, rc, "n", "request_param_policy")
	if rc.RequiresUpstreamBodyRewrite {
		t.Fatal("reject action must not force rewrite before Gemini raw guard")
	}
}

func TestBuildUpstreamRequest_RequestParamPolicyRejectRecordsDisposition(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	n := 2
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := &requestParamPolicyCountingAdapter{}
	plan := requestParamPolicyRejectPlan(withOpenAIOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://upstream.example",
		ProviderID:    "moonshot",
		UpstreamModel: "gpt-4o",
	}), "n", rejectNPolicy())
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         []byte(`{"model":"gpt-4o","messages":[],"n":2}`),
		Hints:           model.RoutingHints{Model: "gpt-4o"},
		Std:             &model.StandardRequest{Model: "gpt-4o", N: &n},
	}

	_, err := tr.buildUpstreamRequest(adapter, plan, rc)
	assertUnsupportedParamError(t, err, "n")
	assertRejectedDisposition(t, rc, "n", "request_param_policy")
	got := rc.FieldDispositions[0]
	if got.FieldPath != "$.n" || got.ClientValue != "2" || got.UpstreamValue != "2" {
		t.Fatalf("reject disposition lost param/value evidence: %+v", got)
	}
	if got.ProviderID != "moonshot" || got.BindingName != "openai-chat-test" || got.ProtocolTo != "openai" {
		t.Fatalf("reject disposition lost routing evidence: %+v", got)
	}
	if rc.RequiresUpstreamBodyRewrite {
		t.Fatal("reject action must not mark request as rewriteable")
	}
}

func TestBuildUpstreamRequest_CompatibilityDisabledWarningActionRejects(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")
	temperature := 0.7
	disabled := false
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := &requestParamPolicyCountingAdapter{}
	plan := requestParamPolicyRejectPlan(withOpenAIOutboundSpec(model.AttemptPlan{
		BaseURL:       "https://upstream.example",
		UpstreamModel: "gpt-4o",
	}), "temperature", fixedSamplingPolicyForEvidenceTest("1"))
	plan.OutboundSpec.CompatibilityMode = &capabilityprofile.CompatibilityMode{OpenAIClientDefaults: &disabled}
	rc := &model.RequestContext{
		InboundProtocol: "openai",
		RawBody:         []byte(`{"model":"gpt-4o","messages":[],"temperature":0.7}`),
		Hints:           model.RoutingHints{Model: "gpt-4o"},
		Std:             &model.StandardRequest{Model: "gpt-4o", Temperature: &temperature},
	}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if req != nil {
		t.Fatalf("request = %+v, want nil", req)
	}
	assertUnsupportedParamError(t, err, "temperature")
	if adapter.rawCalls != 0 || adapter.buildCalls != 0 {
		t.Fatalf("adapter was called despite compatibility-disabled reject: raw=%d build=%d", adapter.rawCalls, adapter.buildCalls)
	}
	assertRejectedDisposition(t, rc, "temperature", "request_param_policy_compatibility_disabled")
	if rc.RequiresUpstreamBodyRewrite {
		t.Fatal("compatibility-disabled warning action must reject, not force rewrite")
	}
}

func requestParamPolicyRejectPlan(plan model.AttemptPlan, param string, policy capabilityprofile.RequestParamPolicy) model.AttemptPlan {
	plan.OutboundSpec.RequestParamPolicy = map[string]capabilityprofile.RequestParamPolicy{param: policy}
	return plan
}

func rejectNPolicy() capabilityprofile.RequestParamPolicy {
	return capabilityprofile.RequestParamPolicy{
		Category:         capabilityprofile.ParamPolicyCategoryGenerationCount,
		UpstreamBehavior: capabilityprofile.ParamPolicyUpstreamFixed,
		FixedValue:       "1",
		OnEqual:          capabilityprofile.ParamPolicyActionOmit,
		OnMismatch:       capabilityprofile.ParamPolicyActionReject,
	}
}

func assertUnsupportedParamError(t *testing.T, err error, param string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected unsupported_param error, got nil")
	}
	var apiErr *model.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error = %T %v, want model.APIError", err, err)
	}
	if apiErr.HTTPStatus != http.StatusBadRequest ||
		apiErr.Type != model.ErrUnsupportedParam.Type ||
		apiErr.Code != model.ErrUnsupportedParam.Code ||
		apiErr.Param != param {
		t.Fatalf("error = %+v, want unsupported_param for %q", apiErr, param)
	}
}

func assertRejectedDisposition(t *testing.T, rc *model.RequestContext, param, reason string) {
	t.Helper()
	for _, got := range rc.FieldDispositions {
		if got.Param == param && got.Action == model.FieldActionRejected && got.Reason == reason {
			return
		}
	}
	t.Fatalf("missing rejected disposition for param=%q reason=%q: %+v", param, reason, rc.FieldDispositions)
}
