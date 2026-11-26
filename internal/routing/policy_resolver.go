package routing

import (
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// ResolvedRoutePolicy is the planner-ready form after request overrides and
// model defaults have been merged.
type ResolvedRoutePolicy struct {
	Strategy             string
	RoutingReason        string
	PreferredProviders   []string
	AllowFallback        bool
	FallbackPolicySource string
	RequiredCapabilities []string
	RequiredParams       []string
	ComplianceTags       []string
	Compliance           model.CompliancePolicy
}

// RoutePolicyResolver merges request-scoped route controls with runtime model
// defaults into a single resolved policy for the planner.
type RoutePolicyResolver interface {
	Resolve(rc *model.RequestContext, catalog *model.ModelCatalog, defaultStrategy string) ResolvedRoutePolicy
}

// DefaultRoutePolicyResolver applies precedence:
// request provider order > request strategy > model default strategy > platform default > planner default.
type DefaultRoutePolicyResolver struct {
	PlatformDefaultStrategy string
}

func NewDefaultRoutePolicyResolver(defaultStrategy ...string) *DefaultRoutePolicyResolver {
	resolver := &DefaultRoutePolicyResolver{}
	if len(defaultStrategy) > 0 {
		resolver.PlatformDefaultStrategy = defaultStrategy[0]
	}
	return resolver
}

func (r *DefaultRoutePolicyResolver) Resolve(
	rc *model.RequestContext,
	catalog *model.ModelCatalog,
	defaultStrategy string,
) ResolvedRoutePolicy {
	resolved := ResolvedRoutePolicy{
		Strategy:             canonicalRoutingStrategy(defaultStrategy),
		RoutingReason:        "planner_default",
		FallbackPolicySource: "default_deny",
	}
	var platformPreferred []string
	var modelPreferred []string
	var requestPreferred []string
	var platformAllowFallback *bool
	var modelAllowFallback *bool
	var requestAllowFallback *bool

	if rc == nil {
		return resolved
	}

	if catalog != nil {
		platformPolicy := catalog.GetPlatformRoutePolicy()
		resolved.RequiredCapabilities = mergeNormalizedLists(resolved.RequiredCapabilities, platformPolicy.RequiredCapabilities)
		resolved.RequiredParams = mergeNormalizedLists(resolved.RequiredParams, platformPolicy.RequiredParams)
		resolved.ComplianceTags = mergeNormalizedLists(resolved.ComplianceTags, platformPolicy.ComplianceTags)
		resolved.Compliance = model.MergeCompliancePolicy(resolved.Compliance, platformPolicy.Compliance)
		platformPreferred = normalizeProviderList(platformPolicy.PreferredProviders)
		platformAllowFallback = cloneBoolPtr(platformPolicy.AllowFallback)
	}

	if catalog != nil {
		modelDefaults := catalog.GetDefaultRoutePolicy(rc.Model)
		resolved.RequiredCapabilities = mergeNormalizedLists(resolved.RequiredCapabilities, modelDefaults.RequiredCapabilities)
		resolved.RequiredParams = mergeNormalizedLists(resolved.RequiredParams, modelDefaults.RequiredParams)
		resolved.ComplianceTags = mergeNormalizedLists(resolved.ComplianceTags, modelDefaults.ComplianceTags)
		resolved.Compliance = model.MergeCompliancePolicy(resolved.Compliance, modelDefaults.Compliance)
		modelPreferred = normalizeProviderList(modelDefaults.PreferredProviders)
		modelAllowFallback = cloneBoolPtr(modelDefaults.AllowFallback)
	}

	if rc.RoutePolicy != nil {
		resolved.RequiredCapabilities = mergeNormalizedLists(resolved.RequiredCapabilities, rc.RoutePolicy.RequiredCapabilities)
		resolved.RequiredParams = mergeNormalizedLists(resolved.RequiredParams, rc.RoutePolicy.RequiredParams)
		resolved.ComplianceTags = mergeNormalizedLists(resolved.ComplianceTags, rc.RoutePolicy.ComplianceTags)
		resolved.Compliance = model.MergeCompliancePolicy(resolved.Compliance, rc.RoutePolicy.Compliance)
		requestPreferred = normalizeProviderList(rc.RoutePolicy.PreferredProviders)
		requestAllowFallback = cloneBoolPtr(rc.RoutePolicy.AllowFallback)
		if len(requestPreferred) > 0 {
			resolved.Strategy = "preferred_order"
			resolved.RoutingReason = "request_header"
			resolved.PreferredProviders = requestPreferred
			return applyResolvedFallbackPolicy(resolved, requestAllowFallback, modelAllowFallback, platformAllowFallback)
		}
		if strategy := canonicalRoutingStrategy(rc.RoutePolicy.Strategy); strategy != "" {
			resolved.Strategy = strategy
			resolved.RoutingReason = "request_header"
			return applyResolvedFallbackPolicy(resolved, requestAllowFallback, modelAllowFallback, platformAllowFallback)
		}
	}

	if catalog != nil {
		if len(modelPreferred) > 0 {
			resolved.Strategy = "preferred_order"
			resolved.RoutingReason = "model_default"
			resolved.PreferredProviders = modelPreferred
			return applyResolvedFallbackPolicy(resolved, requestAllowFallback, modelAllowFallback, platformAllowFallback)
		}
		if strategy := canonicalRoutingStrategy(catalog.GetDefaultStrategy(rc.Model)); strategy != "" {
			resolved.Strategy = strategy
			resolved.RoutingReason = "model_default"
			return applyResolvedFallbackPolicy(resolved, requestAllowFallback, modelAllowFallback, platformAllowFallback)
		}
	}

	if len(platformPreferred) > 0 {
		resolved.Strategy = "preferred_order"
		resolved.RoutingReason = "platform_default"
		resolved.PreferredProviders = platformPreferred
		return applyResolvedFallbackPolicy(resolved, requestAllowFallback, modelAllowFallback, platformAllowFallback)
	}

	if strategy := canonicalRoutingStrategy(r.PlatformDefaultStrategy); strategy != "" {
		resolved.Strategy = strategy
		resolved.RoutingReason = "platform_default"
	}

	return applyResolvedFallbackPolicy(resolved, requestAllowFallback, modelAllowFallback, platformAllowFallback)
}

func normalizeProviderList(providers []string) []string {
	return normalizeLowerList(providers)
}

func mergeNormalizedLists(base []string, extras []string) []string {
	return normalizeLowerList(append(append([]string{}, base...), extras...))
}

func normalizeLowerList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	var normalized []string
	for _, item := range items {
		item = strings.ToLower(strings.TrimSpace(item))
		if item == "" {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		normalized = append(normalized, item)
	}
	return normalized
}

func applyResolvedFallbackPolicy(resolved ResolvedRoutePolicy, requestAllow, modelAllow, platformAllow *bool) ResolvedRoutePolicy {
	switch {
	case requestAllow != nil:
		resolved.AllowFallback = *requestAllow
		resolved.FallbackPolicySource = "request_header"
	case modelAllow != nil:
		resolved.AllowFallback = *modelAllow
		resolved.FallbackPolicySource = "model_default"
	case platformAllow != nil:
		resolved.AllowFallback = *platformAllow
		resolved.FallbackPolicySource = "platform_default"
	default:
		resolved.AllowFallback = false
		resolved.FallbackPolicySource = "default_deny"
	}
	return resolved
}

func cloneBoolPtr(v *bool) *bool {
	if v == nil {
		return nil
	}
	copied := *v
	return &copied
}
