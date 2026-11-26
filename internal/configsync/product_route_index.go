package configsync

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

type ProductRouteIndex struct {
	revision         int64
	snapshotEpoch    int64
	products         map[string]*CompiledProductRoute
	protocolPolicies map[string]ProductProtocolPolicy
	rejections       []ProductRouteSnapshotRejection
	rejectedProducts map[string]ProductRouteSnapshotRejection
	failClosed       map[string]ProductRouteSnapshotRejection
}

type ProductRouteSnapshotRejection struct {
	ProductID     string
	Reason        string
	Detail        string
	BadProviderID string
	Revision      int64
	FailClosed    bool
}

type CompiledProductRoute struct {
	ProductID            string
	PolicyRevision       int64
	RouteGraphRevision   int64
	SnapshotEpoch        int64
	Required             bool
	Enforcement          string
	DefaultTarget        ProductRouteTarget
	Assignments          []CompiledProductRouteAssignment
	GroupsByID           map[string]CompiledProductRouteGroup
	ChannelsByID         map[string]ProductRouteCandidate
	assignmentsBySubject map[string][]CompiledProductRouteAssignment
}

type CompiledProductRouteAssignment struct {
	ProductRouteAssignment
	Pattern CompiledProductRoutePattern
}

type CompiledProductRoutePattern struct {
	Raw    string
	Kind   string
	Prefix string
	Suffix string
}

type CompiledProductRouteGroup struct {
	ID              string
	Code            string
	Status          string
	Strategy        string
	PrimaryMembers  []ProductRouteCandidate
	FallbackMembers []ProductRouteCandidate
	ShadowMembers   []ProductRouteCandidate
}

type ProductRouteCandidate struct {
	ProductChannelID string
	ChannelID        string
	ProviderID       string
	Priority         int
	Weight           int
	Role             string
	MaxRPM           int
	MaxTPM           int
	Status           string
	AllowedModels    []string
	DeniedModels     []string
}

func EmptyProductRouteIndex() *ProductRouteIndex {
	return &ProductRouteIndex{
		products:         make(map[string]*CompiledProductRoute),
		protocolPolicies: make(map[string]ProductProtocolPolicy),
		rejectedProducts: make(map[string]ProductRouteSnapshotRejection),
		failClosed:       make(map[string]ProductRouteSnapshotRejection),
	}
}

// CompileProductRouteIndex compiles cfg.ProductPolicies into a request-time
// ProductRouteIndex using the same reference validation as the loader path.
// Callers that need last-good retention should use ConfigLoader reload
// methods; this helper returns the compiled snapshot directly.
func CompileProductRouteIndex(cfg *GatewayConfig) (*ProductRouteIndex, error) {
	if cfg == nil {
		return EmptyProductRouteIndex(), nil
	}
	return buildProductRouteIndex(cfg, cfg.ProductPolicies, EmptyProductRouteIndex())
}

func (idx *ProductRouteIndex) Get(productID string) (*CompiledProductRoute, bool) {
	if idx == nil || idx.products == nil || productID == "" {
		return nil, false
	}
	p, ok := idx.products[productID]
	return p, ok
}

func (idx *ProductRouteIndex) ProtocolPolicy(productID string) (ProductProtocolPolicy, bool) {
	if idx == nil || idx.protocolPolicies == nil || productID == "" {
		return ProductProtocolPolicy{}, false
	}
	policy, ok := idx.protocolPolicies[productID]
	return policy, ok
}

func (idx *ProductRouteIndex) Revision() int64 {
	if idx == nil {
		return 0
	}
	return idx.revision
}

func (idx *ProductRouteIndex) SnapshotEpoch() int64 {
	if idx == nil {
		return 0
	}
	return idx.snapshotEpoch
}

func (idx *ProductRouteIndex) Rejections() []ProductRouteSnapshotRejection {
	if idx == nil || len(idx.rejections) == 0 {
		return nil
	}
	out := make([]ProductRouteSnapshotRejection, len(idx.rejections))
	copy(out, idx.rejections)
	return out
}

