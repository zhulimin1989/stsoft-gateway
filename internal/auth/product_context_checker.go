package auth

import (
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/observe"
)

// ProductContextChecker outcomes — the exhaustive result set of the G7
// two-layer product admission check (design: tokenplatform-spec
// design/G7-product-context-admission.md §2.1). Every request through an
// auth chain that mounts this checker records exactly one of these on its
// decision trace.
const (
	// ProductContextOutcomeUnasserted — the gate has no published product
	// assertion. First layer absent → pass unconditionally (a missing
	// assertion must never reject; fail-open by construction, risk R5).
	ProductContextOutcomeUnasserted = "unasserted"
	// ProductContextOutcomeMatch — key-proved product ∈ gate's allowed set.
	ProductContextOutcomeMatch = "match"
	// ProductContextOutcomeUnknown — gate asserted but the key carries no
	// product_id (keymeta not backfilled). NEVER rejected, in any mode,
	// until Phase C §5.2-③ coverage reaches 100% (risk R1 PAYG insurance).
	ProductContextOutcomeUnknown = "unknown"
	// ProductContextOutcomeWarnMismatch — key product ∉ allowed set but at
	// least one of the two gates (per-gate mode / global env) is closed:
	// observe + pass.
	ProductContextOutcomeWarnMismatch = "warn_mismatch"
	// ProductContextOutcomeReject — mismatch with mode=enforce AND the
	// global env gate on: 403 product_context_mismatch.
	ProductContextOutcomeReject = "reject"
)

// ProductContextChecker enforces ADR-0010/0011 gate↔key product
// consistency: "the gate asserts product set P; the key must prove a
// product in P". It consumes rc.GateAssertion (stamped by ingress from
// the published assertion index before the chain runs) and rc.ProductID
// (materialized from scope_attrs by KeyValidator), so it performs no I/O.
//
// Chain position: after the 401-class identity checkers (KeyValidator /
// StatusChecker / ExpiryChecker), before ModelPermissionChecker —
// ADR-0011 step ③ ("is the key entitled to this gate's product?") must
// answer before step ④ model-level entitlement details.
//
// Rejection needs BOTH gates open (route_graph 双闸 precedent):
// per-gate assertion mode == enforce AND the global
// GATEWAY_PRODUCT_CONTEXT_ENFORCE deploy gate (constructor arg). Any
// other combination observes (decision event + counter + slog) and
// passes. G7 Phase A ships with no production assertion data published,
// so every live request records outcome=unasserted — zero behavior change.
type ProductContextChecker struct {
	// enforceEnabled is the global deploy gate
	// (GATEWAY_PRODUCT_CONTEXT_ENFORCE, default off). Second of the two
	// gates; the first is the per-gate assertion Mode.
	enforceEnabled bool

	// Phase A observation counters (capability_shadow-style atomics;
	// Prometheus label surface arrives with the Phase B config lane).
	warnMismatches atomic.Int64
	unknowns       atomic.Int64
	rejects        atomic.Int64
}

// NewProductContextChecker builds the checker. enforceEnabled mirrors the
// GATEWAY_PRODUCT_CONTEXT_ENFORCE env gate resolved at wiring time.
func NewProductContextChecker(enforceEnabled bool) *ProductContextChecker {
	return &ProductContextChecker{enforceEnabled: enforceEnabled}
}

func (c *ProductContextChecker) Name() string { return "product_context" }

// WarnMismatchCount returns how many requests were observed with a
// gate↔key product mismatch that was NOT rejected (warn mode / env off).
func (c *ProductContextChecker) WarnMismatchCount() int64 { return c.warnMismatches.Load() }

// UnknownCount returns how many requests hit an asserted gate with a key
// that carries no product_id.
func (c *ProductContextChecker) UnknownCount() int64 { return c.unknowns.Load() }

