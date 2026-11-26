package upstream

import (
	"bytes"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/passthrough"
)

// FastPathPolicy decides whether the dispatch fast path applies for a given
// (request, plan) pair.
//
// The fast path forwards the raw inbound body unchanged to the upstream,
// skipping the StandardRequest decode/encode roundtrip entirely. It applies
// only when the request is byte-for-byte safe to forward:
//
//   - inbound and upstream protocols match
//   - upstream model name matches the inbound one (no rename needed)
//   - no platform-internal fields are present in the body
//
// Anything else falls through to the standard adapter.BuildRequest path.
//
// Earlier iterations attempted a "surgical patch" (parse → mutate model field /
// strip metadata → re-marshal). Benchmarks showed that
// map[string]json.RawMessage round-tripping is ~2x slower and ~4x more
// allocation-heavy than the standard struct marshal — there is no general-case
// fast path that beats Go's optimized struct codepath. So we only optimize
// the truly trivial case: zero-copy passthrough.
// FastPathPolicy is stateless: fast-path eligibility is derived per request
// from protocol/binding data (CanZeroCopyPassthrough), not from a global
// on/off. The former GATEWAY_DISPATCH_FAST_PATH kill-switch was retired once
// the protocol decisions became fully data-driven (bindingspec behavior table);
// the per-request gate is the only control, and it already falls back to the
// convert path whenever a request is not byte-for-byte safe.
type FastPathPolicy struct{}

// DefaultFastPathPolicy returns the stateless policy. Protocol-level eligibility
// (e.g. gemini's URL-borne stream action) lives in the bindingspec data table,
// not here.
func DefaultFastPathPolicy() FastPathPolicy {
	return FastPathPolicy{}
}

// CanFastPath reports whether the lightweight fast-path eligibility check
// passes — same protocol, non-empty raw body, not an embedding. It does NOT
// guarantee the body is safe to forward unchanged; call CanZeroCopyPassthrough
// for that final test.
func (p FastPathPolicy) CanFastPath(rc *model.RequestContext, upstreamProtocol string) bool {
	if rc == nil {
		return false
	}
	if len(rc.RawBody) == 0 {
		return false
	}
	if len(rc.EmbeddingBody) > 0 {
		return false
	}
	if rc.InboundProtocol == "" || upstreamProtocol == "" {
		return false
	}
	// Data-driven (bindingspec protocol behavior) — replaces the hardcoded
	// `== gemini` exclusion. Gemini's stream action lives in the URL, so its
	// body is not byte-complete for raw forwarding.
	if !bindingspec.OutboundFastPathEligible(upstreamProtocol) {
		return false
	}
	return bindingspec.SameWireProtocol(rc.InboundProtocol, upstreamProtocol)
}

// CanZeroCopyPassthrough returns true if the rawBody can be forwarded to the
// upstream unchanged. Combines the protocol/embedding checks from
// CanFastPath with two explicit decoded-flag checks:
//
//   - logical model must match upstream model (otherwise the body's "model"
//     field would lie about the upstream target)
//   - rc.RequiresUpstreamBodyRewrite must be false (the convert layer would
//     mutate the body — usually because the user shipped Metadata / Tags /
//     cross-protocol-only fields that current forwarding policy strips)
//
// Earlier iterations of this function used byte-level scans
// (bytes.Contains(rc.RawBody, []byte(`"metadata"`))) which conflated
// "field-name shape" with "needs rewriting". The decoder owns the
// authoritative answer because it has already parsed the body; we just
// read the flag here. Task #22 (capability registry) will further
// generalize the rewrite predicate.
func (p FastPathPolicy) CanZeroCopyPassthrough(rc *model.RequestContext, plan model.AttemptPlan, upstreamProtocol string) bool {
	if !p.CanFastPath(rc, upstreamProtocol) {
		return false
	}
	if rc.Hints.Model == "" || rc.Hints.Model != plan.UpstreamModel {
		return false
	}
	// Native raw passthrough pairs (data-driven, bindingspec) — e.g.
	// responses -> openai_responses. The inbound JSON already matches the
	// upstream wire and carries stateful fields the convert path would
	// rewrite/strip, so ship the original bytes regardless of the
	// conservative RequiresUpstreamBodyRewrite flag.
	if bindingspec.IsNativeRawPassthrough(rc.InboundProtocol, upstreamProtocol) {
		return true
	}
	if hasOutboundBodyRewriteTriggerKey(rc.RawBody, vendorBehaviorKeyForPlan(plan, upstreamProtocol)) {
		return false
	}
	if passthrough.SameWireCapabilityAdmissionDisabled(rc.InboundProtocol, upstreamProtocol) {
		return true
	}
	if rc.RequiresUpstreamBodyRewrite {
		return false
	}
	// Per-outbound body-rewrite triggers (data-driven, bindingspec) — replaces
	// the hardcoded OpenAI max_tokens scan. A raw body carrying a key the
	// convert layer would rewrite for this upstream (e.g. openai
	// max_tokens -> max_completion_tokens) must not be zero-copied; modern
	// upstreams ignore the legacy key, defeating truncation. The same-wire
	// precondition (CanFastPath) means the outbound key set already implies
	// the matching inbound family. See docs/2026-05-20-fast-path-max-tokens-bug.md.
	return true
}

