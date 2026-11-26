package routing

import (
	"sort"
	"strings"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

const (
	ProductRouteModeNone    = "none"
	ProductRouteModeShadow  = "shadow"
	ProductRouteModeEnforce = "enforce"

	ProductRouteGraphAbsent                  = "product_route_graph_absent"
	ProductRouteInvalidVersion               = "product_route_graph_invalid_version"
	ProductRouteInvalidReference             = "product_route_graph_invalid_reference"
	ProductRouteAssignmentNotFound           = "product_route_assignment_not_found"
	ProductRouteDefaultTargetMissing         = "product_route_default_target_missing"
	ProductRouteChannelTestingBlocked        = "product_route_channel_testing_blocked"
	ProductRouteModelDenied                  = "product_route_model_denied"
	ProductRouteModelNotAllowed              = "product_route_model_not_allowed"
	ProductRouteRouteConfigIntersectionEmpty = "product_route_routeconfig_intersection_empty"
	ProductRouteUnsupportedStrategy          = "product_route_unsupported_strategy"
	ProductRouteSnapshotStale                = "product_route_snapshot_stale"
	ProductRouteBypassedBySessionAffinity    = "route_graph_bypassed_by_session_affinity"
	ProductRouteEnforceGateShadowed          = "route_graph_enforce_gate_shadowed"
	ProductRoutePolicyRejected               = "product_route_policy_rejected"
)

type ProductRouteCandidate = configsync.ProductRouteCandidate

type ProductRouteError struct {
	Code    string
	Message string
}

type ProductRouteDecision struct {
	Mode                string
	ProductID           string
	AssignmentID        string
	AssignmentMode      string
	TargetType          string
	TargetID            string
	PrimaryCandidates   []ProductRouteCandidate
	DefaultCandidates   []ProductRouteCandidate
	PolicyRevision      int64
	RouteGraphRevision  int64
	SnapshotEpoch       int64
	RequestedModel      string
	ResolvedModel       string
	PolicyRequired      bool
	DecisionReason      string
	Error               *ProductRouteError
	CurrentProviders    []string
	ChosenVsCurrentDiff map[string]any
}

type ProductRouteResolver struct {
	index *configsync.ProductRouteIndex
}

func NewProductRouteResolver(index *configsync.ProductRouteIndex) *ProductRouteResolver {
	return &ProductRouteResolver{index: index}
}

func ApplyProductRouteEnforceGate(decision ProductRouteDecision, enabled bool) ProductRouteDecision {
	if decision.Mode == ProductRouteModeEnforce && !enabled && !decision.PolicyRequired {
		decision.Mode = ProductRouteModeShadow
		decision.DecisionReason = ProductRouteEnforceGateShadowed
	}
	return decision
}

func (r *ProductRouteResolver) Resolve(rc *model.RequestContext, logicalModel string, routes []model.ModelRoute) ProductRouteDecision {
	decision := ProductRouteDecision{
		Mode:             ProductRouteModeNone,
		ResolvedModel:    logicalModel,
		RequestedModel:   logicalModel,
		CurrentProviders: routeProviderIDs(routes),
		DecisionReason:   "route_graph_absent",
	}
	if rc != nil {
		decision.ProductID = rc.ProductID
		decision.PolicyRequired = productRoutePolicyRequired(rc)
		decision.RequestedModel = rc.Model
		if decision.RequestedModel == "" {
			decision.RequestedModel = logicalModel
		}
	}
	if r == nil || r.index == nil {
		if decision.PolicyRequired && decision.ProductID != "" {
			decision.Mode = ProductRouteModeEnforce
			decision.DecisionReason = ProductRouteGraphAbsent
			decision.Error = &ProductRouteError{
				Code:    ProductRouteGraphAbsent,
				Message: "product route policy required but product route index is unavailable",
			}
		} else {
			decision.Error = nil
		}
		decision.ChosenVsCurrentDiff = productRouteDiff(nil, routes)
		return decision
	}
	if rc == nil || rc.ProductID == "" {
		decision.DecisionReason = "product_id_missing"
		decision.ChosenVsCurrentDiff = productRouteDiff(nil, routes)
		return decision
	}
	if rej, failClosed := r.index.ProductFailClosed(rc.ProductID); failClosed {
		decision.Mode = ProductRouteModeEnforce
		decision.PolicyRevision = rej.Revision
		decision.RouteGraphRevision = rej.Revision
		decision.SnapshotEpoch = r.index.SnapshotEpoch()
		decision.DecisionReason = ProductRoutePolicyRejected
		decision.Error = &ProductRouteError{
			Code:    ProductRoutePolicyRejected,
			Message: "product route policy rejected: " + rej.Detail,
		}
		decision.ChosenVsCurrentDiff = productRouteDiff(nil, routes)
		return decision
	}
	graph, ok := r.index.Get(rc.ProductID)
	if !ok || graph == nil {
		decision.DecisionReason = "route_graph_absent"
		if decision.PolicyRequired {
			decision.Mode = ProductRouteModeEnforce
			decision.DecisionReason = ProductRouteGraphAbsent
			decision.Error = &ProductRouteError{
				Code:    ProductRouteGraphAbsent,
				Message: "product route policy required but absent",
			}
		}
		decision.ChosenVsCurrentDiff = productRouteDiff(nil, routes)
		return decision
	}
	decision.Mode = graph.Enforcement
	if decision.Mode == "" {
		decision.Mode = ProductRouteModeShadow
	}
	decision.PolicyRevision = graph.PolicyRevision
	decision.RouteGraphRevision = graph.RouteGraphRevision
	decision.SnapshotEpoch = graph.SnapshotEpoch

	assignment, matched := selectProductRouteAssignment(graph, rc, logicalModel)
	target := graph.DefaultTarget
	if matched {
		decision.AssignmentID = assignment.ID
		decision.AssignmentMode = assignment.Mode
		decision.TargetType = assignment.TargetType
		decision.TargetID = assignment.TargetID
		target = configsync.ProductRouteTarget{TargetType: assignment.TargetType, TargetID: assignment.TargetID}
		decision.DecisionReason = "assignment_matched"
	} else {
		decision.AssignmentMode = configsync.ProductRouteAssignmentOnly
		if target.TargetID == "" || target.TargetType == "" {
			decision.DecisionReason = "no_target"
			decision.Error = &ProductRouteError{Code: ProductRouteDefaultTargetMissing, Message: "route_graph assignment did not match and default_target is missing"}
			decision.ChosenVsCurrentDiff = productRouteDiff(nil, routes)
			return decision
		}
		decision.TargetType = target.TargetType
		decision.TargetID = target.TargetID
		decision.DecisionReason = "default_target"
	}

	primary, err := resolveProductRouteTarget(graph, target, logicalModel, decision.Mode, rc)
	if err != nil {
		decision.Error = err
		decision.ChosenVsCurrentDiff = productRouteDiff(primary, routes)
		return decision
	}
	primary, err = intersectProductRouteCandidates(primary, routes)
	if err != nil {
		decision.Error = err
		decision.PrimaryCandidates = primary
		decision.ChosenVsCurrentDiff = productRouteDiff(primary, routes)
		return decision
	}
	decision.PrimaryCandidates = primary

	if decision.AssignmentMode == configsync.ProductRouteAssignmentPrefer && !targetEmpty(graph.DefaultTarget) {
		defaultCandidates, defaultErr := resolveProductRouteTarget(graph, graph.DefaultTarget, logicalModel, decision.Mode, rc)
		if defaultErr == nil {
			defaultCandidates, defaultErr = intersectProductRouteCandidates(defaultCandidates, routes)
		}
		if defaultErr == nil {
			decision.DefaultCandidates = removeDuplicateProductRouteCandidates(defaultCandidates, primary)
		}
	}
	decision.ChosenVsCurrentDiff = productRouteDiff(append(append([]ProductRouteCandidate{}, decision.PrimaryCandidates...), decision.DefaultCandidates...), routes)
	return decision
}

func productRoutePolicyRequired(rc *model.RequestContext) bool {
	if rc == nil || len(rc.ScopeAttrs) == 0 {
		return false
	}
	value := strings.TrimSpace(rc.ScopeAttrs["product_policy_required"])
	if value == "" {
		value = strings.TrimSpace(rc.ScopeAttrs["usr.product_policy_required"])
	}
	return strings.EqualFold(value, "true") || value == "1"
}

func selectProductRouteAssignment(graph *configsync.CompiledProductRoute, rc *model.RequestContext, logicalModel string) (configsync.CompiledProductRouteAssignment, bool) {
	if graph == nil || rc == nil {
		return configsync.CompiledProductRouteAssignment{}, false
	}
	var candidates []configsync.CompiledProductRouteAssignment
	candidates = append(candidates, graph.AssignmentsForSubject(configsync.ProductRouteSubjectUser, rc.UserID)...)
	for _, segmentID := range rc.SegmentIDs {
		candidates = append(candidates, graph.AssignmentsForSubject(configsync.ProductRouteSubjectUserSegment, segmentID)...)
	}
	filtered := candidates[:0]
	for _, candidate := range candidates {
		if !candidate.Pattern.Matches(logicalModel) {
			continue
		}
		if !productRouteClientCompatMatches(candidate.ClientCompatibility, rc.ClientCompat) {
			continue
		}
		filtered = append(filtered, candidate)
	}
	if len(filtered) == 0 {
		return configsync.CompiledProductRouteAssignment{}, false
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		if filtered[i].Priority != filtered[j].Priority {
			return filtered[i].Priority > filtered[j].Priority
		}
		if filtered[i].Pattern.Specificity() != filtered[j].Pattern.Specificity() {
			return filtered[i].Pattern.Specificity() > filtered[j].Pattern.Specificity()
		}
		if productRouteSubjectSpecificity(filtered[i].SubjectType) != productRouteSubjectSpecificity(filtered[j].SubjectType) {
			return productRouteSubjectSpecificity(filtered[i].SubjectType) > productRouteSubjectSpecificity(filtered[j].SubjectType)
		}
		return filtered[i].ID < filtered[j].ID
	})
	return filtered[0], true
}

