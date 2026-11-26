package routing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/passthrough"
)

// Planner produces an ordered list of attempt plans for a request.
// Design ref: routing/ — "发给谁"
type Planner interface {
	Plan(ctx context.Context, rc *model.RequestContext, catalog *model.ModelCatalog, keyPool *model.KeyPool) ([]model.AttemptPlan, error)
}

// errPassthroughOnlyNativeEndpointMissing fires on the dedicated lane when the
// endpoint pinned the explicit passthrough channel (ADR-0014) but the provider
// has no native same-wire binding. The historical "passthrough_only" wording is
// kept because the string reaches events/operator diagnostics.
var errPassthroughOnlyNativeEndpointMissing = errors.New("passthrough_only_native_endpoint_missing")

// explicitChannelDetail distinguishes why an explicit dedicated channel could
// not be satisfied — observability only; both detail values fail closed.
const (
	// explicitChannelInboundUnserved: no binding on the provider accepts this
	// inbound protocol at all (e.g. responses inbound, no responses-accepting
	// binding published) — the classic "producer didn't emit the channel".
	explicitChannelInboundUnserved = "inbound_unserved"
	// explicitChannelDeclaredBridgeAbsent: a binding accepts the inbound, but
	// none carries the channel's declared bridge (e.g. responses_to_chat asked,
	// only a passthrough/native binding present) — a channel/binding mismatch.
	explicitChannelDeclaredBridgeAbsent = "declared_bridge_absent"
)

type explicitChannelBindingMissingError struct {
	channel string
	detail  string
}

func (e explicitChannelBindingMissingError) Error() string {
	if e.detail == "" {
		return "explicit_channel_binding_missing: " + e.channel
	}
	return "explicit_channel_binding_missing: " + e.channel + " (" + e.detail + ")"
}

// SessionAffinityLookup resolves a prior OpenAI Responses turn's upstream
// coordinates so the planner can collapse the candidate plan list to that
// (provider, account, key). task #103.
//
// Returns (nil, nil) when no record exists (TTL expired / never stored / fresh
// session) — caller treats this as "no affinity, fall through to load
// balancing". Returns an error only on backing-store unavailability; callers
// fail open (continue with normal routing).
type SessionAffinityLookup interface {
	Get(ctx context.Context, responseID string) (*SessionAffinity, error)
}

// SessionAffinity is the routing-relevant subset of a stored Responses record.
type SessionAffinity struct {
	ProviderID string
	KeyID      string
}

// DefaultPlanner implements the standard planning logic:
// normalize → filter → select provider → select key → produce AttemptPlan list.
type DefaultPlanner struct {
	filters             []CandidateFilter
	modelSelector       ModelSelector
	keySelector         KeySelector // default fallback when KeyPoolConfig.Strategy is empty/unknown
	strategies          *RouteStrategyRegistry
	keyStrategies       *KeyStrategyRegistry // per-pool key strategy resolution
	policyResolver      RoutePolicyResolver
	coolingChecker      KeyCoolingChecker     // optional: skip 429-cooled keys
	enableTagFilter     bool                  // when true, a per-request TagFilter is prepended in Plan()
	scopedHealthChecker ScopedHealthChecker   // optional: key-level CB check (kr + am scopes)
	authHealthChecker   AuthHealthChecker     // PR-22BA optional: runtime PoolKey 401 degradation check
	sessionAffinity     SessionAffinityLookup // optional: OpenAI Responses previous_response_id → upstream affinity
	// sessionAffinityDisabled flips the gate off. Pointer-typed so the
	// zero value (nil/false → enabled) matches the published-config
	// "absent = on" semantic. Hot-applied via SetSessionAffinityEnabled.
	sessionAffinityDisabled atomic.Bool
	// crossProviderFallbackAllowed is true by default (transparent /
	// debug behavior). When set to false (anonymized / resale mode),
	// fallback model expansion is restricted to the same provider as
	// the primary's first plan. Without this restriction the customer
	// could fingerprint provider switches via response style changes
	// even though metadata.provider_name is hidden. See task #9 docs.
	rt atomic.Pointer[plannerRuntime]
	// providers is the current ProviderSnapshot — atomic.Pointer so
	// reload swaps in O(1) under concurrent reads. Default is
	// EmptyProviderSnapshot, which makes plan tests that don't care
	// about provider metadata work unchanged. PR-22AN.2 introduced;
	// PR-22AN.4 wires the runtime source at startup.
	providers         atomic.Pointer[ProviderSnapshot]
	productRouteIndex atomic.Pointer[configsync.ProductRouteIndex]
	productRouteAudit DecisionAuditEmitter
	// Enforce overlay exists for contract tests and future rollout, but is
	// intentionally off by default for the shadow-only first release.
	productRouteEnforceEnabled atomic.Bool
}

type plannerRuntime struct {
	policyResolver               RoutePolicyResolver
	maxFallbackDepth             int
	crossProviderFallbackAllowed bool
}

func NewDefaultPlanner(ms ModelSelector, ks KeySelector) *DefaultPlanner {
	p := &DefaultPlanner{
		modelSelector: ms,
		keySelector:   ks,
		strategies:    NewRouteStrategyRegistry(ms),
		keyStrategies: NewKeyStrategyRegistry(ks),
	}
	p.rt.Store(&plannerRuntime{
		policyResolver:               NewDefaultRoutePolicyResolver(),
		crossProviderFallbackAllowed: true, // default: behave like transparent
	})
	emptySnap := EmptyProviderSnapshot()
	p.providers.Store(&emptySnap)
	p.SetProductRouteIndex(configsync.EmptyProductRouteIndex())
	p.productRouteAudit = NewRequestContextDecisionEmitter()
	return p
}

// bindingIndexCache memoizes compiled BindingIndexes for the lifetime of a
// single Plan() call. Building the index runs full per-binding validation
// (incl. providerprofile lookups); without this memo the planner rebuilt it on
// every candidate route AND every fallback model of the same provider within
// one request — the hot-path anti-pattern called out in design §22 / §23.12.1.
// The cache is request-scoped (not stored on the shared planner) so a live
// provider-snapshot reload can never serve a stale index.
type bindingIndexCache map[string]*BindingIndex

func (p *DefaultPlanner) resolveProtocolBinding(rc *model.RequestContext, providerID, logicalModel string, cache bindingIndexCache) (*model.OutboundSpec, string, BindingCapabilityDecision, error) {
	return p.resolveProtocolBindingWithOptions(rc, providerID, logicalModel, cache, protocolBindingResolveOptions{})
}

type protocolBindingResolveOptions struct {
	policy          *BindingPolicy
	explicitChannel string
}

func (p *DefaultPlanner) resolveProtocolBindingWithOptions(rc *model.RequestContext, providerID, logicalModel string, cache bindingIndexCache, opts protocolBindingResolveOptions) (*model.OutboundSpec, string, BindingCapabilityDecision, error) {
	if p == nil {
		return nil, "", BindingCapabilityDecision{}, fmt.Errorf("planner_nil")
	}
	snap := p.ProviderSnapshot()
	if snap == nil {
		return nil, "", BindingCapabilityDecision{}, fmt.Errorf("provider_snapshot_missing")
	}
	info, ok := snap.Get(providerID)
	if !ok {
		return nil, "", BindingCapabilityDecision{}, fmt.Errorf("provider_not_found")
	}
	if len(info.ProtocolBindings) == 0 {
		return nil, "", BindingCapabilityDecision{}, fmt.Errorf("protocol_bindings_required")
	}
	if rc == nil {
		return nil, "", BindingCapabilityDecision{}, fmt.Errorf("request_context_required")
	}
	idx, ok := cache[providerID]
	if !ok {
		built, err := BuildBindingIndex(protocolBindingsFromProvider(info.ProtocolBindings))
		if err != nil {
			return nil, "", BindingCapabilityDecision{}, err
		}
		idx = built
		if cache != nil {
			cache[providerID] = idx
		}
	}
	input := BindingResolveInput{
		InboundProtocol: rc.InboundProtocol,
		Capability:      rc.Capability,
		RequestContract: rc.RequestContract,
		LogicalModel:    logicalModel,
		DefaultBinding:  info.DefaultProtocolBinding,
		Policy:          opts.policy,
	}
	resolved, err := idx.ResolveShadow(rc, providerID, input)
	if err != nil {
		// G3c (ADR-0009 §6): no runtime responses_to_chat synthesis fallback.
		// With an explicit dedicated channel, surface a distinct error when the
		// channel's target binding is entirely absent on the provider (no
		// candidate accepts this inbound) vs a policy/loss reject of a present one.
		if opts.explicitChannel != "" {
			candidates, _ := idx.ResolveCandidates(input)
			if len(candidates) == 0 {
				// Re-probe without the RequiredBridge filter to classify: is the
				// inbound entirely unserved, or served by a binding that just
				// lacks the channel's declared bridge? Both fail closed.
				unfiltered := input
				if input.Policy != nil {
					p := *input.Policy
					p.RequiredBridge = nil
					unfiltered.Policy = &p
				}
				detail := explicitChannelInboundUnserved
				if served, _ := idx.ResolveCandidates(unfiltered); len(served) > 0 {
					detail = explicitChannelDeclaredBridgeAbsent
				}
				return nil, "", BindingCapabilityDecision{}, explicitChannelBindingMissingError{channel: opts.explicitChannel, detail: detail}
			}
		}
		return nil, "", BindingCapabilityDecision{}, &BindingResolutionError{
			Cause:   err,
			Summary: SummarizeProviderBindingRejects(providerID, resolved, err),
		}
	}
	return buildOutboundSpecForBinding(rc, providerID, resolved.Binding)
}

func (p *DefaultPlanner) resolveProtocolBindingWithStrategy(rc *model.RequestContext, providerID, logicalModel, protocolStrategy string, cache bindingIndexCache) (*model.OutboundSpec, string, BindingCapabilityDecision, error) {
	strategy := strings.TrimSpace(protocolStrategy)
	opts := protocolBindingResolveOptions{}
	if requiredBridge, ok := dedicatedExplicitChannelRequiredBridge(strategy); ok {
		// Explicit dedicated channel (ADR-0014): pin the binding to exactly this
		// channel's bridge (or native passthrough when requiredBridge==""). An
		// empty strategy means the keypool lane (no dedicated endpoint) and
		// falls through to plain resolution; legacy dedicated values were
		// retired and fail closed at credential validation.
		opts.explicitChannel = strategy
		opts.policy = &BindingPolicy{RequiredBridge: &requiredBridge}
	}
	outboundSpec, bindingAuthScheme, capDecision, err := p.resolveProtocolBindingWithOptions(rc, providerID, logicalModel, cache, opts)
	if err != nil {
		if isDedicatedPassthroughStrategy(strategy) {
			return nil, "", BindingCapabilityDecision{}, errPassthroughOnlyNativeEndpointMissing
		}
		return nil, "", BindingCapabilityDecision{}, err
	}
	if isDedicatedPassthroughStrategy(strategy) && !nativePassthroughSpec(rc, outboundSpec) {
		return nil, "", BindingCapabilityDecision{}, errPassthroughOnlyNativeEndpointMissing
	}
	return outboundSpec, bindingAuthScheme, capDecision, nil
}

