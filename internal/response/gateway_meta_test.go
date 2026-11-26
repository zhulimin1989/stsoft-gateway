package response

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestInjectGatewayMeta_Basic(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.ProviderID = "openai"
	rc.UpstreamModel = "gpt-4o"
	rc.RequestedModel = "gpt-4o"
	rc.Model = "gpt-4o-mini"
	rc.RoutingStrategy = "weight"
	rc.RoutingReason = "request_header"
	rc.FallbackCount = 1
	rc.FallbackReason = "upstream_429"
	rc.TokenSource = "provider"
	rc.UpstreamRequestID = "upstream-req-1"
	rc.TTFBMs = 42
	rc.PolicyGate = model.PolicyGateResult{
		Executed:           true,
		Decision:           "pass",
		CheckedComponents:  []string{"rate_limit", "quota"},
		MatchedPolicyTotal: 2,
	}
	rc.ProviderGate = model.PolicyGateResult{
		Executed:          true,
		Decision:          "pass",
		CheckedComponents: []string{"provider_concurrency", "provider_account_concurrency"},
	}
	// Backdate StartTime so latency_ms is measurable but small.
	rc.StartTime = time.Now().Add(-100 * time.Millisecond)

	body := []byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)

	out := injectGatewayMeta(body, rc, configsync.DisclosurePolicy{Mode: "debug"}.Resolve())

	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("output is not valid JSON: %v\nbody: %s", err, string(out))
	}

	usageRaw, ok := parsed["usage"]
	if !ok {
		t.Fatal("usage field missing from output")
	}
	usage := usageRaw.(map[string]any)

	gwRaw, ok := usage["_gateway"]
	if !ok {
		t.Fatal("_gateway field missing from usage")
	}
	gw := gwRaw.(map[string]any)

	if gw["provider"] != "openai" {
		t.Errorf("expected provider=openai, got %v", gw["provider"])
	}
	if gw["model_id"] != "gpt-4o" {
		t.Errorf("expected model_id=gpt-4o, got %v", gw["model_id"])
	}
	if gw["request_model"] != "gpt-4o" {
		t.Errorf("expected request_model=gpt-4o, got %v", gw["request_model"])
	}
	if gw["logical_model"] != "gpt-4o-mini" {
		t.Errorf("expected logical_model=gpt-4o-mini, got %v", gw["logical_model"])
	}
	if gw["routing_strategy"] != "weight" {
		t.Errorf("expected routing_strategy=weight, got %v", gw["routing_strategy"])
	}
	if gw["routing_reason"] != "request_header" {
		t.Errorf("expected routing_reason=request_header, got %v", gw["routing_reason"])
	}
	if gw["fallback_count"].(float64) != 1 {
		t.Errorf("expected fallback_count=1, got %v", gw["fallback_count"])
	}
	if gw["fallback_reason"] != "upstream_429" {
		t.Errorf("expected fallback_reason=upstream_429, got %v", gw["fallback_reason"])
	}
	if gw["token_source"] != "provider" {
		t.Errorf("expected token_source=provider, got %v", gw["token_source"])
	}
	if gw["upstream_request_id"] != "upstream-req-1" {
		t.Errorf("expected upstream_request_id=upstream-req-1, got %v", gw["upstream_request_id"])
	}
	if gw["policy_gate_decision"] != "pass" {
		t.Errorf("expected policy_gate_decision=pass, got %v", gw["policy_gate_decision"])
	}
	if gw["matched_policy_total"].(float64) != 2 {
		t.Errorf("expected matched_policy_total=2, got %v", gw["matched_policy_total"])
	}
	checked, ok := gw["policy_gate_checked_components"].([]any)
	if !ok || len(checked) != 2 {
		t.Errorf("expected 2 policy_gate_checked_components, got %v", gw["policy_gate_checked_components"])
	}
	providerChecked, ok := gw["provider_gate_checked_components"].([]any)
	if !ok || len(providerChecked) != 2 {
		t.Errorf("expected 2 provider_gate_checked_components, got %v", gw["provider_gate_checked_components"])
	}
	if gw["provider_gate_decision"] != "pass" {
		t.Errorf("expected provider_gate_decision=pass, got %v", gw["provider_gate_decision"])
	}
	if gw["ttfb_ms"].(float64) != 42 {
		t.Errorf("expected ttfb_ms=42, got %v", gw["ttfb_ms"])
	}
	if latency, ok := gw["latency_ms"].(float64); !ok || latency <= 0 {
		t.Errorf("expected latency_ms > 0, got %v", gw["latency_ms"])
	}

	// Existing usage fields must be preserved.
	if usage["prompt_tokens"].(float64) != 10 {
		t.Errorf("expected prompt_tokens=10, got %v", usage["prompt_tokens"])
	}
	if usage["total_tokens"].(float64) != 15 {
		t.Errorf("expected total_tokens=15, got %v", usage["total_tokens"])
	}
}

