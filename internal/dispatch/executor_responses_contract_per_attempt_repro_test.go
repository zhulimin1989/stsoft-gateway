package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// 2026-05-26 #52 reproducer: stateful Responses request fallback bypass.
//
// dispatch.go's enforceResponsesContract only runs at dispatch entry
// with plans[0]. executor refreshes rc.ResponsesMode per-attempt
// (executor.go:495) but does NOT re-check the contract. Planner is
// explicitly allowed to produce mixed plan lists (native first,
// compatible fallback) — see planner_responses_mode_test.go.
//
// Net effect: when plans[0]=Native succeeds at the entry gate (request
// has previous_response_id, Native binding allows it), then plans[0]
// fails at attempt time (e.g., 502), executor falls through to
// plans[1]=Compatible. The Compatible attempt runs the stateful
// request anyway — bypassing the P0-2 responses_native_required gate.
//
// Test pins: after the fix, plans[1] (Compatible) must be SKIPPED when
// the request carries stateful fields, NOT executed.

// stubTransport502ThenTrack returns 502 on the FIRST call (retryable
// failure that triggers fallback) and records every subsequent call so
// the test can verify the bypass behaviour.
type stubTransport502ThenTrack struct {
	calls        int
	plansSeen    []model.AttemptPlan
	statefulSeen []bool // whether rc.Std had stateful fields at attempt time
}

func (s *stubTransport502ThenTrack) Do(_ context.Context, plan model.AttemptPlan, rc *model.RequestContext) *model.UpstreamResult {
	s.calls++
	s.plansSeen = append(s.plansSeen, plan)
	s.statefulSeen = append(s.statefulSeen, rc.Std != nil && rc.Std.PreviousResponseID != "")
	if s.calls == 1 {
		// Retryable 502 — triggers fallback (ShouldFallback() returns true).
		return &model.UpstreamResult{StatusCode: 502, Error: fmt.Errorf("upstream 502")}
	}
	return &model.UpstreamResult{Success: true, StatusCode: 200, Body: []byte(`{"choices":[]}`)}
}

func (s *stubTransport502ThenTrack) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return &model.UpstreamResult{Success: true, StatusCode: 200, Streamed: true}
}

// TestExecutor_ResponsesContract_StatefulFallbackToCompatible_MustBeRejected
// is the canary for #52. Plan list = [native, compatible]; request has
// previous_response_id (stateful). Native attempt 502s and executor
// falls through. Compatible attempt MUST be skipped — anything else is
// the bypass bug.
func TestExecutor_ResponsesContract_StatefulFallbackToCompatible_MustBeRejected(t *testing.T) {
	transport := &stubTransport502ThenTrack{}
	e := newTestExecutor(transport)

	rc := model.NewRequestContext(60000)
	rc.ResponseContract = model.ResponseContractResponses
	rc.ResponsesMode = model.ResponsesModeNativePassthrough
	rc.Std = &model.StandardRequest{
		Model:              "gpt-4o",
		Messages:           []model.StandardMessage{{Role: "user"}},
		PreviousResponseID: "resp_abc", // stateful — must NOT execute on Compatible binding
	}

	plans := []model.AttemptPlan{
		{
			ProviderID:      "openai-native",
			KeyID:           "key-native",
			LogicalModel:    "gpt-4o",
			UpstreamModel:   "gpt-4o",
			BaseURL:         "http://native",
			APIKey:          "secret",
			ResolvedApiType: "openai_responses",
			ResponsesMode:   model.ResponsesModeForApiType("openai_responses"),
		},
		{
			ProviderID:      "openai-compat",
			KeyID:           "key-compat",
			LogicalModel:    "gpt-4o",
			UpstreamModel:   "gpt-4o",
			BaseURL:         "http://compat",
			APIKey:          "secret",
			ResolvedApiType: "openai",
			ResponsesMode:   model.ResponsesModeForApiType("openai"),
		},
	}

	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	// Native attempt should fire once (and 502).
	if transport.calls == 0 {
		t.Fatalf("expected native attempt to fire; transport.calls=%d", transport.calls)
	}
	// The bug: transport.calls == 2 means Compatible attempt also ran
	// despite stateful fields present. After fix: transport.calls == 1
	// (Compatible skipped at per-attempt re-check).
	if transport.calls > 1 {
		t.Fatalf("stateful Responses request must NOT execute against Compatible fallback; "+
			"transport.calls=%d, plans seen=%+v, stateful flag at each attempt=%+v",
			transport.calls, providerSeen(transport.plansSeen), transport.statefulSeen)
	}
}

