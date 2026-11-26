package model

import (
	"fmt"
	"strings"
)

const PolicySchemaVersion = 2

var allowedPolicySemanticMatrix = map[string]map[string]struct{}{
	"budget": {
		"hard_cutoff":       {},
		"accumulate_record": {},
		"degrade":           {},
	},
	"concurrency": {
		"lease": {},
	},
	"rate_limit": {
		"window_reject": {},
		"degrade":       {},
	},
}

var (
	allowedSubjectSides = map[string]struct{}{"user": {}, "procurement": {}, "platform": {}}
	allowedScopes       = map[string]struct{}{"key": {}, "app": {}, "tenant": {}, "workspace": {}, "provider": {}, "provider_account": {}, "model": {}}
	allowedMetrics      = map[string]struct{}{"request": {}, "rpm": {}, "tpm": {}, "cc": {}, "token": {}, "tokens": {}, "tokens_total": {}}
	allowedPeriodKinds  = map[string]struct{}{"daily": {}, "monthly": {}, "yearly": {}, "lifetime": {}, "contract": {}}
	allowedFamilies     = map[string]struct{}{"budget": {}, "cc": {}, "rl": {}}
	allowedPolicyFamilies = map[string]string{
		"budget":      "budget",
		"concurrency": "cc",
		"rate_limit":  "rl",
	}
)

// EffectivePolicy is the normalized runtime policy contract the gateway
// consumes after the control-plane compiler flattens richer domain models.
type EffectivePolicy struct {
	Version         int               `json:"version"`
	PolicyID        string            `json:"policy_id"`
	PolicyType      string            `json:"policy_type"`
	ControlSemantic string            `json:"control_semantic,omitempty"`
	SubjectSide     string            `json:"subject_side,omitempty"`
	Metric          string            `json:"metric"`
	Scope           string            `json:"scope"`
	ScopeID         string            `json:"scope_id"`
	PeriodKind      string            `json:"period_kind,omitempty"`
	PeriodID        string            `json:"period_id,omitempty"`
	Window          string            `json:"window,omitempty"`
	LimitValue      int64             `json:"limit_value"`
	Unlimited       bool              `json:"unlimited,omitempty"`
	EnforcementMode EnforcementMode   `json:"enforcement_mode,omitempty"`
	Conditions      PolicyConditions  `json:"conditions,omitempty"`
	RuntimeKeys     PolicyRuntimeKeys `json:"runtime_keys,omitempty"`
	Meta            map[string]string `json:"meta,omitempty"`
}

type PolicyConditions struct {
	Models        []string `json:"models,omitempty"`
	Providers     []string `json:"providers,omitempty"`
	Protocols     []string `json:"protocols,omitempty"`
	CallTypes     []string `json:"call_types,omitempty"`
	EffectiveFrom string   `json:"effective_from,omitempty"`
	EffectiveTo   string   `json:"effective_to,omitempty"`
}

type PolicyRuntimeKeys struct {
	Family        string `json:"family,omitempty"`
	PendingSuffix string `json:"pending_suffix,omitempty"`
	SettledSuffix string `json:"settled_suffix,omitempty"`
	CountSuffix   string `json:"count_suffix,omitempty"`
	LeaseSuffix   string `json:"lease_suffix,omitempty"`
	MetaSuffix    string `json:"meta_suffix,omitempty"`
	PendingKey    string `json:"pending_key,omitempty"`
	SettledKey    string `json:"settled_key,omitempty"`
	MetaKey       string `json:"meta_key,omitempty"`
	LeaseKey      string `json:"lease_key,omitempty"`
	CountKey      string `json:"count_key,omitempty"`
}