// M-6 (probe-037, 2026-05-23): in anonymized mode the customer is
// promised a vendor-shape response. The `_gateway` debug block (with
// fallback_chain, policy_gate_*, provider_gate_*, routing_strategy,
// matched_policy_total — internal architecture markers) was unconditionally
// injected and leaked the existence of the gateway plus internal component
// names. Anonymized mode must omit the entire `_gateway` field.
func TestInjectGatewayMeta_AnonymizedMode_Omitted(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.ProviderID = "openai"
	rc.UpstreamModel = "gpt-4o"
	rc.RoutingStrategy = "weight"
	rc.FallbackCount = 1
	rc.TokenSource = "provider"
	rc.PolicyGate = model.PolicyGateResult{
		Executed:          true,
		Decision:          "pass",
		CheckedComponents: []string{"rate_limit", "quota"},
	}
	rc.StartTime = time.Now().Add(-100 * time.Millisecond)

	body := []byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-4o","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)

	out := injectGatewayMeta(body, rc, configsync.DisclosurePolicy{Mode: "anonymized"}.Resolve())

	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("output not valid JSON: %v\nbody: %s", err, string(out))
	}
	usage, _ := parsed["usage"].(map[string]any)
	if usage == nil {
		t.Fatal("usage field missing from output")
	}
	if _, has := usage["_gateway"]; has {
		t.Errorf("anonymized mode must omit _gateway field; got: %v", usage["_gateway"])
	}
	// Existing usage fields preserved.
	if usage["prompt_tokens"].(float64) != 10 {
		t.Errorf("expected prompt_tokens=10 untouched, got %v", usage["prompt_tokens"])
	}
}

func TestInjectGatewayMeta_NilRC(t *testing.T) {
	body := []byte(`{"usage":{"prompt_tokens":1}}`)
	out := injectGatewayMeta(body, nil, configsync.AnonymizedDisclosure)
	if string(out) != string(body) {
		t.Errorf("expected body unchanged when rc=nil")
	}
}

func TestInjectGatewayMeta_NoUsageField(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.ProviderID = "anthropic"
	body := []byte(`{"id":"msg-1","type":"message"}`)
	out := injectGatewayMeta(body, rc, configsync.DisclosurePolicy{Mode: "debug"}.Resolve())
	if string(out) != string(body) {
		t.Errorf("expected body unchanged when no usage field present")
	}
}

func TestInjectGatewayMeta_InvalidJSON(t *testing.T) {
	rc := model.NewRequestContext(60000)
	body := []byte(`not json`)
	out := injectGatewayMeta(body, rc, configsync.DisclosurePolicy{Mode: "debug"}.Resolve())
	if string(out) != string(body) {
		t.Errorf("expected body unchanged on invalid JSON")
	}
}

func TestInjectGatewayMeta_ZeroTTFB_OmittedFromOutput(t *testing.T) {
	rc := model.NewRequestContext(60000)
	rc.ProviderID = "deepseek"
	rc.UpstreamModel = "deepseek-chat"
	rc.TTFBMs = 0 // not set

	body := []byte(`{"usage":{"prompt_tokens":5,"completion_tokens":3,"total_tokens":8}}`)
	out := injectGatewayMeta(body, rc, configsync.DisclosurePolicy{Mode: "debug"}.Resolve())

	var parsed map[string]any
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("output not valid JSON: %v", err)
	}
	usage := parsed["usage"].(map[string]any)
	gw := usage["_gateway"].(map[string]any)

	// ttfb_ms=0 should be omitted (omitempty in gatewayMeta struct)
	if _, exists := gw["ttfb_ms"]; exists {
		t.Errorf("expected ttfb_ms to be omitted when 0, but it was present: %v", gw["ttfb_ms"])
	}
	if gw["provider"] != "deepseek" {
		t.Errorf("expected provider=deepseek, got %v", gw["provider"])
	}
}
