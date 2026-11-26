package bindingspec

import (
	"reflect"
	"testing"
)

func TestVendoredBridgeContractsExposeLossyTierAndAdmittedSubset(t *testing.T) {
	contracts := RegisteredBridgeContracts()
	if len(contracts) != 2 {
		t.Fatalf("bridge contract count=%d, want 2: %+v", len(contracts), contracts)
	}

	anthropic, ok := BridgeContractFor(BridgeAnthropicToOpenAIChat)
	if !ok {
		t.Fatalf("missing bridge contract for %s", BridgeAnthropicToOpenAIChat)
	}
	if anthropic.LossyTier != LossyTierHigh {
		t.Fatalf("%s lossy_tier=%q, want %q", BridgeAnthropicToOpenAIChat, anthropic.LossyTier, LossyTierHigh)
	}
	if anthropic.AdmittedSubset != nil {
		t.Fatalf("%s must not declare the responses admitted subset: %+v", BridgeAnthropicToOpenAIChat, anthropic.AdmittedSubset)
	}

	responses, ok := BridgeContractFor(BridgeResponsesToChat)
	if !ok {
		t.Fatalf("missing bridge contract for %s", BridgeResponsesToChat)
	}
	if responses.LossyTier != LossyTierLow {
		t.Fatalf("%s lossy_tier=%q, want %q", BridgeResponsesToChat, responses.LossyTier, LossyTierLow)
	}
	if responses.AdmittedSubset == nil {
		t.Fatalf("%s admitted subset missing", BridgeResponsesToChat)
	}
	assertStringSet(t, responses.AdmittedSubset.Request.AllowedItemTypes, []string{
		"function_call",
		"function_call_output",
		"input_text",
		"message",
	})
	assertStringSet(t, responses.AdmittedSubset.Response.AllowedOutputTypes, []string{
		"function_call",
		"message",
	})
	assertStringSet(t, responses.AdmittedSubset.Streaming.AllowedEvents, []string{
		"completed",
		"final_usage",
		"function_call_arguments.delta",
		"function_call_arguments.done",
		"response.output_item.added",
		"response.output_text.delta",
	})
}

func assertStringSet(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("set mismatch\ngot:  %v\nwant: %v", got, want)
	}
}
