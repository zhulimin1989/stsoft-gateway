package routing

import (
	"context"
	"strings"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/model"
)

type RouteExplainer interface {
	Explain(ctx context.Context, rc *model.RequestContext) (*ExplainResult, error)
}

type SelectionTrace struct {
	Strategy      string `json:"strategy,omitempty"`
	Selector      string `json:"selector,omitempty"`
	Deterministic bool   `json:"deterministic"`
	Summary       string `json:"summary,omitempty"`
}

type KeyEvaluation struct {
	KeyID           string         `json:"key_id"`
	Alias           string         `json:"alias,omitempty"`
	Priority        int            `json:"priority,omitempty"`
	Weight          int            `json:"weight,omitempty"`
	Order           int            `json:"order,omitempty"`
	SelectionReason string         `json:"selection_reason,omitempty"`
	SelectionAttrs  map[string]any `json:"selection_attrs,omitempty"`
	Cooling         bool           `json:"cooling,omitempty"`
	Healthy         *bool          `json:"healthy,omitempty"`
	Accepted        bool           `json:"accepted"`
	RejectReason    FilterReason   `json:"reject_reason,omitempty"`
}

type RuntimeRouteEvaluation struct {
	ProviderHealthy *bool           `json:"provider_healthy,omitempty"`
	RouteHealthy    *bool           `json:"route_healthy,omitempty"`
	KeySelection    *SelectionTrace `json:"key_selection,omitempty"`
	Accepted        bool            `json:"accepted"`
	RejectReason    FilterReason    `json:"reject_reason,omitempty"`
	RejectAttrs     map[string]any  `json:"reject_attrs,omitempty"`
	KeysFound       int             `json:"keys_found"`
	KeysAccepted    int             `json:"keys_accepted"`
	KeyStrategy     string          `json:"key_strategy,omitempty"` // configured KeyPoolConfig.Strategy ("" = planner default)
	SelectedKeyIDs  []string        `json:"selected_key_ids,omitempty"`
	Keys            []KeyEvaluation `json:"keys,omitempty"`
}

type RouteEvaluation struct {
	ProviderID      string                  `json:"provider_id"`
	UpstreamModel   string                  `json:"upstream_model"`
	Priority        int                     `json:"priority"`
	Weight          int                     `json:"weight"`
	Capabilities    []string                `json:"capabilities,omitempty"`
	ComplianceTags  []string                `json:"compliance_tags,omitempty"`
	Compliance      model.CompliancePolicy  `json:"compliance,omitempty"`
	Order           int                     `json:"order,omitempty"`
	SelectionReason string                  `json:"selection_reason,omitempty"`
	SelectionAttrs  map[string]any          `json:"selection_attrs,omitempty"`
	StaticAccepted  bool                    `json:"static_accepted"`
	RuntimeAccepted *bool                   `json:"runtime_accepted,omitempty"`
	Accepted        bool                    `json:"accepted"`
	RejectStage     string                  `json:"reject_stage,omitempty"`
	RejectReason    FilterReason            `json:"reject_reason,omitempty"`
	RejectAttrs     map[string]any          `json:"reject_attrs,omitempty"`
	Runtime         *RuntimeRouteEvaluation `json:"runtime,omitempty"`
	Binding         *BindingEvaluation      `json:"binding,omitempty"`
}

