package routing

import (
	"fmt"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/capabilityspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/passthrough"
	"github.com/tokenplatform/gateway/internal/providerprofile"
)

// DefaultOutboundSpecResolver resolves the provider's named
// default_protocol_binding into the same transport-facing OutboundSpec shape
// used by request planning. It is for non-request runtime paths, such as the
// model prober, that need a provider's native probe path without deriving a
// protocol from provider_id.
type DefaultOutboundSpecResolver struct {
	providers ProviderSnapshot
}

func NewDefaultOutboundSpecResolver(providers ProviderSnapshot) DefaultOutboundSpecResolver {
	if providers == nil {
		providers = EmptyProviderSnapshot()
	}
	return DefaultOutboundSpecResolver{providers: providers}
}

func (r DefaultOutboundSpecResolver) Resolve(providerID, upstreamModel string) (*model.OutboundSpec, error) {
	if r.providers == nil {
		return nil, fmt.Errorf("provider_snapshot_missing")
	}
	info, ok := r.providers.Get(providerID)
	if !ok {
		return nil, fmt.Errorf("provider_not_found")
	}
	if len(info.ProtocolBindings) == 0 {
		return nil, fmt.Errorf("protocol_bindings_required")
	}
	if info.DefaultProtocolBinding == "" {
		return nil, fmt.Errorf("default_protocol_binding_required")
	}
	idx, err := BuildBindingIndex(protocolBindingsFromProvider(info.ProtocolBindings))
	if err != nil {
		return nil, err
	}
	binding, ok := idx.ByName[info.DefaultProtocolBinding]
	if !ok {
		return nil, fmt.Errorf("default_binding_not_found: %s", info.DefaultProtocolBinding)
	}
	if binding.Bridge != "" {
		return nil, fmt.Errorf("default_binding_not_native: binding=%s bridge=%s", binding.Name, binding.Bridge)
	}
	inboundProtocol, capability, requestContract, err := defaultProbeRequirement(binding)
	if err != nil {
		return nil, err
	}
	rc := &model.RequestContext{
		Model:           upstreamModel,
		InboundProtocol: inboundProtocol,
		Capability:      capability,
		RequestContract: requestContract,
		RequestRequirement: model.RequestRequirement{
			Task:            capability,
			InboundProtocol: inboundProtocol,
			RequestContract: requestContract,
		},
	}
	spec, _, _, err := buildOutboundSpecForBinding(rc, providerID, binding)
	return spec, err
}

func (p *DefaultPlanner) ResolveDefaultOutboundSpec(providerID, upstreamModel string) (*model.OutboundSpec, error) {
	if p == nil {
		return nil, fmt.Errorf("planner_nil")
	}
	return NewDefaultOutboundSpecResolver(p.ProviderSnapshot()).Resolve(providerID, upstreamModel)
}

func defaultProbeRequirement(binding ProtocolBinding) (string, string, string, error) {
	for _, accept := range binding.Accepts {
		if !containsString(accept.Capabilities, bindingspec.CapabilityChat) {
			continue
		}
		if _, ok := bindingspec.PathTemplate(binding.OutboundProtocol, bindingspec.CapabilityChat, accept.RequestContract); !ok {
			continue
		}
		return accept.Protocol, bindingspec.CapabilityChat, accept.RequestContract, nil
	}
	return "", "", "", fmt.Errorf("default_binding_probe_contract_not_found: binding=%s outbound_protocol=%s", binding.Name, binding.OutboundProtocol)
}

// adapterBundleForBinding stamps the adapter bundle for a binding (G4 D1,
// design/G4-wire-purity-migration.md §3.0). Selection rule:
//
//	binding.CompatAPIType != ""          → providerprofile.ResolveAPITypeSpec(compat).BundleKey
//	binding.LegacyOutboundProtocol != "" → CanonicalProtocol(legacy) bundle column
//	else                                 → bindingspec.AdapterBundleKey(binding.OutboundProtocol)
//
// For every live binding shape the paths agree (equivalence table in
// outbound_spec_adapter_bundle_test.go), so stamping changes no behavior
// today. It becomes load-bearing at P2 when the GLM coding line republishes
// as outbound=openai + compat_api_type=glm_coding: the compat rule keeps the
// "glm" bundle (thinking/tool_stream body adaptation) selected.
//
// The middle preference (G4 P1) covers compat-less LEGACY data: configsync
// load normalization rewrites outbound glm_coding→openai, so without it a
// vendor binding that never carried compat_api_type would silently fall to
// the "openai" bundle and lose the zhipu body adaptation (risk R2). The
// canonicalization table pins bundle == AdapterBundleKey(legacy value), so
// this is exactly what the pre-normalization binding resolved.
//
// Unknown compat values fall back to the remaining rules (configsync
// validation separately hard-rejects them); unknown outbound protocols leave
// the stamp empty so adapter resolution stays fail-closed.
func adapterBundleForBinding(binding ProtocolBinding) string {
	if binding.CompatAPIType != "" {
		if spec, ok := providerprofile.ResolveAPITypeSpec(binding.CompatAPIType); ok && spec.BundleKey != "" {
			return spec.BundleKey
		}
	}
	if binding.LegacyOutboundProtocol != "" {
		if _, bundle, isLegacy := bindingspec.CanonicalProtocol(binding.LegacyOutboundProtocol); isLegacy && bundle != "" {
			return bundle
		}
	}
	bundle, _ := bindingspec.AdapterBundleKey(binding.OutboundProtocol)
	return bundle
}

