package configsync

import (
	"log/slog"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/observe"
)

// normalizeLegacyVendorBinding is the G4 Phase 1 read-side normalization
// (design/G4-wire-purity-migration.md §3.0 D2): legacy vendor protocol
// values in a binding loaded from Redis are aliased to their pure wire
// dialect — warn + counter, never hard reject — so old-shape (vendor enums)
// and new-shape (pure dialect + compat_api_type bundle selector) payloads
// produce identical execution behavior from the same gateway binary. That
// bidirectional tolerance is what decouples the publisher republish (P2)
// from gateway deploys.
//
// Scope rules (deliberately narrow — normalization must not widen what
// loads):
//
//   - outbound_protocol: all four legacy values normalize; the original is
//     preserved in LegacyOutboundProtocol for bundle selection (D1 second
//     preference, covers compat_api_type-less legacy data) and for the
//     legacy_protocol event field (R9).
//   - accepts[].protocol: only values that are legal inbound protocols
//     today (glm / glm_coding) normalize. doubao_ark / azure_openai were
//     never inbound enums, so such rows keep failing structural validation
//     exactly as before.
//   - accepts rows that became exact duplicates BECAUSE of normalization
//     (the live glm_coding row collapsing onto its openai sibling) are
//     deduped; payloads that were already pure pass through byte-identical,
//     duplicates included.
//
// The caller (ValidateProviderProtocolBindingsRegistryForLoad) runs this on
// its per-binding value copy before any enum validation, so validation and
// everything downstream (BuildBindingIndex, planner, probe resolver,
// precheck) only ever see canonical values.
func normalizeLegacyVendorBinding(providerID string, b ProtocolBinding) ProtocolBinding {
	if canonical, _, isLegacy := bindingspec.CanonicalProtocol(b.OutboundProtocol); isLegacy {
		observe.RecordLegacyVendorProtocolNormalized(b.OutboundProtocol)
		slog.Warn("legacy vendor outbound_protocol normalized at load (G4 D2 alias window)",
			"provider_id", providerID,
			"binding_name", b.Name,
			"legacy_protocol", b.OutboundProtocol,
			"canonical_protocol", canonical)
		b.LegacyOutboundProtocol = b.OutboundProtocol
		b.OutboundProtocol = canonical
	}

	changed := false
	accepts := make([]BindingAccept, len(b.Accepts))
	copy(accepts, b.Accepts)
	for i := range accepts {
		if !bindingspec.IsInboundProtocol(accepts[i].Protocol) {
			continue // unknown values stay owned by structural validation
		}
		canonical, _, isLegacy := bindingspec.CanonicalProtocol(accepts[i].Protocol)
		if !isLegacy {
			continue
		}
		observe.RecordLegacyVendorProtocolNormalized(accepts[i].Protocol)
		slog.Warn("legacy vendor accepts.protocol normalized at load (G4 D2 alias window)",
			"provider_id", providerID,
			"binding_name", b.Name,
			"legacy_protocol", accepts[i].Protocol,
			"canonical_protocol", canonical)
		accepts[i].Protocol = canonical
		changed = true
	}
	if !changed {
		return b
	}
	b.Accepts = dedupeExactAcceptRows(accepts)
	return b
}

// dedupeExactAcceptRows removes rows that are exact duplicates of an earlier
// row (protocol, request_contract, capabilities and models in order). Only
// called after normalization changed at least one row.
func dedupeExactAcceptRows(accepts []BindingAccept) []BindingAccept {
	out := make([]BindingAccept, 0, len(accepts))
	for _, a := range accepts {
		dup := false
		for _, kept := range out {
			if acceptRowsEqual(kept, a) {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, a)
		}
	}
	return out
}

func acceptRowsEqual(a, b BindingAccept) bool {
	if a.Protocol != b.Protocol || a.RequestContract != b.RequestContract {
		return false
	}
	return stringSlicesEqual(a.Capabilities, b.Capabilities) && stringSlicesEqual(a.Models, b.Models)
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
