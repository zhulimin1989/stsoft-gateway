package configsync

import (
	"fmt"
	"log/slog"
	"strings"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/capabilityspec"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/providerprofile"
)

func ValidateProviderProtocolBindingsShape(p ProviderInfo) error {
	if len(p.ProtocolBindings) == 0 {
		return fmt.Errorf("protocol_bindings must be non-empty")
	}
	seen := make(map[string]struct{}, len(p.ProtocolBindings))
	for i, b := range p.ProtocolBindings {
		if b.Name == "" {
			return fmt.Errorf("protocol_bindings[%d].name required", i)
		}
		if _, dup := seen[b.Name]; dup {
			return fmt.Errorf("protocol_bindings[%d].name duplicate: %s", i, b.Name)
		}
		seen[b.Name] = struct{}{}
		if len(b.Accepts) == 0 {
			return fmt.Errorf("protocol_bindings[%d].accepts must be non-empty", i)
		}
		for j, a := range b.Accepts {
			if a.Protocol == "" {
				return fmt.Errorf("protocol_bindings[%d].accepts[%d].protocol required", i, j)
			}
			if len(a.Capabilities) == 0 {
				return fmt.Errorf("protocol_bindings[%d].accepts[%d].capabilities must be non-empty", i, j)
			}
			if a.RequestContract == "" {
				return fmt.Errorf("protocol_bindings[%d].accepts[%d].request_contract required", i, j)
			}
		}
		if b.OutboundProtocol == "" {
			return fmt.Errorf("protocol_bindings[%d].outbound_protocol required", i)
		}
		if b.AuthScheme == "" {
			return fmt.Errorf("protocol_bindings[%d].auth_scheme required", i)
		}
	}
	if p.DefaultProtocolBinding != "" {
		if _, ok := seen[p.DefaultProtocolBinding]; !ok {
			return fmt.Errorf("default_protocol_binding references unknown binding: %s", p.DefaultProtocolBinding)
		}
	}
	return nil
}

func ValidateProviderProtocolBindingsRegistry(p ProviderInfo) error {
	if err := ValidateProviderProtocolBindingsShape(p); err != nil {
		return err
	}
	for i, b := range p.ProtocolBindings {
		if err := validateProviderProtocolBindingStructure(i, b); err != nil {
			return err
		}
		if reject := validateProviderProtocolBindingExpressibility(i, b); reject != nil {
			return reject.err
		}
		if reject := validateProviderProtocolBindingBridgePolicy(i, b); reject != nil {
			return reject.err
		}
	}
	return nil
}

type protocolBindingPolicyReject struct {
	reason string
	err    error
}

type protocolBindingPolicyPruned struct {
	bindingName string
	reason      string
}

type allProtocolBindingsPrunedError struct {
	providerID string
	pruned     []protocolBindingPolicyPruned
}

func (e *allProtocolBindingsPrunedError) Error() string {
	if e == nil {
		return "all protocol_bindings pruned at load"
	}
	parts := make([]string, 0, len(e.pruned))
	for _, p := range e.pruned {
		parts = append(parts, fmt.Sprintf("%s:%s", p.bindingName, p.reason))
	}
	return fmt.Sprintf("provider_id=%s all protocol_bindings pruned at load: %s", e.providerID, strings.Join(parts, ","))
}

