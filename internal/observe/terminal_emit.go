package observe

import (
	"github.com/tokenplatform/gateway/internal/model"
)

// EmitTerminalFacts is the single entry point for emitting terminal-fact
// events at the end of a request lifecycle (dispatch.postProcess and
// ingress.Server.emitRequestEnd). Audit Phase 7B (2026-05-24): collapsed
// to 2 events — ErrorEvent and ProcessEvent retired (§12), their content
// is fully absorbed by RequestEvent.Error + Decision.Attempts / Steps.
//
//  1. RequestEvent — canonical full request fact / audit ledger. Always
//     emitted; failure detail rides inside RequestEvent.Error.
//  2. UsageEvent  — billing / metering projection, emitted iff rc carries
//     token-consumption facts (§7).
//
// Idempotency: rc.RequestEventEmitted ensures a single request only
// produces one set of terminal facts.
func EmitTerminalFacts(emitter EventEmitter, rc *model.RequestContext, quotaSettlement string) {
	if emitter == nil || rc == nil {
		return
	}
	if rc.RequestEventEmitted {
		return
	}
	rc.RequestEventEmitted = true
	if quotaSettlement != "" {
		rc.RequestQuotaSettlement = quotaSettlement
	}
	if target, ok := emitter.(FieldDispositionExternalizer); ok {
		target.ExternalizeFieldDispositions(rc)
	}
	// Build and validate the billing projection before RequestEvent so any
	// terminal-usage mismatch alert is included in that request's historical
	// forensic record. Emission order remains RequestEvent then UsageEvent.
	reconciliationAnchor := hasProviderReconciliationAnchor(rc)
	if reconciliationAnchor {
		recordProviderReconciliationAnchor(rc)
	}
	emitUsage := hasUsageFact(rc) || reconciliationAnchor
	var usageEvent *model.UsageEvent
	if emitUsage || hasExpectedSSETerminalUsageFact(rc) {
		usageEvent = BuildUsageEvent(rc)
		validateSSETerminalUsageEvent(rc, usageEvent)
	}

	// 1. RequestEvent — always emitted, including for failures.
	EmitRequestEvent(emitter, BuildRequestEvent(rc))

	// 2. UsageEvent — emitted whenever rc carries token-consumption facts,
	//    regardless of status. The previous filter was status-based
	//    (success-only) under the assumption "failed call → consumed
	//    nothing". That assumption broke after two changes:
	//      (a) SSE mid-stream paths accept the request, consume input
	//          tokens, stream partial output, then fail. The path calls
	//          applyStreamedTokenFallback to fill estimated / provider
	//          tokens + token_source.
	//      (b) BUG-16 (2026-05-21) moved token fields off RequestEvent
	//          entirely — they live on UsageEvent only.
	//    Filter is therefore token-fact-based: pre-upstream rejects and
	//    upstream 4xx/5xx (which don't trigger applyStreamedTokenFallback)
	//    still skip UsageEvent because rc has no token facts to bill.
	if emitUsage {
		emitter.EmitUsage(usageEvent)
	}
}

// hasProviderReconciliationAnchor retains requests that may have created
// provider cost even though no authoritative usage reached the gateway. A
// completed request write is the minimum proof; local rejects, DNS failures,
// connection refusal and TLS setup failures never satisfy this predicate.
// Any local estimate remains visible, but incomplete evidence opens
// reconciliation rather than authorizing it as provider truth.
func hasProviderReconciliationAnchor(rc *model.RequestContext) bool {
	if rc == nil || !rc.UpstreamStarted {
		return false
	}
	_, reconciliationRequired := buildUsageEvidence(rc)
	if !reconciliationRequired {
		return false
	}
	if rc.FailureDisconnect || rc.DisconnectStage != "" {
		return true
	}
	return rc.StatusCode == 499 || rc.StatusCode >= 500 || rc.StatusCode == 0
}

// hasExpectedSSETerminalUsageFact keeps the mismatch detector live even when
// the exact regression it guards against has erased every core token field.
// In that case a temporary zero projection is validated for alerting, while
// the existing hasUsageFact contract still controls whether UsageEvent emits.
func hasExpectedSSETerminalUsageFact(rc *model.RequestContext) bool {
	if rc == nil || rc.SSETerminalUsage == nil {
		return false
	}
	snapshot := rc.SSETerminalUsage
	if snapshot.InputTokensReported && snapshot.InputTokens > 0 {
		return true
	}
	return snapshot.IsCompleteAndValid() && providerUsageRequiredDimensionsPresent(snapshot)
}

// hasUsageFact reports whether rc carries any token-consumption fact
// worth emitting on UsageEvent. Covers both core token totals (set by
// usage_extractor for non-stream and applyStreamedTokenFallback for SSE)
// and vendor-specific extras (cache_read / reasoning / audio etc., set
// by per-vendor SSE parsers — possible to arrive in isolation when a
// stream dies right after the message_start chunk that carried them).
func hasUsageFact(rc *model.RequestContext) bool {
	if rc == nil {
		return false
	}
	if rc.TotalTokens > 0 || rc.InputTokens > 0 || rc.OutputTokens > 0 {
		return true
	}
	providerSnapshot := rc.ProviderUsage
	if providerSnapshot == nil {
		providerSnapshot = rc.SSETerminalUsage
	}
	if providerSnapshot != nil && len(providerSnapshot.DimensionsPresent()) > 0 {
		// Wire presence itself is a material evidence fact, even when every
		// reported value is zero or a required dimension is missing. Emit the
		// event so provider-evidence audit can retain partial/invalid facts.
		// Evidence authority is decided separately by buildUsageEvidence; neither
		// its status nor reconciliation flag is a customer-settlement hard gate.
		return true
	}
	return len(rc.TokenExtras) > 0
}
