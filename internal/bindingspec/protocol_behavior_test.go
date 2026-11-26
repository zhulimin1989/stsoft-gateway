package bindingspec

import "testing"

// These pin the protocol behavioral facts as DATA and document the equivalence
// to the current hardcoded fast_path.go branches (step ① shadow). When
// fast_path.go switches to read this table (step ②), these stay as the
// behavior oracle.

func TestOutboundFastPathEligible(t *testing.T) {
	for _, p := range []string{OutboundOpenAI, OutboundAnthropic, OutboundGLM, OutboundDoubaoArk, OutboundOpenAIResponses, OutboundGemini} {
		if !OutboundFastPathEligible(p) {
			t.Errorf("%s must be fast-path eligible", p)
		}
	}
}

func TestIsNativeRawPassthrough(t *testing.T) {
	if !IsNativeRawPassthrough(InboundResponses, OutboundOpenAIResponses) {
		t.Error("responses -> openai_responses must be native raw passthrough")
	}
	if IsNativeRawPassthrough(InboundOpenAI, OutboundOpenAI) {
		t.Error("openai -> openai is NOT the native-responses passthrough pair (it goes through the generic same-wire path)")
	}
}

func TestCanPatchModelAliasRaw(t *testing.T) {
	yes := [][2]string{
		{InboundOpenAI, OutboundOpenAI},
		{InboundAnthropic, OutboundAnthropic},
		{InboundGemini, OutboundGemini},
		{InboundResponses, OutboundOpenAIResponses},
	}
	for _, pair := range yes {
		if !CanPatchModelAliasRaw(pair[0], pair[1]) {
			t.Errorf("%s -> %s must allow raw model alias patch", pair[0], pair[1])
		}
	}

	no := [][2]string{
		{InboundOpenAI, OutboundAzureOpenAI},
		{InboundOpenAI, OutboundDoubaoArk},
		{InboundOpenAI, OutboundGLM},
		{InboundAnthropic, OutboundOpenAI},
		{InboundResponses, OutboundOpenAI},
	}
	for _, pair := range no {
		if CanPatchModelAliasRaw(pair[0], pair[1]) {
			t.Errorf("%s -> %s must not allow raw model alias patch", pair[0], pair[1])
		}
	}
}

func TestOutboundBodyRewriteTriggerKeys(t *testing.T) {
	keys := OutboundBodyRewriteTriggerKeys(OutboundOpenAI)
	if len(keys) != 1 || keys[0] != "max_tokens" {
		t.Fatalf("openai must declare max_tokens as a body-rewrite trigger, got %v", keys)
	}
	if len(OutboundBodyRewriteTriggerKeys(OutboundAnthropic)) != 0 {
		t.Error("anthropic keeps max_tokens natively; no rewrite trigger expected")
	}
}
