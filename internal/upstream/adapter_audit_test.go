package upstream

import (
	"slices"
	"testing"

	"github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
)

// 2026-05-26 P1: adapter-registry split audit.
//
// Production wiring goes through NewDefaultAdapterRegistry → bundles only;
// legacy RegisterRequest / RegisterResponse is now flagged as deprecated
// and meant only for test fixtures. AuditLegacy gives operators a way to
// verify the split at boot — production should always report
// LegacyRequestCount=0 / LegacyResponseCount=0.

func TestAuditLegacy_EmptyRegistry(t *testing.T) {
	reg := NewAdapterRegistry()
	audit := reg.AuditLegacy()
	if audit.LegacyRequestCount != 0 || audit.LegacyResponseCount != 0 {
		t.Errorf("fresh registry must have zero legacy counts, got req=%d resp=%d",
			audit.LegacyRequestCount, audit.LegacyResponseCount)
	}
	if audit.ProtocolBundleCount != 0 {
		t.Errorf("fresh registry must have zero bundles, got %d", audit.ProtocolBundleCount)
	}
}

func TestAuditLegacy_ProductionWiringIsBundleOnly(t *testing.T) {
	// NewDefaultAdapterRegistry mirrors the production boot path. The
	// invariant we pin: zero legacy registrations, all the built-in
	// bundles present. Regression here means someone slipped a
	// RegisterRequest into production wiring.
	reg := NewDefaultAdapterRegistry(nil)
	audit := reg.AuditLegacy()
	if audit.LegacyRequestCount != 0 {
		t.Errorf("production registry must have zero legacy request registrations, got %d (keys=%v)",
			audit.LegacyRequestCount, audit.LegacyRequestKeys)
	}
	if audit.LegacyResponseCount != 0 {
		t.Errorf("production registry must have zero legacy response registrations, got %d (keys=%v)",
			audit.LegacyResponseCount, audit.LegacyResponseKeys)
	}
	if audit.ProtocolBundleCount < 5 {
		t.Errorf("production registry must wire at least the 5 builtin bundles (openai/anthropic/gemini/glm/openai_responses), got %d (keys=%v)",
			audit.ProtocolBundleCount, audit.ProtocolBundleKeys)
	}
	// Spot-check the canonical bundles every production deployment needs.
	for _, mustHave := range []string{"openai", "anthropic", "gemini", "openai_responses"} {
		if !slices.Contains(audit.ProtocolBundleKeys, mustHave) {
			t.Errorf("production registry missing canonical bundle %q; got bundles=%v", mustHave, audit.ProtocolBundleKeys)
		}
	}
}

func TestAuditLegacy_DetectsLegacyRegistration(t *testing.T) {
	// Verify the audit actually picks up legacy registrations — i.e. if
	// a test fixture (or a regression in prod wiring) calls
	// RegisterRequest, AuditLegacy reports it. Without this guard the
	// boot-time visibility would silently miss the very thing it's
	// supposed to catch.
	reg := NewAdapterRegistry()
	openai := chat.NewOpenAI()
	reg.RegisterRequest("test-legacy-provider", openai)
	reg.RegisterResponse("test-legacy-provider", openai)
	audit := reg.AuditLegacy()
	if audit.LegacyRequestCount != 1 {
		t.Errorf("legacy request count: got %d want 1", audit.LegacyRequestCount)
	}
	if audit.LegacyResponseCount != 1 {
		t.Errorf("legacy response count: got %d want 1", audit.LegacyResponseCount)
	}
	if !slices.Contains(audit.LegacyRequestKeys, "test-legacy-provider") {
		t.Errorf("legacy request keys: missing test-legacy-provider; got %v", audit.LegacyRequestKeys)
	}
	if !slices.Contains(audit.LegacyResponseKeys, "test-legacy-provider") {
		t.Errorf("legacy response keys: missing test-legacy-provider; got %v", audit.LegacyResponseKeys)
	}
}

func TestAuditLegacy_KeysAreSorted(t *testing.T) {
	// Deterministic key order so the boot log lines are diffable across
	// restarts (same fleet → same key list → easy to grep "did the
	// adapter set change today?").
	reg := NewAdapterRegistry()
	openai := chat.NewOpenAI()
	for _, id := range []string{"zeta", "alpha", "mu", "beta"} {
		reg.RegisterRequest(id, openai)
	}
	audit := reg.AuditLegacy()
	if !slices.IsSorted(audit.LegacyRequestKeys) {
		t.Errorf("legacy request keys must be sorted; got %v", audit.LegacyRequestKeys)
	}
}