func dedicatedExplicitChannelRequiredBridge(strategy string) (string, bool) {
	switch strategy {
	case model.DedicatedProtocolStrategyPassthrough:
		return "", true
	case model.DedicatedProtocolStrategyResponsesToChat:
		return bindingspec.BridgeResponsesToChat, true
	case model.DedicatedProtocolStrategyAnthropicToChat:
		return bindingspec.BridgeAnthropicToOpenAIChat, true
	default:
		return "", false
	}
}

func (p *DefaultPlanner) resolveProtocolBindingForRoute(rc *model.RequestContext, route model.ModelRoute, logicalModel string, cache bindingIndexCache) (*model.OutboundSpec, string, BindingCapabilityDecision, error) {
	return p.resolveProtocolBindingWithStrategy(rc, route.ProviderID, logicalModel, "", cache)
}

func nativePassthroughSpec(rc *model.RequestContext, spec *model.OutboundSpec) bool {
	return rc != nil &&
		spec != nil &&
		spec.Bridge == "" &&
		bindingspec.SameWireProtocol(rc.InboundProtocol, spec.OutboundProtocol)
}

// isDedicatedPassthroughStrategy reports whether the dedicated endpoint pinned
// the explicit native-passthrough channel (ADR-0014). For this channel a
// missing native same-wire binding must fail closed rather than degrade to a
// bridge.
func isDedicatedPassthroughStrategy(strategy string) bool {
	return strings.TrimSpace(strategy) == model.DedicatedProtocolStrategyPassthrough
}

// providerHasCapabilityContract reports whether ANY binding on the provider
// carries a capability contract.
func (p *DefaultPlanner) providerHasCapabilityContract(providerID string) bool {
	if p == nil {
		return false
	}
	info, ok := p.ProviderSnapshot().Get(providerID)
	if !ok {
		return false
	}
	for _, b := range info.ProtocolBindings {
		if len(b.CapabilityProfiles) > 0 || len(b.SupportedFeatures) > 0 ||
			len(b.UnsupportedFeatures) > 0 || len(b.SupportedParams) > 0 ||
			len(b.UnsupportedParams) > 0 || len(b.ParamConstraints) > 0 ||
			len(b.FeatureConstraints) > 0 || len(b.CombinationConstraints) > 0 ||
			len(b.RequestParamPolicy) > 0 || bindingHasFieldDisposition(b) {
			return true
		}
	}
	return false
}

func (p *DefaultPlanner) providerHasProtocolBindings(providerID string) bool {
	if p == nil {
		return false
	}
	info, ok := p.ProviderSnapshot().Get(providerID)
	return ok && len(info.ProtocolBindings) > 0
}

func (p *DefaultPlanner) providerHasSameWireBindingCandidate(providerID string, rc *model.RequestContext, logicalModel string, cache bindingIndexCache) bool {
	if p == nil || rc == nil || !p.providerHasProtocolBindings(providerID) {
		return false
	}
	info, ok := p.ProviderSnapshot().Get(providerID)
	if !ok {
		return false
	}
	idx, ok := cache[providerID]
	if !ok {
		built, err := BuildBindingIndex(protocolBindingsFromProvider(info.ProtocolBindings))
		if err != nil {
			return false
		}
		idx = built
		if cache != nil {
			cache[providerID] = idx
		}
	}
	input := BindingResolveInput{
		InboundProtocol: rc.InboundProtocol,
		Capability:      rc.Capability,
		RequestContract: rc.RequestContract,
		LogicalModel:    logicalModel,
		DefaultBinding:  info.DefaultProtocolBinding,
	}
	candidates, _ := idx.ResolveCandidates(input)
	for _, candidate := range candidates {
		if !passthrough.SameWireCapabilityAdmissionDisabled(rc.InboundProtocol, candidate.OutboundProtocol) {
			continue
		}
		if _, ok := bindingspec.PathTemplate(candidate.OutboundProtocol, rc.Capability, rc.RequestContract); !ok {
			continue
		}
		return true
	}
	return false
}

func (p *DefaultPlanner) providerHasNativeBindingCandidate(providerID string, rc *model.RequestContext, logicalModel string, cache bindingIndexCache) bool {
	if p == nil || rc == nil || !p.providerHasProtocolBindings(providerID) {
		return false
	}
	info, ok := p.ProviderSnapshot().Get(providerID)
	if !ok {
		return false
	}
	idx, ok := cache[providerID]
	if !ok {
		built, err := BuildBindingIndex(protocolBindingsFromProvider(info.ProtocolBindings))
		if err != nil {
			return false
		}
		idx = built
		if cache != nil {
			cache[providerID] = idx
		}
	}
	input := BindingResolveInput{
		InboundProtocol: rc.InboundProtocol,
		Capability:      rc.Capability,
		RequestContract: rc.RequestContract,
		LogicalModel:    logicalModel,
		DefaultBinding:  info.DefaultProtocolBinding,
	}
	candidates, _ := idx.ResolveCandidates(input)
	for _, candidate := range candidates {
		if candidate.Bridge != "" || !bindingspec.SameWireProtocol(rc.InboundProtocol, candidate.OutboundProtocol) {
			continue
		}
		if _, ok := bindingspec.PathTemplate(candidate.OutboundProtocol, rc.Capability, rc.RequestContract); !ok {
			continue
		}
		return true
	}
	return false
}

func (p *DefaultPlanner) preferProtocolNativeRoutes(routes []model.ModelRoute, rc *model.RequestContext, logicalModel string, cache bindingIndexCache) []model.ModelRoute {
	if p == nil || rc == nil || len(routes) < 2 {
		return routes
	}
	type routeProtocolScore struct {
		route    model.ModelRoute
		identity string
		native   bool
	}
	scored := make([]routeProtocolScore, 0, len(routes))
	identityCounts := map[string]int{}
	nativeByIdentity := map[string]bool{}
	for _, route := range routes {
		identity := p.providerProtocolIdentity(route)
		native := p.providerHasNativeBindingCandidate(route.ProviderID, rc, logicalModel, cache)
		scored = append(scored, routeProtocolScore{route: route, identity: identity, native: native})
		if identity != "" {
			identityCounts[identity]++
			if native {
				nativeByIdentity[identity] = true
			}
		}
	}
	shouldPrefer := false
	for identity, hasNative := range nativeByIdentity {
		if hasNative && identityCounts[identity] > 1 {
			shouldPrefer = true
			break
		}
	}
	if !shouldPrefer {
		return routes
	}
	out := make([]model.ModelRoute, 0, len(routes))
	for _, item := range scored {
		if item.identity != "" && identityCounts[item.identity] > 1 && nativeByIdentity[item.identity] && !item.native {
			continue
		}
		out = append(out, item.route)
	}
	if len(out) == 0 {
		return routes
	}
	return out
}

func (p *DefaultPlanner) providerProtocolIdentity(route model.ModelRoute) string {
	if p == nil {
		return route.OwnedBy
	}
	if info, ok := p.ProviderSnapshot().Get(route.ProviderID); ok {
		if info.OwnedBy != "" {
			return info.OwnedBy
		}
	}
	return route.OwnedBy
}

func (p *DefaultPlanner) modelHasSameWireBindingCandidate(rc *model.RequestContext, catalog *model.ModelCatalog, logicalModel, providerHint string) bool {
	if p == nil || rc == nil || catalog == nil {
		return false
	}
	routes := catalog.Resolve(logicalModel)
	if providerHint != "" {
		routes = filterRoutesByProvider(routes, providerHint)
	}
	cache := make(bindingIndexCache)
	for _, route := range routes {
		if p.providerHasSameWireBindingCandidate(route.ProviderID, rc, logicalModel, cache) {
			return true
		}
	}
	return false
}

func protocolBindingsFromProvider(in []configsync.ProtocolBinding) []ProtocolBinding {
	out := make([]ProtocolBinding, 0, len(in))
	for _, b := range in {
		accepts := make([]BindingAccept, 0, len(b.Accepts))
		for _, a := range b.Accepts {
			accepts = append(accepts, BindingAccept{
				Protocol:        a.Protocol,
				Capabilities:    append([]string(nil), a.Capabilities...),
				RequestContract: a.RequestContract,
				Models:          append([]string(nil), a.Models...),
			})
		}
		out = append(out, ProtocolBinding{
			Name:                   b.Name,
			Priority:               b.Priority,
			Accepts:                accepts,
			OutboundProtocol:       b.OutboundProtocol,
			PathPrefix:             b.PathPrefix,
			QueryTemplate:          b.QueryTemplate,
			AuthScheme:             b.AuthScheme,
			TranslatorKey:          b.TranslatorKey,
			Bridge:                 b.Bridge,
			CompatAPIType:          b.CompatAPIType,
			CapabilityProfiles:     append([]string(nil), b.CapabilityProfiles...),
			SupportedFeatures:      append([]string(nil), b.SupportedFeatures...),
			UnsupportedFeatures:    append([]string(nil), b.UnsupportedFeatures...),
			SupportedParams:        append([]string(nil), b.SupportedParams...),
			UnsupportedParams:      append([]string(nil), b.UnsupportedParams...),
			ParamConstraints:       cloneStringSliceMap(b.ParamConstraints),
			FeatureConstraints:     cloneBindingStringMap(b.FeatureConstraints),
			CombinationConstraints: cloneCombinationConstraints(b.CombinationConstraints),
			RequestParamPolicy:     cloneRequestParamPolicyMap(b.RequestParamPolicy),
			CompatibilityMode:      capabilityprofile.CloneCompatibilityMode(b.CompatibilityMode),
			RequestFields:          cloneBindingStringMap(bindingRequestFields(b)),
			ResponseFields:         cloneBindingStringMap(bindingResponseFields(b)),
			RequestCorrelationMode: b.RequestCorrelationMode,
			LegacyOutboundProtocol: b.LegacyOutboundProtocol,
		})
	}
	return out
}