// vendorBehaviorKeyForPlan is the lookup key for VENDOR-EXECUTION behavior
// tables (outboundBodyRewriteTriggerKeys, modelAliasPatchPassthroughPairs).
//
// G4 P1: those tables express "what does this upstream's execution profile
// do to the body", which is adapter-bundle knowledge, not wire-dialect
// knowledge. Pre-G4 the outbound protocol string doubled as both; once load
// normalization rewrites the GLM coding line to outbound=openai, keying on
// the protocol string would (a) force max_tokens bodies through the convert
// path where StandardToOpenAI rewrites max_tokens into a field GLM does not
// read, and (b) newly allow raw model-alias patching that skips chat.Zhipu's
// std-aware thinking swap (risk R2). The planner-stamped bundle keeps both
// decisions attached to the vendor profile: bundle "glm"/"doubao"/"azure"
// are absent from the tables exactly like the vendor protocol strings were,
// and pure dialects have bundle key == protocol name, so nothing else moves.
//
// Plans without a stamped spec (probe/legacy shims) keep the pre-G4
// protocol-string keying.
//
// Same-WIRE gates (SameWireProtocol / OutboundFastPathEligible /
// IsNativeRawPassthrough) intentionally stay on the protocol string — they
// answer a dialect question, and WireProfileForProtocol already folds vendor
// values.
func vendorBehaviorKeyForPlan(plan model.AttemptPlan, upstreamProtocol string) string {
	if bundle, ok := adapterBundleKeyForPlan(plan); ok && bundle != "" {
		return bundle
	}
	return upstreamProtocol
}

func hasOutboundBodyRewriteTriggerKey(rawBody []byte, vendorBehaviorKey string) bool {
	for _, key := range bindingspec.OutboundBodyRewriteTriggerKeys(vendorBehaviorKey) {
		if bytes.Contains(rawBody, []byte(`"`+key+`"`)) {
			return true
		}
	}
	return false
}

func canSameWireModelAliasPatch(p FastPathPolicy, rc *model.RequestContext, plan model.AttemptPlan, upstreamProtocol string) bool {
	if !p.CanFastPath(rc, upstreamProtocol) {
		return false
	}
	if !bindingspec.CanPatchModelAliasRaw(rc.InboundProtocol, vendorBehaviorKeyForPlan(plan, upstreamProtocol)) {
		return false
	}
	if rc.Hints.Model == "" || rc.Hints.Model == plan.UpstreamModel {
		return false
	}
	if hasOutboundBodyRewriteTriggerKey(rc.RawBody, vendorBehaviorKeyForPlan(plan, upstreamProtocol)) {
		return false
	}
	if !passthrough.SameWireCapabilityAdmissionDisabled(rc.InboundProtocol, upstreamProtocol) && rc.RequiresUpstreamBodyRewrite {
		return false
	}
	return true
}
