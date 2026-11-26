package model

// Provider represents an upstream LLM provider.
//
// Note: as of 2026-05-18 this struct has no live consumers — historical
// yaml-bootstrap path is gone, runtime providers come from configsync
// (ProviderInfo). Kept for now to avoid an unrelated cleanup churn; safe
// to delete once nothing imports the type.
type Provider struct {
	ID       string `json:"id" yaml:"id"`
	Name     string `json:"name" yaml:"name"`
	BaseURL  string `json:"base_url" yaml:"base_url"`
	Status   string `json:"status" yaml:"status"`     // active / disabled
	Priority int    `json:"priority" yaml:"priority"` // lower = higher priority
}

// ProviderCredential represents an upstream API key.
type ProviderCredential struct {
	ID         string `json:"id" yaml:"id"`
	ProviderID string `json:"provider_id" yaml:"provider_id"`
	Plaintext  string `json:"-" yaml:"plaintext"`       // never serialize
	Priority   int    `json:"priority" yaml:"priority"` // lower = higher priority
	Status     string `json:"status" yaml:"status"`     // enabled / disabled
	RPMLimit   int    `json:"rpm_limit" yaml:"rpm_limit"`
}

// UpstreamModel represents a model available from a provider.
type UpstreamModel struct {
	LogicalName  string `json:"logical_name" yaml:"logical_name"`   // gpt-4o (what clients use)
	UpstreamName string `json:"upstream_name" yaml:"upstream_name"` // gpt-4o-2024-08-06
	ProviderID   string `json:"provider_id" yaml:"provider_id"`
	MaxOutput    int    `json:"max_output" yaml:"max_output"`
}
