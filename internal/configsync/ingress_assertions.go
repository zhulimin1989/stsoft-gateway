package configsync

import (
	"log/slog"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// CompileIngressAssertions validates the published G7
// ingress_product_assertions entries and compiles them into the
// pattern-keyed index consumed by ingress.Server.SetIngressAssertions
// (which snapshot-swaps it atomically).
//
// Fail-open by design (G7 §4) — assertions are an observation/admission
// enhancement, never core routing config:
//
//   - nil / empty / all-invalid input ⇒ nil ⇒ the caller clears the index
//     (every gate unasserted — byte-for-byte pre-G7 behavior);
//   - a bad entry (blank pattern, no usable allowed_products) is dropped
//     with a WARN log and must never fail the whole platform apply — the
//     same payload carries retry / auth / timeout config that has to land;
//   - unknown Mode strings pass through verbatim: the Phase A checker
//     normalizes anything that isn't "enforce" to warn, and keeping the
//     original string preserves debuggability;
//   - duplicate patterns: last entry wins, logged at WARN (publisher-side
//     validation should make this unreachable).
func CompileIngressAssertions(entries []IngressProductAssertion) map[string]model.GateAssertion {
	if len(entries) == 0 {
		return nil
	}
	index := make(map[string]model.GateAssertion, len(entries))
	for i, entry := range entries {
		pattern := strings.TrimSpace(entry.Pattern)
		if pattern == "" {
			slog.Warn("ingress_product_assertions: dropping entry with empty pattern",
				"index", i)
			continue
		}
		products := make([]string, 0, len(entry.AllowedProducts))
		for _, p := range entry.AllowedProducts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				products = append(products, trimmed)
			}
		}
		if len(products) == 0 {
			slog.Warn("ingress_product_assertions: dropping entry with no usable allowed_products",
				"index", i, "pattern", pattern)
			continue
		}
		if _, dup := index[pattern]; dup {
			slog.Warn("ingress_product_assertions: duplicate pattern, last entry wins",
				"pattern", pattern)
		}
		index[pattern] = model.GateAssertion{
			Pattern:  pattern,
			Products: products,
			Mode:     entry.Mode,
		}
	}
	if len(index) == 0 {
		return nil
	}
	return index
}