// ValidateProviderProtocolBindingsRegistryForLoad validates a provider as it is
// loaded from Redis. Failure tiers (ADR-0016 blast-radius decision):
//
//   - STRUCTURAL: the payload itself is broken or speaks a vocabulary this
//     gateway build does not know — shape violations (missing name, empty
//     accepts, duplicate names) and unknown enum values (protocol, capability,
//     contract, auth scheme, translator, bridge, profile, param, ...). These
//     reject the WHOLE provider: we cannot trust our reading of the payload,
//     so fail closed. (Future schema_version is guarded one level up in the
//     decode/Guard*SchemaVersion path, same tier.)
//
//   - DATA-LEVEL: every field is a known enum but this one binding can never
//     execute — bridge-policy violations and (outbound_protocol, capability,
//     request_contract) tuples absent from the PathTemplate table. The payload
//     is well-formed and the sibling bindings are independently trustworthy,
//     so prune ONLY the offending binding (warn log + prune metric) and keep
//     the provider plus its remaining bindings routable. If the pruned binding
//     was the default_protocol_binding, the default is cleared; downstream
//     consumers (probe DefaultOutboundSpecResolver, request-time
//     BindingResolver) fail closed per-call on an empty default.
func ValidateProviderProtocolBindingsRegistryForLoad(p ProviderInfo) (ProviderInfo, int, error) {
	if err := ValidateProviderProtocolBindingsShape(p); err != nil {
		return p, 0, err
	}
	filtered := make([]ProtocolBinding, 0, len(p.ProtocolBindings))
	pruned := make([]protocolBindingPolicyPruned, 0)
	skipped := 0
	for i, b := range p.ProtocolBindings {
		// G4 D2 read-side normalization runs BEFORE enum validation so
		// validation and everything downstream only see canonical protocol
		// values — old-shape (vendor enums) and new-shape (pure dialect)
		// payloads become indistinguishable from this point on.
		b = normalizeLegacyVendorBinding(p.ID, b)
		if err := validateProviderProtocolBindingStructure(i, b); err != nil {
			return p, skipped, err
		}
		reject := validateProviderProtocolBindingExpressibility(i, b)
		if reject == nil {
			reject = validateProviderProtocolBindingBridgePolicy(i, b)
		}
		if reject != nil {
			skipped++
			pruned = append(pruned, protocolBindingPolicyPruned{bindingName: b.Name, reason: reject.reason})
			observe.RecordBindingPolicyPruned(p.ID, reject.reason)
			slog.Warn("provider protocol binding skipped: not executable",
				"provider_id", p.ID,
				"binding_name", b.Name,
				"reason", reject.reason,
				"error", reject.err)
			if p.DefaultProtocolBinding == b.Name {
				p.DefaultProtocolBinding = ""
				slog.Warn("provider default_protocol_binding cleared: binding skipped",
					"provider_id", p.ID,
					"binding_name", b.Name,
					"reason", reject.reason)
			}
			continue
		}
		filtered = append(filtered, b)
	}
	p.ProtocolBindings = filtered
	if skipped > 0 {
		slog.Warn("provider protocol binding policy failures skipped",
			"provider_id", p.ID,
			"skipped", skipped,
			"remaining", len(filtered))
	}
	if skipped > 0 && len(filtered) == 0 {
		return p, skipped, &allProtocolBindingsPrunedError{providerID: p.ID, pruned: pruned}
	}
	return p, skipped, nil
}

func validateProviderProtocolBindingStructure(i int, b ProtocolBinding) error {
	for j, a := range b.Accepts {
		if !bindingspec.IsInboundProtocol(a.Protocol) {
			return fmt.Errorf("protocol_bindings[%d].accepts[%d].protocol unknown: %s", i, j, a.Protocol)
		}
		for k, c := range a.Capabilities {
			if !bindingspec.IsCapability(c) {
				return fmt.Errorf("protocol_bindings[%d].accepts[%d].capabilities[%d] unknown: %s", i, j, k, c)
			}
		}
		if !bindingspec.IsRequestContract(a.RequestContract) {
			return fmt.Errorf("protocol_bindings[%d].accepts[%d].request_contract unknown: %s", i, j, a.RequestContract)
		}
	}
	if !bindingspec.IsOutboundProtocol(b.OutboundProtocol) {
		return fmt.Errorf("protocol_bindings[%d].outbound_protocol unknown: %s", i, b.OutboundProtocol)
	}
	if b.AuthScheme != "" && !bindingspec.IsAuthScheme(b.AuthScheme) {
		return fmt.Errorf("protocol_bindings[%d].auth_scheme unknown: %s", i, b.AuthScheme)
	}
	if b.TranslatorKey != "" && !bindingspec.IsTranslator(b.TranslatorKey) {
		return fmt.Errorf("protocol_bindings[%d].translator unknown: %s", i, b.TranslatorKey)
	}
	if b.Bridge != "" && !bindingspec.IsBridge(b.Bridge) {
		return fmt.Errorf("protocol_bindings[%d].bridge: %s: %s", i, bindingspec.CrossProtocolBridgeUnknown, b.Bridge)
	}
	if b.CompatAPIType != "" {
		if _, ok := providerprofile.ResolveAPITypeSpec(b.CompatAPIType); !ok {
			return fmt.Errorf("protocol_bindings[%d].compat_api_type unknown: %s", i, b.CompatAPIType)
		}
	}
	if err := validateBindingCapabilityContract(i, b); err != nil {
		return err
	}
	return nil
}

