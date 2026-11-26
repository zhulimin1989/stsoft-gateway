package routing

import (
	"context"

	"github.com/tokenplatform/gateway/internal/model"
)

// CandidateState is the per-candidate fact captured by the selector at
// decision time. Matches the minimum fields enumerated in design doc §6.5.1.
type CandidateState struct {
	Scope           Scope
	Warm            bool
	P50Ms           int
	P95Ms           int
	FreshnessMs     int64
	CBState         string // open / closed / half_open / "" (no CB data)
	KeyFailureState string // reserved for v1.5 KeyFailureTracker
}

// DecisionAudit is the structured fact handed to the audit emitter when the
// selector finishes. It will be serialized into `request_event.decision`
// (see §6.5.1 / T32). Implementations that just want to log can write the
// fields directly; production code routes this into the request event.
type DecisionAudit struct {
	ProductRoute *ProductRouteDecision

	// Candidates is the routes the selector considered after override and
	// CB filtering. May be empty if everything was filtered out.
	Candidates []model.ModelRoute

	// CandidateState maps a stable scope key ("provider|baseURL|upstream")
	// to its observed shadow + health state at decision time.
	CandidateState map[string]CandidateState

	// BufferCandidates is the subset of Candidates that survived the
	// ceiling + buffer_ratio filter, i.e. the eligible pool for random
	// selection. Always empty when ReasonCode is "hard_override" or
	// "priority_fallback_all_cold".
	BufferCandidates []model.ModelRoute

	// Chosen is the route the selector returned (or zero-value if it
	// returned nil — in that case ReasonCode explains why).
	Chosen model.ModelRoute

	// ReasonCode is the machine-readable label that callers can grep for.
	// Stable values:
	//   - hard_override
	//   - auto_latency_buffer
	//   - auto_latency_best_only
	//   - priority_fallback_all_cold
	//   - no_candidates
	ReasonCode string

	// OverrideMatch captures which override (if any) participated. Empty
	// when no override hit.
	OverrideMatch string

	// FallbackCount is bumped by the caller if this selector run was
	// triggered as part of a fallback chain; the selector itself
	// passes through 0.
	FallbackCount int
}

// DecisionAuditEmitter receives the audit fact. The production
// implementation pulls the in-flight RequestContext out of ctx (bound via
// model.WithRequestContext) and writes a step into rc.EventDecisionSteps
// so request_event.decision.steps[] carries it. Tests typically use a
// capture-style mock that ignores ctx.
type DecisionAuditEmitter interface {
	Emit(ctx context.Context, audit DecisionAudit)
}

// NoopDecisionAuditEmitter discards audit facts. Used when shadow mode is
// off (no decision audit to publish) so the selector can call Emit
// unconditionally.
type NoopDecisionAuditEmitter struct{}

func (NoopDecisionAuditEmitter) Emit(context.Context, DecisionAudit) {}

// ScopeKey is the canonical string serialization used for CandidateState
// map keys. Cross-repo consumers must match this format.
func ScopeKey(s Scope) string {
	return s.ProviderID + "|" + s.BaseURL + "|" + s.UpstreamModel
}
