package routing

import (
	"fmt"
	"sort"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerprofile"
)

// ProtocolBinding is the gateway-local v2 provider binding contract. PR5.1
// keeps it independent of configsync.ProviderInfo; PR6 wires the same shape to
// the ProviderInfo JSON reader.
type ProtocolBinding struct {
	Name                   string
	Priority               int
	Accepts                []BindingAccept
	OutboundProtocol       string
	PathPrefix             string
	QueryTemplate          string
	AuthScheme             string
	TranslatorKey          string
	Bridge                 string
	CompatAPIType          string
	CapabilityProfiles     []string
	SupportedFeatures      []string
	UnsupportedFeatures    []string
	SupportedParams        []string
	UnsupportedParams      []string
	ParamConstraints       map[string][]string
	FeatureConstraints     map[string]string
	CombinationConstraints []capabilityprofile.CombinationConstraint
	RequestParamPolicy     map[string]capabilityprofile.RequestParamPolicy
	CompatibilityMode      *capabilityprofile.CompatibilityMode
	RequestFields          map[string]string
	ResponseFields         map[string]string
	RequestCorrelationMode string
	// LegacyOutboundProtocol mirrors configsync.ProtocolBinding's field: the
	// original vendor outbound protocol before G4 D2 load normalization.
	// Feeds adapter-bundle preservation (D1 second preference) and the
	// legacy_protocol event trace. Empty for pure payloads.
	LegacyOutboundProtocol string
}

type BindingAccept struct {
	Protocol        string
	Capabilities    []string
	RequestContract string
	Models          []string
}

type BindingIndex struct {
	ByName map[string]ProtocolBinding
	All    []ProtocolBinding
}

type BindingResolveInput struct {
	InboundProtocol string
	Capability      string
	RequestContract string
	LogicalModel    string
	DefaultBinding  string
	Policy          *BindingPolicy
}

type BindingPolicy struct {
	DeniedBindings           map[string]bool
	AllowedOutboundProtocols map[string]bool
	DeniedOutboundProtocols  map[string]bool
	PreferredBindings        map[string]int
	PreferredOutbound        map[string]int
	RequiredBridge           *string
}

type ResolvedBinding struct {
	Binding          ProtocolBinding
	ExplicitDefault  bool
	RejectReasons    map[string]string
	MultipleMatched  bool
	PolicyPreference int
}

type bindingCandidate struct {
	binding          ProtocolBinding
	explicitDefault  bool
	policyPreference int
	modelSpecific    int
	protocolCount    int
	capabilityCount  int
}

func BuildBindingIndex(bindings []ProtocolBinding) (*BindingIndex, error) {
	idx := &BindingIndex{
		ByName: make(map[string]ProtocolBinding, len(bindings)),
		All:    make([]ProtocolBinding, 0, len(bindings)),
	}
	for i, b := range bindings {
		if err := validateProtocolBinding(b); err != nil {
			return nil, fmt.Errorf("protocol_bindings[%d]: %w", i, err)
		}
		if _, dup := idx.ByName[b.Name]; dup {
			return nil, fmt.Errorf("protocol_bindings[%d].name duplicate: %s", i, b.Name)
		}
		idx.ByName[b.Name] = b
		idx.All = append(idx.All, b)
	}
	return idx, nil
}

func (idx *BindingIndex) Resolve(input BindingResolveInput) (ResolvedBinding, error) {
	candidates, rejectReasons := idx.resolveCandidates(input, false)
	if len(candidates) == 0 && input.DefaultBinding != "" {
		if _, ok := idx.ByName[input.DefaultBinding]; !ok {
			rejectReasons[input.DefaultBinding] = "default_binding_not_found"
		}
	}
	if len(candidates) == 0 {
		return ResolvedBinding{RejectReasons: rejectReasons}, fmt.Errorf("binding_not_available")
	}
	sortBindingCandidates(candidates)
	if len(candidates) > 1 && sameBindingRank(candidates[0], candidates[1]) {
		return ResolvedBinding{RejectReasons: rejectReasons}, fmt.Errorf("ambiguous_binding")
	}
	top := candidates[0]
	return ResolvedBinding{
		Binding:          top.binding,
		ExplicitDefault:  top.explicitDefault,
		RejectReasons:    rejectReasons,
		MultipleMatched:  len(candidates) > 1,
		PolicyPreference: top.policyPreference,
	}, nil
}

