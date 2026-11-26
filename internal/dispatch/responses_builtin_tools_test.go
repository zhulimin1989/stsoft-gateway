package dispatch

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Plain Compatible builtin tools reject:
//
// Pre-P0-2 behaviour: Compatible mode + rc.Hints.BuiltinTools non-empty
// → silently mirror onto DroppedBuiltinTools and let the request through.
// The client got a text-only reply believing web_search / code_interpreter
// / file_search had executed; the model just looked dumb.
//
// This test intentionally covers the no-bridge Compatible path. The
// explicit responses_to_chat bridge admits builtin tools and lets the
// converter drop them with FieldDisposition evidence.

func TestEnforceResponsesContract_CompatibleBuiltinTools_Rejects(t *testing.T) {
	cases := []struct {
		name  string
		tools []string
	}{
		{"web_search", []string{"web_search"}},
		{"code_interpreter", []string{"code_interpreter"}},
		{"file_search", []string{"file_search"}},
		{"image_generation", []string{"image_generation"}},
		{"computer_use_preview", []string{"computer_use_preview"}},
		{"multiple_tools", []string{"web_search", "code_interpreter"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc := &model.RequestContext{
				RequestID:        "req-1",
				ResponseContract: model.ResponseContractResponses,
				ResponsesMode:    model.ResponsesModeCompatible,
				Std:              &model.StandardRequest{},
				Hints:            model.RoutingHints{BuiltinTools: tc.tools},
			}
			plan := model.AttemptPlan{
				ResolvedApiType: "openai", // Compatible binding, not openai_responses
				ResponsesMode:   model.ResponsesModeForApiType("openai"),
			}

			err := enforceResponsesContract(rc, plan)
			if err == nil {
				t.Fatalf("Compatible binding with builtin tools %v must 400", tc.tools)
			}
			if err.Code != "responses_builtin_tools_not_supported" {
				t.Errorf("error code: got %q want responses_builtin_tools_not_supported", err.Code)
			}
			if err.HTTPStatus != 400 {
				t.Errorf("http status: got %d want 400", err.HTTPStatus)
			}
			if err.RequestID != "req-1" {
				t.Errorf("request_id propagation broken: %q", err.RequestID)
			}
			// DroppedBuiltinTools must still be populated so the response
			// surface / decision step can render the offending tools.
			if len(rc.Hints.DroppedBuiltinTools) != len(tc.tools) {
				t.Errorf("DroppedBuiltinTools: got %v want %v", rc.Hints.DroppedBuiltinTools, tc.tools)
			}
		})
	}
}

// Native passthrough must NEVER reject builtin tools — the OpenAI Responses
// upstream is the one that actually executes them. Reject only fires on
// Compatible bindings.
func TestEnforceResponsesContract_NativeBuiltinTools_Allowed(t *testing.T) {
	rc := &model.RequestContext{
		RequestID:        "req-1",
		ResponseContract: model.ResponseContractResponses,
		ResponsesMode:    model.ResponsesModeCompatible, // decoder default; plan flips this
		Std:              &model.StandardRequest{},
		Hints:            model.RoutingHints{BuiltinTools: []string{"web_search", "code_interpreter"}},
	}
	plan := model.AttemptPlan{
		ResolvedApiType: "openai_responses",
		ResponsesMode:   model.ResponsesModeForApiType("openai_responses"),
	}

	err := enforceResponsesContract(rc, plan)
	if err != nil {
		t.Fatalf("Native passthrough must accept builtin tools; got %v", err)
	}
	if rc.ResponsesMode != model.ResponsesModeNativePassthrough {
		t.Errorf("ResponsesMode: want native_passthrough, got %q", rc.ResponsesMode)
	}
	if len(rc.Hints.DroppedBuiltinTools) != 0 {
		t.Errorf("DroppedBuiltinTools must stay empty on Native path; got %v", rc.Hints.DroppedBuiltinTools)
	}
}

// Compatible mode with NO builtin tools must pass through. Regression
// guard: the new reject branch must not over-trigger on the common case.
func TestEnforceResponsesContract_CompatibleNoBuiltinTools_Allowed(t *testing.T) {
	rc := &model.RequestContext{
		RequestID:        "req-1",
		ResponseContract: model.ResponseContractResponses,
		ResponsesMode:    model.ResponsesModeCompatible,
		Std:              &model.StandardRequest{},
		Hints:            model.RoutingHints{}, // BuiltinTools empty
	}
	plan := model.AttemptPlan{
		ResolvedApiType: "openai",
		ResponsesMode:   model.ResponsesModeForApiType("openai"),
	}

	err := enforceResponsesContract(rc, plan)
	if err != nil {
		t.Fatalf("Compatible without builtin tools must pass; got %v", err)
	}
}

// Compatible mode with both stateful fields AND builtin tools: builtin
// tools check runs first (it's the first reject branch in
// enforceResponsesContract after the Native short-circuit). Pin this so
// future refactors don't change which error code clients see.
func TestEnforceResponsesContract_CompatibleBuiltinTools_TakesPrecedenceOverStateful(t *testing.T) {
	rc := &model.RequestContext{
		RequestID:        "req-1",
		ResponseContract: model.ResponseContractResponses,
		ResponsesMode:    model.ResponsesModeCompatible,
		Std: &model.StandardRequest{
			PreviousResponseID: "resp_abc", // also stateful
		},
		Hints: model.RoutingHints{BuiltinTools: []string{"web_search"}},
	}
	plan := model.AttemptPlan{
		ResolvedApiType: "openai",
		ResponsesMode:   model.ResponsesModeForApiType("openai"),
	}

	err := enforceResponsesContract(rc, plan)
	if err == nil {
		t.Fatal("expected error")
	}
	if err.Code != "responses_builtin_tools_not_supported" {
		t.Errorf("builtin tools must take precedence over stateful-field check; got code %q", err.Code)
	}
}