func bindingHasFieldDisposition(b configsync.ProtocolBinding) bool {
	return b.FieldDisposition != nil &&
		(len(b.FieldDisposition.Request) > 0 || len(b.FieldDisposition.Response) > 0)
}

func bindingRequestFields(b configsync.ProtocolBinding) map[string]string {
	if b.FieldDisposition == nil {
		return nil
	}
	return b.FieldDisposition.Request
}

func bindingResponseFields(b configsync.ProtocolBinding) map[string]string {
	if b.FieldDisposition == nil {
		return nil
	}
	return b.FieldDisposition.Response
}

func cloneStringSliceMap(in map[string][]string) map[string][]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = append([]string(nil), v...)
	}
	return out
}

func cloneBindingStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneCombinationConstraints(in []capabilityprofile.CombinationConstraint) []capabilityprofile.CombinationConstraint {
	if len(in) == 0 {
		return nil
	}
	out := make([]capabilityprofile.CombinationConstraint, 0, len(in))
	for _, c := range in {
		out = append(out, capabilityprofile.CombinationConstraint{
			When:      cloneBindingStringMap(c.When),
			Requires:  cloneBindingStringMap(c.Requires),
			Conflicts: cloneBindingStringMap(c.Conflicts),
		})
	}
	return out
}

func cloneRequestParamPolicyMap(in map[string]capabilityprofile.RequestParamPolicy) map[string]capabilityprofile.RequestParamPolicy {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]capabilityprofile.RequestParamPolicy, len(in))
	for k, v := range in {
		v.AllowedValues = append([]string(nil), v.AllowedValues...)
		out[k] = v
	}
	return out
}

func outboundSpecWithRouteParamPolicy(spec *model.OutboundSpec, routePolicy map[string]capabilityprofile.RequestParamPolicy) *model.OutboundSpec {
	if spec == nil || len(routePolicy) == 0 {
		return spec
	}
	out := *spec
	out.RequestParamPolicy = cloneRequestParamPolicyMap(spec.RequestParamPolicy)
	for k, v := range routePolicy {
		if out.RequestParamPolicy == nil {
			out.RequestParamPolicy = make(map[string]capabilityprofile.RequestParamPolicy, len(routePolicy))
		}
		v.AllowedValues = append([]string(nil), v.AllowedValues...)
		out.RequestParamPolicy[k] = v
	}
	return &out
}

func responsesModeForOutboundSpec(spec *model.OutboundSpec) string {
	if spec == nil {
		return ""
	}
	if spec.OutboundProtocol == bindingspec.OutboundOpenAIResponses {
		return model.ResponsesModeNativePassthrough
	}
	if spec.Bridge == bindingspec.BridgeResponsesToChat || spec.TranslatorKey == bindingspec.TranslatorResponsesToChat {
		return model.ResponsesModeEmulated
	}
	return model.ResponsesModeCompatible
}

func requirementEmpty(req model.RequestRequirement) bool {
	return req.Task == "" &&
		req.InboundProtocol == "" &&
		req.RequestContract == "" &&
		req.OutputContract == "" &&
		len(req.RequiredFeatures) == 0 &&
		len(req.RequiredParams) == 0 &&
		len(req.ParamValues) == 0 &&
		len(req.FeatureConstraints) == 0
}

// SetProviderSnapshot installs the source for ProviderInfo lookups used
// during binding resolution. Called once at startup from wire_dispatch
// (PR-22AN.4) and again whenever provider config reloads (the
// underlying ProviderSnapshot impl returns fresh state on every Get).
// Safe to call concurrently with Plan.
func (p *DefaultPlanner) SetProviderSnapshot(snap ProviderSnapshot) {
	if snap == nil {
		snap = EmptyProviderSnapshot()
	}
	p.providers.Store(&snap)
}

// ProviderSnapshot returns the currently installed snapshot.
// Used by tests and by the binding-aware resolution code in PR-22AN.4+.
func (p *DefaultPlanner) ProviderSnapshot() ProviderSnapshot {
	if snap := p.providers.Load(); snap != nil {
		return *snap
	}
	return EmptyProviderSnapshot()
}

func (p *DefaultPlanner) SetProductRouteIndex(index *configsync.ProductRouteIndex) {
	if p == nil {
		return
	}
	if index == nil {
		index = configsync.EmptyProductRouteIndex()
	}
	p.productRouteIndex.Store(index)
}

func (p *DefaultPlanner) ProductRouteIndex() *configsync.ProductRouteIndex {
	if p == nil {
		return configsync.EmptyProductRouteIndex()
	}
	if index := p.productRouteIndex.Load(); index != nil {
		return index
	}
	return configsync.EmptyProductRouteIndex()
}

func (p *DefaultPlanner) SetProductRouteEnforceEnabled(enabled bool) {
	if p == nil {
		return
	}
	p.productRouteEnforceEnabled.Store(enabled)
}

func (p *DefaultPlanner) runtime() *plannerRuntime {
	if p == nil {
		return &plannerRuntime{}
	}
	if rt := p.rt.Load(); rt != nil {
		return rt
	}
	return &plannerRuntime{}
}

func (p *DefaultPlanner) RegisterFilter(f CandidateFilter) {
	p.filters = append(p.filters, f)
}

func (p *DefaultPlanner) RegisterStrategy(selector ModelSelector) {
	if p.strategies == nil {
		p.strategies = NewRouteStrategyRegistry()
	}
	p.strategies.Register(selector)
}

// RegisterKeyStrategy adds a KeySelector under its canonical name (and any
// declared aliases). Mirrors RegisterStrategy for the key dimension. Selectors
// registered here are looked up at request time via KeyPoolConfig.Strategy;
// missing or empty strategy falls back to the default keySelector.
func (p *DefaultPlanner) RegisterKeyStrategy(selector KeySelector) {
	if p.keyStrategies == nil {
		p.keyStrategies = NewKeyStrategyRegistry()
	}
	p.keyStrategies.Register(selector)
}

func (p *DefaultPlanner) SetPolicyResolver(resolver RoutePolicyResolver) {
	rt := p.runtime()
	p.rt.Store(&plannerRuntime{
		policyResolver:               resolver,
		maxFallbackDepth:             rt.maxFallbackDepth,
		crossProviderFallbackAllowed: rt.crossProviderFallbackAllowed,
	})
}

// SetCoolingChecker registers a KeyCoolingChecker to skip rate-limited keys.
func (p *DefaultPlanner) SetCoolingChecker(c KeyCoolingChecker) {
	p.coolingChecker = c
}

// SetScopedHealthChecker wires in a ScopedHealthChecker for key-level CB checks.
func (p *DefaultPlanner) SetScopedHealthChecker(c ScopedHealthChecker) {
	p.scopedHealthChecker = c
}

// AuthHealthChecker is the minimum surface the planner needs to skip
// PoolKeys that internal/runtime/auth_health has flagged auth_degraded
// (upstream 401/403 burst). Production binding: *runtime.AuthHealth.
// Interface keeps routing decoupled from runtime + lets tests substitute
// a stub. Nil = no filtering (back-compat for any planner not yet wired).
type AuthHealthChecker interface {
	IsDegraded(poolKeyID string) bool
}

// AuthHealthEvidenceProvider is an optional refinement of AuthHealthChecker
// that explains WHY a PoolKey is auth_degraded — consecutive 401/403 count,
// marked_at, marked_by_node, last_request_id. Implemented by
// runtime.AuthHealth.AuthHealthEvidence. Planner detects via type
// assertion; mock checkers without evidence don't need to implement.
type AuthHealthEvidenceProvider interface {
	AuthHealthEvidence(poolKeyID string) map[string]any
}

// SetAuthHealthChecker installs the runtime auth_degraded filter. Each
// planner-time key candidate is rejected if checker.IsDegraded(keyID)
// returns true, so dead PoolKeys (upstream-revoked) stop being scheduled
// across all gateway instances sharing the same Redis snapshot.
func (p *DefaultPlanner) SetAuthHealthChecker(c AuthHealthChecker) {
	p.authHealthChecker = c
}

// EnableTagFilter activates per-request tag-based route filtering.
// When enabled, Plan() prepends a TagFilter(rc.Tags) before the registered filters.
func (p *DefaultPlanner) EnableTagFilter() {
	p.enableTagFilter = true
}

// SetSessionAffinityEnabled flips the affinity gate. Default (zero) is
// enabled — only an explicit false from PlatformConfig.ResponsesAffinityEnabled
// disables it. Hot-applied by PlatformApplier on platform_update; no restart.
func (p *DefaultPlanner) SetSessionAffinityEnabled(enabled bool) {
	if p == nil {
		return
	}
	p.sessionAffinityDisabled.Store(!enabled)
}

// SetSessionAffinity wires in a lookup for OpenAI Responses session affinity.
// When set, a request carrying RoutingHints.PreviousResponseID will have its
// candidate plan list collapsed to the upstream (provider, account, key) that
// served the prior turn — see SessionAffinityLookup for fall-back semantics.
// task #103.
func (p *DefaultPlanner) SetSessionAffinity(lookup SessionAffinityLookup) {
	p.sessionAffinity = lookup
}

// SetMaxFallbackDepth configures how far the planner walks
// ModelCatalog.FallbackModels after the primary model's plans are built.
// 0 disables fallback chain expansion entirely (default). 1 means try
// primary then one fallback model; 2 means up to two fallback models, etc.
// Cycle detection runs independently — the chain stops if a model has
// already appeared.
func (p *DefaultPlanner) SetMaxFallbackDepth(depth int) {
	if depth < 0 {
		depth = 0
	}
	rt := p.runtime()
	p.rt.Store(&plannerRuntime{
		policyResolver:               rt.policyResolver,
		maxFallbackDepth:             depth,
		crossProviderFallbackAllowed: rt.crossProviderFallbackAllowed,
	})
}

// SetCrossProviderFallbackAllowed controls whether fallback model
// expansion is allowed to pick plans from a different provider than
// the primary model's first plan.
//
// false = anonymized / resale mode: cross-provider fallback is a
// fingerprinting leak (Anthropic-style response interleaved with OpenAI
// -style responses lets customers identify the supply chain). The
// planner stays within the primary's provider when expanding the
// fallback chain; if a fallback model has no matching provider, that
// link is skipped.
//
// true = transparent / debug mode (default): standard fallback
// behavior, may switch providers if the primary model's provider runs
// out of healthy keys.
func (p *DefaultPlanner) SetCrossProviderFallbackAllowed(allowed bool) {
	rt := p.runtime()
	p.rt.Store(&plannerRuntime{
		policyResolver:               rt.policyResolver,
		maxFallbackDepth:             rt.maxFallbackDepth,
		crossProviderFallbackAllowed: allowed,
	})
}