func productRouteClientCompatMatches(assignmentCompat, requestCompat string) bool {
	if assignmentCompat == "" || assignmentCompat == "all" {
		return true
	}
	if requestCompat == "" {
		requestCompat = "all"
	}
	return assignmentCompat == requestCompat
}

func productRouteSubjectSpecificity(subjectType string) int {
	switch subjectType {
	case configsync.ProductRouteSubjectUser:
		return 2
	case configsync.ProductRouteSubjectUserSegment:
		return 1
	default:
		return 0
	}
}

func resolveProductRouteTarget(graph *configsync.CompiledProductRoute, target configsync.ProductRouteTarget, logicalModel, mode string, rc *model.RequestContext) ([]ProductRouteCandidate, *ProductRouteError) {
	switch target.TargetType {
	case configsync.ProductRouteTargetProductChannel:
		channel, ok := graph.Channel(target.TargetID)
		if !ok {
			return nil, &ProductRouteError{Code: ProductRouteInvalidReference, Message: "target product_channel not found"}
		}
		return filterProductRouteCandidates([]ProductRouteCandidate{channel}, logicalModel, mode, rc)
	case configsync.ProductRouteTargetGroup:
		group, ok := graph.Group(target.TargetID)
		if !ok {
			return nil, &ProductRouteError{Code: ProductRouteInvalidReference, Message: "target group not found"}
		}
		if mode == ProductRouteModeEnforce && productRouteStrategyUnsupportedInEnforce(group.Strategy) {
			return nil, &ProductRouteError{Code: ProductRouteUnsupportedStrategy, Message: "route_graph group strategy is unsupported in enforce mode"}
		}
		candidates := append([]ProductRouteCandidate{}, group.PrimaryMembers...)
		candidates = append(candidates, group.FallbackMembers...)
		return filterProductRouteCandidates(candidates, logicalModel, mode, rc)
	default:
		return nil, &ProductRouteError{Code: ProductRouteInvalidReference, Message: "target type unsupported"}
	}
}

