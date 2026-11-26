package upstream

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// 2026-05-27 #58 reproducer: buildUpstreamRequest historically logged
// pickedPath / skipReason via slog.Debug, then the slog was commented
// out as hot-path noise. The values continued to be computed by every
// branch but were discarded — operators on production lost the ability
// to tell, per request, whether the call took raw passthrough, the
// responses_native_model_patch, the zero-copy fast path, or the
// convert path. The three paths have different field-retention
// semantics (Anthropic cache_control / OpenAI vendor extras / model
// name rewrite); without the marker, raw-body retention bugs and
// model-rewrite mishaps could not be localized from logs alone.
//
// Post-fix contract: each invocation emits an observe.RecordDecision
// step (stage="upstream", component="build_path") so the RequestEvent's
// decision_steps carries the path + skip_reason verbatim. Per-request
// slog stays off; the diagnostic rides the existing event pipeline
// (one extra entry per request — same O() as the auth / flow_control
// decisions already emitted).

// findDecisionStep returns the LAST decision step matching
// (stage, component) — buildUpstreamRequest may be invoked multiple
// times on a request when a transport-level retry kicks in, and the
// most recent invocation is the one operators want to inspect.
func findDecisionStep(rc *model.RequestContext, stage, component string) *model.RequestEventDecisionStep {
	for i := len(rc.EventDecisionSteps) - 1; i >= 0; i-- {
		s := &rc.EventDecisionSteps[i]
		if s.Stage == stage && s.Component == component {
			return s
		}
	}
	return nil
}

// TestBuildPath_ConvertPath_RecordsDecisionStep is the baseline:
// fast path disabled, no Responses native rewrite → buildUpstreamRequest
// hits the convert branch and must record path="convert" with a
// skip_reason explaining WHY fast path was bypassed.
func TestBuildPath_ConvertPath_RecordsDecisionStep(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 1000}, NewDefaultAdapterRegistry(nil))
	// Fast path off (default unless SetFastPathEnabled true) so the
	// branch we want exercised is reachable from this lean fixture.
	adapter := openAIAdapterForTest(t, tr)
	rc := &model.RequestContext{
		RequestID: "req-convert",
		Std:       &model.StandardRequest{Model: "gpt-4o", Messages: []model.StandardMessage{{Role: "user"}}},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", UpstreamModel: "gpt-4o", BaseURL: "http://up.test"})

	if _, err := tr.buildUpstreamRequest(adapter, plan, rc); err != nil {
		t.Fatalf("buildUpstreamRequest: %v", err)
	}

	step := findDecisionStep(rc, "upstream", "build_path")
	if step == nil {
		t.Fatalf("missing upstream.build_path decision step; got steps=%+v", rc.EventDecisionSteps)
	}
	if step.Attributes["path"] != "convert" {
		t.Errorf("path: got %v want convert", step.Attributes["path"])
	}
	if step.Attributes["skip_reason"] == "" || step.Attributes["skip_reason"] == nil {
		t.Errorf("skip_reason must be present on convert path so operators see why fast path was bypassed; got %v", step.Attributes)
	}
}

// TestBuildPath_NativeResponsesModelPatch_RecordsDecisionStep covers
// the #53 patch branch — a Responses-native passthrough where the
// client's model name differs from plan.UpstreamModel and the body
// gets a targeted JSON model-field patch.
func TestBuildPath_NativeResponsesModelPatch_RecordsDecisionStep(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 1000}, NewDefaultAdapterRegistry(nil))
	adapter := openAIResponsesAdapterForTest(t, tr)
	// Realistic native-passthrough fixture: responsesModeForOutboundSpec only
	// returns NativePassthrough when OutboundProtocol=="openai_responses", and
	// the /v1/responses decoder always sets InboundProtocol="responses". The
	// alias model patch is gated on that protocol pair (CanPatchModelAliasRaw),
	// so the fixture must carry both, not just ResponsesMode.
	rc := &model.RequestContext{
		RequestID:       "req-native-patch",
		InboundProtocol: "responses",
		ResponsesMode:   model.ResponsesModeNativePassthrough,
		RawBody:         []byte(`{"model":"gpt-5.5-alias","input":[{"role":"user","content":"hi"}]}`),
		Hints:           model.RoutingHints{Model: "gpt-5.5-alias"},
		Std:             &model.StandardRequest{Model: "gpt-5.5-alias"},
	}
	plan := withResponsesOutboundSpec(model.AttemptPlan{
		ProviderID:      "openai",
		UpstreamModel:   "gpt-5.5-real",
		BaseURL:         "http://up.test",
		ResolvedApiType: "openai_responses",
	})

	if _, err := tr.buildUpstreamRequest(adapter, plan, rc); err != nil {
		t.Fatalf("buildUpstreamRequest: %v", err)
	}

	step := findDecisionStep(rc, "upstream", "build_path")
	if step == nil {
		t.Fatalf("missing upstream.build_path decision step")
	}
	if step.Attributes["path"] != "responses_native_model_patch" {
		t.Errorf("path: got %v want responses_native_model_patch", step.Attributes["path"])
	}
}