func (p *DefaultPlanner) Plan(ctx context.Context, rc *model.RequestContext, catalog *model.ModelCatalog, keyPool *model.KeyPool) ([]model.AttemptPlan, error) {
	rt := p.runtime()
	providerHint, primaryModel, modelResolution := resolveRequestedModel(catalog, rc.Model)
	rc.ResolvedModel = primaryModel
	rc.ModelResolution = modelResolution
	observe.LogStep(rc, "<==", "模型主路由解析", "pass", map[string]any{
		"requested_model":  rc.Model,
		"resolved_model":   rc.ResolvedModel,
		"model_resolution": rc.ModelResolution,
		"provider_hint":    providerHint,
	})

	primaryPolicy := p.resolveRoutePolicyForModel(rt, rc, catalog, primaryModel)
	rc.AllowFallback = primaryPolicy.AllowFallback
	rc.FallbackPolicy = primaryPolicy.FallbackPolicySource

	// Design §7.4: when a quota policy emits meta.degrade_target, it is now
	// treated as an explicit cross-model downgrade. We only honor it when
	// fallback/downgrade is explicitly enabled by request/model/platform policy.
	if rc.Hints.DegradeTarget != "" {
		degradeModel := rc.Hints.DegradeTarget
		if catalog != nil {
			if aliasTarget, ok := catalog.ResolveAlias(degradeModel); ok && aliasTarget != "" {
				degradeModel = aliasTarget
			}
		}
		switch {
		case degradeModel == "" || degradeModel == primaryModel:
			observe.LogStep(rc, "<==", "配额降级目标判定", "skip", map[string]any{
				"degrade_target": degradeModel,
				"decision":       "same_model_or_empty",
			})
		case !primaryPolicy.AllowFallback:
			observe.LogStep(rc, "<==", "配额降级目标判定", "reject", map[string]any{
				"degrade_target":         degradeModel,
				"decision":               "cross_model_degrade_disabled",
				"fallback_policy_source": rc.FallbackPolicy,
			})
		case rc.Meta != nil && !rc.Meta.IsModelAllowed(degradeModel):
			observe.LogStep(rc, "<==", "配额降级目标判定", "reject", map[string]any{
				"degrade_target":         degradeModel,
				"decision":               "model_not_allowed",
				"fallback_policy_source": rc.FallbackPolicy,
			})
		default:
			primaryModel = degradeModel
			rc.ResolvedModel = primaryModel
			rc.ModelResolution = "quota_degrade"
			rc.RoutingReason = "quota_degrade"
			observe.LogStep(rc, "<==", "配额降级目标判定", "pass", map[string]any{
				"degrade_target":         degradeModel,
				"decision":               "cross_model_degrade_enabled",
				"fallback_policy_source": rc.FallbackPolicy,
			})
		}
	}

	// BUG-2 sibling: enforce the per-model output-tokens ceiling before
	// any planning work happens. Each ModelRoute.MaxOutput carries the
	// per-route published cap; if the request asks for more than ANY
	// route can serve, the upstream would either truncate silently or
	// 422 with a vendor-specific JSON. Reject up front with a clean
	// 400 invalid_param so the client knows exactly which knob is
	// out of range.
	//
	// Semantics:
	//   - rc.MaxTokens == 0 (absent / omitempty) → skip.
	//   - All routes have MaxOutput == 0 (unset by publisher) → skip.
	//     Some catalogs ship models without a published cap; we cannot
	//     fabricate one.
	//   - Otherwise compare against the MAX MaxOutput across all routes
	//     for primaryModel — a request is acceptable if ANY route could
	//     serve it. Per-attempt truncation by a smaller-cap route is the
	//     responder's job, not ours here.
	if rc.MaxTokens > 0 && !p.modelHasSameWireBindingCandidate(rc, catalog, primaryModel, providerHint) {
		routes := catalog.Resolve(primaryModel)
		modelMaxOutput := 0
		for _, r := range routes {
			if r.MaxOutput > modelMaxOutput {
				modelMaxOutput = r.MaxOutput
			}
		}
		if modelMaxOutput > 0 && rc.MaxTokens > modelMaxOutput {
			return nil, &model.APIError{
				HTTPStatus: 400,
				Type:       "invalid_request_error",
				Code:       "invalid_param",
				Message: fmt.Sprintf(
					"max_tokens (%d) exceeds model's max_output_tokens (%d) for %q",
					rc.MaxTokens, modelMaxOutput, primaryModel,
				),
				Param: "max_tokens",
			}
		}
	}

	// Build plans for the primary model. Routing strategy/policy resolution
	// runs once here and is reused for any fallback model in the chain — the
	// strategy is a per-request decision, not a per-model one.
	// Request-scoped memo so the binding index is compiled at most once per
	// provider for this whole Plan() call (primary + every fallback model).
	idxCache := make(bindingIndexCache)
	var affinityHit *SessionAffinity
	if p.sessionAffinity != nil && rc.Hints.PreviousResponseID != "" && !p.sessionAffinityDisabled.Load() {
		if aff, err := p.sessionAffinity.Get(ctx, rc.Hints.PreviousResponseID); err == nil && aff != nil {
			affinityHit = aff
		}
	}
	productRouteBypassedByAffinity := affinityHit != nil
	primaryPlans, primaryErr := p.buildPlansForModel(rt, ctx, rc, catalog, keyPool, primaryModel, providerHint, false, idxCache, productRouteBypassedByAffinity)
	if primaryErr != nil {
		// Primary unavailable is a hard failure — no fallback. Fallback only
		// exists to absorb runtime upstream failures, not configuration gaps.
		return nil, primaryErr
	}
	plans := primaryPlans
	if isDedicatedRequest(rc) {
		return plans, nil
	}

	// task #103: OpenAI Responses session affinity. When the client sends
	// previous_response_id, we must route to the same upstream that served
	// the prior turn — otherwise the upstream returns invalid_encrypted_content
	// because the encrypted state is keyed by deployment.
	//
	// Failure model (audit #12, 2026-05-21 reconciled — older comment said
	// "fall through" for hit-without-surviving-plan, but test
	// TestDefaultPlanner_SessionAffinityUnavailableFailsClosed pinned the
	// opposite and the code matches the test. Updated comment to reflect
	// the actual design contract.):
	//
	//   - Lookup MISS (TTL expired / never stored / fresh request) → fall
	//     through to unfiltered plan list (fails-open). Affinity is best-effort
	//     when the binding never existed.
	//   - Lookup ERROR (Redis down / parse fail) → fall through (fails-open).
	//     Don't punish callers for our infra hiccup.
	//   - Lookup HIT but no surviving matching plan (binding pointed at a
	//     provider/key/model that is now cooling, CB open, or removed) →
	//     RETURN ReasonSessionAffinityLost (fails-CLOSED). The client's
	//     prior-turn state is keyed to that specific deployment — silently
	//     rerouting to a different one would return cryptic decrypt errors
	//     downstream. Fails-closed lets the client retry without
	//     previous_response_id and start a fresh turn instead.
	//   - Kill switch (sessionAffinityDisabled) OFF — never consult the
	//     lookup at all, falls through to primary plans.
	if affinityHit != nil {
		if collapsed := filterPlansByAffinity(plans, *affinityHit); len(collapsed) > 0 {
			rc.RoutingReason = "session_affinity"
			return collapsed, nil
		}
		return nil, &PlannerError{
			Reason: ReasonSessionAffinityLost,
			Model:  primaryModel,
			Attrs: map[string]any{
				"previous_response_id": rc.Hints.PreviousResponseID,
				"provider_id":          affinityHit.ProviderID,
				"key_id":               affinityHit.KeyID,
			},
		}
	}

	// Walk catalog.FallbackModels chain until depth limit, cycle, or no
	// further fallback configured. Each fallback model goes through the
	// same filter/selector/keypool pipeline; failed expansions are skipped
	// (they do not abort the request because primary plans are already
	// available).
	//
	// Cross-model fallback is now default-deny. It only activates when the
	// merged route policy explicitly allows it.
	if !primaryPolicy.AllowFallback {
		observe.LogStep(rc, "<==", "跨模型 fallback 规划", "skip", map[string]any{
			"allow_fallback":         false,
			"fallback_policy_source": rc.FallbackPolicy,
		})
		return plans, nil
	}
	if rt.maxFallbackDepth > 0 {
		// In anonymized mode, lock the fallback chain to the primary's
		// provider. We pick the primary's first plan as the canonical
		// provider — fallback plans whose ProviderID differs are
		// dropped before being appended. See task #9 / disclosure docs.
		var primaryProviderID string
		if !rt.crossProviderFallbackAllowed && len(plans) > 0 {
			primaryProviderID = plans[0].ProviderID
		}
		visited := map[string]bool{primaryModel: true}
		current := primaryModel
		for depth := 0; depth < rt.maxFallbackDepth; depth++ {
			fromModel := current
			next := catalog.GetFallbackModel(current)
			if next == "" {
				break
			}
			if catalog != nil {
				if aliasTarget, ok := catalog.ResolveAlias(next); ok && aliasTarget != "" {
					next = aliasTarget
				}
			}
			if visited[next] {
				break
			}
			visited[next] = true
			current = next
			observe.LogStep(rc, "<==", "追加 fallback 模型计划", "pass", map[string]any{
				"from_model":    fromModel,
				"to_model":      next,
				"depth":         depth + 1,
				"provider_hint": providerHint,
			})

			// Authorisation: the original auth check ran against rc.Model.
			// Fallback to a model the key isn't allowed to use would bypass
			// the user's policy, so skip it.
			if rc.Meta != nil && !rc.Meta.IsModelAllowed(next) {
				observe.LogStep(rc, "<==", "fallback 模型权限检查", "reject", map[string]any{
					"fallback_model": next,
					"decision":       "model_not_allowed",
				})
				continue
			}

			fallbackPlans, fbErr := p.buildPlansForModel(rt, ctx, rc, catalog, keyPool, next, providerHint, true, idxCache, false)
			if fbErr != nil {
				// Skip this fallback model and continue walking the chain.
				// Common reasons: model not in catalog, all keys cooling,
				// CB open. The next link may still be healthy.
				continue
			}
			if primaryProviderID != "" {
				// Anonymized mode: filter to plans matching the primary
				// provider. Drop the rest so the customer never sees a
				// response style change between attempts.
				filtered := fallbackPlans[:0]
				for _, fp := range fallbackPlans {
					if fp.ProviderID == primaryProviderID {
						filtered = append(filtered, fp)
					}
				}
				if len(filtered) == 0 {
					observe.LogStep(rc, "<==", "fallback 跨厂商过滤", "skip", map[string]any{
						"fallback_model":   next,
						"primary_provider": primaryProviderID,
						"reason":           "no_same_provider_route",
						"anonymized_mode":  true,
					})
					continue
				}
				fallbackPlans = filtered
			}
			plans = append(plans, fallbackPlans...)
		}
	}

	return plans, nil
}