func filterProductRouteCandidates(candidates []ProductRouteCandidate, logicalModel, mode string, rc *model.RequestContext) ([]ProductRouteCandidate, *ProductRouteError) {
	out := make([]ProductRouteCandidate, 0, len(candidates))
	lastCode := ProductRouteModelNotAllowed
	for _, candidate := range candidates {
		if candidate.Status == "disabled" {
			lastCode = ProductRouteModelNotAllowed
			continue
		}
		if candidate.Status == "testing" && mode == ProductRouteModeEnforce && (rc == nil || !rc.ProductRouteTesting) {
			return nil, &ProductRouteError{Code: ProductRouteChannelTestingBlocked, Message: "testing product_channel cannot serve enforce traffic"}
		}
		if stringSliceContains(candidate.DeniedModels, logicalModel) {
			lastCode = ProductRouteModelDenied
			continue
		}
		if len(candidate.AllowedModels) > 0 && !stringSliceContains(candidate.AllowedModels, logicalModel) {
			lastCode = ProductRouteModelNotAllowed
			continue
		}
		out = append(out, candidate)
	}
	if len(out) == 0 {
		return nil, &ProductRouteError{Code: lastCode, Message: "route_graph target has no candidate for logical model"}
	}
	return out, nil
}

func intersectProductRouteCandidates(candidates []ProductRouteCandidate, routes []model.ModelRoute) ([]ProductRouteCandidate, *ProductRouteError) {
	routeProviders := make(map[string]struct{}, len(routes))
	for _, route := range routes {
		routeProviders[route.ProviderID] = struct{}{}
	}
	out := make([]ProductRouteCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if _, ok := routeProviders[candidate.ProviderID]; ok {
			out = append(out, candidate)
		}
	}
	if len(out) == 0 {
		return nil, &ProductRouteError{Code: ProductRouteRouteConfigIntersectionEmpty, Message: "route_graph candidates do not intersect current model routes"}
	}
	return out, nil
}