func buildOutboundSpecForBinding(rc *model.RequestContext, providerID string, binding ProtocolBinding) (*model.OutboundSpec, string, BindingCapabilityDecision, error) {
	if rc == nil {
		return nil, "", BindingCapabilityDecision{}, fmt.Errorf("request_context_required")
	}
	pathContract := rc.RequestContract
	if binding.Bridge == bindingspec.BridgeResponsesToChat {
		pathContract = bindingspec.ContractChatCompletions
	}
	pathTemplate, ok := bindingspec.PathTemplate(binding.OutboundProtocol, rc.Capability, pathContract)
	if !ok {
		return nil, "", BindingCapabilityDecision{}, fmt.Errorf("path_template_not_found: outbound_protocol=%s capability=%s request_contract=%s", binding.OutboundProtocol, rc.Capability, pathContract)
	}
	queryTemplate := binding.QueryTemplate
	if queryTemplate == "" {
		if tpl, ok := bindingspec.QueryTemplate(binding.OutboundProtocol, rc.Capability, pathContract); ok {
			queryTemplate = tpl
		}
	}
	if binding.AuthScheme == "" {
		return nil, "", BindingCapabilityDecision{}, fmt.Errorf("auth_scheme_required")
	}
	req := rc.RequestRequirement
	if requirementEmpty(req) {
		req = model.BuildRequestRequirement(rc)
		rc.RequestRequirement = req
	}
	if req.InboundProtocol == "" {
		req.InboundProtocol = rc.InboundProtocol
	}
	if req.RequestContract == "" {
		req.RequestContract = rc.RequestContract
	}
	decision := DecideBindingCapability(req, binding)
	recordBindingCapabilityShadow(rc, providerID, binding, decision)
	// Metering request-shaping needs the capability result even for same-wire
	// passthrough. SameWireCapabilityAdmissionDisabled only bypasses client
	// admission/field-policy enforcement; it must not erase the selected
	// binding's explicit support for stream_options.include_usage.
	bindingCapability, _ := EffectiveBindingCapability(binding)
	effective := capabilityprofile.EffectiveCapability{}
	if !passthrough.SameWireCapabilityAdmissionDisabled(rc.InboundProtocol, binding.OutboundProtocol) {
		effective = bindingCapability
	}
	return &model.OutboundSpec{
		BindingName:              binding.Name,
		OutboundProtocol:         binding.OutboundProtocol,
		AdapterBundle:            adapterBundleForBinding(binding),
		LegacyProtocol:           binding.LegacyOutboundProtocol,
		PathPrefix:               binding.PathPrefix,
		Method:                   "POST",
		PathTemplate:             pathTemplate,
		QueryTemplate:            queryTemplate,
		AuthScheme:               binding.AuthScheme,
		TranslatorKey:            binding.TranslatorKey,
		Bridge:                   binding.Bridge,
		RequestFieldDisposition:  cloneBindingStringMap(effective.RequestFields),
		ResponseFieldDisposition: cloneBindingStringMap(effective.ResponseFields),
		RequestParamPolicy:       cloneRequestParamPolicyMap(effective.RequestParamPolicy),
		CompatibilityMode:        capabilityprofile.CloneCompatibilityMode(binding.CompatibilityMode),
		StreamingUsageSupport:    streamingUsageSupport(bindingCapability),
		RequestCorrelationMode:   binding.RequestCorrelationMode,
	}, binding.AuthScheme, decision, nil
}

func streamingUsageSupport(effective capabilityprofile.EffectiveCapability) string {
	if containsString(effective.UnsupportedFeatures, capabilityspec.FeatureStreamingUsage) ||
		containsString(effective.UnsupportedParams, capabilityspec.ParamStreamOptions) {
		return model.StreamingUsageSupportUnsupported
	}
	if containsString(effective.SupportedFeatures, capabilityspec.FeatureStreamingUsage) &&
		containsString(effective.SupportedParams, capabilityspec.ParamStreamOptions) {
		return model.StreamingUsageSupportSupported
	}
	return model.StreamingUsageSupportUnknown
}