func (idx *BindingIndex) ResolveShadow(rc *model.RequestContext, providerID string, input BindingResolveInput) (ResolvedBinding, error) {
	resolved, err := idx.Resolve(input)
	RecordBindingResolverShadow(rc, providerID, input, resolved, err)
	return resolved, err
}

func (idx *BindingIndex) ResolveCandidates(input BindingResolveInput) ([]ProtocolBinding, map[string]string) {
	candidates, rejectReasons := idx.resolveCandidates(input, false)
	sortBindingCandidates(candidates)
	out := make([]ProtocolBinding, 0, len(candidates))
	for _, c := range candidates {
		out = append(out, c.binding)
	}
	return out, rejectReasons
}

func (idx *BindingIndex) resolveCandidates(input BindingResolveInput, explicitDefault bool) ([]bindingCandidate, map[string]string) {
	if idx == nil {
		return nil, map[string]string{}
	}
	return idx.resolveCandidatesForBindings(input, idx.All, explicitDefault, map[string]string{})
}

func (idx *BindingIndex) resolveCandidatesForBindings(input BindingResolveInput, bindings []ProtocolBinding, explicitDefault bool, rejectReasons map[string]string) ([]bindingCandidate, map[string]string) {
	if rejectReasons == nil {
		rejectReasons = map[string]string{}
	}
	candidates := make([]bindingCandidate, 0, len(bindings))
	for _, b := range bindings {
		match, modelSpecific, protocolCount, capabilityCount := bindingMatches(b, input, explicitDefault)
		if !match {
			rejectReasons[b.Name] = "binding_not_matched"
			continue
		}
		if reason := policyRejectReason(b, input.Policy); reason != "" {
			rejectReasons[b.Name] = reason
			continue
		}
		// Per-binding capability viability (design §7.2 / §15.4): a binding
		// whose outbound_protocol cannot express the requested
		// (capability, request_contract) is rejected here so a sibling
		// binding on the same provider can still serve the request. This is
		// NOT a whole-provider reject — that distinction is the whole point
		// of doing it per candidate instead of after a single winner is
		// picked.
		if !bindingspec.OutboundSupportsCapability(b.OutboundProtocol, input.Capability) {
			rejectReasons[b.Name] = "capability_not_supported"
			continue
		}
		if reason := bindingspec.BridgeRejectReason(b.Bridge, input.InboundProtocol, b.OutboundProtocol, input.Capability, input.RequestContract); reason != "" {
			rejectReasons[b.Name] = reason
			continue
		}
		candidates = append(candidates, bindingCandidate{
			binding:          b,
			explicitDefault:  explicitDefault,
			policyPreference: policyPreferenceRank(b, input.Policy),
			modelSpecific:    modelSpecific,
			protocolCount:    protocolCount,
			capabilityCount:  capabilityCount,
		})
	}
	return candidates, rejectReasons
}

func validateProtocolBinding(b ProtocolBinding) error {
	if b.Name == "" {
		return fmt.Errorf("name is required")
	}
	if len(b.Accepts) == 0 {
		return fmt.Errorf("accepts must be non-empty")
	}
	for i, a := range b.Accepts {
		if !bindingspec.IsInboundProtocol(a.Protocol) {
			return fmt.Errorf("accepts[%d].protocol unknown: %s", i, a.Protocol)
		}
		if len(a.Capabilities) == 0 {
			return fmt.Errorf("accepts[%d].capabilities must be non-empty", i)
		}
		for j, c := range a.Capabilities {
			if !bindingspec.IsCapability(c) {
				return fmt.Errorf("accepts[%d].capabilities[%d] unknown: %s", i, j, c)
			}
		}
		if !bindingspec.IsRequestContract(a.RequestContract) {
			return fmt.Errorf("accepts[%d].request_contract unknown: %s", i, a.RequestContract)
		}
	}
	if !bindingspec.IsOutboundProtocol(b.OutboundProtocol) {
		return fmt.Errorf("outbound_protocol unknown: %s", b.OutboundProtocol)
	}
	if b.AuthScheme != "" && !bindingspec.IsAuthScheme(b.AuthScheme) {
		return fmt.Errorf("auth_scheme unknown: %s", b.AuthScheme)
	}
	if b.TranslatorKey != "" && !bindingspec.IsTranslator(b.TranslatorKey) {
		return fmt.Errorf("translator unknown: %s", b.TranslatorKey)
	}
	if b.Bridge != "" && !bindingspec.IsBridge(b.Bridge) {
		return fmt.Errorf("%s: %s", bindingspec.CrossProtocolBridgeUnknown, b.Bridge)
	}
	if b.CompatAPIType != "" {
		if _, ok := providerprofile.ResolveAPITypeSpec(b.CompatAPIType); !ok {
			return fmt.Errorf("compat_api_type unknown: %s", b.CompatAPIType)
		}
	}
	if !model.IsRequestCorrelationMode(b.RequestCorrelationMode) {
		return fmt.Errorf("request_correlation_mode unknown: %s", b.RequestCorrelationMode)
	}
	return nil
}