func (p EffectivePolicy) Validate() error {
	if p.Version != PolicySchemaVersion {
		return fmt.Errorf("policy %s version=%d is unsupported", p.PolicyID, p.Version)
	}
	if strings.TrimSpace(p.PolicyID) == "" {
		return fmt.Errorf("policy_id is required")
	}
	policyType := strings.TrimSpace(p.PolicyType)
	if !containsPolicyValue(allowedPolicySemanticMatrix, policyType) {
		return fmt.Errorf("policy %s type=%s is invalid", p.PolicyID, p.PolicyType)
	}
	if _, ok := allowedPolicySemanticMatrix[policyType][strings.TrimSpace(p.ControlSemantic)]; !ok {
		return fmt.Errorf("policy %s type=%s semantic=%s is invalid", p.PolicyID, p.PolicyType, p.ControlSemantic)
	}
	if !containsPolicyValue(allowedSubjectSides, p.SubjectSide) {
		return fmt.Errorf("policy %s subject_side=%s is invalid", p.PolicyID, p.SubjectSide)
	}
	if !containsPolicyValue(allowedScopes, p.Scope) {
		return fmt.Errorf("policy %s scope=%s is invalid", p.PolicyID, p.Scope)
	}
	if strings.TrimSpace(p.ScopeID) == "" {
		return fmt.Errorf("policy %s scope_id is required", p.PolicyID)
	}
	if !containsPolicyValue(allowedMetrics, p.Metric) {
		return fmt.Errorf("policy %s metric=%s is invalid", p.PolicyID, p.Metric)
	}
	if p.PeriodKind != "" {
		if policyType != "budget" {
			return fmt.Errorf("policy %s period_kind is only allowed for budget", p.PolicyID)
		}
		if !containsPolicyValue(allowedPeriodKinds, p.PeriodKind) {
			return fmt.Errorf("policy %s period_kind=%s is invalid", p.PolicyID, p.PeriodKind)
		}
	}
	if strings.TrimSpace(p.RuntimeKeys.Family) != "" && !containsPolicyValue(allowedFamilies, p.RuntimeKeys.Family) {
		return fmt.Errorf("policy %s runtime_keys.family=%s is invalid", p.PolicyID, p.RuntimeKeys.Family)
	}
	if expectedFamily := allowedPolicyFamilies[policyType]; strings.TrimSpace(p.RuntimeKeys.Family) != "" && p.RuntimeKeys.Family != expectedFamily {
		return fmt.Errorf("policy %s type=%s requires runtime_keys.family=%s", p.PolicyID, policyType, expectedFamily)
	}
	if p.ControlSemantic == "lease" && p.Metric != "cc" {
		return fmt.Errorf("policy %s lease requires metric=cc", p.PolicyID)
	}
	if p.ControlSemantic == "window_reject" && strings.TrimSpace(p.Window) == "" {
		return fmt.Errorf("policy %s window_reject requires window", p.PolicyID)
	}
	if strings.TrimSpace(p.PeriodKind) == "contract" && !hasNonEmptyPolicyMeta(p.Meta, "contract_id") {
		return fmt.Errorf("policy %s period_kind=contract requires meta.contract_id", p.PolicyID)
	}
	if normalizePolicyEnforcementMode(p.EnforcementMode) == "degrade" && !hasNonEmptyPolicyMeta(p.Meta, "degrade_target") {
		return fmt.Errorf("policy %s enforcement_mode=degrade requires meta.degrade_target", p.PolicyID)
	}
	if p.LimitValue < 0 {
		return fmt.Errorf("policy %s limit_value cannot be negative", p.PolicyID)
	}
	if usesRolloverPolicyMeta(p.Meta) && p.ControlSemantic != "hard_cutoff" && p.ControlSemantic != "accumulate_record" {
		return fmt.Errorf("policy %s rollover meta is only allowed for accumulated policies", p.PolicyID)
	}
	if err := validatePolicyConditions(p.Conditions); err != nil {
		return fmt.Errorf("policy %s %w", p.PolicyID, err)
	}
	if policyType == "budget" &&
		strings.TrimSpace(p.PeriodID) == "" &&
		strings.TrimSpace(p.RuntimeKeys.PendingSuffix) == "" &&
		strings.TrimSpace(p.RuntimeKeys.SettledSuffix) == "" &&
		strings.TrimSpace(p.RuntimeKeys.PendingKey) == "" &&
		strings.TrimSpace(p.RuntimeKeys.SettledKey) == "" {
		return fmt.Errorf("policy %s budget runtime_keys are missing", p.PolicyID)
	}
	return nil
}

