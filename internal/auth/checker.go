package auth

import (
	"net/http"
	"sort"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// AdmissionChecker validates a request against a specific admission rule.
// Each checker focuses on one concern (single responsibility).
// Design ref: 编码实施计划.md 四-5.2 鉴权检查链
type AdmissionChecker interface {
	// Check validates the request. Returns nil if passed, *model.APIError if rejected.
	Check(r *http.Request, rc *model.RequestContext) error
	// Name returns the checker name for logging and tracing.
	Name() string
}

// PrioritizedChecker is the optional extension an AdmissionChecker
// implements when it cares about its position in the chain. Smaller
// numbers run earlier; checkers that do not declare a priority default
// to the order in which they were registered.
//
// This enables a new checker (e.g. a future GeoBlocker or JWT validator)
// to declare "I must run before KeyValidator" by returning a smaller
// priority, without forcing every wire site to manually re-order
// Register calls.
type PrioritizedChecker interface {
	Priority() int
}

// Chain executes a sequence of AdmissionCheckers in order.
// Short-circuits on the first failure (no further checks after a rejection).
type Chain struct {
	checkers []AdmissionChecker
}

// NewChain creates an empty admission chain.
func NewChain() *Chain {
	return &Chain{}
}

// Register adds a checker to the chain. Checkers execute in registration order.
func (c *Chain) Register(checker AdmissionChecker) {
	c.checkers = append(c.checkers, checker)
}

// RegisterAll appends every checker and re-sorts the chain by priority so
// callers can register a batch in any order. Checkers that do not
// implement PrioritizedChecker keep their relative registration order
// (stable sort).
func (c *Chain) RegisterAll(checkers ...AdmissionChecker) {
	for _, checker := range checkers {
		if checker != nil {
			c.checkers = append(c.checkers, checker)
		}
	}
	c.sortByPriority()
}

func (c *Chain) sortByPriority() {
	sort.SliceStable(c.checkers, func(i, j int) bool {
		return checkerPriority(c.checkers[i]) < checkerPriority(c.checkers[j])
	})
}

func checkerPriority(checker AdmissionChecker) int {
	if p, ok := checker.(PrioritizedChecker); ok {
		return p.Priority()
	}
	// Default sentinel: keeps non-prioritized checkers after every checker
	// that declares an explicit priority but preserves their relative
	// order.
	return 1 << 30
}

// Check runs all registered checkers in order. Returns on first failure.
func (c *Chain) Check(r *http.Request, rc *model.RequestContext) error {
	for _, checker := range c.checkers {
		// 2026-05-25: per-checker "==> 执行 X 检查 / <== 执行 X 检查 pass"
		// is 30 lines per request × 15 checkers = pure noise on the happy
		// path. The aggregate "执行认证链 pass" line (emitted by the
		// outer caller) is enough — single milestone per request.
		// Reject path keeps its <== with full evidence, see below.
		if err := checker.Check(r, rc); err != nil {
			attrs := map[string]any{
				"checker": checker.Name(),
			}
			if apiErr, ok := err.(*model.APIError); ok {
				attrs["status"] = apiErr.HTTPStatus
				attrs["error_code"] = apiErr.Code
				if apiErr.Type != "" {
					attrs["error_type"] = apiErr.Type
				}
				if apiErr.Message != "" {
					attrs["error_message"] = apiErr.Message
				}
				if apiErr.Param != "" {
					attrs["error_param"] = apiErr.Param
				}
				if apiErr.RetryAfter > 0 {
					attrs["retry_after_sec"] = apiErr.RetryAfter
				}
				// Surface checker-specific evidence stashed in
				// APIError.Metadata (rate-limit current/limit/remaining,
				// missing capability, etc.). Skip key_id — checkers
				// already populate it via rc.KeyID which the request
				// event builder reads separately.
				for k, v := range apiErr.Metadata {
					if k == "key_id" {
						continue
					}
					attrs["error_meta_"+k] = v
				}
			} else {
				attrs["error"] = err.Error()
			}
			observe.LogStep(rc, "<==", "执行 "+checker.Name()+" 检查", "reject", attrs)
			// Push to RequestContext.FailureRejectAttrs so RequestEvent.
			// Error.RejectAttrs carries the same evidence the slog line
			// did — request_id reverse-lookup off the event store has
			// the full reject reason without joining decision steps.
			if rc != nil {
				if rc.FailureRejectAttrs == nil {
					rc.FailureRejectAttrs = make(map[string]any, len(attrs))
				}
				for k, v := range attrs {
					rc.FailureRejectAttrs[k] = v
				}
			}
			return err
		}
		// Happy-path "<== 执行 X 检查 pass" suppressed — see comment
		// at the top of this loop.
	}
	return nil
}

// Len returns the number of registered checkers.
func (c *Chain) Len() int {
	return len(c.checkers)
}

// Names returns the registered checkers in chain order. Useful for
// diagnostics and tests asserting chain composition.
func (c *Chain) Names() []string {
	out := make([]string, len(c.checkers))
	for i, checker := range c.checkers {
		out[i] = checker.Name()
	}
	return out
}