func (idx *ProductRouteIndex) ProductRejection(productID string) (ProductRouteSnapshotRejection, bool) {
	if idx == nil || idx.rejectedProducts == nil || productID == "" {
		return ProductRouteSnapshotRejection{}, false
	}
	rej, ok := idx.rejectedProducts[productID]
	return rej, ok
}

func (idx *ProductRouteIndex) ProductFailClosed(productID string) (ProductRouteSnapshotRejection, bool) {
	if idx == nil || idx.failClosed == nil || productID == "" {
		return ProductRouteSnapshotRejection{}, false
	}
	rej, ok := idx.failClosed[productID]
	return rej, ok
}

func (idx *ProductRouteIndex) withRejection(rej ProductRouteSnapshotRejection) *ProductRouteIndex {
	base := idx
	if base == nil {
		base = EmptyProductRouteIndex()
	}
	out := cloneProductRouteIndex(base)
	out.recordRejection(rej)
	return out
}

func (g *CompiledProductRoute) AssignmentsForSubject(subjectType, subjectID string) []CompiledProductRouteAssignment {
	if g == nil || g.assignmentsBySubject == nil {
		return nil
	}
	assignments := g.assignmentsBySubject[subjectKey(subjectType, subjectID)]
	if len(assignments) == 0 {
		return nil
	}
	out := make([]CompiledProductRouteAssignment, len(assignments))
	copy(out, assignments)
	return out
}

func (g *CompiledProductRoute) Group(id string) (CompiledProductRouteGroup, bool) {
	if g == nil || g.GroupsByID == nil {
		return CompiledProductRouteGroup{}, false
	}
	group, ok := g.GroupsByID[id]
	return group, ok
}

func (g *CompiledProductRoute) Channel(id string) (ProductRouteCandidate, bool) {
	if g == nil || g.ChannelsByID == nil {
		return ProductRouteCandidate{}, false
	}
	ch, ok := g.ChannelsByID[id]
	return ch, ok
}

func (p CompiledProductRoutePattern) Matches(logicalModel string) bool {
	switch p.Kind {
	case "", "all":
		return true
	case "exact":
		return logicalModel == p.Raw
	case "prefix":
		return strings.HasPrefix(logicalModel, p.Prefix)
	case "suffix":
		return strings.HasSuffix(logicalModel, p.Suffix)
	default:
		return false
	}
}

func (p CompiledProductRoutePattern) Specificity() int {
	switch p.Kind {
	case "exact":
		return 3
	case "prefix", "suffix":
		return 2
	case "all":
		return 1
	default:
		return 0
	}
}

func buildProductRouteIndex(cfg *GatewayConfig, policies map[string]ProductRuntimePolicy, previous *ProductRouteIndex) (*ProductRouteIndex, error) {
	idx := &ProductRouteIndex{
		products:         make(map[string]*CompiledProductRoute, len(policies)),
		protocolPolicies: make(map[string]ProductProtocolPolicy, len(policies)),
		rejectedProducts: make(map[string]ProductRouteSnapshotRejection),
		failClosed:       make(map[string]ProductRouteSnapshotRejection),
		snapshotEpoch:    time.Now().UnixNano(),
	}
	if len(policies) == 0 {
		return idx, nil
	}
	if cfg == nil {
		return previous.withRejection(ProductRouteSnapshotRejection{Reason: "gateway_config_missing", Detail: "cannot validate product route references"}), nil
	}
	references := collectProductRouteReferences(cfg)
	for productID, policy := range policies {
		if policy.ProductID == "" {
			policy.ProductID = productID
		}
		if policy.ProductID != "" {
			idx.protocolPolicies[policy.ProductID] = ProtocolPolicyFromProductRuntimePolicy(policy)
		}
		compiled, err := compileProductRoutePolicy(policy, references, idx.snapshotEpoch)
		if err != nil {
			rej := productRouteSnapshotRejection(policy, err)
			if previousGraph, ok := previous.Get(policy.ProductID); ok {
				idx.recordRejection(rej)
				idx.products[policy.ProductID] = previousGraph
				if previousGraph.PolicyRevision > idx.revision {
					idx.revision = previousGraph.PolicyRevision
				}
				continue
			}
			if productRouteRejectShouldFailClosed(policy) {
				rej.FailClosed = true
				idx.recordRejection(rej)
				continue
			}
			idx.recordRejection(rej)
			continue
		}
		if compiled == nil {
			continue
		}
		idx.products[compiled.ProductID] = compiled
		if policy.Revision > idx.revision {
			idx.revision = policy.Revision
		}
	}
	return idx, nil
}