type BindingEvaluation struct {
	Name                     string                                          `json:"name,omitempty"`
	OutboundProtocol         string                                          `json:"outbound_protocol,omitempty"`
	PathPrefix               string                                          `json:"path_prefix,omitempty"`
	PathTemplate             string                                          `json:"path_template,omitempty"`
	QueryTemplate            string                                          `json:"query_template,omitempty"`
	Translator               string                                          `json:"translator,omitempty"`
	CapabilityDecision       map[string]any                                  `json:"capability_decision,omitempty"`
	EffectiveCapability      *EffectiveCapabilityEvaluation                  `json:"effective_capability,omitempty"`
	RequestFieldDisposition  map[string]string                               `json:"request_field_disposition,omitempty"`
	ResponseFieldDisposition map[string]string                               `json:"response_field_disposition,omitempty"`
	RequestParamPolicy       map[string]capabilityprofile.RequestParamPolicy `json:"request_param_policy,omitempty"`
	RejectReasons            map[string]string                               `json:"reject_reasons,omitempty"`
	CandidateBindings        []string                                        `json:"candidate_bindings,omitempty"`
	BindingError             string                                          `json:"binding_error,omitempty"`
	MissingCapability        string                                          `json:"missing_capability,omitempty"`
	FinalUpstreamURL         string                                          `json:"final_upstream_url,omitempty"`
}

type EffectiveCapabilityEvaluation struct {
	SupportedFeatures   []string            `json:"supported_features,omitempty"`
	UnsupportedFeatures []string            `json:"unsupported_features,omitempty"`
	SupportedParams     []string            `json:"supported_params,omitempty"`
	UnsupportedParams   []string            `json:"unsupported_params,omitempty"`
	ParamConstraints    map[string][]string `json:"param_constraints,omitempty"`
	FeatureConstraints  map[string]string   `json:"feature_constraints,omitempty"`
}

type ExplainResult struct {
	Model          string              `json:"model"`
	ResolvedPolicy ResolvedRoutePolicy `json:"resolved_policy"`
	RouteSelection SelectionTrace      `json:"route_selection"`
	Evaluations    []RouteEvaluation   `json:"evaluations"`
}

// ExplainRouting evaluates static route eligibility for a logical model using
// the same request policy resolution and capability/compliance checks as the planner.
// It does not include runtime-only filters like key cooling or circuit breaker state.
func ExplainRouting(ctx context.Context, rc *model.RequestContext, catalog *model.ModelCatalog, defaultStrategy string) (*ExplainResult, error) {
	return ExplainRoutingWithProviders(ctx, rc, catalog, nil, defaultStrategy)
}

func ExplainRoutingWithProviders(ctx context.Context, rc *model.RequestContext, catalog *model.ModelCatalog, providers ProviderSnapshot, defaultStrategy string) (*ExplainResult, error) {
	if rc == nil || catalog == nil {
		return nil, &PlannerError{Reason: ReasonAllFiltered}
	}
	logicalModel := rc.Model
	if aliasTarget, ok := catalog.ResolveAlias(logicalModel); ok && aliasTarget != "" {
		logicalModel = aliasTarget
	}
	routes := catalog.Resolve(logicalModel)
	if len(routes) == 0 {
		return nil, &PlannerError{Reason: ReasonModelNotFound, Model: logicalModel}
	}

	resolver := NewDefaultRoutePolicyResolver()
	policyRC := *rc
	policyRC.Model = logicalModel
	resolved := resolver.Resolve(&policyRC, catalog, defaultStrategy)
	if len(resolved.PreferredProviders) > 0 {
		routes = orderRoutesByProviderPreference(routes, resolved.PreferredProviders)
	}

	filter := NewRequestPolicyFilter(rc, resolved)
	if filter != nil && providers != nil {
		filter.SetInboundProtocolCheckDefer(func(providerID string) bool {
			info, ok := providers.Get(providerID)
			return ok && len(info.ProtocolBindings) > 0
		})
	}
	out := &ExplainResult{
		Model:          logicalModel,
		ResolvedPolicy: resolved,
		RouteSelection: SelectionTrace{
			Strategy:      resolved.Strategy,
			Deterministic: canonicalRoutingStrategy(resolved.Strategy) != "weight",
			Summary:       staticRouteSelectionSummary(resolved.Strategy),
		},
		Evaluations: make([]RouteEvaluation, 0, len(routes)),
	}
	for _, route := range routes {
		eval := RouteEvaluation{
			ProviderID:     route.ProviderID,
			UpstreamModel:  route.UpstreamName,
			Priority:       route.Priority,
			Weight:         route.Weight,
			Capabilities:   cloneStrings(route.Capabilities),
			ComplianceTags: cloneStrings(route.ComplianceTags),
			Compliance:     route.Compliance,
			StaticAccepted: true,
			Accepted:       true,
		}
		if filter != nil {
			if filtered := filter.Filter([]model.ModelRoute{route}); len(filtered) == 0 {
				eval.StaticAccepted = false
				eval.Accepted = false
				eval.RejectStage = "static"
				eval.RejectReason = filter.FailureReason()
				eval.RejectAttrs = filter.FailureAttrs()
				filter.lastFailureReason = ""
				filter.lastFailureAttrs = nil
			}
		}
		if providers != nil && eval.StaticAccepted {
			eval.Binding = explainBinding(rc, providers, route.ProviderID, logicalModel, route.UpstreamName)
			if eval.Binding != nil && eval.Binding.BindingError != "" {
				eval.Accepted = false
				eval.RejectStage = "binding"
				eval.RejectReason = ReasonProtocolNotSupported
				eval.RejectAttrs = map[string]any{
					"binding_error":      eval.Binding.BindingError,
					"missing_capability": eval.Binding.MissingCapability,
					"candidate_bindings": eval.Binding.CandidateBindings,
					"reject_reasons":     eval.Binding.RejectReasons,
				}
			}
			if eval.Binding != nil && eval.Binding.CapabilityDecision["decision"] == CapabilityDecisionReject {
				eval.Accepted = false
				eval.RejectStage = "binding"
				eval.RejectReason = ReasonCapabilityNoMatch
				eval.RejectAttrs = eval.Binding.CapabilityDecision
			}
		}
		out.Evaluations = append(out.Evaluations, eval)
	}
	_ = ctx
	return out, nil
}

