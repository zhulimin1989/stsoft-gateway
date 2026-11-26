package bindingspec

import (
	"encoding/json"
	"fmt"
	"sort"

	contractsvendor "github.com/tokenplatform/gateway/contracts-vendor"
)

const (
	LossyTierLow  = "low"
	LossyTierHigh = "high"
)

type BridgeContract struct {
	Bridge         string                `json:"bridge"`
	LossyTier      string                `json:"lossy_tier"`
	AdmittedSubset *BridgeAdmittedSubset `json:"admitted_subset,omitempty"`
}

type BridgeAdmittedSubset struct {
	Request   BridgeAdmittedRequest   `json:"request"`
	Response  BridgeAdmittedResponse  `json:"response"`
	Streaming BridgeAdmittedStreaming `json:"streaming"`
}

type BridgeAdmittedRequest struct {
	AllowedItemTypes []string `json:"allowed_item_types"`
}

type BridgeAdmittedResponse struct {
	AllowedOutputTypes []string `json:"allowed_output_types"`
}

type BridgeAdmittedStreaming struct {
	AllowedEvents []string `json:"allowed_events"`
}

type protocolBindingsBridgeContractFile struct {
	LossyTiers      []string         `json:"lossy_tiers"`
	BridgeContracts []BridgeContract `json:"bridge_contracts"`
}

var bridgeContracts = mustLoadVendoredBridgeContracts()

func RegisteredBridgeContracts() []BridgeContract {
	out := make([]BridgeContract, len(bridgeContracts))
	for i, contract := range bridgeContracts {
		out[i] = cloneBridgeContract(contract)
	}
	return out
}

func RegisteredLossyTiers() []string {
	return []string{LossyTierLow, LossyTierHigh}
}

func BridgeContractFor(bridge string) (BridgeContract, bool) {
	for _, contract := range bridgeContracts {
		if contract.Bridge == bridge {
			return cloneBridgeContract(contract), true
		}
	}
	return BridgeContract{}, false
}

func BridgeLossyTier(bridge string) (string, bool) {
	contract, ok := BridgeContractFor(bridge)
	if !ok {
		return "", false
	}
	return contract.LossyTier, true
}

func mustLoadVendoredBridgeContracts() []BridgeContract {
	contracts, err := parseVendoredBridgeContracts(contractsvendor.ProtocolBindingsContractJSON())
	if err != nil {
		panic(err)
	}
	return contracts
}

func parseVendoredBridgeContracts(raw []byte) ([]BridgeContract, error) {
	var file protocolBindingsBridgeContractFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("parse vendored protocol bindings contract: %w", err)
	}
	if len(file.BridgeContracts) == 0 {
		return nil, fmt.Errorf("vendored protocol bindings contract missing bridge_contracts")
	}
	lossyTiers := make(map[string]struct{}, len(file.LossyTiers))
	for _, tier := range file.LossyTiers {
		lossyTiers[tier] = struct{}{}
	}
	for _, required := range []string{LossyTierLow, LossyTierHigh} {
		if _, ok := lossyTiers[required]; !ok {
			return nil, fmt.Errorf("vendored protocol bindings contract missing lossy_tier %q", required)
		}
	}

	seen := make(map[string]struct{}, len(file.BridgeContracts))
	out := make([]BridgeContract, 0, len(file.BridgeContracts))
	for _, contract := range file.BridgeContracts {
		if !IsBridge(contract.Bridge) {
			return nil, fmt.Errorf("vendored bridge_contract bridge %q is not registered", contract.Bridge)
		}
		if _, dup := seen[contract.Bridge]; dup {
			return nil, fmt.Errorf("vendored bridge_contract bridge %q duplicated", contract.Bridge)
		}
		seen[contract.Bridge] = struct{}{}
		if _, ok := lossyTiers[contract.LossyTier]; !ok {
			return nil, fmt.Errorf("vendored bridge_contract %q has unknown lossy_tier %q", contract.Bridge, contract.LossyTier)
		}
		if contract.Bridge == BridgeResponsesToChat && contract.AdmittedSubset == nil {
			return nil, fmt.Errorf("vendored %s contract missing admitted_subset", BridgeResponsesToChat)
		}
		out = append(out, cloneBridgeContract(contract))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Bridge < out[j].Bridge })
	return out, nil
}

func cloneBridgeContract(contract BridgeContract) BridgeContract {
	cp := contract
	if contract.AdmittedSubset != nil {
		subset := *contract.AdmittedSubset
		subset.Request.AllowedItemTypes = append([]string(nil), contract.AdmittedSubset.Request.AllowedItemTypes...)
		subset.Response.AllowedOutputTypes = append([]string(nil), contract.AdmittedSubset.Response.AllowedOutputTypes...)
		subset.Streaming.AllowedEvents = append([]string(nil), contract.AdmittedSubset.Streaming.AllowedEvents...)
		cp.AdmittedSubset = &subset
	}
	return cp
}