func cloneProductRouteIndex(idx *ProductRouteIndex) *ProductRouteIndex {
	out := EmptyProductRouteIndex()
	if idx == nil {
		return out
	}
	out.revision = idx.revision
	out.snapshotEpoch = idx.snapshotEpoch
	for productID, graph := range idx.products {
		out.products[productID] = graph
	}
	for productID, policy := range idx.protocolPolicies {
		out.protocolPolicies[productID] = policy
	}
	out.rejections = append(out.rejections, idx.rejections...)
	for productID, rej := range idx.rejectedProducts {
		out.rejectedProducts[productID] = rej
	}
	for productID, rej := range idx.failClosed {
		out.failClosed[productID] = rej
	}
	return out
}

func (idx *ProductRouteIndex) recordRejection(rej ProductRouteSnapshotRejection) {
	if idx == nil {
		return
	}
	idx.rejections = append(idx.rejections, rej)
	if rej.ProductID == "" {
		return
	}
	if idx.rejectedProducts == nil {
		idx.rejectedProducts = make(map[string]ProductRouteSnapshotRejection)
	}
	idx.rejectedProducts[rej.ProductID] = rej
	if rej.FailClosed {
		if idx.failClosed == nil {
			idx.failClosed = make(map[string]ProductRouteSnapshotRejection)
		}
		idx.failClosed[rej.ProductID] = rej
	}
}

func productRouteSnapshotRejection(policy ProductRuntimePolicy, err error) ProductRouteSnapshotRejection {
	detail := ""
	if err != nil {
		detail = err.Error()
	}
	return ProductRouteSnapshotRejection{
		ProductID:     policy.ProductID,
		Reason:        "product_route_snapshot_rejected",
		Detail:        detail,
		BadProviderID: productRouteRejectionProviderID(detail),
		Revision:      policy.Revision,
	}
}

func productRouteRejectShouldFailClosed(policy ProductRuntimePolicy) bool {
	return policy.RouteGraphRequired || strings.TrimSpace(policy.RouteGraphEnforcement) == ProductRouteEnforcementEnforce
}

func productRouteRejectionProviderID(detail string) string {
	const marker = `provider_id "`
	i := strings.Index(detail, marker)
	if i < 0 {
		return ""
	}
	rest := detail[i+len(marker):]
	j := strings.Index(rest, `"`)
	if j < 0 {
		return ""
	}
	return rest[:j]
}

type productRouteReferenceSet struct {
	providers                 map[string]struct{}
	providerCredentialSources map[string]string
	routeProviders            map[string]struct{}
	keyPoolProviders          map[string]struct{}
	policyProviders           map[string]struct{}
}

func productRouteReferenceSetFromGateway(cfg *GatewayConfig) productRouteReferenceSet {
	refs := productRouteReferenceSet{
		providers:                 make(map[string]struct{}, len(cfg.Providers)),
		providerCredentialSources: make(map[string]string, len(cfg.Providers)),
		routeProviders:            make(map[string]struct{}),
		keyPoolProviders:          make(map[string]struct{}, len(cfg.KeyPools)),
		policyProviders:           make(map[string]struct{}),
	}
	for id, provider := range cfg.Providers {
		providerID := provider.ID
		if providerID == "" {
			providerID = id
		}
		refs.providers[providerID] = struct{}{}
		refs.providerCredentialSources[providerID] = provider.CredentialSource
	}
	for _, route := range cfg.Routes {
		for _, entry := range route.Providers {
			if entry.ProviderID != "" {
				refs.routeProviders[entry.ProviderID] = struct{}{}
			}
		}
	}
	for id, pool := range cfg.KeyPools {
		providerID := pool.Meta.ProviderID
		if providerID == "" {
			providerID = id
		}
		if providerID != "" {
			refs.keyPoolProviders[providerID] = struct{}{}
		}
	}
	if cfg.Platform != nil {
		for _, policy := range cfg.Platform.ProviderBudgetPolicies {
			if policy.Scope == "provider" && policy.ScopeID != "" {
				refs.policyProviders[policy.ScopeID] = struct{}{}
			}
		}
	}
	return refs
}

