package routing

import (
	"strings"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/model"
)

// RequestPolicyFilter applies pre-binding request policy that is still safe at
// route-filter time: inbound protocol deferral and compliance constraints.
type RequestPolicyFilter struct {
	inboundProtocol   string
	requiredParams    []string
	complianceTags    []string
	compliance        model.CompliancePolicy
	lastFailureReason FilterReason
	lastFailureAttrs  map[string]any
	// deferInboundProtocolCheck, when set and true for a providerID, lets the
	// provider's protocol_bindings decide inbound protocol compatibility.
	deferInboundProtocolCheck func(providerID string) bool
}

// SetInboundProtocolCheckDefer installs the binding-aware inbound-protocol
// defer predicate. Providers with protocol_bindings are evaluated by the
// BindingResolver instead of any provider_id-based static table.
func (f *RequestPolicyFilter) SetInboundProtocolCheckDefer(fn func(providerID string) bool) {
	if f == nil {
		return
	}
	f.deferInboundProtocolCheck = fn
}

func NewRequestPolicyFilter(rc *model.RequestContext, resolved ResolvedRoutePolicy) *RequestPolicyFilter {
	filter := &RequestPolicyFilter{
		inboundProtocol: canonicalInboundProtocol(rc),
		complianceTags:  cloneStrings(resolved.ComplianceTags),
		compliance:      model.NormalizeCompliancePolicy(resolved.Compliance),
	}
	filter.requiredParams = requestedParams(rc, resolved)
	if len(filter.requiredParams) == 0 &&
		emptyCompliancePolicy(filter.compliance) &&
		len(filter.complianceTags) == 0 &&
		filter.inboundProtocol == "" {
		return nil
	}
	return filter
}

func (f *RequestPolicyFilter) Name() string { return "request_policy_filter" }

func (f *RequestPolicyFilter) Filter(routes []model.ModelRoute) []model.ModelRoute {
	if f == nil {
		return routes
	}
	var out []model.ModelRoute
	for _, route := range routes {
		if !f.supportsInboundProtocol(route.ProviderID) {
			f.recordFailure(ReasonProtocolNotSupported, map[string]any{
				"provider_id":         route.ProviderID,
				"inbound_protocol":    f.inboundProtocol,
				"supported_protocols": "protocol_bindings_required",
			})
			continue
		}
		if ok, missing := f.supportsRequiredParams(route.ProviderID); !ok {
			f.recordFailure(ReasonParamNotSupported, map[string]any{
				"provider_id":     route.ProviderID,
				"missing_param":   missing,
				"required_params": cloneStrings(f.requiredParams),
			})
			continue
		}
		if ok, field, value := f.satisfiesStructuredCompliance(route); !ok {
			f.recordFailure(ReasonComplianceNoMatch, map[string]any{
				"provider_id":        route.ProviderID,
				"missing_compliance": field,
				"required_value":     value,
				"route_compliance":   route.Compliance,
			})
			continue
		}
		if ok, missing := f.satisfiesComplianceTags(route); !ok {
			f.recordFailure(ReasonComplianceNoMatch, map[string]any{
				"provider_id":      route.ProviderID,
				"missing_tag":      missing,
				"compliance_tags":  cloneStrings(f.complianceTags),
				"route_compliance": cloneStrings(route.ComplianceTags),
			})
			continue
		}
		out = append(out, route)
	}
	return out
}

func (f *RequestPolicyFilter) FailureReason() FilterReason {
	if f.lastFailureReason != "" {
		return f.lastFailureReason
	}
	switch {
	case len(f.complianceTags) > 0 || !emptyCompliancePolicy(f.compliance):
		return ReasonComplianceNoMatch
	case len(f.requiredParams) > 0:
		return ReasonParamNotSupported
	case f.inboundProtocol != "":
		return ReasonProtocolNotSupported
	default:
		return ReasonAllFiltered
	}
}

func (f *RequestPolicyFilter) FailureAttrs() map[string]any {
	if len(f.lastFailureAttrs) == 0 {
		return nil
	}
	out := make(map[string]any, len(f.lastFailureAttrs))
	for k, v := range f.lastFailureAttrs {
		out[k] = v
	}
	return out
}

// highRiskInboundProtocols is retained as taxonomy documentation for tests and
// diagnostics. Routing no longer uses it to consult provider_id static caps:
// protocol_bindings are the only source of truth for inbound compatibility.
var highRiskInboundProtocols = map[string]struct{}{
	bindingspec.InboundAnthropic: {},
	bindingspec.InboundGemini:    {},
	bindingspec.InboundResponses: {},
}

// highRiskParams lists request body parameters that must be represented in a
// binding capability contract. It is taxonomy only; admission is enforced by
// DecideBindingCapability after the binding is resolved.
var highRiskParams = map[string]struct{}{
	"tools":               {},
	"tool_choice":         {},
	"response_format":     {},
	"reasoning_effort":    {},
	"stream_options":      {},
	"parallel_tool_calls": {},
}