// reasonOutboundCannotExpress labels a binding whose declared
// (outbound_protocol, capability, request_contract) tuple has no PathTemplate.
// Bounded reason enum for logs + the binding prune metric, alongside the
// bridge-policy reasons (cross_protocol_bridge_*, bridge_translator_mismatch).
const reasonOutboundCannotExpress = "outbound_cannot_express"

// validateProviderProtocolBindingExpressibility enforces F3 / design §14: the
// outbound protocol must expose an endpoint for every declared
// (capability, request_contract). This is a DATA-LEVEL check, not a structural
// one — all fields are known enums, the combination just cannot be executed —
// so at load time it prunes the offending binding instead of rejecting the
// provider (ADR-0016). Catching it at load keeps the misconfigured binding out
// of the routable set instead of surfacing it as a request-time
// path_template_not_found.
func validateProviderProtocolBindingExpressibility(i int, b ProtocolBinding) *protocolBindingPolicyReject {
	for j, a := range b.Accepts {
		for k, c := range a.Capabilities {
			if _, ok := bindingspec.PathTemplate(b.OutboundProtocol, c, a.RequestContract); !ok {
				return &protocolBindingPolicyReject{
					reason: reasonOutboundCannotExpress,
					err:    fmt.Errorf("protocol_bindings[%d].accepts[%d].capabilities[%d]: %s: outbound_protocol %s cannot express capability=%s request_contract=%s", i, j, k, reasonOutboundCannotExpress, b.OutboundProtocol, c, a.RequestContract),
				}
			}
		}
	}
	return nil
}

func validateProviderProtocolBindingBridgePolicy(i int, b ProtocolBinding) *protocolBindingPolicyReject {
	for j, a := range b.Accepts {
		for k, c := range a.Capabilities {
			if reason := bindingspec.BridgeRejectReason(b.Bridge, a.Protocol, b.OutboundProtocol, c, a.RequestContract); reason != "" {
				return &protocolBindingPolicyReject{
					reason: reason,
					err:    fmt.Errorf("protocol_bindings[%d].accepts[%d].capabilities[%d]: %s", i, j, k, reason),
				}
			}
		}
	}
	if b.Bridge != "" {
		want, ok := bindingspec.TranslatorForBridge(b.Bridge)
		if !ok {
			return &protocolBindingPolicyReject{
				reason: bindingspec.CrossProtocolBridgeUnknown,
				err:    fmt.Errorf("protocol_bindings[%d].bridge: %s: %s", i, bindingspec.CrossProtocolBridgeUnknown, b.Bridge),
			}
		}
		if b.TranslatorKey != want {
			return &protocolBindingPolicyReject{
				reason: "bridge_translator_mismatch",
				err:    fmt.Errorf("protocol_bindings[%d].translator mismatch for bridge=%s: got %s want %s", i, b.Bridge, b.TranslatorKey, want),
			}
		}
	}
	return nil
}