// Companion: when the request has NO stateful fields, Compatible
// fallback IS allowed (the bug only applies to stateful requests).
// Pins that the fix doesn't over-reject.
func TestExecutor_ResponsesContract_StatelessFallbackToCompatible_StillWorks(t *testing.T) {
	transport := &stubTransport502ThenTrack{}
	e := newTestExecutor(transport)

	rc := model.NewRequestContext(60000)
	rc.ResponseContract = model.ResponseContractResponses
	rc.ResponsesMode = model.ResponsesModeNativePassthrough
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user"}},
		// no stateful fields
	}

	plans := []model.AttemptPlan{
		{
			ProviderID:      "openai-native",
			KeyID:           "key-native",
			LogicalModel:    "gpt-4o",
			UpstreamModel:   "gpt-4o",
			BaseURL:         "http://native",
			APIKey:          "secret",
			ResolvedApiType: "openai_responses",
			ResponsesMode:   model.ResponsesModeForApiType("openai_responses"),
		},
		{
			ProviderID:      "openai-compat",
			KeyID:           "key-compat",
			LogicalModel:    "gpt-4o",
			UpstreamModel:   "gpt-4o",
			BaseURL:         "http://compat",
			APIKey:          "secret",
			ResolvedApiType: "openai",
			ResponsesMode:   model.ResponsesModeForApiType("openai"),
		},
	}

	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if transport.calls != 2 {
		t.Fatalf("stateless request: both plans should execute on fallback; calls=%d", transport.calls)
	}
}

// Companion: builtin tools (web_search/code_interpreter/file_search)
// trigger the same fallback bypass. enforceResponsesContract rejects
// them at entry gate against plans[0]=Compatible, but if plans[0]=Native
// (passes), then fallback to Compatible should ALSO reject — same
// rationale as stateful fields.
func TestExecutor_ResponsesContract_BuiltinToolsFallbackToCompatible_MustBeRejected(t *testing.T) {
	transport := &stubTransport502ThenTrack{}
	e := newTestExecutor(transport)

	rc := model.NewRequestContext(60000)
	rc.ResponseContract = model.ResponseContractResponses
	rc.ResponsesMode = model.ResponsesModeNativePassthrough
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user"}},
	}
	rc.Hints.BuiltinTools = []string{"web_search"}

	plans := []model.AttemptPlan{
		{
			ProviderID:      "openai-native",
			KeyID:           "key-native",
			LogicalModel:    "gpt-4o",
			UpstreamModel:   "gpt-4o",
			BaseURL:         "http://native",
			APIKey:          "secret",
			ResolvedApiType: "openai_responses",
			ResponsesMode:   model.ResponsesModeForApiType("openai_responses"),
		},
		{
			ProviderID:      "openai-compat",
			KeyID:           "key-compat",
			LogicalModel:    "gpt-4o",
			UpstreamModel:   "gpt-4o",
			BaseURL:         "http://compat",
			APIKey:          "secret",
			ResolvedApiType: "openai",
			ResponsesMode:   model.ResponsesModeForApiType("openai"),
		},
	}

	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if transport.calls > 1 {
		t.Fatalf("builtin tools request must NOT fallback to Compatible; transport.calls=%d", transport.calls)
	}
}

func TestExecutor_ResponsesToChatRawBridge_StatefulRejectedBeforeTransport(t *testing.T) {
	transport := &stubTransport{}
	e := newTestExecutor(transport)

	rc := model.NewRequestContext(60000)
	rc.ResponseContract = model.ResponseContractResponses
	rc.ResponsesMode = model.ResponsesModeEmulated
	rc.RawBody = []byte(`{"model":"gpt-4o","input":"hi","previous_response_id":"resp_previous","truncation":"auto"}`)
	rc.Std = &model.StandardRequest{
		Model:              "gpt-4o",
		Messages:           []model.StandardMessage{{Role: "user"}},
		PreviousResponseID: "resp_previous",
		Truncation:         "auto",
	}

	plans := []model.AttemptPlan{{
		ProviderID:      "openai-compat",
		KeyID:           "key-compat",
		LogicalModel:    "gpt-4o",
		UpstreamModel:   "gpt-4o",
		BaseURL:         "http://compat",
		APIKey:          "secret",
		ResolvedApiType: "openai",
		ResponsesMode:   model.ResponsesModeForApiType("openai"),
		OutboundSpec: &model.OutboundSpec{
			BindingName:      "responses-openai-chat",
			OutboundProtocol: bindingspec.OutboundOpenAI,
			TranslatorKey:    bindingspec.TranslatorResponsesToChat,
			Bridge:           bindingspec.BridgeResponsesToChat,
		},
	}}

	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if transport.calls != 0 {
		t.Fatalf("stateful Responses request must be rejected before raw bridge transport; transport.calls=%d", transport.calls)
	}
}

func providerSeen(plans []model.AttemptPlan) []string {
	out := make([]string, len(plans))
	for i, p := range plans {
		out[i] = p.ProviderID
	}
	return out
}