func collectProductRouteReferences(cfg *GatewayConfig) productRouteReferenceSet {
	if cfg == nil {
		return productRouteReferenceSet{}
	}
	return productRouteReferenceSetFromGateway(cfg)
}

func compileProductRoutePolicy(policy ProductRuntimePolicy, refs productRouteReferenceSet, epoch int64) (*CompiledProductRoute, error) {
	if strings.TrimSpace(policy.ProductID) == "" {
		return nil, fmt.Errorf("product_id required")
	}
	if policy.Status != "" && policy.Status != "active" && policy.Status != "disabled" {
		return nil, fmt.Errorf("status %q unsupported", policy.Status)
	}
	if policy.RouteGraph.SchemaVersion > ProductRouteGraphSchemaVersion {
		return nil, fmt.Errorf("route_graph schema_version %d exceeds supported %d", policy.RouteGraph.SchemaVersion, ProductRouteGraphSchemaVersion)
	}
	if productRouteGraphEmpty(policy.RouteGraph) {
		return nil, nil
	}
	enforcement := strings.TrimSpace(policy.RouteGraphEnforcement)
	if enforcement == "" {
		enforcement = ProductRouteEnforcementShadow
	}
	if enforcement != ProductRouteEnforcementShadow && enforcement != ProductRouteEnforcementEnforce {
		return nil, fmt.Errorf("route_graph_enforcement %q unsupported", policy.RouteGraphEnforcement)
	}
	compiled := &CompiledProductRoute{
		ProductID:            policy.ProductID,
		PolicyRevision:       policy.Revision,
		RouteGraphRevision:   policy.Revision,
		SnapshotEpoch:        epoch,
		Required:             policy.RouteGraphRequired,
		Enforcement:          enforcement,
		DefaultTarget:        policy.RouteGraph.DefaultTarget,
		GroupsByID:           make(map[string]CompiledProductRouteGroup, len(policy.RouteGraph.Groups)),
		ChannelsByID:         make(map[string]ProductRouteCandidate, len(policy.RouteGraph.ProductChannels)),
		assignmentsBySubject: make(map[string][]CompiledProductRouteAssignment),
	}
	for _, channel := range policy.RouteGraph.ProductChannels {
		candidate, err := compileProductRouteChannel(channel, refs)
		if err != nil {
			return nil, err
		}
		if _, exists := compiled.ChannelsByID[channel.ID]; exists {
			return nil, fmt.Errorf("product_channel %q duplicated", channel.ID)
		}
		compiled.ChannelsByID[channel.ID] = candidate
	}
	for _, group := range policy.RouteGraph.Groups {
		compiledGroup, err := compileProductRouteGroup(group, compiled.ChannelsByID, refs)
		if err != nil {
			return nil, err
		}
		if _, exists := compiled.GroupsByID[group.ID]; exists {
			return nil, fmt.Errorf("group %q duplicated", group.ID)
		}
		compiled.GroupsByID[group.ID] = compiledGroup
	}
	if !targetEmpty(policy.RouteGraph.DefaultTarget) {
		if err := validateProductRouteTarget(policy.RouteGraph.DefaultTarget, compiled); err != nil {
			return nil, fmt.Errorf("default_target: %w", err)
		}
	}
	for _, assignment := range policy.RouteGraph.Assignments {
		if assignment.ProductID != "" && assignment.ProductID != policy.ProductID {
			return nil, fmt.Errorf("assignment %q product_id %q does not match policy %q", assignment.ID, assignment.ProductID, policy.ProductID)
		}
		compiledAssignment, err := compileProductRouteAssignment(assignment, compiled)
		if err != nil {
			return nil, err
		}
		compiled.Assignments = append(compiled.Assignments, compiledAssignment)
		key := subjectKey(compiledAssignment.SubjectType, compiledAssignment.SubjectID)
		compiled.assignmentsBySubject[key] = append(compiled.assignmentsBySubject[key], compiledAssignment)
	}
	for key := range compiled.assignmentsBySubject {
		sortCompiledAssignments(compiled.assignmentsBySubject[key])
	}
	sortCompiledAssignments(compiled.Assignments)
	return compiled, nil
}

