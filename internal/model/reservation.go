package model

// ConcurrencyLease represents one request-scoped concurrency slot.
type ConcurrencyLease struct {
	PolicyID string `json:"policy_id,omitempty"`
	Scope    string `json:"scope,omitempty"`
	ScopeID  string `json:"scope_id,omitempty"`
	Metric   string `json:"metric,omitempty"`
	CountKey string `json:"count_key,omitempty"`
	LeaseKey string `json:"lease_key,omitempty"`
	HolderID string `json:"holder_id,omitempty"`
	LeaseTTL string `json:"lease_ttl,omitempty"`
}

// BudgetReservation mirrors quota-style pending/settled accounting for
// provider-side budgets. The gateway populates Reserved at admission and
// Actual at finalize.
type BudgetReservation struct {
	PolicyID            string `json:"policy_id,omitempty"`
	Scope               string `json:"scope,omitempty"`
	ScopeID             string `json:"scope_id,omitempty"`
	Metric              string `json:"metric,omitempty"`
	PeriodID            string `json:"period_id,omitempty"`
	RetentionTTLSeconds int    `json:"retention_ttl_seconds,omitempty"`
	PendingKey          string `json:"pending_key,omitempty"`
	SettledKey          string `json:"settled_key,omitempty"`
	Reserved            int    `json:"reserved,omitempty"`
	Actual              int64  `json:"actual,omitempty"`
	Selected            bool   `json:"selected,omitempty"`
}

// RateLimitReservation records that a request consumed a slot in a fixed-window
// rate limiter. It is fire-and-forget on the hot path (no rollback on failure
// for TTL-bounded counters), but kept explicit so observe / finalize code can
// surface the accounting.
type RateLimitReservation struct {
	PolicyID  string `json:"policy_id,omitempty"`
	Scope     string `json:"scope,omitempty"`
	ScopeID   string `json:"scope_id,omitempty"`
	Metric    string `json:"metric,omitempty"`
	CountKey  string `json:"count_key,omitempty"`
	Window    string `json:"window,omitempty"`
	WindowID  string `json:"window_id,omitempty"`
	Increment int    `json:"increment,omitempty"`
	TTLMillis int64  `json:"ttl_millis,omitempty"`
}

// PolicyDecision is the canonical record of one evaluator's outcome for a
// single matched policy. It complements the per-component PolicyGateResult
// summary by giving downstream observe / debug surfaces a uniform shape.
type PolicyDecision struct {
	PolicyID          string         `json:"policy_id"`
	PolicyType        string         `json:"policy_type"`
	ControlSemantic   string         `json:"control_semantic,omitempty"`
	Result            string         `json:"result"` // pass / reject / degrade / record_only
	DecisionBasis     string         `json:"decision_basis,omitempty"`
	LimitValue        int64          `json:"limit_value,omitempty"`
	UsedBefore        int64          `json:"used_before,omitempty"`
	UsedAfter         int64          `json:"used_after,omitempty"`
	AdditionalContext map[string]any `json:"additional_context,omitempty"`
}