// buildPlansForModel runs the standard filter → select → key-pair pipeline
// for one logical model. Used for both primary and fallback model expansion.
// When isFallback is true, every produced plan is tagged so the executor
// can attribute success to the fallback model.
// buildPlansForModel plans the attempts for one logical model. When the only
// thing blocking every candidate is 429 key cooling it plans again with
// cooling ignored and sends the request anyway: cooling exists to steer
// traffic to a sibling key, so once no non-cooling candidate is left a local
// rejection only turns "the upstream may accept now" into a guaranteed
// failure. The upstream then decides — 200 if its window has reset, its own
// 429 if not. Every other filter (breaker, auth health, whitelist, unusable
// key) still applies on the second pass.
func (p *DefaultPlanner) buildPlansForModel(rt *plannerRuntime, ctx context.Context, rc *model.RequestContext, catalog *model.ModelCatalog, keyPool *model.KeyPool, logicalModel string, providerHint string, isFallback bool, idxCache bindingIndexCache, productRouteBypassedByAffinity bool) ([]model.AttemptPlan, error) {
	plans, err := p.buildPlansForModelOpts(rt, ctx, rc, catalog, keyPool, logicalModel, providerHint, isFallback, idxCache, productRouteBypassedByAffinity, false)
	var pe *PlannerError
	if err == nil || !errors.As(err, &pe) || pe.Reason != ReasonAllKeysCooling {
		return plans, err
	}
	openPlans, openErr := p.buildPlansForModelOpts(rt, ctx, rc, catalog, keyPool, logicalModel, providerHint, isFallback, idxCache, productRouteBypassedByAffinity, true)
	if openErr != nil {
		return nil, openErr
	}
	observe.LogStep(rc, "==>", "冷却放行", "pass", map[string]any{
		"logical_model":         logicalModel,
		"plans":                 len(openPlans),
		"cooling_remaining_sec": pe.Attrs["retry_after_sec"],
	})
	return openPlans, nil
}