func compileProductRouteChannel(channel ProductRouteChannel, refs productRouteReferenceSet) (ProductRouteCandidate, error) {
	if channel.ID == "" {
		return ProductRouteCandidate{}, fmt.Errorf("product_channel id required")
	}
	if channel.ProviderID == "" {
		return ProductRouteCandidate{}, fmt.Errorf("product_channel %q provider_id required", channel.ID)
	}
	if channel.Status != "" && channel.Status != "active" && channel.Status != "disabled" && channel.Status != "testing" {
		return ProductRouteCandidate{}, fmt.Errorf("product_channel %q status %q unsupported", channel.ID, channel.Status)
	}
	if err := refs.validateProvider(channel.ProviderID); err != nil {
		return ProductRouteCandidate{}, fmt.Errorf("product_channel %q: %w", channel.ID, err)
	}
	return ProductRouteCandidate{
		ProductChannelID: channel.ID,
		ChannelID:        channel.ChannelID,
		ProviderID:       channel.ProviderID,
		Priority:         channel.Priority,
		Weight:           channel.Weight,
		Role:             ProductRouteMemberRolePrimary,
		MaxRPM:           channel.MaxRPM,
		MaxTPM:           channel.MaxTPM,
		Status:           channel.Status,
		AllowedModels:    append([]string(nil), channel.AllowedModels...),
		DeniedModels:     append([]string(nil), channel.DeniedModels...),
	}, nil
}

func compileProductRouteGroup(group ProductRouteGroup, channels map[string]ProductRouteCandidate, refs productRouteReferenceSet) (CompiledProductRouteGroup, error) {
	if group.ID == "" {
		return CompiledProductRouteGroup{}, fmt.Errorf("group id required")
	}
	status := group.Status
	if status == "" {
		status = "active"
	}
	if status != "active" && status != "disabled" {
		return CompiledProductRouteGroup{}, fmt.Errorf("group %q status %q unsupported", group.ID, group.Status)
	}
	strategy := group.Strategy
	if strategy == "" {
		strategy = ProductRouteStrategyPriorityFailover
	}
	if !validProductRouteStrategy(strategy) {
		return CompiledProductRouteGroup{}, fmt.Errorf("group %q strategy %q unsupported", group.ID, group.Strategy)
	}
	out := CompiledProductRouteGroup{ID: group.ID, Code: group.Code, Status: status, Strategy: strategy}
	for _, member := range group.Members {
		candidate, err := compileProductRouteGroupMember(group.ID, member, channels, refs)
		if err != nil {
			return CompiledProductRouteGroup{}, err
		}
		switch candidate.Role {
		case ProductRouteMemberRolePrimary:
			out.PrimaryMembers = append(out.PrimaryMembers, candidate)
		case ProductRouteMemberRoleFallback:
			out.FallbackMembers = append(out.FallbackMembers, candidate)
		case ProductRouteMemberRoleShadow:
			out.ShadowMembers = append(out.ShadowMembers, candidate)
		}
	}
	sortProductRouteCandidates(out.PrimaryMembers, strategy)
	sortProductRouteCandidates(out.FallbackMembers, strategy)
	sortProductRouteCandidates(out.ShadowMembers, strategy)
	return out, nil
}

