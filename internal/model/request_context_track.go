package model

import "slices"

// TrackAttempt updates reroute / degrade counters at the start of each
// attempt iteration in dispatch.executor.
//
// Conceptually, every retry is one of two kinds:
//   - degrade: switching to a *different* logical model (model-layer
//     fallback). FallbackChain / FallbackCount track this dimension.
//   - reroute: same logical model, *different* provider or key. The
//     newer RerouteChain / RerouteCount fields track this.
//
// Audit (2026-05-19) flagged that "fallback" was overloaded — operators
// couldn't tell from RequestEvent whether the request had cycled five
// keys on the primary model or had degraded twice. T.2 splits these
// dimensions so the event payload answers both questions independently.
//
// The very first attempt is neither reroute nor degrade — it appends
// the logical model to FallbackChain (which makes Count=0) and writes
// nothing to RerouteChain.
//
// Called once per attempt, BEFORE the upstream call.
func (rc *RequestContext) TrackAttempt(plan AttemptPlan) {
	if rc == nil {
		return
	}
	isNewModel := !slices.Contains(rc.FallbackChain, plan.LogicalModel)
	if isNewModel {
		rc.FallbackChain = append(rc.FallbackChain, plan.LogicalModel)
		rc.FallbackCount = len(rc.FallbackChain) - 1
		return
	}
	// Logical model already in chain — this attempt is a reroute (same
	// model, different provider/key). Record provider:key as the hop.
	rc.RerouteCount++
	rc.RerouteChain = append(rc.RerouteChain, plan.ProviderID+":"+plan.KeyID)
}