func (p *DefaultPlanner) buildPlansForModelOpts(rt *plannerRuntime, ctx context.Context, rc *model.RequestContext, catalog *model.ModelCatalog, keyPool *model.KeyPool, logicalModel string, providerHint string, isFallback bool, idxCache bindingIndexCache, productRouteBypassedByAffinity bool, ignoreCooling bool) ([]model.AttemptPlan, error) {
	var routes []model.ModelRoute
	if catalog != nil {
		routes = catalog.Resolve(logicalModel)
	}
	if isDedicatedRequest(rc) {
		return p.buildDedicatedPlanForModel(ctx, rc, routes, logicalModel, isFallback, idxCache)
	}
	if len(routes) == 0 {
		return nil, &PlannerError{Reason: ReasonModelNotFound, Model: logicalModel}
	}
	if providerHint != "" {
		routes = filterRoutesByProvider(routes, providerHint)
		if len(routes) == 0 {
			return nil, &PlannerError{
				Reason: ReasonAllFiltered,
				Model:  logicalModel,
				Attrs: map[string]any{
					"provider_hint": providerHint,
					"filter":        "provider_prefix",
				},
			}
		}
	}
	// G2 normal-lane fail-closed: drop providers whose isolation contract
	// forbids product/model-route traffic (dedicated_only / internal) or whose
	// owner_scope.product_id does not match the request product context. Run
	// before product-route resolution and capability filters so an isolation
	// breach is reported as provider_scope_violation rather than masquerading
	// as a downstream capability/compliance miss. Legacy providers (missing
	// isolation fields → product_route default via G1) pass through unchanged.
	if filteredByScope, isolationDropped := p.filterRoutesByProviderScope(routes, rc); isolationDropped > 0 {
		if len(filteredByScope) == 0 {
			return nil, &PlannerError{
				Reason: ReasonProviderScopeViolation,
				Model:  logicalModel,
				Attrs: map[string]any{
					"filter":            "provider_scope",
					"isolation_dropped": isolationDropped,
				},
			}
		}
		routes = filteredByScope
	}

	if productRouteBypassedByAffinity {
		productID := ""
		requestedModel := logicalModel
		if rc != nil {
			productID = rc.ProductID
			requestedModel = rc.Model
			if requestedModel == "" {
				requestedModel = logicalModel
			}
		}
		decision := ProductRouteDecision{
			Mode:                ProductRouteModeShadow,
			ProductID:           productID,
			ResolvedModel:       logicalModel,
			RequestedModel:      requestedModel,
			DecisionReason:      ProductRouteBypassedBySessionAffinity,
			CurrentProviders:    routeProviderIDs(routes),
			ChosenVsCurrentDiff: productRouteDiff(nil, routes),
		}
		if !ignoreCooling { // the cooling fail-open re-plan must not double-audit
			p.emitProductRouteDecision(ctx, decision)
		}
	} else {
		decision := NewProductRouteResolver(p.ProductRouteIndex()).Resolve(rc, logicalModel, routes)
		decision = ApplyProductRouteEnforceGate(decision, p.productRouteEnforceEnabled.Load())
		if !ignoreCooling {
			p.emitProductRouteDecision(ctx, decision)
		}
		if decision.Mode == ProductRouteModeEnforce {
			if decision.Error != nil {
				return nil, productRoutePlannerError(logicalModel, decision)
			}
			routes = applyProductRouteOverlay(routes, decision)
			if len(routes) == 0 {
				decision.Error = &ProductRouteError{Code: ProductRouteRouteConfigIntersectionEmpty, Message: "route_graph overlay removed all routes"}
				return nil, productRoutePlannerError(logicalModel, decision)
			}
		}
	}

	resolved := p.resolveRoutePolicyForModel(rt, rc, catalog, logicalModel)
	if len(resolved.PreferredProviders) > 0 {
		routes = orderRoutesByProviderPreference(routes, resolved.PreferredProviders)
	}

	selector := p.modelSelector
	if strategySelector := p.strategies.Resolve(resolved.Strategy, p.modelSelector); strategySelector != nil {
		selector = strategySelector
	} else {
		resolved.Strategy = canonicalRoutingStrategy(selector.Name())
		resolved.RoutingReason = "planner_default"
	}
	// Only the primary call writes routing metadata onto rc; fallback
	// expansion shouldn't overwrite it.
	if !isFallback {
		rc.RoutingStrategy = resolved.Strategy
		rc.RoutingReason = resolved.RoutingReason
		if rc.RoutingStrategy == "" {
			rc.RoutingStrategy = canonicalRoutingStrategy(selector.Name())
		}
	}

	// Apply route-level filters (TagFilter, ScopedHealthFilter checks pm+pe scopes).
	filters := p.filters
	if requestFilter := NewRequestPolicyFilter(rc, resolved); requestFilter != nil {
		// Protocol compatibility is a protocol_binding fact, not provider_id
		// static data. Parameter semantics are enforced after binding resolve.
		requestFilter.SetInboundProtocolCheckDefer(p.providerHasProtocolBindings)
		filters = append([]CandidateFilter{requestFilter}, filters...)
	}
	if p.enableTagFilter {
		filters = append([]CandidateFilter{NewTagFilter(rc.Tags)}, filters...)
	}
	filtered := routes
	var lastFilterName string
	var lastFilterReason FilterReason
	var lastFilterAttrs map[string]any
	for _, f := range filters {
		prev := len(filtered)
		filtered = f.Filter(filtered)
		if len(filtered) == 0 && prev > 0 {
			lastFilterName = f.Name()
			if rf, ok := f.(*RequestPolicyFilter); ok {
				lastFilterReason = rf.FailureReason()
				lastFilterAttrs = rf.FailureAttrs()
			}
			break
		}
	}
	if len(filtered) == 0 {
		if lastFilterReason == "" {
			lastFilterReason = plannerReasonFromFilter(lastFilterName)
		}
		return nil, &PlannerError{
			Reason:     lastFilterReason,
			Model:      logicalModel,
			FilteredBy: lastFilterName,
			Attrs:      lastFilterAttrs,
		}
	}
	var contextErr *model.APIError
	filtered, contextErr = filterRoutesByContextCapacity(rc, logicalModel, filtered)
	if contextErr != nil {
		return nil, contextErr
	}
	filtered = p.preferProtocolNativeRoutes(filtered, rc, logicalModel, idxCache)

	// Build attempt plans: for each provider, pair with best available key.
	var plans []model.AttemptPlan
	used := make(map[string]bool)
	var lastKeyRejectedReason FilterReason
	// lastRejectionEvidence carries per-cause diagnostic attrs from the
	// last key that got rejected. Populated for CB skip so dispatch can
	// surface why the CB tripped (upstream status / err / class) instead
	// of just "key_route_cb_open". Merged into PlannerError.Attrs below.
	var lastRejectionEvidence map[string]any
	// When every candidate key is cooling, expose the earliest recovery
	// window to dispatch so Retry-After matches real Redis/local state.
	// Zero means no usable cooling evidence was available.
	soonestCoolingRemainingSec := 0
	var lastBindingReject map[string]any
	bindingRejectCount := 0
	// Audit #106: differentiate "no keys configured" from "keys existed
	// but all got rejected" (cooling / CB Open). Without this distinction
	// the empty-keypool case collapsed to ReasonAllFiltered, which made
	// operators chase phantom filter issues instead of seeing "you
	// forgot to add an upstream API key to this provider".
	totalKeysAcrossRoutes := 0

	for len(filtered) > 0 {
		route := selector.Select(ctx, filtered)
		if route == nil {
			break
		}
		outboundSpec, bindingAuthScheme, capDecision, bindingErr := p.resolveProtocolBindingForRoute(rc, *route, logicalModel, idxCache)
		if bindingErr != nil {
			bindingRejectCount++
			lastBindingReject = map[string]any{
				"evidence_source":  "protocol_binding",
				"reject_stage":     "binding_resolver",
				"provider_id":      route.ProviderID,
				"binding_error":    bindingErr.Error(),
				"inbound_protocol": rc.InboundProtocol,
				"capability":       rc.Capability,
				"request_contract": rc.RequestContract,
			}
			var bindingResolutionErr *BindingResolutionError
			if errors.As(bindingErr, &bindingResolutionErr) {
				lastBindingReject["candidate_bindings"] = BindingCandidateNamesFromRejects(bindingResolutionErr.Summary.BindingReasons)
				lastBindingReject["reject_reasons"] = bindingResolutionErr.Summary.BindingReasons
				lastBindingReject["binding_reason_counts"] = bindingResolutionErr.Summary.ReasonCounts
				if shouldExposeBindingMissingCapability(rc.Capability, bindingResolutionErr.Summary) {
					lastBindingReject["missing_capability"] = rc.Capability
				}
			}
			filtered = removeRoute(filtered, *route)
			continue
		}
		// Binding-aware admission ENFORCE. The resolved binding's capability
		// contract is authoritative for request semantics.
		if capDecision.Decision == CapabilityDecisionReject {
			bindingRejectCount++
			lastBindingReject = map[string]any{
				"evidence_source":    "binding_capability",
				"reject_stage":       "binding_admission",
				"provider_id":        route.ProviderID,
				"reject_source":      capDecision.Reason,
				"binding_name":       capDecision.BindingName,
				"missing_capability": bindingCapabilityMissing(capDecision, rc.Capability),
				"missing_feature":    capDecision.MissingFeature,
				"missing_param":      capDecision.MissingParam,
				"invalid_param":      capDecision.InvalidParam,
				"invalid_value":      capDecision.InvalidValue,
				"inbound_protocol":   rc.InboundProtocol,
				"capability":         rc.Capability,
				"request_contract":   rc.RequestContract,
			}
			filtered = removeRoute(filtered, *route)
			continue
		}
		protocolTrace, protocolErr := p.enforceProtocolStrategyForRoute(rc, *route, outboundSpec, nil)
		if protocolErr != nil {
			bindingRejectCount++
			lastBindingReject = protocolStrategyRejectAttrs(*route, protocolTrace, protocolErr, outboundSpec)
			filtered = removeRoute(filtered, *route)
			continue
		}
		providerInfo, _ := p.ProviderSnapshot().Get(route.ProviderID)
		keys, poolStrategy := keyPool.GetKeysWithStrategy(route.ProviderID, logicalModel)
		totalKeysAcrossRoutes += len(keys)
		var remaining []model.PoolKey
		for _, k := range keys {
			// IsEnabled (admin-intent) check FIRST — admin gating dominates
			// everything else. Skipping here ensures CB / cooling /
			// auth_degraded state stays scoped to upstream behaviour and
			// never gets polluted by "the gateway shouldn't have tried
			// in the first place" decisions (admin-disabled key,
			// decrypt_failed key, auth_degraded runtime marker).
			//
			// Why IsEnabled, not IsUsable: empty Plaintext on an
			// admin-enabled key is a transient race (KMS reload in
			// flight). Most unit tests construct PoolKey without
			// Plaintext on purpose to exercise routing logic without
			// real crypto. The executor has its own safety net
			// (plan.APIKey=="" early-return) that catches the prod
			// race without breaking tests.
			//
			// Incident 2026-05-25: CB got stuck Open for hours because
			// a decrypt-failed key was dispatched anyway. The fix is
			// admin-status filtering here + executor safety net —
			// CB never receives empty-Authorization 401s as evidence.
			if !(&k).IsEnabled() {
				lastKeyRejectedReason = ReasonKeyUnusable
				lastRejectionEvidence = map[string]any{
					"evidence_source": "key_unusable",
					"key_id":          k.ID,
					"key_alias":       k.Alias,
					"unusable_reason": (&k).UnusableReason(),
					"key_status":      k.Status,
				}
				continue
			}
			// Per-key model whitelist — checked BEFORE cooling/CB so
			// the failure reason reflects "this key isn't licensed
			// for this model" rather than masking it behind a
			// transient health state. Incident 2026-05-20: kimi-only
			// key was being assigned to claude-haiku traffic because
			// this layer didn't exist.
			if !(&k).IsModelAllowed(logicalModel) {
				lastKeyRejectedReason = ReasonKeyModelNotAllowed
				continue
			}
			if !ignoreCooling && p.coolingChecker != nil && p.coolingChecker.IsKeyCooling(k.ID) {
				lastKeyRejectedReason = ReasonAllKeysCooling
				if ev, ok := p.coolingChecker.(KeyCoolingEvidenceProvider); ok {
					if attrs := ev.KeyCoolingEvidence(k.ID); len(attrs) > 0 {
						lastRejectionEvidence = attrs
						if remaining, ok := positiveIntAttr(attrs["cooling_remaining_sec"]); ok &&
							(soonestCoolingRemainingSec == 0 || remaining < soonestCoolingRemainingSec) {
							soonestCoolingRemainingSec = remaining
						}
					}
				}
				continue
			}
			if p.scopedHealthChecker != nil && !p.scopedHealthChecker.IsKeyHealthy(*route, k) {
				lastKeyRejectedReason = ReasonKeyRouteCBOpen
				if ev, ok := p.scopedHealthChecker.(ScopedHealthEvidenceProvider); ok {
					if attrs := ev.KeyHealthEvidence(*route, k); len(attrs) > 0 {
						lastRejectionEvidence = attrs
					}
				}
				continue
			}
			// PR-22BA 2026-05-22: runtime auth_degraded filter. When
			// internal/runtime/auth_health has marked this PoolKey dead
			// (upstream 401/403 burst), skip it across all gateway
			// instances via the shared Redis snapshot. Distinct reason
			// code from CB / cooling so dispatch can emit a precise
			// fail_code on full-exhaustion.
			if p.authHealthChecker != nil && p.authHealthChecker.IsDegraded(k.ID) {
				lastKeyRejectedReason = ReasonKeyAuthDegraded
				if ev, ok := p.authHealthChecker.(AuthHealthEvidenceProvider); ok {
					if attrs := ev.AuthHealthEvidence(k.ID); len(attrs) > 0 {
						lastRejectionEvidence = attrs
					}
				}
				continue
			}
			remaining = append(remaining, k)
		}

		// Resolve key selector per pool: KeyPoolConfig.Strategy → registry →
		// fall back to planner-default keySelector when empty/unknown.
		keySelector := p.keySelector
		if p.keyStrategies != nil {
			keySelector = p.keyStrategies.Resolve(poolStrategy, p.keySelector)
		}

		for len(remaining) > 0 {
			selected := keySelector.Select(ctx, remaining)
			if selected == nil {
				break
			}

			comboKey := attemptPlanKey(*route, *selected)
			if !used[comboKey] {
				used[comboKey] = true
				attemptOutboundSpec := outboundSpecWithRouteParamPolicy(outboundSpec, route.RequestParamPolicy)
				plan := model.AttemptPlan{
					ProviderID:            route.ProviderID,
					KeyID:                 selected.ID,
					KeyAlias:              selected.Alias,
					ProviderAccountRef:    providerAccountRefForAttempt(providerInfo, *selected),
					BaseURL:               route.BaseURL,
					APIKey:                selected.Plaintext,
					LogicalModel:          logicalModel,
					UpstreamModel:         route.UpstreamName,
					OutboundSpec:          attemptOutboundSpec,
					ProtocolStrategyTrace: protocolTrace,
					ResponsesMode:         responsesModeForOutboundSpec(attemptOutboundSpec),
					AuthType:              bindingAuthScheme,
					MaxOutput:             route.MaxOutput,
					ContextWindow:         route.ContextWindow,
					Priority:              route.Priority,
					RPMLimit:              selected.RPMLimit,
					TPMLimit:              selected.TPMLimit,
					APIVersion:            route.APIVersion,
					AnthropicBeta:         route.AnthropicBeta,
					// BUG-5: client-requested anthropic-beta lifted from the
					// inbound request header (decoder_anthropic.go stashed it
					// on rc.VendorExtras). The adapter unions it with the
					// platform-forced AnthropicBeta above. Empty for any
					// cross-protocol attempt (only the Anthropic decoder
					// populates this key).
					ClientAnthropicBeta: rc.VendorExtras["client_anthropic_beta"],
					// AdapterOverride deleted entirely. Bundle selection is
					// determined by OutboundSpec.
					IsFallback: isFallback,
				}
				plans = append(plans, plan)
			}

			var next []model.PoolKey
			for _, k := range remaining {
				if k.ID != selected.ID {
					next = append(next, k)
				}
			}
			remaining = next
		}

		filtered = removeRoute(filtered, *route)
	}

	if len(plans) == 0 {
		reason := lastKeyRejectedReason
		if reason == "" {
			// Audit #106: distinguish "keypool was empty for every route"
			// (admin forgot to add upstream keys) from "all candidate keys
			// got filtered" (CB / cooling). Both legitimately produce 0
			// plans; the diagnostic story is completely different.
			if bindingRejectCount > 0 {
				reason = ReasonProtocolNotSupported
			} else if totalKeysAcrossRoutes == 0 {
				reason = ReasonNoKeys
			} else {
				reason = ReasonAllFiltered
			}
		}
		// Always attach diagnostic Attrs — incident 2026-05-20 surfaced
		// that this bottom path returned a bare PlannerError, so the
		// emitted decision event had filtered_by="" + no counters, and
		// operators couldn't tell whether "all_candidates_filtered" meant
		// CB / cooling / whitelist / something else. requested_model is
		// the key field for the ReasonKeyModelNotAllowed case (dispatch
		// uses it to build the error message).
		attrs := map[string]any{
			"requested_model":          logicalModel,
			"total_keys_across_routes": totalKeysAcrossRoutes,
			"last_key_rejected_reason": string(lastKeyRejectedReason),
		}
		for k, v := range lastRejectionEvidence {
			attrs[k] = v
		}
		for k, v := range lastBindingReject {
			attrs[k] = v
		}
		if reason == ReasonAllKeysCooling && soonestCoolingRemainingSec > 0 {
			attrs["retry_after_sec"] = soonestCoolingRemainingSec
		}
		return nil, &PlannerError{Reason: reason, Model: logicalModel, Attrs: attrs}
	}
	// 2026-05-25 observability: emit which candidates the planner picked for
	// this logical model. Two reports today (codex 503 + 缓存命中测试报告)
	// both started from "why was this model unavailable / cache hint not
	// honored". Without a candidate-list log, ops had to infer the catalog
	// state from the catalog hash + reject reason. With this, one grep on
	// request_id shows the full set: provider:key:upstream_model trio for
	// every plan the planner returned, plus how many keys the catalog
	// considered before filtering.
	// 2026-05-26: hot-path slog.Debug 关闭(每请求 planner 触发,生产无价值)。
	// if rc != nil && len(plans) > 0 {
	// 	candidates := make([]string, 0, len(plans))
	// 	for i := range plans {
	// 		candidates = append(candidates, plans[i].ProviderID+":"+plans[i].KeyID+":"+plans[i].UpstreamModel)
	// 	}
	// 	slog.Debug("planner candidates selected",
	// 		"request_id", rc.RequestID,
	// 		"client_request_id", rc.ClientRequestID,
	// 		"requested_model", logicalModel,
	// 		"candidate_count", len(plans),
	// 		"candidates", candidates,
	// 		"total_keys_across_routes", totalKeysAcrossRoutes,
	// 		"is_fallback", isFallback,
	// 	)
	// }
	return plans, nil
}