func compileProductRouteGroupMember(groupID string, member ProductRouteGroupMember, channels map[string]ProductRouteCandidate, refs productRouteReferenceSet) (ProductRouteCandidate, error) {
	if member.ProductChannelID == "" {
		return ProductRouteCandidate{}, fmt.Errorf("group %q member product_channel_id required", groupID)
	}
	channel, ok := channels[member.ProductChannelID]
	if !ok {
		return ProductRouteCandidate{}, fmt.Errorf("group %q member references missing product_channel_id %q", groupID, member.ProductChannelID)
	}
	if member.ProviderID == "" {
		return ProductRouteCandidate{}, fmt.Errorf("group %q member %q provider_id required", groupID, member.ProductChannelID)
	}
	if member.ProviderID != channel.ProviderID {
		return ProductRouteCandidate{}, fmt.Errorf("group %q member %q provider_id=%q does not match product_channel provider_id=%q", groupID, member.ProductChannelID, member.ProviderID, channel.ProviderID)
	}
	if err := refs.validateProvider(member.ProviderID); err != nil {
		return ProductRouteCandidate{}, fmt.Errorf("group %q member %q: %w", groupID, member.ProductChannelID, err)
	}
	role := member.Role
	if role == "" {
		role = ProductRouteMemberRolePrimary
	}
	if role != ProductRouteMemberRolePrimary && role != ProductRouteMemberRoleFallback && role != ProductRouteMemberRoleShadow {
		return ProductRouteCandidate{}, fmt.Errorf("group %q member %q role %q unsupported", groupID, member.ProductChannelID, member.Role)
	}
	channel.Role = role
	channel.Priority = firstNonZero(member.Priority, channel.Priority)
	channel.Weight = firstNonZero(member.Weight, channel.Weight)
	channel.MaxRPM = firstNonZero(member.MaxRPM, channel.MaxRPM)
	channel.MaxTPM = firstNonZero(member.MaxTPM, channel.MaxTPM)
	return channel, nil
}

func compileProductRouteAssignment(assignment ProductRouteAssignment, graph *CompiledProductRoute) (CompiledProductRouteAssignment, error) {
	if assignment.ID == "" {
		return CompiledProductRouteAssignment{}, fmt.Errorf("assignment id required")
	}
	if assignment.SubjectType != ProductRouteSubjectUser && assignment.SubjectType != ProductRouteSubjectUserSegment {
		return CompiledProductRouteAssignment{}, fmt.Errorf("assignment %q subject_type %q unsupported", assignment.ID, assignment.SubjectType)
	}
	if assignment.SubjectID == "" {
		return CompiledProductRouteAssignment{}, fmt.Errorf("assignment %q subject_id required", assignment.ID)
	}
	if assignment.Mode != ProductRouteAssignmentOnly && assignment.Mode != ProductRouteAssignmentPrefer {
		return CompiledProductRouteAssignment{}, fmt.Errorf("assignment %q mode %q unsupported", assignment.ID, assignment.Mode)
	}
	target := ProductRouteTarget{TargetType: assignment.TargetType, TargetID: assignment.TargetID}
	if err := validateProductRouteTarget(target, graph); err != nil {
		return CompiledProductRouteAssignment{}, fmt.Errorf("assignment %q: %w", assignment.ID, err)
	}
	pattern, err := compileProductRoutePattern(assignment.ModelPattern)
	if err != nil {
		return CompiledProductRouteAssignment{}, fmt.Errorf("assignment %q model_pattern: %w", assignment.ID, err)
	}
	if assignment.ClientCompatibility == "" {
		assignment.ClientCompatibility = "all"
	}
	return CompiledProductRouteAssignment{ProductRouteAssignment: assignment, Pattern: pattern}, nil
}

func compileProductRoutePattern(pattern string) (CompiledProductRoutePattern, error) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || pattern == "*" {
		return CompiledProductRoutePattern{Raw: "*", Kind: "all"}, nil
	}
	if !strings.Contains(pattern, "*") {
		return CompiledProductRoutePattern{Raw: pattern, Kind: "exact"}, nil
	}
	if strings.Count(pattern, "*") != 1 {
		return CompiledProductRoutePattern{}, fmt.Errorf("%q has more than one glob star", pattern)
	}
	if strings.HasSuffix(pattern, "*") {
		return CompiledProductRoutePattern{Raw: pattern, Kind: "prefix", Prefix: strings.TrimSuffix(pattern, "*")}, nil
	}
	if strings.HasPrefix(pattern, "*") {
		return CompiledProductRoutePattern{Raw: pattern, Kind: "suffix", Suffix: strings.TrimPrefix(pattern, "*")}, nil
	}
	return CompiledProductRoutePattern{}, fmt.Errorf("%q must be exact, prefix glob, suffix glob, or *", pattern)
}

