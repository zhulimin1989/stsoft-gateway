package providerctl

import (
	"context"
	"sort"

	"github.com/tokenplatform/gateway/internal/model"
)

// ProviderGate checks whether an attempt plan is allowed to proceed.
// Multiple gates are checked in sequence; any rejection triggers fallback.
// Gates that reserve resources (TPM buckets) write the Redis key name into rc
// so TPMCorrector can apply delta corrections post-response.
// Design ref: providerctl/ — "当前能不能发"
type ProviderGate interface {
	Check(ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext) error
	Name() string
}

// PrioritizedGate is the optional extension a ProviderGate implements when
// it cares about its position in the chain. Smaller numbers run earlier;
// gates that do not declare a priority default to the order in which
// they were registered.
//
// This lets a new gate (e.g. a future compliance gate) declare "I must run
// before BudgetChecker" by returning a smaller priority, without forcing
// every wire site to manually re-order Register calls.
type PrioritizedGate interface {
	Priority() int
}

// GateChain runs multiple gates in sequence.
type GateChain struct {
	gates []ProviderGate
}

func NewGateChain() *GateChain {
	return &GateChain{}
}

func (c *GateChain) Register(g ProviderGate) {
	c.gates = append(c.gates, g)
}

// RegisterAll appends every gate and re-sorts the chain by priority so
// callers can register a batch in any order. Gates that do not implement
// PrioritizedGate keep their relative registration order (stable sort).
func (c *GateChain) RegisterAll(gates ...ProviderGate) {
	for _, g := range gates {
		if g != nil {
			c.gates = append(c.gates, g)
		}
	}
	c.sortByPriority()
}

func (c *GateChain) sortByPriority() {
	sort.SliceStable(c.gates, func(i, j int) bool {
		return gatePriority(c.gates[i]) < gatePriority(c.gates[j])
	})
}

func gatePriority(g ProviderGate) int {
	if p, ok := g.(PrioritizedGate); ok {
		return p.Priority()
	}
	// Default sentinel: keeps non-prioritized gates after every gate that
	// declares an explicit priority but preserves their relative order.
	return 1 << 30
}

// Check runs all gates. Returns first error (short-circuit).
func (c *GateChain) Check(ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext) error {
	for _, g := range c.gates {
		if err := g.Check(ctx, plan, rc); err != nil {
			return err
		}
	}
	return nil
}

// Names returns the registered gates in chain order. Useful for
// diagnostics and tests asserting chain composition.
func (c *GateChain) Names() []string {
	out := make([]string, len(c.gates))
	for i, g := range c.gates {
		out[i] = g.Name()
	}
	return out
}