func productRouteStrategyUnsupportedInEnforce(strategy string) bool {
	switch strategy {
	case configsync.ProductRouteStrategyRoundRobin, configsync.ProductRouteStrategyCostFirst, configsync.ProductRouteStrategyLatencyFirst:
		return true
	default:
		return false
	}
}

func removeDuplicateProductRouteCandidates(candidates, existing []ProductRouteCandidate) []ProductRouteCandidate {
	seen := make(map[string]struct{}, len(existing))
	for _, candidate := range existing {
		seen[candidate.ProviderID] = struct{}{}
	}
	out := candidates[:0]
	for _, candidate := range candidates {
		if _, ok := seen[candidate.ProviderID]; ok {
			continue
		}
		seen[candidate.ProviderID] = struct{}{}
		out = append(out, candidate)
	}
	return out
}

func routeProviderIDs(routes []model.ModelRoute) []string {
	out := make([]string, 0, len(routes))
	for _, route := range routes {
		out = append(out, route.ProviderID)
	}
	return out
}

func productRouteDiff(candidates []ProductRouteCandidate, routes []model.ModelRoute) map[string]any {
	diff := map[string]any{
		"changed": false,
	}
	if len(routes) > 0 {
		diff["current_first_provider"] = routes[0].ProviderID
	}
	if len(candidates) > 0 {
		diff["route_graph_first_provider"] = candidates[0].ProviderID
	}
	if len(candidates) > 0 && len(routes) > 0 && candidates[0].ProviderID != routes[0].ProviderID {
		diff["changed"] = true
	}
	diff["route_graph_providers"] = productRouteCandidateProviderIDs(candidates)
	diff["current_providers"] = routeProviderIDs(routes)
	return diff
}

func productRouteCandidateProviderIDs(candidates []ProductRouteCandidate) []string {
	out := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		out = append(out, candidate.ProviderID)
	}
	return out
}

func stringSliceContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func targetEmpty(target configsync.ProductRouteTarget) bool {
	return target.TargetType == "" && target.TargetID == ""
}