func ValidateEffectivePolicies(policies []EffectivePolicy) error {
	for _, policy := range policies {
		if err := policy.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func containsPolicyValue[T any](values map[string]T, target string) bool {
	_, ok := values[strings.TrimSpace(target)]
	return ok
}

func hasNonEmptyPolicyMeta(meta map[string]string, key string) bool {
	if len(meta) == 0 {
		return false
	}
	return strings.TrimSpace(meta[key]) != ""
}

func usesRolloverPolicyMeta(meta map[string]string) bool {
	return hasNonEmptyPolicyMeta(meta, "rollover_enabled") ||
		hasNonEmptyPolicyMeta(meta, "rollover_max") ||
		hasNonEmptyPolicyMeta(meta, "rollover_ttl_days")
}

func validatePolicyConditions(c PolicyConditions) error {
	from := strings.TrimSpace(c.EffectiveFrom)
	to := strings.TrimSpace(c.EffectiveTo)
	if from == "" && to == "" {
		return nil
	}
	if from == "" || to == "" {
		return fmt.Errorf("conditions effective_from/effective_to must be set together")
	}
	return nil
}

func normalizePolicyEnforcementMode(mode EnforcementMode) string {
	switch strings.TrimSpace(string(mode)) {
	case "", "hard_reject", "block":
		return "hard_reject"
	case "record_only", "cap":
		return "record_only"
	case "degrade":
		return "degrade"
	default:
		return strings.TrimSpace(string(mode))
	}
}

// Reservation is the unified hot-path reservation envelope. Existing quota /
// budget / concurrency structs can be projected into this type incrementally.
type Reservation struct {
	ReservationID   string            `json:"reservation_id,omitempty"`
	PolicyID        string            `json:"policy_id,omitempty"`
	PolicyType      string            `json:"policy_type"`
	Metric          string            `json:"metric,omitempty"`
	Scope           string            `json:"scope,omitempty"`
	ScopeID         string            `json:"scope_id,omitempty"`
	PeriodID        string            `json:"period_id,omitempty"`
	Window          string            `json:"window,omitempty"`
	ReservedValue   int64             `json:"reserved_value,omitempty"`
	PendingKey      string            `json:"pending_key,omitempty"`
	SettledKey      string            `json:"settled_key,omitempty"`
	LeaseKey        string            `json:"lease_key,omitempty"`
	CountKey        string            `json:"count_key,omitempty"`
	EnforcementMode EnforcementMode   `json:"enforcement_mode,omitempty"`
	Meta            map[string]string `json:"meta,omitempty"`
}

// UsageActual is the canonical measured usage envelope for a single request.
// Not every metric is currently populated by the gateway, but the shape is
// defined now so future enforcement can be added without redesigning events.
type UsageActual struct {
	RequestCount     int64 `json:"request_count,omitempty"`
	TokensInput      int64 `json:"tokens_input,omitempty"`
	TokensOutput     int64 `json:"tokens_output,omitempty"`
	TokensTotal      int64 `json:"tokens_total,omitempty"`
	ReasoningTokens  int64 `json:"reasoning_tokens,omitempty"`
	ToolCalls        int64 `json:"tool_calls,omitempty"`
	ImageRequests    int64 `json:"image_requests,omitempty"`
	AudioSeconds     int64 `json:"audio_seconds,omitempty"`
	StreamSessions   int64 `json:"stream_sessions,omitempty"`
	CacheHitTokens   int64 `json:"cache_hit_tokens,omitempty"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitempty"`
	CacheMissTokens  int64 `json:"cache_miss_tokens,omitempty"`
}

// UsageSnapshot is the generic fact snapshot contract used by future baseline
// overlay / reconcile workers.
type UsageSnapshot struct {
	Version     int               `json:"version"`
	SnapshotID  string            `json:"snapshot_id"`
	PolicyType  string            `json:"policy_type"`
	Metric      string            `json:"metric"`
	Scope       string            `json:"scope"`
	ScopeID     string            `json:"scope_id"`
	PeriodKind  string            `json:"period_kind,omitempty"`
	PeriodID    string            `json:"period_id,omitempty"`
	RuntimeKey  string            `json:"runtime_key"`
	Value       int64             `json:"value"`
	Revision    int64             `json:"revision"`
	Watermark   string            `json:"watermark"`
	Status      string            `json:"status"`
	GeneratedAt string            `json:"generated_at"`
	Meta        map[string]string `json:"meta,omitempty"`
}
