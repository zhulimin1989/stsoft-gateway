package auth

import (
	"net/http"

	"github.com/tokenplatform/gateway/internal/model"
)

// PolicyResolver is the canonical façade over policy matching. It is registered
// in the auth chain ahead of UnifiedPolicyGate so subsequent components can
// rely on rc.MatchedPolicies being populated.
//
// The resolver itself never writes to Redis — it only:
//   1. iterates rc.Meta.Policies
//   2. filters by scope / metric / conditions / effective time
//   3. instantiates runtime keys (period_id / window_id / holder_id placeholders)
//   4. populates rc.MatchedPolicies with the {Quota, RateLimit, Concurrency} buckets
//
// Tests and unit checkers that need the same behavior independently can call
// EnsureMatchedPolicies directly.
type PolicyResolver struct{}

// NewPolicyResolver returns a stateless PolicyResolver suitable for the auth chain.
func NewPolicyResolver() *PolicyResolver { return &PolicyResolver{} }

func (p *PolicyResolver) Name() string { return "policy_resolver" }

func (p *PolicyResolver) Check(_ *http.Request, rc *model.RequestContext) error {
	EnsureMatchedPolicies(rc)
	return nil
}

// EnsureMatchedPolicies populates rc.MatchedPolicies if not yet resolved and
// returns a pointer to it. Returns nil when rc / rc.Meta is nil.
//
// This is the public entrypoint that internal callers should prefer over the
// package-private ensureMatchedPolicies helper.
func EnsureMatchedPolicies(rc *model.RequestContext) *model.PolicyMatchSet {
	return ensureMatchedPolicies(rc)
}