// TestBuildPath_ZeroCopyResponsesNative_RecordsDecisionStep — same
// Responses-native passthrough but logical model already matches the
// upstream name, so the patch step is skipped and zero-copy fires.
func TestBuildPath_ZeroCopyResponsesNative_RecordsDecisionStep(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 1000}, NewDefaultAdapterRegistry(nil))
	adapter := openAIResponsesAdapterForTest(t, tr)
	rc := &model.RequestContext{
		RequestID:     "req-native-zerocopy",
		ResponsesMode: model.ResponsesModeNativePassthrough,
		RawBody:       []byte(`{"model":"gpt-4o","input":[{"role":"user","content":"hi"}]}`),
		Hints:         model.RoutingHints{Model: "gpt-4o"},
		Std:           &model.StandardRequest{Model: "gpt-4o"},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:      "openai",
		UpstreamModel:   "gpt-4o",
		BaseURL:         "http://up.test",
		ResolvedApiType: "openai_responses",
	})

	if _, err := tr.buildUpstreamRequest(adapter, plan, rc); err != nil {
		t.Fatalf("buildUpstreamRequest: %v", err)
	}

	step := findDecisionStep(rc, "upstream", "build_path")
	if step == nil {
		t.Fatalf("missing upstream.build_path decision step")
	}
	if step.Attributes["path"] != "zero_copy_responses_native" {
		t.Errorf("path: got %v want zero_copy_responses_native", step.Attributes["path"])
	}
}

func TestBuildPath_EmulatedResponsesToChat_RecordsBridgeModeAndUsesRawBridge(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 1000}, NewDefaultAdapterRegistry(nil))
	adapter := openAIAdapterForTest(t, tr)
	rc := &model.RequestContext{
		RequestID:     "req-emulated",
		ResponsesMode: model.ResponsesModeEmulated,
		RawBody:       []byte(`{"model":"gpt-4o","input":[{"role":"user","content":"hi"}]}`),
		Hints:         model.RoutingHints{Model: "gpt-4o"},
		Std:           &model.StandardRequest{Model: "gpt-4o", Messages: []model.StandardMessage{{Role: "user"}}},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{
		ProviderID:    "openai-chat",
		UpstreamModel: "gpt-4o",
		BaseURL:       "http://up.test",
	})
	plan.OutboundSpec.Bridge = bindingspec.BridgeResponsesToChat
	plan.OutboundSpec.TranslatorKey = bindingspec.TranslatorResponsesToChat

	if _, err := tr.buildUpstreamRequest(adapter, plan, rc); err != nil {
		t.Fatalf("buildUpstreamRequest: %v", err)
	}

	step := findDecisionStep(rc, "upstream", "build_path")
	if step == nil {
		t.Fatalf("missing upstream.build_path decision step")
	}
	if step.Attributes["path"] != "responses_to_chat_raw_bridge" {
		t.Fatalf("path: got %v want responses_to_chat_raw_bridge attrs=%+v", step.Attributes["path"], step.Attributes)
	}
	if step.Attributes["responses_native"] != false {
		t.Fatalf("responses_native: got %v want false attrs=%+v", step.Attributes["responses_native"], step.Attributes)
	}
	if step.Attributes["responses_mode"] != model.ResponsesModeEmulated {
		t.Fatalf("responses_mode: got %v want %q attrs=%+v", step.Attributes["responses_mode"], model.ResponsesModeEmulated, step.Attributes)
	}
	if step.Attributes["response_bridge"] != bindingspec.BridgeResponsesToChat {
		t.Fatalf("response_bridge: got %v want %q attrs=%+v", step.Attributes["response_bridge"], bindingspec.BridgeResponsesToChat, step.Attributes)
	}
	if step.Attributes["translator"] != bindingspec.TranslatorResponsesToChat {
		t.Fatalf("translator: got %v want %q attrs=%+v", step.Attributes["translator"], bindingspec.TranslatorResponsesToChat, step.Attributes)
	}
}

// TestBuildPath_AttributesShape pins the diagnostic field set that
// operators rely on — losing any of these in a future refactor
// silently degrades the observability the production task #58 was
// meant to restore.
func TestBuildPath_AttributesShape(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 1000}, NewDefaultAdapterRegistry(nil))
	adapter := openAIAdapterForTest(t, tr)
	rc := &model.RequestContext{
		RequestID: "req-attrs",
		Std:       &model.StandardRequest{Model: "gpt-4o", Messages: []model.StandardMessage{{Role: "user"}}},
		Hints:     model.RoutingHints{Model: "gpt-4o"},
	}
	plan := withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai", UpstreamModel: "gpt-4o", BaseURL: "http://up.test"})

	if _, err := tr.buildUpstreamRequest(adapter, plan, rc); err != nil {
		t.Fatalf("buildUpstreamRequest: %v", err)
	}

	step := findDecisionStep(rc, "upstream", "build_path")
	if step == nil {
		t.Fatalf("missing decision step")
	}
	for _, key := range []string{"path", "skip_reason", "raw_body_size", "model_match", "requires_rewrite", "responses_mode", "response_bridge", "translator"} {
		if _, ok := step.Attributes[key]; !ok {
			t.Errorf("attribute %q missing — production debugging needs the full diagnostic shape; got attrs=%+v", key, step.Attributes)
		}
	}
}

// Test helpers — minimal adapter fixtures.

func openAIAdapterForTest(t *testing.T, tr *HTTPTransport) RequestAdapter {
	t.Helper()
	adapter := tr.adapters.ResolveRequestAdapterForPlan(withOpenAIOutboundSpec(model.AttemptPlan{ProviderID: "openai"}))
	if adapter == nil {
		t.Fatal("openai request adapter not registered in default registry")
	}
	return adapter
}

func openAIResponsesAdapterForTest(t *testing.T, tr *HTTPTransport) RequestAdapter {
	t.Helper()
	adapter := tr.adapters.ResolveRequestAdapterForPlan(withResponsesOutboundSpec(model.AttemptPlan{ProviderID: "openai"}))
	if adapter == nil {
		t.Fatal("openai_responses request adapter not registered")
	}
	return adapter
}

// Compile-time canary: observe.RecordDecision signature must remain
// compatible — if it changes, this file fails to compile rather than
// silently dropping the diagnostic step.
var _ = observe.RecordDecision
