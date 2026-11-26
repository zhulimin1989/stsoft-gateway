package upstream

import (
	"log/slog"

	"github.com/tokenplatform/gateway/internal/providerprofile"
)

// RegisterBuiltinProtocolBundles installs the gateway's built-in upstream
// adapter bundles.
//
// The bundle count intentionally tracks distinct upstream wire shapes, not
// provider count:
//   - OpenAI-compatible providers share the "openai" bundle
//   - Provider-specific quirks such as Azure / Doubao get their own bundle
//   - Anthropic / Gemini / GLM keep separate bundles because their request or
//     response wire formats differ materially
//
// This keeps "same model, many vendors" easy to extend: adding another
// OpenAI-compatible vendor usually only needs a new provider profile, while a
// truly new protocol adds one new bundle here.
func RegisterBuiltinProtocolBundles(reg *AdapterRegistry) {
	if reg == nil {
		panic("upstream: adapter registry must not be nil")
	}
	RegisterProtocolBundles(reg, BuiltinProtocolBundles()...)
}

// NewDefaultAdapterRegistry returns an AdapterRegistry pre-wired with the
// gateway's built-in protocol bundles plus provider profiles. Passing nil uses
// the process-wide default provider profile registry.
//
// 2026-05-26: emits an INFO-level boot audit summarizing the registry split
// between legacy (per-provider) and bundle-based registrations. Production
// boots should show LegacyRequestCount=0 / LegacyResponseCount=0 — non-zero
// values point at a regression (test fixture wired into prod wiring, or a
// new integration that skipped the bundle path).
func NewDefaultAdapterRegistry(profiles *providerprofile.Registry) *AdapterRegistry {
	reg := NewAdapterRegistry()
	if profiles == nil {
		profiles = providerprofile.DefaultRegistry()
	}
	reg.SetProviderProfiles(profiles)
	RegisterBuiltinProtocolBundles(reg)

	audit := reg.AuditLegacy()
	level := slog.LevelInfo
	if audit.LegacyRequestCount > 0 || audit.LegacyResponseCount > 0 {
		// Bump to Warn so the deprecated path is loud at boot, not buried
		// in an INFO sea. Real production wiring should never hit this.
		level = slog.LevelWarn
	}
	slog.Log(nil, level, "adapter registry initialized",
		"protocol_bundle_count", audit.ProtocolBundleCount,
		"protocol_bundle_keys", audit.ProtocolBundleKeys,
		"provider_profile_count", audit.ProviderProfileCount,
		"legacy_request_count", audit.LegacyRequestCount,
		"legacy_response_count", audit.LegacyResponseCount,
		"legacy_request_keys", audit.LegacyRequestKeys,
		"legacy_response_keys", audit.LegacyResponseKeys,
	)
	return reg
}