func bindingMatches(b ProtocolBinding, input BindingResolveInput, explicitDefault bool) (bool, int, int, int) {
	if explicitDefault {
		return true, 0, distinctProtocolCount(b), distinctCapabilityCount(b)
	}
	bestModelSpecific := 0
	for _, a := range b.Accepts {
		if a.Protocol != input.InboundProtocol || a.RequestContract != input.RequestContract {
			continue
		}
		if !containsString(a.Capabilities, input.Capability) {
			continue
		}
		if len(a.Models) > 0 {
			if !containsString(a.Models, input.LogicalModel) {
				continue
			}
			bestModelSpecific = 1
		}
		return true, bestModelSpecific, distinctProtocolCount(b), distinctCapabilityCount(b)
	}
	return false, 0, distinctProtocolCount(b), distinctCapabilityCount(b)
}

func policyRejectReason(b ProtocolBinding, p *BindingPolicy) string {
	if p == nil {
		return ""
	}
	if p.DeniedBindings[b.Name] {
		return "binding_denied"
	}
	if p.DeniedOutboundProtocols[b.OutboundProtocol] {
		return "protocol_denied"
	}
	if len(p.AllowedOutboundProtocols) > 0 && !p.AllowedOutboundProtocols[b.OutboundProtocol] {
		return "protocol_not_allowed"
	}
	if p.RequiredBridge != nil && b.Bridge != *p.RequiredBridge {
		if *p.RequiredBridge == "" {
			return "native_binding_required"
		}
		return "explicit_bridge_required:" + *p.RequiredBridge
	}
	return ""
}

func policyPreferenceRank(b ProtocolBinding, p *BindingPolicy) int {
	if p == nil {
		return 0
	}
	if rank := p.PreferredBindings[b.Name]; rank != 0 {
		return rank
	}
	return p.PreferredOutbound[b.OutboundProtocol]
}

func sortBindingCandidates(candidates []bindingCandidate) {
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.binding.Priority != b.binding.Priority {
			return a.binding.Priority > b.binding.Priority
		}
		if a.policyPreference != b.policyPreference {
			return a.policyPreference > b.policyPreference
		}
		if a.modelSpecific != b.modelSpecific {
			return a.modelSpecific > b.modelSpecific
		}
		if a.protocolCount != b.protocolCount {
			return a.protocolCount < b.protocolCount
		}
		if a.capabilityCount != b.capabilityCount {
			return a.capabilityCount < b.capabilityCount
		}
		if a.explicitDefault != b.explicitDefault {
			return !a.explicitDefault
		}
		return a.binding.Name < b.binding.Name
	})
}

func sameBindingRank(a, b bindingCandidate) bool {
	return a.binding.Priority == b.binding.Priority &&
		a.policyPreference == b.policyPreference &&
		a.modelSpecific == b.modelSpecific &&
		a.protocolCount == b.protocolCount &&
		a.capabilityCount == b.capabilityCount &&
		a.explicitDefault == b.explicitDefault
}

func distinctProtocolCount(b ProtocolBinding) int {
	seen := map[string]struct{}{}
	for _, a := range b.Accepts {
		seen[a.Protocol] = struct{}{}
	}
	return len(seen)
}

func distinctCapabilityCount(b ProtocolBinding) int {
	seen := map[string]struct{}{}
	for _, a := range b.Accepts {
		for _, c := range a.Capabilities {
			seen[c] = struct{}{}
		}
	}
	return len(seen)
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
