package response

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

type contractPatchResult struct {
	Body      []byte
	Fields    []string
	Attempted bool
	Failed    bool
	Err       error
}

// patchFastPathContract applies the minimum client-contract patch needed for
// same-wire fast-path responses from compatible providers. It only fills
// structural default fields and never overwrites provider-supplied values.
func (r *Responder) patchFastPathContract(rc *model.RequestContext, body []byte, upstreamProtocolKey string, rt *responderRuntime) contractPatchResult {
	if !shouldPatchFastPathContract(rc, upstreamProtocolKey, rt) {
		return contractPatchResult{Body: body}
	}

	switch bindingspec.WireProfileForProtocol(upstreamProtocolKey) {
	case bindingspec.OutboundOpenAI:
		return patchOpenAIChatContract(body)
	case bindingspec.OutboundAnthropic:
		return patchAnthropicMessageContract(body)
	default:
		return contractPatchResult{Body: body}
	}
}

func shouldPatchFastPathContract(rc *model.RequestContext, upstreamProtocolKey string, rt *responderRuntime) bool {
	_ = rt // providerCodes no longer consulted; signature kept for symmetry with other rt-aware helpers.
	if rc == nil || upstreamProtocolKey == "" {
		return false
	}
	wire := bindingspec.WireProfileForProtocol(upstreamProtocolKey)
	// 2026-05-25: removed the "trusted first-party skip" that previously
	// returned providerName != "openai" / != "anthropic". providerID is
	// just a catalog string — anything (sub2api proxy, claudecode-router,
	// internal stub) can be registered under that name and reply with a
	// usage block that omits prompt_tokens_details / cache_creation_*. The
	// patch itself is additive-only: it only adds missing zero fields and
	// never overwrites provider-supplied values (see patchOpenAIChatContract
	// and patchAnthropicMessageContract — every write is gated on
	// `if _, exists := …; !exists`). So running it unconditionally on every
	// OpenAI/Anthropic-wire fast_path response is a no-op when the upstream
	// already conforms, and saves SDK clients from NaN/missing-key crashes
	// when it doesn't. Root cause: 缓存命中测试报告 2026-05-25 — proxy under
	// provider_id="anthropic" returning OpenAI-shape usage was bypassing
	// the patch and surfacing as "gateway strips cache fields" to ops.
	return wire == bindingspec.OutboundOpenAI || wire == bindingspec.OutboundAnthropic
}

func patchOpenAIChatContract(body []byte) contractPatchResult {
	root, err := decodeJSONObject(body)
	if err != nil {
		return contractPatchResult{Body: body, Attempted: true, Failed: true, Err: err}
	}
	usageAny, ok := root["usage"]
	if !ok || usageAny == nil {
		return contractPatchResult{Body: body, Attempted: true}
	}
	usage, ok := usageAny.(map[string]any)
	if !ok {
		return contractPatchResult{Body: body, Attempted: true, Failed: true, Err: fmt.Errorf("usage is %T, want object", usageAny)}
	}

	var patched []string
	promptDetails, fields, ok := ensureObjectField(usage, "prompt_tokens_details", "usage.prompt_tokens_details")
	if !ok {
		return contractPatchResult{Body: body, Attempted: true, Failed: true, Err: fmt.Errorf("usage.prompt_tokens_details is not an object")}
	}
	patched = append(patched, fields...)
	if _, exists := promptDetails["cached_tokens"]; !exists {
		promptDetails["cached_tokens"] = json.Number("0")
		patched = append(patched, "usage.prompt_tokens_details.cached_tokens")
	}

	completionDetails, fields, ok := ensureObjectField(usage, "completion_tokens_details", "usage.completion_tokens_details")
	if !ok {
		return contractPatchResult{Body: body, Attempted: true, Failed: true, Err: fmt.Errorf("usage.completion_tokens_details is not an object")}
	}
	patched = append(patched, fields...)
	if _, exists := completionDetails["reasoning_tokens"]; !exists {
		completionDetails["reasoning_tokens"] = json.Number("0")
		patched = append(patched, "usage.completion_tokens_details.reasoning_tokens")
	}

	if len(patched) == 0 {
		return contractPatchResult{Body: body, Attempted: true}
	}
	out, err := json.Marshal(root)
	if err != nil {
		return contractPatchResult{Body: body, Attempted: true, Failed: true, Err: err}
	}
	return contractPatchResult{Body: out, Fields: patched, Attempted: true}
}

// patchAnthropicMessageContract is intentionally a no-op for fast_path
// passthrough.
//
// History: 2026-05-25 缓存命中测试报告 noted that proxies registered under
// provider_id="anthropic" sometimes returned an Anthropic usage block
// without cache_creation_input_tokens / cache_read_input_tokens. The
// initial fix (commit edce6dc) injected `0` for the missing fields with
// the same "minimum client-contract patch" framing used for OpenAI's
// prompt_tokens_details. This was wrong:
//
//  1. Anthropic's official wire shape OMITS these fields when the
//     request had no cache interaction — they are sentinel-absent,
//     not sentinel-zero. The Python / TS SDKs model them as
//     Optional[int] = None and do NOT crash on a missing key (unlike
//     OpenAI ≥1.40 SDK's deep-access usage.prompt_tokens_details.cached_tokens
//     which DOES crash on None).
//
//  2. Injecting `0` overwrites "unknown" with "known zero". Downstream
//     billing reconciliation that distinguishes the two (e.g. "if
//     cache_creation_input_tokens is present, trust it; else estimate
//     from cache_write_ttl") now mis-treats genuinely uncached
//     requests as having an explicit zero-token cache write.
//
//  3. The wire-oracle conformance check in anthropic_wire_oracle.go
//     explicitly lists these as optional fields; the patch was
//     contradicting our own conformance contract.
//
// Test pinning this behaviour: TestE2E_Anthropic_FastPathDoesNotSynthesizeMissingCacheUsageFields
// in internal/e2e/cache_usage_e2e_test.go.
//
// Future Anthropic fast_path patches CAN add other normalisation here
// (e.g. structural defaults that Anthropic SDKs actually do crash on),
// so the function stub is retained instead of removing the switch case.
func patchAnthropicMessageContract(body []byte) contractPatchResult {
	return contractPatchResult{Body: body, Attempted: true}
}

func decodeJSONObject(body []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	if root == nil {
		return nil, fmt.Errorf("top-level JSON is null")
	}
	return root, nil
}

func ensureObjectField(parent map[string]any, key, path string) (map[string]any, []string, bool) {
	value, exists := parent[key]
	if !exists || value == nil {
		child := map[string]any{}
		parent[key] = child
		return child, []string{path}, true
	}
	child, ok := value.(map[string]any)
	if !ok {
		return nil, nil, false
	}
	return child, nil, true
}
