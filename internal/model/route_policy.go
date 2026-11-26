package model

import (
	"strings"
)

// RoutePolicy carries request-scoped routing overrides expressed by the caller.
// It is intentionally narrow: provider preference, strategy, retry width, and
// whether cross-model fallback / downgrade is allowed.
type RoutePolicy struct {
	PreferredProviders   []string         `json:"preferred_providers,omitempty"`
	AllowFallback        *bool            `json:"allow_fallback,omitempty"`
	MaxAttempts          int              `json:"max_attempts,omitempty"`
	Strategy             string           `json:"strategy,omitempty"`
	RequiredCapabilities []string         `json:"required_capabilities,omitempty"`
	RequiredParams       []string         `json:"required_params,omitempty"`
	ComplianceTags       []string         `json:"compliance_tags,omitempty"`
	Compliance           CompliancePolicy `json:"compliance,omitempty"`
}

// GuardrailPolicy carries request admission constraints attached to a key.
// These are enforced before rate/quota consumption.
//
// `MaxOutputTokens` is the upper bound on the client's `max_tokens` field
// (i.e. how many completion tokens the model is asked to generate).
//
// History: this field used to be named `max_max_tokens` on the wire. The
// legacy name was dropped on 2026-05-14 — control-server MUST write the
// canonical name. Any payload still carrying `max_max_tokens` will be
// silently ignored by encoding/json (unknown field, omitted), causing the
// guardrail to fall to its default (0 = unlimited) — which is dangerous,
// so confirm all writers have cut over before deploying this version.
type GuardrailPolicy struct {
	MaxMessages     int   `json:"max_messages,omitempty"`
	MaxOutputTokens int   `json:"max_output_tokens,omitempty"`
	AllowTools      *bool `json:"allow_tools,omitempty"`
	AllowVision     *bool `json:"allow_vision,omitempty"`
}

type CompliancePolicy struct {
	Region            string `json:"region,omitempty"`
	ZeroDataRetention *bool  `json:"zero_data_retention,omitempty"`
	NoTraining        *bool  `json:"no_training,omitempty"`
}

func NormalizeCompliancePolicy(in CompliancePolicy) CompliancePolicy {
	in.Region = normalizeLower(in.Region)
	return in
}

func MergeCompliancePolicy(base, extra CompliancePolicy) CompliancePolicy {
	out := NormalizeCompliancePolicy(base)
	extra = NormalizeCompliancePolicy(extra)
	if extra.Region != "" {
		out.Region = extra.Region
	}
	if extra.ZeroDataRetention != nil {
		v := *extra.ZeroDataRetention
		out.ZeroDataRetention = &v
	}
	if extra.NoTraining != nil {
		v := *extra.NoTraining
		out.NoTraining = &v
	}
	return out
}

func normalizeLower(v string) string {
	return strings.ToLower(strings.TrimSpace(v))
}