func isDedicatedRequest(rc *model.RequestContext) bool {
	return rc != nil && rc.Meta != nil && rc.Meta.DedicatedUpstream != nil
}

func (p *DefaultPlanner) buildDedicatedPlanForModel(ctx context.Context, rc *model.RequestContext, routes []model.ModelRoute, logicalModel string, isFallback bool, idxCache bindingIndexCache) ([]model.AttemptPlan, error) {
	cred := rc.Meta.DedicatedUpstream
	attrs := map[string]any{
		"credential_source": model.CredentialSourceDedicatedUpstream,
		"fallback_to_pool":  false,
	}
	if cred != nil {
		attrs["upstream_key_id"] = cred.UpstreamKeyID
	}
	if !dedicatedModelAllowed(rc, logicalModel) {
		attrs["decision"] = "model_not_allowed"
		attrs["allowed_model_count"] = len(rc.Meta.AllowedModels)
		return nil, &PlannerError{Reason: ReasonModelNotAllowed, Model: logicalModel, Attrs: attrs}
	}
	if err := cred.Validate(time.Now()); err != nil {
		attrs["credential_error"] = err.Error()
		return nil, &PlannerError{Reason: ReasonDedicatedCredentialUnavailable, Model: logicalModel, Attrs: attrs}
	}
	endpoint, ok := cred.EndpointForClientProtocol(rc.InboundProtocol)
	if !ok {
		attrs["credential_error"] = "endpoint_not_found"
		attrs["client_protocol"] = rc.InboundProtocol
		return nil, &PlannerError{Reason: ReasonDedicatedEndpointMissing, Model: logicalModel, Attrs: attrs}
	}
	attrs["dedicated_provider_id"] = endpoint.ProviderID
	attrs["client_protocol"] = endpoint.ClientProtocol
	attrs["protocol_strategy"] = endpoint.ProtocolStrategy
	snap := p.ProviderSnapshot()
	info, ok := snap.Get(endpoint.ProviderID)
	if !ok {
		attrs["credential_error"] = "provider_not_found"
		return nil, &PlannerError{Reason: ReasonDedicatedCredentialUnavailable, Model: logicalModel, Attrs: attrs}
	}
	if info.Status != "" && info.Status != "active" {
		attrs["credential_error"] = "provider_inactive"
		attrs["provider_status"] = info.Status
		return nil, &PlannerError{Reason: ReasonDedicatedCredentialUnavailable, Model: logicalModel, Attrs: attrs}
	}
	// G2 dedicated-lane fail-closed: the resolved target provider must be a
	// genuine dedicated provider on BOTH axes — (1) its isolation contract
	// permits the dedicated_route kind under a dedicated visibility, and (2) it
	// is backed by credential_source == dedicated_upstream. A dedicated request
	// must never borrow a keypool-backed or product-route provider. Reported as
	// credential_mode_mismatch (ADR-0001/0003).
	if !providerAllowsDedicatedRoute(info) {
		attrs["credential_error"] = string(ReasonCredentialModeMismatch)
		attrs["isolation_reason"] = "provider_not_dedicated_route_kind"
		attrs["provider_visibility"] = info.Visibility
		attrs["allowed_route_kinds"] = info.AllowedRouteKinds
		return nil, &PlannerError{Reason: ReasonCredentialModeMismatch, Model: logicalModel, Attrs: attrs}
	}
	if !providerCredentialSourceIsDedicated(info) {
		attrs["credential_error"] = string(ReasonCredentialModeMismatch)
		attrs["isolation_reason"] = "credential_source_not_dedicated_upstream"
		attrs["provider_credential_source"] = info.CredentialSource
		return nil, &PlannerError{Reason: ReasonCredentialModeMismatch, Model: logicalModel, Attrs: attrs}
	}
	route := dedicatedRouteForEndpoint(routes, endpoint.ProviderID)
	route.ProviderID = endpoint.ProviderID
	if route.UpstreamName == "" {
		route.UpstreamName = dedicatedClientModel(rc, logicalModel)
	}
	baseURL := strings.TrimSpace(info.BaseURL)
	if baseURL == "" {
		baseURL = strings.TrimSpace(route.BaseURL)
	}
	if baseURL == "" {
		attrs["credential_error"] = "provider_base_url_missing"
		return nil, &PlannerError{Reason: ReasonDedicatedCredentialUnavailable, Model: logicalModel, Attrs: attrs}
	}
	route.BaseURL = baseURL
	contextRoutes, contextErr := filterRoutesByContextCapacity(rc, logicalModel, []model.ModelRoute{route})
	if contextErr != nil {
		return nil, contextErr
	}
	route = contextRoutes[0]

	if rc != nil && !isFallback {
		rc.RoutingStrategy = model.CredentialSourceDedicatedUpstream
		rc.RoutingReason = model.CredentialSourceDedicatedUpstream
	}

	outboundSpec, bindingAuthScheme, capDecision, bindingErr := p.resolveProtocolBindingWithStrategy(rc, endpoint.ProviderID, logicalModel, endpoint.ProtocolStrategy, idxCache)
	if bindingErr != nil {
		attrs["credential_error"] = "protocol_binding_rejected"
		attrs["binding_error"] = bindingErr.Error()
		if errors.Is(bindingErr, errPassthroughOnlyNativeEndpointMissing) {
			attrs["credential_error"] = "native_endpoint_missing"
			return nil, &PlannerError{Reason: ReasonDedicatedEndpointMissing, Model: logicalModel, Attrs: attrs}
		}
		return nil, &PlannerError{Reason: ReasonDedicatedCredentialUnavailable, Model: logicalModel, Attrs: attrs}
	}
	if capDecision.Decision == CapabilityDecisionReject {
		attrs["credential_error"] = "binding_capability_rejected"
		attrs["reject_source"] = capDecision.Reason
		attrs["binding_name"] = capDecision.BindingName
		return nil, &PlannerError{Reason: ReasonDedicatedCredentialUnavailable, Model: logicalModel, Attrs: attrs}
	}
	attemptOutboundSpec := outboundSpecWithRouteParamPolicy(outboundSpec, route.RequestParamPolicy)
	protocolTrace, protocolErr := p.enforceProtocolStrategyForRoute(rc, route, attemptOutboundSpec, &endpoint)
	if protocolErr != nil {
		attrs["credential_error"] = "protocol_strategy_rejected"
		attrs["reason_code"] = protocolTrace.ReasonCode
		attrs["bridge"] = protocolTrace.Bridge
		attrs["bridge_lossy_tier"] = protocolTrace.BridgeLossyTier
		attrs["effective_max_allowed_loss"] = protocolTrace.EffectiveMaxAllowedLoss
		return nil, &PlannerError{Reason: ReasonDedicatedCredentialUnavailable, Model: logicalModel, Attrs: attrs}
	}
	plan := model.AttemptPlan{
		ProviderID:             endpoint.ProviderID,
		KeyID:                  cred.UpstreamKeyID,
		ProviderAccountRef:     cred.ProviderAccountRef,
		BaseURL:                route.BaseURL,
		LogicalModel:           logicalModel,
		UpstreamModel:          route.UpstreamName,
		OutboundSpec:           attemptOutboundSpec,
		ProtocolStrategyTrace:  protocolTrace,
		ResponsesMode:          responsesModeForOutboundSpec(attemptOutboundSpec),
		AuthType:               bindingAuthScheme,
		CredentialSource:       model.CredentialSourceDedicatedUpstream,
		DedicatedProviderID:    endpoint.ProviderID,
		DedicatedUpstreamKeyID: cred.UpstreamKeyID,
		DedicatedUpstream:      cred.Clone(),
		SkipQuota:              true,
		SkipProviderRateLimit:  true,
		MaxOutput:              route.MaxOutput,
		ContextWindow:          route.ContextWindow,
		Priority:               route.Priority,
		APIVersion:             route.APIVersion,
		AnthropicBeta:          route.AnthropicBeta,
		ClientAnthropicBeta:    rc.VendorExtras["client_anthropic_beta"],
		IsFallback:             isFallback,
	}
	return []model.AttemptPlan{plan}, nil
}

