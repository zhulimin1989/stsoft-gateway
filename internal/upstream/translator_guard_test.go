package upstream

import (
	"net/http"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

type translatorGuardCountingAdapter struct {
	called bool
}

func (a *translatorGuardCountingAdapter) BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error) {
	a.called = true
	return http.NewRequest(http.MethodPost, plan.BaseURL, http.NoBody)
}

func (a *translatorGuardCountingAdapter) Name() string { return "translator_guard_counting" }

func TestValidateTranslatorKeyForExecution_AllowsCompatibleTranslators(t *testing.T) {
	cases := []model.OutboundSpec{
		{OutboundProtocol: bindingspec.OutboundOpenAI, TranslatorKey: ""},
		{OutboundProtocol: bindingspec.OutboundOpenAI, TranslatorKey: bindingspec.TranslatorPassthrough},
		{OutboundProtocol: bindingspec.OutboundOpenAI, TranslatorKey: bindingspec.TranslatorStandardToOpenAI},
		{OutboundProtocol: bindingspec.OutboundOpenAI, TranslatorKey: bindingspec.TranslatorResponsesToChat},
		{OutboundProtocol: bindingspec.OutboundAnthropic, TranslatorKey: bindingspec.TranslatorStandardToAnthropic},
		{OutboundProtocol: bindingspec.OutboundAnthropic, TranslatorKey: bindingspec.TranslatorResponsesToChat},
		{OutboundProtocol: bindingspec.OutboundGemini, TranslatorKey: bindingspec.TranslatorStandardToGemini},
		{OutboundProtocol: bindingspec.OutboundGemini, TranslatorKey: bindingspec.TranslatorResponsesToChat},
		{OutboundProtocol: bindingspec.OutboundAzureOpenAI, TranslatorKey: bindingspec.TranslatorStandardToOpenAI},
		{OutboundProtocol: bindingspec.OutboundOpenAIResponses, TranslatorKey: bindingspec.TranslatorStandardToOpenAIResponses},
	}
	for _, spec := range cases {
		plan := model.AttemptPlan{OutboundSpec: &spec}
		if err := validateTranslatorKeyForExecution(plan); err != nil {
			t.Fatalf("validateTranslatorKeyForExecution(%+v): %v", spec, err)
		}
	}
}

func TestValidateTranslatorKeyForExecution_RejectsMismatchedExplicitTranslator(t *testing.T) {
	cases := []model.OutboundSpec{
		{OutboundProtocol: bindingspec.OutboundOpenAI, TranslatorKey: bindingspec.TranslatorStandardToAnthropic},
		{OutboundProtocol: bindingspec.OutboundAnthropic, TranslatorKey: bindingspec.TranslatorStandardToOpenAI},
		{OutboundProtocol: bindingspec.OutboundGemini, TranslatorKey: bindingspec.TranslatorStandardToAnthropic},
	}
	for _, spec := range cases {
		plan := model.AttemptPlan{OutboundSpec: &spec}
		err := validateTranslatorKeyForExecution(plan)
		if err == nil {
			t.Fatalf("validateTranslatorKeyForExecution(%+v) unexpectedly allowed mismatch", spec)
		}
		if !strings.Contains(err.Error(), "translator_outbound_mismatch") {
			t.Fatalf("error = %v, want translator_outbound_mismatch", err)
		}
	}
}

func TestBuildUpstreamRequest_RejectsMismatchedTranslatorBeforeAdapter(t *testing.T) {
	tr := NewHTTPTransport(TransportOptions{TimeoutMs: 100}, nil)
	adapter := &translatorGuardCountingAdapter{}
	plan := model.AttemptPlan{
		BaseURL: "https://upstream.example",
		OutboundSpec: &model.OutboundSpec{
			OutboundProtocol: bindingspec.OutboundOpenAI,
			TranslatorKey:    bindingspec.TranslatorStandardToAnthropic,
		},
	}
	rc := &model.RequestContext{Std: &model.StandardRequest{Model: "gpt-4o"}}

	req, err := tr.buildUpstreamRequest(adapter, plan, rc)
	if err == nil {
		t.Fatal("expected translator mismatch error")
	}
	if req != nil {
		t.Fatalf("request = %+v, want nil", req)
	}
	if adapter.called {
		t.Fatal("adapter BuildRequest was called despite translator mismatch")
	}
	if !strings.Contains(err.Error(), "translator_outbound_mismatch") {
		t.Fatalf("error = %v, want translator_outbound_mismatch", err)
	}
}
