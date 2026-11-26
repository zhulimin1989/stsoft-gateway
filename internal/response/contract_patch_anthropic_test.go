package response

import (
	"encoding/json"
	"strings"
	"testing"
)

// Anthropic fast_path passthrough contract: when upstream omits cache
// fields, gateway MUST NOT synthesise zeros. Pre-PR-CP-FIX (commit
// edce6dc) the patcher injected cache_creation_input_tokens=0 and
// cache_read_input_tokens=0 with the same "minimum client-contract
// patch" framing used for OpenAI's prompt_tokens_details. That was
// wrong for Anthropic — Optional[int]=None is the SDK's idiomatic
// representation of "upstream didn't say", and 0 means "upstream said
// zero". Billing reconciliation that distinguishes the two was getting
// polluted.
//
// This test is the unit-level pin; the e2e equivalent
// (TestE2E_Anthropic_FastPathDoesNotSynthesizeMissingCacheUsageFields)
// drives the same scenario through the full HTTP loop.
func TestPatchAnthropicMessageContract_OmittedCacheFields_StayOmitted(t *testing.T) {
	body := []byte(`{
		"id":"msg_no_cache",
		"type":"message",
		"role":"assistant",
		"model":"claude-sonnet-4-6",
		"content":[{"type":"text","text":"ok"}],
		"stop_reason":"end_turn",
		"usage":{"input_tokens":1200,"output_tokens":10}
	}`)

	result := patchAnthropicMessageContract(body)
	if result.Failed {
		t.Fatalf("patcher must not fail on conformant Anthropic body: %v", result.Err)
	}
	if len(result.Fields) != 0 {
		t.Fatalf("no fields should be patched; got %v", result.Fields)
	}

	var got map[string]any
	if err := json.Unmarshal(result.Body, &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	usage := got["usage"].(map[string]any)
	if _, exists := usage["cache_creation_input_tokens"]; exists {
		t.Fatalf("patcher must not inject cache_creation_input_tokens; usage=%+v", usage)
	}
	if _, exists := usage["cache_read_input_tokens"]; exists {
		t.Fatalf("patcher must not inject cache_read_input_tokens; usage=%+v", usage)
	}
}

// Sanity: when upstream DOES populate cache fields, they pass through
// unchanged. This pins the "fast_path is a passthrough" semantic — the
// patcher's job is to not break anything, not to normalise.
func TestPatchAnthropicMessageContract_PresentCacheFields_PassThrough(t *testing.T) {
	body := []byte(`{
		"id":"msg_with_cache",
		"type":"message",
		"role":"assistant",
		"model":"claude-sonnet-4-6",
		"content":[{"type":"text","text":"ok"}],
		"stop_reason":"end_turn",
		"usage":{
			"input_tokens":50,
			"output_tokens":10,
			"cache_creation_input_tokens":1000,
			"cache_read_input_tokens":900
		}
	}`)

	result := patchAnthropicMessageContract(body)
	if result.Failed {
		t.Fatalf("patcher must not fail on conformant Anthropic body: %v", result.Err)
	}

	// String containment check is sufficient — we just need to know the
	// values rode the round-trip untouched (the body == body identity
	// path is allowed too; both pass).
	out := string(result.Body)
	if !strings.Contains(out, `"cache_creation_input_tokens":1000`) {
		t.Fatalf("cache_creation_input_tokens value must pass through verbatim; got %s", out)
	}
	if !strings.Contains(out, `"cache_read_input_tokens":900`) {
		t.Fatalf("cache_read_input_tokens value must pass through verbatim; got %s", out)
	}
}

// Empty / nil usage block must not crash. Anthropic spec technically
// requires usage on success; defensive: don't make the gateway panic
// if a misbehaving proxy strips it entirely.
func TestPatchAnthropicMessageContract_MissingUsage_NoOp(t *testing.T) {
	body := []byte(`{"id":"msg_x","type":"message","content":[]}`)
	result := patchAnthropicMessageContract(body)
	if result.Failed {
		t.Fatalf("missing usage must NOT be a failure: %v", result.Err)
	}
	if len(result.Fields) != 0 {
		t.Fatalf("nothing to patch; got %v", result.Fields)
	}
}