// RejectCount returns how many requests were rejected with
// product_context_mismatch. Phase A/B acceptance requires this to stay 0
// in production (no enforce data published, env off).
func (c *ProductContextChecker) RejectCount() int64 { return c.rejects.Load() }

func (c *ProductContextChecker) Check(_ *http.Request, rc *model.RequestContext) error {
	if rc == nil {
		return nil
	}

	assertion := rc.GateAssertion
	if assertion == nil {
		c.observe(rc, ProductContextOutcomeUnasserted, nil)
		return nil
	}

	keyProduct := rc.ProductID
	switch {
	case keyProduct == "":
		c.unknowns.Add(1)
		c.observe(rc, ProductContextOutcomeUnknown, assertion)
		return nil
	case containsProduct(assertion.Products, keyProduct):
		c.observe(rc, ProductContextOutcomeMatch, assertion)
		return nil
	}

	// Mismatch. Reject only when the per-gate mode says enforce AND the
	// global deploy gate is open.
	if normalizeGateAssertionMode(assertion.Mode) == model.GateAssertionModeEnforce && c.enforceEnabled {
		c.rejects.Add(1)
		c.observe(rc, ProductContextOutcomeReject, assertion)
		// Bare sentinel on purpose: gate_products / key_product must not
		// ride APIError.Metadata toward the client wire (§2.4); the
		// decision event above carries the full evidence.
		return model.ErrProductContextMismatch
	}
	c.warnMismatches.Add(1)
	c.observe(rc, ProductContextOutcomeWarnMismatch, assertion)
	return nil
}

// normalizeGateAssertionMode maps the published mode string onto the two
// legal modes. Anything that is not an explicit "enforce" — empty,
// "warn", garbage — is warn: enforce must never be the accidental
// interpretation of a malformed value (risk R4/R6 fail-open rule).
func normalizeGateAssertionMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), model.GateAssertionModeEnforce) {
		return model.GateAssertionModeEnforce
	}
	return model.GateAssertionModeWarn
}

func containsProduct(products []string, product string) bool {
	for _, p := range products {
		if p == product {
			return true
		}
	}
	return false
}

// observe emits the per-request decision step and, for the outcomes that
// oncall must be able to grep without the event pipeline
// (unknown / warn_mismatch / reject), a structured slog line. Pass-class
// outcomes record at normal priority; warn_mismatch / reject are critical
// (they are the Phase B→C graduation evidence, §5.2).
func (c *ProductContextChecker) observe(rc *model.RequestContext, outcome string, assertion *model.GateAssertion) {
	attrs := map[string]any{
		"outcome":     outcome,
		"enforce_env": c.enforceEnabled,
	}
	if assertion != nil {
		attrs["gate_pattern"] = assertion.Pattern
		attrs["gate_products"] = assertion.Products
		attrs["mode"] = normalizeGateAssertionMode(assertion.Mode)
	}
	if rc.ProductID != "" {
		attrs["key_product"] = rc.ProductID
	}

	priority := model.EventPriorityNormal
	detail := "summary"
	if outcome == ProductContextOutcomeWarnMismatch || outcome == ProductContextOutcomeReject {
		priority = model.EventPriorityCritical
		detail = "detail"
	}
	observe.RecordDecision(rc, "auth", "product_context", outcome, detail, priority, attrs)

	switch outcome {
	case ProductContextOutcomeUnknown, ProductContextOutcomeWarnMismatch, ProductContextOutcomeReject:
		logAttrs := []any{
			"request_id", rc.RequestID,
			"key_id", rc.KeyID,
			"outcome", outcome,
			"key_product", rc.ProductID,
			"enforce_env", c.enforceEnabled,
		}
		if assertion != nil {
			logAttrs = append(logAttrs,
				"gate_pattern", assertion.Pattern,
				"gate_products", strings.Join(assertion.Products, ","),
				"mode", normalizeGateAssertionMode(assertion.Mode),
			)
		}
		slog.Warn("product context admission", logAttrs...)
	}
}
