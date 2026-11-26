package e2e

import "github.com/tokenplatform/gateway/internal/model"

// e2eDefaultRouteCapabilities lists every high-risk capability so test
// fixtures that don't otherwise care about capability gating just pass
// through the policy filter post-#54 fail-closed contract.
//
// Mirrors what a production publisher seed declares for a top-tier LLM
// provider that serves chat + tool-calling + vision + json + reasoning
// traffic. Tests that exercise capability gating itself (e.g.
// capability_high_risk_fail_closed_test.go in internal/routing) build
// their own routes with narrower capability sets — those are unaffected.
//
// #65 2026-05-26.
var e2eDefaultRouteCapabilities = []string{
	model.CapabilityChat,
	model.CapabilityTools,
	model.CapabilityStreamingTools,
	model.CapabilityVision,
	model.CapabilityJSONMode,
	model.CapabilityReasoning,
}

// defaultRouteCapsIfEmpty fills in e2eDefaultRouteCapabilities when the
// caller didn't set any. Callers that DO set capabilities (typically
// because the test asserts a specific capability filter behaviour) are
// passed through unchanged.
//
// Embeddings / rerank fixtures don't need this: their inferred
// capabilities (embeddings / rerank) are low-risk, so policy_filter's
// "empty Capabilities = allow" fall-through (#54) still serves them.
func defaultRouteCapsIfEmpty(r model.ModelRoute) model.ModelRoute {
	if len(r.Capabilities) == 0 {
		r.Capabilities = e2eDefaultRouteCapabilities
	}
	return r
}
