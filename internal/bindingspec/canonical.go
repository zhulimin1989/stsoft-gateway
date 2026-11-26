package bindingspec

import "sort"

// legacyVendorProtocol describes how a legacy vendor-named protocol value
// (ADR-0009 "vendor-as-protocol" pollution) normalizes to a pure wire
// dialect while preserving the adapter bundle that carries the vendor's
// execution quirks.
//
// G4 D2 (design/G4-wire-purity-migration.md §3.0): during the compatibility
// window the gateway normalizes on the READ side (alias + warn, never hard
// reject) so old-shape and new-shape redis data produce identical execution
// behavior from the same binary. The bundle column is what makes that safe:
// glm_coding→openai without bundle=glm would silently drop the zhipu
// thinking/tool_stream body adaptation (risk R2).
type legacyVendorProtocol struct {
	// canonical is the pure wire dialect the value collapses to.
	canonical string
	// adapterBundle is the upstream bundle that must stay selected after
	// normalization (equal to AdapterBundleKey(legacy value) by test pin).
	adapterBundle string
}

// legacyVendorProtocols is the complete vendor→dialect table. It covers both
// axes: glm/glm_coding occur as inbound accepts values AND outbound
// protocols (both are openai dialect — the zhipu decoders literally reuse
// DecodeCompletionRequest); doubao_ark/azure_openai are outbound-only.
//
// openai_responses is intentionally absent: its rename to "responses" is a
// separate Phase 3 decision (design §1.6), not vendor pollution.
//
// NOT WIRED YET (§7 commit 3): no production caller normalizes through this
// table today. Phase 1 connects it in configsync/BuildBindingIndex; Phase 3
// deletes the vendor enum values once the normalization counter stays zero.
var legacyVendorProtocols = map[string]legacyVendorProtocol{
	OutboundGLM:         {canonical: OutboundOpenAI, adapterBundle: "glm"},
	OutboundGLMCoding:   {canonical: OutboundOpenAI, adapterBundle: "glm"},
	OutboundDoubaoArk:   {canonical: OutboundOpenAI, adapterBundle: "doubao"},
	OutboundAzureOpenAI: {canonical: OutboundOpenAI, adapterBundle: "azure"},
}

// CanonicalProtocol normalizes a protocol enum value from binding data.
//
// For the four legacy vendor values it returns the pure dialect, the adapter
// bundle that must be preserved, and isLegacy=true (callers count/warn via
// observe.RecordLegacyVendorProtocolNormalized when wired). Every other
// value — pure dialects, empty strings, unknown garbage — passes through
// unchanged with isLegacy=false so existing validation keeps owning the
// reject decision; this function never widens or narrows what loads.
func CanonicalProtocol(value string) (canonical string, adapterBundle string, isLegacy bool) {
	if legacy, ok := legacyVendorProtocols[value]; ok {
		return legacy.canonical, legacy.adapterBundle, true
	}
	return value, "", false
}

// RegisteredLegacyVendorProtocols returns the vendor values the
// canonicalization table covers, sorted for deterministic logging/tests.
func RegisteredLegacyVendorProtocols() []string {
	out := make([]string, 0, len(legacyVendorProtocols))
	for value := range legacyVendorProtocols {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