func explainBinding(rc *model.RequestContext, providers ProviderSnapshot, providerID, logicalModel, upstreamModel string) *BindingEvaluation {
	info, ok := providers.Get(providerID)
	if !ok || len(info.ProtocolBindings) == 0 {
		return nil
	}
	idx, err := BuildBindingIndex(protocolBindingsFromProvider(info.ProtocolBindings))
	if err != nil {
		return &BindingEvaluation{
			RejectReasons: map[string]string{"_build": err.Error()},
			BindingError:  "invalid_protocol_bindings",
		}
	}
	input := BindingResolveInput{
		InboundProtocol: rc.InboundProtocol,
		Capability:      rc.Capability,
		RequestContract: rc.RequestContract,
		LogicalModel:    logicalModel,
		DefaultBinding:  info.DefaultProtocolBinding,
	}
	resolved, err := idx.Resolve(input)
	if err != nil {
		return &BindingEvaluation{
			RejectReasons:     resolved.RejectReasons,
			CandidateBindings: BindingCandidateNamesFromRejects(resolved.RejectReasons),
			BindingError:      bindingResolveErrorCode(err),
			MissingCapability: rc.Capability,
		}
	}
	pathTemplate, _ := bindingspec.PathTemplate(resolved.Binding.OutboundProtocol, rc.Capability, rc.RequestContract)
	queryTemplate := resolved.Binding.QueryTemplate
	if queryTemplate == "" {
		queryTemplate, _ = bindingspec.QueryTemplate(resolved.Binding.OutboundProtocol, rc.Capability, rc.RequestContract)
	}
	decision := DecideBindingCapability(rc.RequestRequirement, resolved.Binding)
	effective, effErr := EffectiveBindingCapability(resolved.Binding)
	out := &BindingEvaluation{
		Name:                     resolved.Binding.Name,
		OutboundProtocol:         resolved.Binding.OutboundProtocol,
		PathPrefix:               resolved.Binding.PathPrefix,
		PathTemplate:             pathTemplate,
		QueryTemplate:            queryTemplate,
		Translator:               resolved.Binding.TranslatorKey,
		CapabilityDecision:       capabilityDecisionMap(decision),
		RequestFieldDisposition:  cloneBindingStringMap(resolved.Binding.RequestFields),
		ResponseFieldDisposition: cloneBindingStringMap(resolved.Binding.ResponseFields),
		RequestParamPolicy:       cloneRequestParamPolicyMap(resolved.Binding.RequestParamPolicy),
		RejectReasons:            resolved.RejectReasons,
		CandidateBindings:        BindingCandidateNamesFromRejects(resolved.RejectReasons),
		FinalUpstreamURL:         explainFinalUpstreamURL(providerID, providers, upstreamModel, resolved.Binding.PathPrefix, pathTemplate),
	}
	if effErr == nil {
		out.EffectiveCapability = &EffectiveCapabilityEvaluation{
			SupportedFeatures:   cloneStrings(effective.SupportedFeatures),
			UnsupportedFeatures: cloneStrings(effective.UnsupportedFeatures),
			SupportedParams:     cloneStrings(effective.SupportedParams),
			UnsupportedParams:   cloneStrings(effective.UnsupportedParams),
			ParamConstraints:    cloneStringSliceMap(effective.ParamConstraints),
			FeatureConstraints:  cloneBindingStringMap(effective.FeatureConstraints),
		}
		out.RequestFieldDisposition = cloneBindingStringMap(effective.RequestFields)
		out.ResponseFieldDisposition = cloneBindingStringMap(effective.ResponseFields)
		out.RequestParamPolicy = cloneRequestParamPolicyMap(effective.RequestParamPolicy)
	}
	return out
}