func validateBindingCapabilityContract(i int, b ProtocolBinding) error {
	for j, profile := range b.CapabilityProfiles {
		if !capabilityprofile.IsProfile(profile) {
			return fmt.Errorf("protocol_bindings[%d].capability_profiles[%d] unknown: %s", i, j, profile)
		}
	}
	for j, feature := range b.SupportedFeatures {
		if !capabilityspec.IsFeature(feature) {
			return fmt.Errorf("protocol_bindings[%d].supported_features[%d] unknown: %s", i, j, feature)
		}
	}
	for j, feature := range b.UnsupportedFeatures {
		if !capabilityspec.IsFeature(feature) {
			return fmt.Errorf("protocol_bindings[%d].unsupported_features[%d] unknown: %s", i, j, feature)
		}
	}
	for j, param := range b.SupportedParams {
		if !capabilityspec.IsParam(param) {
			return fmt.Errorf("protocol_bindings[%d].supported_params[%d] unknown: %s", i, j, param)
		}
	}
	for j, param := range b.UnsupportedParams {
		if !capabilityspec.IsParam(param) {
			return fmt.Errorf("protocol_bindings[%d].unsupported_params[%d] unknown: %s", i, j, param)
		}
	}
	for param := range b.ParamConstraints {
		if !capabilityspec.IsParam(param) {
			return fmt.Errorf("protocol_bindings[%d].param_constraints[%s] unknown", i, param)
		}
	}
	for feature := range b.FeatureConstraints {
		if !capabilityspec.IsFeature(feature) {
			return fmt.Errorf("protocol_bindings[%d].feature_constraints[%s] unknown", i, feature)
		}
	}
	for j, constraint := range b.CombinationConstraints {
		if len(constraint.When) == 0 {
			return fmt.Errorf("protocol_bindings[%d].combination_constraints[%d].when must be non-empty", i, j)
		}
		if len(constraint.Requires) == 0 && len(constraint.Conflicts) == 0 {
			return fmt.Errorf("protocol_bindings[%d].combination_constraints[%d] must define requires or conflicts", i, j)
		}
		for field, value := range constraint.When {
			if err := validateCombinationFieldValue(i, j, "when", field, value); err != nil {
				return err
			}
		}
		for field, value := range constraint.Requires {
			if err := validateCombinationFieldValue(i, j, "requires", field, value); err != nil {
				return err
			}
		}
		for field, value := range constraint.Conflicts {
			if err := validateCombinationFieldValue(i, j, "conflicts", field, value); err != nil {
				return err
			}
		}
	}
	for param, policy := range b.RequestParamPolicy {
		if !capabilityspec.IsParam(param) {
			return fmt.Errorf("protocol_bindings[%d].request_param_policy[%s] unknown param", i, param)
		}
		if !capabilityprofile.IsParamPolicyCategory(policy.Category) {
			return fmt.Errorf("protocol_bindings[%d].request_param_policy[%s].category unknown: %s", i, param, policy.Category)
		}
		if !capabilityprofile.IsParamPolicyUpstreamBehavior(policy.UpstreamBehavior) {
			return fmt.Errorf("protocol_bindings[%d].request_param_policy[%s].upstream_behavior unknown: %s", i, param, policy.UpstreamBehavior)
		}
		if !capabilityprofile.IsParamPolicyAction(policy.OnEqual) {
			return fmt.Errorf("protocol_bindings[%d].request_param_policy[%s].on_equal unknown action: %s", i, param, policy.OnEqual)
		}
		if !capabilityprofile.IsParamPolicyAction(policy.OnMismatch) {
			return fmt.Errorf("protocol_bindings[%d].request_param_policy[%s].on_mismatch unknown action: %s", i, param, policy.OnMismatch)
		}
		if policy.UpstreamBehavior == capabilityprofile.ParamPolicyUpstreamFixed && policy.FixedValue == "" {
			return fmt.Errorf("protocol_bindings[%d].request_param_policy[%s].fixed_value required for fixed upstream behavior", i, param)
		}
	}
	if b.FieldDisposition != nil {
		for field, action := range b.FieldDisposition.Request {
			if field == "" || action == "" {
				return fmt.Errorf("protocol_bindings[%d].field_disposition.request contains empty field/action", i)
			}
			if !capabilityprofile.IsFieldDispositionAction(action) {
				return fmt.Errorf("protocol_bindings[%d].field_disposition.request[%s] unknown action: %s", i, field, action)
			}
		}
		for field, action := range b.FieldDisposition.Response {
			if field == "" || action == "" {
				return fmt.Errorf("protocol_bindings[%d].field_disposition.response contains empty field/action", i)
			}
			if !capabilityprofile.IsFieldDispositionAction(action) {
				return fmt.Errorf("protocol_bindings[%d].field_disposition.response[%s] unknown action: %s", i, field, action)
			}
		}
	}
	return nil
}

func validateCombinationFieldValue(bindingIndex, constraintIndex int, section, field, value string) error {
	if field == "" || value == "" {
		return fmt.Errorf("protocol_bindings[%d].combination_constraints[%d].%s contains empty field/value", bindingIndex, constraintIndex, section)
	}
	if !combinationFieldKnown(field) {
		return fmt.Errorf("protocol_bindings[%d].combination_constraints[%d].%s[%s] unknown field", bindingIndex, constraintIndex, section, field)
	}
	return nil
}

func combinationFieldKnown(field string) bool {
	if capabilityspec.IsParam(field) {
		return true
	}
	for i, ch := range field {
		if ch == '.' {
			return i > 0 && capabilityspec.IsParam(field[:i])
		}
	}
	return false
}

func firstCapability(capabilities []string) string {
	if len(capabilities) == 0 {
		return ""
	}
	return capabilities[0]
}