func isHighRiskParam(name string) bool {
	_, ok := highRiskParams[strings.ToLower(strings.TrimSpace(name))]
	return ok
}

func (f *RequestPolicyFilter) supportsInboundProtocol(providerID string) bool {
	if f.inboundProtocol == "" {
		return true
	}
	if f.deferInboundProtocolCheck != nil && f.deferInboundProtocolCheck(providerID) {
		return true
	}
	// No protocol_binding means no data-declared inbound compatibility. Fail
	// closed rather than falling back to provider_id static facts.
	return false
}

func (f *RequestPolicyFilter) supportsRequiredParams(providerID string) (bool, string) {
	// Parameter support is a binding capability fact. Pre-binding route policy
	// must not consult provider_id static tables; the resolved binding enforces
	// request semantics in DecideBindingCapability.
	return true, ""
}

func (f *RequestPolicyFilter) satisfiesComplianceTags(route model.ModelRoute) (bool, string) {
	if len(f.complianceTags) == 0 {
		return true, ""
	}
	if len(route.ComplianceTags) == 0 {
		return false, f.complianceTags[0]
	}
	routeTags := make(map[string]struct{}, len(route.ComplianceTags))
	for _, tag := range route.ComplianceTags {
		tag = strings.ToLower(strings.TrimSpace(tag))
		if tag == "" {
			continue
		}
		routeTags[tag] = struct{}{}
	}
	for _, want := range f.complianceTags {
		if _, ok := routeTags[want]; !ok {
			return false, want
		}
	}
	return true, ""
}

func (f *RequestPolicyFilter) satisfiesStructuredCompliance(route model.ModelRoute) (bool, string, any) {
	required := model.NormalizeCompliancePolicy(f.compliance)
	actual := model.NormalizeCompliancePolicy(route.Compliance)
	if required.Region != "" && actual.Region != required.Region {
		return false, "region", required.Region
	}
	if required.ZeroDataRetention != nil && *required.ZeroDataRetention {
		if actual.ZeroDataRetention == nil || !*actual.ZeroDataRetention {
			return false, "zero_data_retention", true
		}
	}
	if required.NoTraining != nil && *required.NoTraining {
		if actual.NoTraining == nil || !*actual.NoTraining {
			return false, "no_training", true
		}
	}
	return true, "", nil
}

func requestedParams(rc *model.RequestContext, resolved ResolvedRoutePolicy) []string {
	seen := make(map[string]struct{})
	var out []string
	add := func(name string) {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	for _, name := range resolved.RequiredParams {
		add(name)
	}
	if rc == nil || rc.Std == nil {
		return out
	}
	std := rc.Std
	if std.MaxTokens > 0 {
		add("max_tokens")
	}
	if std.Temperature != nil {
		add("temperature")
	}
	if std.TopP != nil {
		add("top_p")
	}
	if std.Stream {
		add("stream")
	}
	if len(std.StreamOptions) > 0 {
		add("stream_options")
	}
	if std.ParallelToolCalls != nil {
		add("parallel_tool_calls")
	}
	if len(std.Stop) > 0 {
		add("stop")
	}
	if len(std.Tools) > 0 {
		add("tools")
	}
	if len(std.ToolChoice) > 0 {
		add("tool_choice")
	}
	if std.Seed != nil {
		add("seed")
	}
	if std.FrequencyPenalty != nil {
		add("frequency_penalty")
	}
	if std.PresencePenalty != nil {
		add("presence_penalty")
	}
	if std.User != "" {
		add("user")
	}
	if len(std.ResponseFormat) > 0 {
		add("response_format")
	}
	if std.N != nil {
		add("n")
	}
	if std.LogProbs != nil {
		add("logprobs")
	}
	if std.TopLogProbs != nil {
		add("top_logprobs")
	}
	if std.TopK != nil {
		add("top_k")
	}
	if len(std.LogitBias) > 0 {
		add("logit_bias")
	}
	if len(std.SafetySettings) > 0 {
		add("safety_settings")
	}
	if std.ReasoningEffort != nil {
		add("reasoning_effort")
	}
	if len(std.Thinking) > 0 {
		add("thinking")
	}
	if std.ThinkingBudget != nil {
		add("thinking_budget")
	}
	if std.ReasoningSplit != nil {
		add("reasoning_split")
	}
	return out
}

func canonicalInboundProtocol(rc *model.RequestContext) string {
	if rc == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(rc.InboundProtocol))
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func emptyCompliancePolicy(in model.CompliancePolicy) bool {
	in = model.NormalizeCompliancePolicy(in)
	return in.Region == "" && in.ZeroDataRetention == nil && in.NoTraining == nil
}

func (f *RequestPolicyFilter) recordFailure(reason FilterReason, attrs map[string]any) {
	if f == nil || f.lastFailureReason != "" {
		return
	}
	f.lastFailureReason = reason
	f.lastFailureAttrs = attrs
}
