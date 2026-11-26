package providerctl

// ComputeEffectivePerKeyCap returns the per-key concurrency cap a single
// upstream key is allowed to hold within a provider's total concurrency
// budget.
//
// Formula:
//
//	cap = max(min_per_key, ceil(provider_total / n_active))
//
// Rationale: PR-22AT — when one slow/bad upstream key fans out into
// many in-flight requests, it can monopolise the provider-level slot
// pool and starve healthy sibling keys. This function defines the
// fair share each key may hold; the executor enforces it via a second
// concurrency counter gw2:cc:provider_key:{pid}:{kid}:cc:count layered
// on top of the existing gw2:cc:provider:{pid}:cc:count.
//
// Edge cases:
//   - total <= 0 returns 0 (caller should skip per-key enforcement)
//   - n_active <= 0 returns total (degenerate; falls back to provider-total)
//   - min_per_key <= 0 is normalized to 1 (the design intent is a floor)
func ComputeEffectivePerKeyCap(total, nActive, minPerKey int) int {
	if total <= 0 {
		return 0
	}
	if minPerKey < 1 {
		minPerKey = 1
	}
	if nActive <= 0 {
		return total
	}
	share := (total + nActive - 1) / nActive // ceil(total / nActive)
	if share < minPerKey {
		return minPerKey
	}
	return share
}