// filterRoutesByContextCapacity applies the hot-published context window to
// each concrete provider route. A request is admitted when at least one
// eligible route can hold its estimated input plus the client-requested output
// ceiling. Routes without metadata remain temporarily eligible during catalog
// backfill, but the missing fact is recorded on the request trace.
func filterRoutesByContextCapacity(rc *model.RequestContext, logicalModel string, routes []model.ModelRoute) ([]model.ModelRoute, *model.APIError) {
	if rc == nil || rc.EstimatedInputTokens <= 0 || len(routes) == 0 {
		return routes, nil
	}
	outputBudget := rc.EstimatedOutputBudget
	if outputBudget < 0 {
		outputBudget = 0
	}
	required := saturatingTokenSum(rc.EstimatedInputTokens, outputBudget)
	survivors := make([]model.ModelRoute, 0, len(routes))
	missingCount := 0
	rejectedCount := 0
	maxKnownWindow := 0
	for _, route := range routes {
		if route.ContextWindow <= 0 {
			missingCount++
			survivors = append(survivors, route)
			continue
		}
		if route.ContextWindow > maxKnownWindow {
			maxKnownWindow = route.ContextWindow
		}
		if required > route.ContextWindow {
			rejectedCount++
			continue
		}
		survivors = append(survivors, route)
	}

	if missingCount > 0 {
		observe.RecordDecision(rc, "routing", "model_context_metadata", "pass", "detail", model.EventPriorityNormal, map[string]any{
			"decision_basis":          "missing_metadata_fail_open",
			"logical_model":           logicalModel,
			"missing_route_count":     missingCount,
			"candidate_route_count":   len(routes),
			"estimated_input_tokens":  rc.EstimatedInputTokens,
			"estimated_output_budget": outputBudget,
		})
	}
	if rejectedCount > 0 {
		decision := "pass"
		priority := model.EventPriorityNormal
		if len(survivors) == 0 {
			decision = "reject"
			priority = model.EventPriorityCritical
		}
		observe.RecordDecision(rc, "routing", "provider_context_capacity", decision, "detail", priority, map[string]any{
			"logical_model":           logicalModel,
			"estimated_input_tokens":  rc.EstimatedInputTokens,
			"estimated_output_budget": outputBudget,
			"required_context_tokens": required,
			"max_context_window":      maxKnownWindow,
			"rejected_route_count":    rejectedCount,
			"surviving_route_count":   len(survivors),
		})
	}
	if len(survivors) > 0 || rejectedCount == 0 {
		return survivors, nil
	}

	param := "messages"
	if rc.EstimatedInputTokens <= maxKnownWindow && outputBudget > 0 {
		param = "max_tokens"
	}
	return nil, &model.APIError{
		HTTPStatus: 400,
		Type:       "invalid_request_error",
		Code:       "context_length_exceeded",
		Message: fmt.Sprintf(
			"estimated input tokens (%d) plus requested output tokens (%d) exceed the available context window (%d) for %q",
			rc.EstimatedInputTokens, outputBudget, maxKnownWindow, logicalModel,
		),
		Param: param,
		Metadata: map[string]any{
			"estimated_input_tokens":  rc.EstimatedInputTokens,
			"estimated_output_tokens": outputBudget,
			"context_window":          maxKnownWindow,
		},
	}
}

func saturatingTokenSum(a, b int) int {
	maxInt := int(^uint(0) >> 1)
	if b > maxInt-a {
		return maxInt
	}
	return a + b
}

func providerAccountRefForAttempt(info configsync.ProviderInfo, key model.PoolKey) string {
	ref := key.ProviderAccountRef
	if info.CredentialSource == model.CredentialSourceProviderEntitlement {
		ref = info.ProviderAccountRef
		if ref != "" && (ref == info.ID || ref == info.BaseURL) {
			return ""
		}
	} else if ref != "" && (ref == key.ID || model.ProviderAccountRefMatchesSecret(ref, key.Plaintext)) {
		return ""
	}
	if !model.IsValidProviderAccountRef(ref) {
		return ""
	}
	return ref
}

func dedicatedModelAllowed(rc *model.RequestContext, logicalModel string) bool {
	if rc == nil || rc.Meta == nil || len(rc.Meta.AllowedModels) == 0 {
		return true
	}
	return rc.Meta.IsModelAllowed(dedicatedClientModel(rc, logicalModel))
}

func dedicatedClientModel(rc *model.RequestContext, logicalModel string) string {
	if rc != nil && rc.Model != "" {
		return rc.Model
	}
	return logicalModel
}

func dedicatedRouteForEndpoint(routes []model.ModelRoute, providerID string) model.ModelRoute {
	for _, route := range routes {
		if route.ProviderID == providerID {
			return route
		}
	}
	return model.ModelRoute{}
}

func shouldExposeBindingMissingCapability(capability string, summary ProviderBindingRejectSummary) bool {
	if capability == "" {
		return false
	}
	if capability == bindingspec.CapabilityCountTokens {
		return true
	}
	return summary.ReasonCounts["capability_not_supported"] > 0
}

func bindingCapabilityMissing(decision BindingCapabilityDecision, fallback string) string {
	switch {
	case decision.MissingFeature != "":
		return decision.MissingFeature
	case decision.MissingParam != "":
		return decision.MissingParam
	case decision.InvalidParam != "":
		return decision.InvalidParam
	case decision.InvalidCombination != "":
		return decision.InvalidCombination
	default:
		return fallback
	}
}

func (p *DefaultPlanner) resolveRoutePolicyForModel(rt *plannerRuntime, rc *model.RequestContext, catalog *model.ModelCatalog, logicalModel string) ResolvedRoutePolicy {
	resolved := ResolvedRoutePolicy{
		Strategy:             canonicalRoutingStrategy(p.modelSelector.Name()),
		RoutingReason:        "planner_default",
		FallbackPolicySource: "default_deny",
	}
	if rt == nil || rt.policyResolver == nil || rc == nil {
		return resolved
	}

	policyRC := *rc
	policyRC.Model = logicalModel
	return rt.policyResolver.Resolve(&policyRC, catalog, p.modelSelector.Name())
}

// plannerReasonFromFilter maps a filter name to a FilterReason for error diagnostics.
func plannerReasonFromFilter(filterName string) FilterReason {
	switch filterName {
	case "tag_filter":
		return ReasonTagNoMatch
	case "scoped_health_filter":
		return ReasonProviderModelCBOpen
	case "health_filter":
		return ReasonProviderModelCBOpen
	default:
		return ReasonAllFiltered
	}
}

// PR-22Z: client model names are required to be bare (validated at
// ingress). The legacy "openai/gpt-4o" provider_prefix resolution path
// has been removed — anything that reaches here without a '/' is a bare
// name and resolves via catalog direct/alias lookup only.
func resolveRequestedModel(catalog *model.ModelCatalog, requested string) (providerHint string, logicalModel string, resolution string) {
	logicalModel = requested
	resolution = "direct"
	if requested == "" {
		return "", "", resolution
	}
	if catalog != nil {
		if aliasTarget, ok := catalog.ResolveAlias(requested); ok && aliasTarget != "" {
			return "", aliasTarget, "alias"
		}
	}
	return "", requested, resolution
}

func filterRoutesByProvider(routes []model.ModelRoute, providerID string) []model.ModelRoute {
	if providerID == "" || len(routes) == 0 {
		return routes
	}
	filtered := make([]model.ModelRoute, 0, len(routes))
	for _, route := range routes {
		if route.ProviderID == providerID {
			filtered = append(filtered, route)
		}
	}
	return filtered
}

func removeRoute(routes []model.ModelRoute, route model.ModelRoute) []model.ModelRoute {
	var result []model.ModelRoute
	removed := false
	for _, r := range routes {
		if !removed && sameRoute(r, route) {
			removed = true
			continue
		}
		result = append(result, r)
	}
	return result
}

func sameRoute(a, b model.ModelRoute) bool {
	return a.ProviderID == b.ProviderID &&
		a.UpstreamName == b.UpstreamName &&
		a.BaseURL == b.BaseURL &&
		a.AuthType == b.AuthType &&
		a.APIVersion == b.APIVersion
}

func attemptPlanKey(route model.ModelRoute, key model.PoolKey) string {
	return route.ProviderID + "|" + route.BaseURL + "|" + route.UpstreamName + "|" +
		route.AuthType + "|" + route.APIVersion + "|" + key.ID
}

func positiveIntAttr(value any) (int, bool) {
	var n int64
	switch v := value.(type) {
	case int:
		n = int64(v)
	case int32:
		n = int64(v)
	case int64:
		n = v
	case float64:
		n = int64(v)
	default:
		return 0, false
	}
	if n <= 0 || uint64(n) > uint64(^uint(0)>>1) {
		return 0, false
	}
	return int(n), true
}

// filterPlansByAffinity returns the subset of plans matching the upstream
// (provider, key) recorded for a prior Responses turn. KeyID matches
// exactly when set on the affinity. task #103.
func filterPlansByAffinity(plans []model.AttemptPlan, aff SessionAffinity) []model.AttemptPlan {
	var out []model.AttemptPlan
	for _, plan := range plans {
		if plan.ProviderID != aff.ProviderID {
			continue
		}
		if aff.KeyID != "" && plan.KeyID != aff.KeyID {
			continue
		}
		out = append(out, plan)
	}
	return out
}

func (p *DefaultPlanner) emitProductRouteDecision(ctx context.Context, decision ProductRouteDecision) {
	if p == nil || p.productRouteAudit == nil {
		return
	}
	if decision.Mode == ProductRouteModeNone && decision.ProductID == "" && decision.DecisionReason != ProductRouteBypassedBySessionAffinity {
		return
	}
	p.productRouteAudit.Emit(ctx, DecisionAudit{ProductRoute: &decision})
}

func productRoutePlannerError(logicalModel string, decision ProductRouteDecision) *PlannerError {
	attrs := map[string]any{
		"product_id":           decision.ProductID,
		"assignment_id":        decision.AssignmentID,
		"assignment_mode":      decision.AssignmentMode,
		"target_type":          decision.TargetType,
		"target_id":            decision.TargetID,
		"decision_reason":      decision.DecisionReason,
		"policy_revision":      decision.PolicyRevision,
		"route_graph_revision": decision.RouteGraphRevision,
		"snapshot_epoch":       decision.SnapshotEpoch,
		"current_providers":    decision.CurrentProviders,
	}
	if decision.Error != nil {
		attrs["error_code"] = decision.Error.Code
		attrs["error_message"] = decision.Error.Message
	}
	return &PlannerError{
		Reason: ReasonProductRouteFailClosed,
		Model:  logicalModel,
		Attrs:  attrs,
	}
}

func applyProductRouteOverlay(routes []model.ModelRoute, decision ProductRouteDecision) []model.ModelRoute {
	candidates := append([]ProductRouteCandidate{}, decision.PrimaryCandidates...)
	if decision.AssignmentMode == configsync.ProductRouteAssignmentPrefer {
		candidates = append(candidates, decision.DefaultCandidates...)
	}
	if len(candidates) == 0 {
		return nil
	}
	routesByProvider := make(map[string][]model.ModelRoute, len(routes))
	for _, route := range routes {
		routesByProvider[route.ProviderID] = append(routesByProvider[route.ProviderID], route)
	}
	out := make([]model.ModelRoute, 0, len(routes))
	seenProviders := make(map[string]struct{}, len(candidates))
	for i, candidate := range candidates {
		if _, seen := seenProviders[candidate.ProviderID]; seen {
			continue
		}
		seenProviders[candidate.ProviderID] = struct{}{}
		for _, route := range routesByProvider[candidate.ProviderID] {
			route.Priority = i + 1
			if candidate.Weight > 0 {
				route.Weight = candidate.Weight
			}
			out = append(out, route)
		}
	}
	return out
}
