package bindingspec

import "strings"

// Protocol behavioral facts that drive raw-body fast-path / zero-copy
// passthrough — data, NOT hardcoded `if protocol == X` branches (design
// 2026-06-02 §15: "no hardcoded matching/validation; data-driven protocol
// routing & forwarding"). Today these facts live as scattered conditionals in
// upstream/fast_path.go (CanZeroCopyPassthrough); this table is their
// data-driven home so fast_path becomes a lookup, not a branch.
//
// Keyed by canonical bindingspec protocol constants. Provider/model support for
// these protocols remains config-driven via protocol_bindings; this file only
// declares gateway-owned wire-shape behavior.

// WireProfileForProtocol maps a concrete inbound/outbound protocol identity
// onto its request/response wire family for raw passthrough, contract patching,
// and fallback safety checks. This is protocol implementation knowledge, not a
// provider capability fact.
func WireProfileForProtocol(protocol string) string {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case OutboundOpenAI, OutboundGLM, OutboundGLMCoding, OutboundDoubaoArk, OutboundAzureOpenAI:
		return OutboundOpenAI
	case OutboundAnthropic:
		return OutboundAnthropic
	case OutboundGemini:
		return OutboundGemini
	case InboundResponses, OutboundOpenAIResponses:
		return InboundResponses
	case OutboundCohereV2:
		return OutboundCohereV2
	// OutboundArk == InboundArk == "ark": the native Ark video wire is its own
	// family (ADR-0017), deliberately distinct from OutboundDoubaoArk above,
	// which is the legacy vendor-named CHAT alias on the openai dialect.
	case OutboundArk:
		return OutboundArk
	default:
		return ""
	}
}

// SameWireProtocol reports whether inbound and upstream share the same wire
// shape closely enough for raw request/response passthrough. It is narrower
// than "convertible": cross-protocol adapters may translate between protocols
// even when this returns false.
func SameWireProtocol(inboundProtocol, upstreamProtocol string) bool {
	inboundProfile := WireProfileForProtocol(inboundProtocol)
	if inboundProfile == "" {
		return false
	}
	return inboundProfile == WireProfileForProtocol(upstreamProtocol)
}

// fastPathIneligibleOutbound: outbound protocols whose request shape is NOT
// fully carried in the body, so a byte-for-byte raw forward is unsafe. Gemini
// is eligible via a transport-level raw path that supplies the URL action from
// decoded request intent.
var fastPathIneligibleOutbound = map[string]struct{}{}

// outboundBodyRewriteTriggerKeys: top-level body keys that the convert layer
// rewrites for an outbound protocol, so a raw body containing the key must NOT
// be zero-copied (the upstream would receive a stale/legacy field).
//   - openai: max_tokens → max_completion_tokens (modern OpenAI ignores the
//     legacy key, defeating truncation).
var outboundBodyRewriteTriggerKeys = map[string][]string{
	OutboundOpenAI: {"max_tokens"},
}

// nativeRawPassthroughPairs: (inbound, outbound) pairs that are byte-identical
// native passthrough and must forward raw even when the generic
// RequiresUpstreamBodyRewrite flag is conservatively set — the inbound wire
// already matches the upstream and carries fields convert would strip.
//   - responses → openai_responses: stateful Responses native passthrough.
var nativeRawPassthroughPairs = map[[2]string]struct{}{
	{InboundResponses, OutboundOpenAIResponses}: {},
}

// modelAliasPatchPassthroughPairs are the protocol pairs whose body wire is
// identical enough that a model-alias miss may be fixed by replacing only the
// top-level JSON "model" string and forwarding the rest of the raw bytes.
//
// This is intentionally narrower than SameWireProtocol: Azure/Doubao/GLM share
// the OpenAI wire profile but can still need URL/auth/body normalization by
// their adapters.
var modelAliasPatchPassthroughPairs = map[[2]string]struct{}{
	{InboundOpenAI, OutboundOpenAI}:             {},
	{InboundAnthropic, OutboundAnthropic}:       {},
	{InboundGemini, OutboundGemini}:             {},
	{InboundResponses, OutboundOpenAIResponses}: {},
}

// OutboundFastPathEligible reports whether an outbound protocol's request shape
// is body-complete enough for raw zero-copy forwarding.
func OutboundFastPathEligible(outbound string) bool {
	_, ineligible := fastPathIneligibleOutbound[outbound]
	return !ineligible
}

// IsNativeRawPassthrough reports whether the (inbound, outbound) pair is an
// always-raw native passthrough.
func IsNativeRawPassthrough(inbound, outbound string) bool {
	_, ok := nativeRawPassthroughPairs[[2]string{inbound, outbound}]
	return ok
}

// CanPatchModelAliasRaw reports whether a model-alias mismatch is the only
// allowed byte rewrite for the inbound/outbound pair.
func CanPatchModelAliasRaw(inbound, outbound string) bool {
	_, ok := modelAliasPatchPassthroughPairs[[2]string{inbound, outbound}]
	return ok
}

// OutboundBodyRewriteTriggerKeys returns the top-level body keys whose presence
// forces the convert path (no zero-copy) for an outbound protocol.
func OutboundBodyRewriteTriggerKeys(outbound string) []string {
	return outboundBodyRewriteTriggerKeys[outbound]
}
