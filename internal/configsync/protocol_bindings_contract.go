package configsync

import (
	"sort"

	"github.com/tokenplatform/gateway/internal/bindingspec"
	"github.com/tokenplatform/gateway/internal/capabilityprofile"
	"github.com/tokenplatform/gateway/internal/capabilityspec"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerprofile"
)

const ProtocolBindingsContractVersion = 2

type ProtocolBindingsContract struct {
	Version                      int                           `json:"version"`
	Source                       string                        `json:"source"`
	InboundProtocols             []string                      `json:"inbound_protocols"`
	Capabilities                 []string                      `json:"capabilities"`
	RequestContracts             []string                      `json:"request_contracts"`
	OutboundProtocols            []string                      `json:"outbound_protocols"`
	AuthSchemes                  []string                      `json:"auth_schemes"`
	Translators                  []string                      `json:"translators"`
	Bridges                      []string                      `json:"bridges"`
	LossyTiers                   []string                      `json:"lossy_tiers"`
	BridgeContracts              []bindingspec.BridgeContract  `json:"bridge_contracts"`
	CompatAPITypes               []string                      `json:"compat_api_types"`
	CapabilityProfiles           []string                      `json:"capability_profiles"`
	CapabilityFeatures           []string                      `json:"capability_features"`
	CapabilityParams             []string                      `json:"capability_params"`
	ParamPolicyCategories        []string                      `json:"param_policy_categories"`
	ParamPolicyUpstreamBehaviors []string                      `json:"param_policy_upstream_behaviors"`
	ParamPolicyActions           []string                      `json:"param_policy_actions"`
	FieldDispositionActions      []string                      `json:"field_disposition_actions"`
	RequestCorrelationModes      []string                      `json:"request_correlation_modes"`
	RuntimeEndpoints             []bindingspec.RuntimeEndpoint `json:"runtime_endpoints"`
	TranslationMatrix            []ProtocolTranslationContract `json:"translation_matrix"`
}

type ProtocolTranslationContract struct {
	From            string `json:"from"`
	To              string `json:"to"`
	Capability      string `json:"capability"`
	RequestContract string `json:"request_contract"`
	Translator      string `json:"translator"`
	Bridge          string `json:"bridge"`
}

// CurrentProtocolBindingsContract exports the gateway-owned binding contract
// that publisher/control-plane can vendor verbatim for pre-publish validation.
func CurrentProtocolBindingsContract() ProtocolBindingsContract {
	translations := make([]ProtocolTranslationContract, 0, len(bindingspec.DefaultTranslationMatrix()))
	for _, entry := range bindingspec.DefaultTranslationMatrix() {
		translations = append(translations, ProtocolTranslationContract{
			From:            entry.From,
			To:              entry.To,
			Capability:      entry.Capability,
			RequestContract: entry.Contract,
			Translator:      entry.Translator,
			Bridge:          entry.Bridge,
		})
	}
	sort.Slice(translations, func(i, j int) bool {
		a, b := translations[i], translations[j]
		if a.From != b.From {
			return a.From < b.From
		}
		if a.To != b.To {
			return a.To < b.To
		}
		if a.Capability != b.Capability {
			return a.Capability < b.Capability
		}
		return a.RequestContract < b.RequestContract
	})

	return ProtocolBindingsContract{
		Version:                      ProtocolBindingsContractVersion,
		Source:                       "tokenplatform-gateway/internal/bindingspec+capabilityspec+capabilityprofile",
		InboundProtocols:             bindingspec.RegisteredInboundProtocols(),
		Capabilities:                 bindingspec.RegisteredCapabilities(),
		RequestContracts:             bindingspec.RegisteredRequestContracts(),
		OutboundProtocols:            bindingspec.RegisteredOutboundProtocols(),
		AuthSchemes:                  bindingspec.RegisteredAuthSchemes(),
		Translators:                  bindingspec.RegisteredTranslators(),
		Bridges:                      bindingspec.RegisteredBridges(),
		LossyTiers:                   bindingspec.RegisteredLossyTiers(),
		BridgeContracts:              bindingspec.RegisteredBridgeContracts(),
		CompatAPITypes:               providerprofile.RegisteredAPITypes(),
		CapabilityProfiles:           capabilityprofile.RegisteredProfiles(),
		CapabilityFeatures:           capabilityspec.RegisteredFeatures(),
		CapabilityParams:             capabilityspec.RegisteredParams(),
		ParamPolicyCategories:        capabilityprofile.RegisteredParamPolicyCategories(),
		ParamPolicyUpstreamBehaviors: capabilityprofile.RegisteredParamPolicyUpstreamBehaviors(),
		ParamPolicyActions:           capabilityprofile.RegisteredParamPolicyActions(),
		FieldDispositionActions:      capabilityprofile.RegisteredFieldDispositionActions(),
		RequestCorrelationModes:      model.RegisteredRequestCorrelationModes(),
		RuntimeEndpoints:             bindingspec.RegisteredRuntimeEndpoints(),
		TranslationMatrix:            translations,
	}
}
