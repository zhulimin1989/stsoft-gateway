package observe

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// bindingShadowTotal counts binding shadow comparisons. Labels are bounded by
// provider_id and a small result enum (match / mismatch / error / skipped).
var bindingShadowTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_binding_shadow_total",
	Help: "Binding resolver shadow comparisons by provider and result.",
}, []string{"provider_id", "result"})

// bindingShadowMismatches counts binding shadow comparisons that disagreed
// with legacy routing. reason must be a bounded enum such as no_binding,
// selected_binding_diff, outbound_protocol_diff, or error.
var bindingShadowMismatches = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_binding_shadow_mismatch_total",
	Help: "Binding resolver shadow mismatches by provider and reason.",
}, []string{"provider_id", "reason"})

// outboundSpecShadowMismatches counts differences between the legacy
// planner/adapter URL-auth view and the shadow OutboundSpec view. field is a
// bounded enum such as auth_scheme, base_url, path_prefix, or outbound_protocol.
var outboundSpecShadowMismatches = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_outbound_spec_shadow_mismatch_total",
	Help: "OutboundSpec shadow mismatches between legacy plan fields and shadow outbound request spec.",
}, []string{"provider_id", "field"})

// resolvedAPITypeMisses counts api_type strings selected by legacy/planner
// logic that do not resolve through providerprofile.ResolveAPITypeSpec. This
// is the PR4.5 guard against silently falling back to a provider default
// protocol when compat_api_type / resolved_api_type is mistyped.
var resolvedAPITypeMisses = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_resolved_api_type_miss_total",
	Help: "Resolved api_type values that missed providerprofile.ResolveAPITypeSpec.",
}, []string{"provider_id", "resolved_api_type"})

// capabilityShadowMismatches counts disagreement between legacy endpoint
// sentinels and the new binding-routing Capability field. Labels are bounded:
// endpoint is the gateway API path, capabilities come from bindingspec enum.
var capabilityShadowMismatches = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_capability_shadow_mismatch_total",
	Help: "Binding migration shadow mismatches between legacy CallType-derived capability and RequestContext.Capability.",
}, []string{"endpoint", "legacy_capability", "new_capability"})

// bindingPolicyPrunedTotal counts bindings pruned during provider load because
// they violate bridge policy. Provider ID is intentionally present here: the
// metric answers "which publisher config was pruned" during startup/reload.
var bindingPolicyPrunedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gw_binding_policy_pruned_total",
	Help: "Protocol bindings pruned during provider load by provider and bridge-policy reason.",
}, []string{"provider_id", "reason"})

// RecordBindingShadow increments the PR2 shadow-compare counters. It is safe to
// call before BindingResolver is on the request path; callers pass mismatch=true
// only when the new shadow decision disagrees with the legacy decision.
func RecordBindingShadow(providerID, result, reason string, mismatch bool) {
	providerID = unknownIfEmpty(providerID)
	result = unknownIfEmpty(result)
	bindingShadowTotal.WithLabelValues(providerID, result).Inc()
	if mismatch {
		bindingShadowMismatches.WithLabelValues(providerID, unknownIfEmpty(reason)).Inc()
	}
}

// RecordOutboundSpecShadowMismatch increments the PR4.3 shadow-diff metric.
func RecordOutboundSpecShadowMismatch(providerID, field string) {
	outboundSpecShadowMismatches.WithLabelValues(unknownIfEmpty(providerID), unknownIfEmpty(field)).Inc()
}

// RecordResolvedAPITypeMiss increments the PR4.5 miss guard metric.
func RecordResolvedAPITypeMiss(providerID, resolvedAPIType string) {
	resolvedAPITypeMisses.WithLabelValues(unknownIfEmpty(providerID), unknownIfEmpty(resolvedAPIType)).Inc()
}

// RecordCapabilityShadowMismatch increments the bounded shadow-mismatch metric.
func RecordCapabilityShadowMismatch(endpoint, legacyCapability, newCapability string) {
	if endpoint == "" {
		endpoint = "unknown"
	}
	if legacyCapability == "" || newCapability == "" {
		return
	}
	capabilityShadowMismatches.WithLabelValues(endpoint, legacyCapability, newCapability).Inc()
}

// RecordBindingPolicyPruned increments the binding load-time policy-prune
// counter. Reason is a bounded enum: bridge policy reasons such as
// cross_protocol_bridge_required or bridge_translator_mismatch, plus
// outbound_cannot_express for (outbound_protocol, capability,
// request_contract) tuples absent from the PathTemplate table (ADR-0016
// data-level prune).
func RecordBindingPolicyPruned(providerID, reason string) {
	bindingPolicyPrunedTotal.WithLabelValues(unknownIfEmpty(providerID), unknownIfEmpty(reason)).Inc()
}

func unknownIfEmpty(value string) string {
	if value == "" {
		return "unknown"
	}
	return value
}
