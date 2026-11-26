package routing

import "testing"

// 2026-06-03: routing no longer consults provider_id -> static provider caps for
// admission. Inbound protocol compatibility is declared by protocol_bindings;
// request params/features are declared by the resolved binding capability
// contract. These tests pin the pre-binding filter as a pure deferrer.

func TestSupportsInboundProtocol_NoBindingRejectsAllInboundProtocols(t *testing.T) {
	for _, proto := range []string{"openai", "anthropic", "gemini", "responses"} {
		t.Run(proto, func(t *testing.T) {
			filter := &RequestPolicyFilter{inboundProtocol: proto}
			if filter.supportsInboundProtocol("custom-provider") {
				t.Fatalf("provider without protocol_bindings must fail-closed for inbound=%s", proto)
			}
		})
	}
}

func TestSupportsInboundProtocol_WithBindingDefersToResolver(t *testing.T) {
	filter := &RequestPolicyFilter{inboundProtocol: "anthropic"}
	filter.SetInboundProtocolCheckDefer(func(providerID string) bool { return providerID == "custom-provider" })
	if !filter.supportsInboundProtocol("custom-provider") {
		t.Fatal("provider with protocol_bindings must defer inbound compatibility to BindingResolver")
	}
	if filter.supportsInboundProtocol("provider-without-binding") {
		t.Fatal("provider without protocol_bindings must not be admitted by provider_id static facts")
	}
}

func TestSupportsRequiredParams_PreBindingDoesNotUseProviderCaps(t *testing.T) {
	filter := &RequestPolicyFilter{requiredParams: []string{"tools", "tool_choice", "response_format", "temperature", "parallel_tool_calls"}}
	ok, missing := filter.supportsRequiredParams("custom-provider")
	if !ok || missing != "" {
		t.Fatalf("params must be enforced post-binding, got ok=%v missing=%q", ok, missing)
	}
}

// IsHighRiskParam helper coverage — retained as taxonomy for diagnostics and
// docs even though provider_id static admission no longer consumes it.
func TestIsHighRiskParam_Classification(t *testing.T) {
	highRisk := []string{
		"tools",
		"tool_choice",
		"response_format",
		"reasoning_effort",
		"stream_options",
		"parallel_tool_calls",
	}
	for _, p := range highRisk {
		if !isHighRiskParam(p) {
			t.Errorf("%q must be high-risk", p)
		}
	}
	lowRisk := []string{
		"max_tokens",
		"temperature",
		"top_p",
		"stop",
		"stream",
		"seed",
		"frequency_penalty",
		"presence_penalty",
		"",
		"unknown_future_param",
	}
	for _, p := range lowRisk {
		if isHighRiskParam(p) {
			t.Errorf("%q must NOT be high-risk", p)
		}
	}
	if !isHighRiskParam("  TOOLS  ") {
		t.Errorf("whitespace/case variant must normalize to tools and be high-risk")
	}
}