func explainFinalUpstreamURL(providerID string, providers ProviderSnapshot, upstreamModel, pathPrefix, pathTemplate string) string {
	if providers == nil {
		return ""
	}
	info, ok := providers.Get(providerID)
	if !ok || info.BaseURL == "" {
		return ""
	}
	if upstreamModel == "" {
		upstreamModel = "{upstream_model}"
	}
	path := strings.TrimRight(pathPrefix, "/") + "/" + strings.TrimLeft(pathTemplate, "/")
	path = strings.ReplaceAll(path, "{upstream_model}", upstreamModel)
	path = strings.ReplaceAll(path, "{action}", "generateContent")
	return strings.TrimRight(info.BaseURL, "/") + "/" + strings.TrimLeft(path, "/")
}

func capabilityDecisionMap(d BindingCapabilityDecision) map[string]any {
	out := map[string]any{"decision": d.Decision}
	if d.Reason != "" {
		out["reason"] = d.Reason
	}
	if d.MissingFeature != "" {
		out["missing_feature"] = d.MissingFeature
	}
	if d.MissingParam != "" {
		out["missing_param"] = d.MissingParam
	}
	if d.InvalidParam != "" {
		out["invalid_param"] = d.InvalidParam
	}
	if d.InvalidValue != "" {
		out["invalid_value"] = d.InvalidValue
	}
	if d.UsedLegacy {
		out["used_legacy"] = true
	}
	return out
}

func staticRouteSelectionSummary(strategy string) string {
	switch canonicalRoutingStrategy(strategy) {
	case "preferred_order":
		return "按请求或默认 provider 顺序解释 route 排序"
	case "fixed_order":
		return "按 route priority 升序解释 route 排序"
	case "weight":
		return "weight 为概率选择；排序展示的是更高权重的优先概率，不代表每次请求都固定按该顺序命中"
	case "least_busy":
		return "静态 explain 无法读取实时并发计数；如果使用 runtime explain，会补充 least_busy 的实时排序依据"
	case "latency":
		return "latency 基于近期上游 EWMA 延迟选择路由；静态 explain 无法读取运行时 EWMA，runtime explain 会补充实测延迟"
	default:
		return ""
	}
}

func selectorNameForStrategy(strategy string) string {
	switch canonicalRoutingStrategy(strategy) {
	case "least_busy":
		return "least_busy_model"
	case "weight":
		return "weight"
	case "latency":
		return "latency_model"
	case "preferred_order":
		return "preferred_order"
	default:
		return "fixed_order"
	}
}