func validateProductRouteTarget(target ProductRouteTarget, graph *CompiledProductRoute) error {
	if target.TargetID == "" || target.TargetType == "" {
		return fmt.Errorf("target_type and target_id required")
	}
	switch target.TargetType {
	case ProductRouteTargetGroup:
		if _, ok := graph.GroupsByID[target.TargetID]; !ok {
			return fmt.Errorf("target group %q not found", target.TargetID)
		}
	case ProductRouteTargetProductChannel:
		if _, ok := graph.ChannelsByID[target.TargetID]; !ok {
			return fmt.Errorf("target product_channel %q not found", target.TargetID)
		}
	default:
		return fmt.Errorf("target_type %q unsupported", target.TargetType)
	}
	return nil
}

func (refs productRouteReferenceSet) validateProvider(providerID string) error {
	if _, ok := refs.providers[providerID]; !ok {
		return fmt.Errorf("provider_id %q missing from providers", providerID)
	}
	if _, ok := refs.routeProviders[providerID]; !ok {
		return fmt.Errorf("provider_id %q missing from route config", providerID)
	}
	if _, ok := refs.keyPoolProviders[providerID]; !ok {
		if refs.providerCredentialSources[providerID] != model.CredentialSourceProviderEntitlement {
			return fmt.Errorf("provider_id %q missing from keypool", providerID)
		}
	}
	if len(refs.policyProviders) > 0 {
		if _, ok := refs.policyProviders[providerID]; !ok {
			return fmt.Errorf("provider_id %q missing from provider EffectivePolicy scope_id", providerID)
		}
	}
	return nil
}

func productRouteGraphEmpty(graph ProductRouteGraph) bool {
	return graph.SchemaVersion == 0 &&
		targetEmpty(graph.DefaultTarget) &&
		len(graph.Groups) == 0 &&
		len(graph.ProductChannels) == 0 &&
		len(graph.Assignments) == 0
}

func targetEmpty(target ProductRouteTarget) bool {
	return target.TargetType == "" && target.TargetID == ""
}

func subjectKey(subjectType, subjectID string) string {
	return subjectType + "\x00" + subjectID
}

func validProductRouteStrategy(strategy string) bool {
	switch strategy {
	case ProductRouteStrategyPriorityFailover,
		ProductRouteStrategyWeightedFailover,
		ProductRouteStrategyRoundRobin,
		ProductRouteStrategyCostFirst,
		ProductRouteStrategyLatencyFirst:
		return true
	default:
		return false
	}
}

func sortProductRouteCandidates(candidates []ProductRouteCandidate, strategy string) {
	sort.SliceStable(candidates, func(i, j int) bool {
		if strategy == ProductRouteStrategyWeightedFailover && candidates[i].Weight != candidates[j].Weight {
			return candidates[i].Weight > candidates[j].Weight
		}
		if candidates[i].Priority != candidates[j].Priority {
			return candidates[i].Priority < candidates[j].Priority
		}
		return candidates[i].ProviderID < candidates[j].ProviderID
	})
}

func sortCompiledAssignments(assignments []CompiledProductRouteAssignment) {
	sort.SliceStable(assignments, func(i, j int) bool {
		if assignments[i].Priority != assignments[j].Priority {
			return assignments[i].Priority > assignments[j].Priority
		}
		if assignments[i].Pattern.Specificity() != assignments[j].Pattern.Specificity() {
			return assignments[i].Pattern.Specificity() > assignments[j].Pattern.Specificity()
		}
		if subjectSpecificity(assignments[i].SubjectType) != subjectSpecificity(assignments[j].SubjectType) {
			return subjectSpecificity(assignments[i].SubjectType) > subjectSpecificity(assignments[j].SubjectType)
		}
		return assignments[i].ID < assignments[j].ID
	})
}

func subjectSpecificity(subjectType string) int {
	switch subjectType {
	case ProductRouteSubjectUser:
		return 2
	case ProductRouteSubjectUserSegment:
		return 1
	default:
		return 0
	}
}

func firstNonZero(v, fallback int) int {
	if v != 0 {
		return v
	}
	return fallback
}
