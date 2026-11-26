package model

import (
	"fmt"
	"strings"
)

// ResourceBinding is the flattened static execution contract attached to a key.
// Control-plane compiles workspace ancestry and policy ownership into this list
// so gateway hot paths never need to walk the workspace tree dynamically.
type ResourceBinding struct {
	BindingID       string `json:"binding_id,omitempty"`
	ScopeType       string `json:"scope_type"`
	ScopeID         string `json:"scope_id"`
	Metric          string `json:"metric"`
	UnitKind        string `json:"unit_kind,omitempty"`
	StateSemantic   string `json:"state_semantic,omitempty"`
	ReservationMode string `json:"reservation_mode,omitempty"`
	PeriodKind      string `json:"period_kind,omitempty"`
	SourcePolicyID  string `json:"source_policy_id,omitempty"`
	LineageRole     string `json:"lineage_role,omitempty"`
}

func (b ResourceBinding) Validate() error {
	if strings.TrimSpace(b.ScopeType) == "" {
		return fmt.Errorf("resource_binding.scope_type is required")
	}
	if strings.TrimSpace(b.ScopeID) == "" {
		return fmt.Errorf("resource_binding.scope_id is required")
	}
	if strings.TrimSpace(b.Metric) == "" {
		return fmt.Errorf("resource_binding.metric is required")
	}
	return nil
}
