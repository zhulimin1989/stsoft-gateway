package convert

import "strings"

// Effort levels recognised across providers. Lowercase canonical form.
const (
	ReasoningEffortMinimal = "minimal"
	ReasoningEffortLow     = "low"
	ReasoningEffortMedium  = "medium"
	ReasoningEffortHigh    = "high"
)

// effortBudgetTokens is the conversion table from a coarse-grained effort
// level to an explicit token budget for providers that need a number
// (Anthropic thinking.budget_tokens, Gemini thinkingConfig.thinkingBudget).
//
// The mapping is intentionally conservative — it's better to underspend than
// to OOM the upstream's token quota. Callers who care about exact budget
// should set BudgetTokens explicitly rather than relying on this table.
var effortBudgetTokens = map[string]int{
	ReasoningEffortMinimal: 1024,
	ReasoningEffortLow:     4096,
	ReasoningEffortMedium:  8192,
	ReasoningEffortHigh:    16384,
}

// EffortToBudget converts an effort level to a token budget. Unknown levels
// (or the empty string) return 0.
func EffortToBudget(effort string) int {
	return effortBudgetTokens[strings.ToLower(strings.TrimSpace(effort))]
}

// BudgetToEffort buckets a token budget into the closest effort level.
// Used when a caller set Reasoning.BudgetTokens but the upstream (OpenAI
// Chat Completions) only accepts an effort level. Returns "" for budget ≤ 0
// so callers can treat it as "no reasoning preference set".
func BudgetToEffort(budget int) string {
	switch {
	case budget <= 0:
		return ""
	case budget < 2048:
		return ReasoningEffortMinimal
	case budget < 6144:
		return ReasoningEffortLow
	case budget < 12288:
		return ReasoningEffortMedium
	default:
		return ReasoningEffortHigh
	}
}
