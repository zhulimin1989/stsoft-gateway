package model

// RequestLengthClass classifies a request by its declared output upper bound
// (`max_tokens`). The class drives length-aware routing decisions (timeout
// budgets, concurrency pool, key filtering) — see
// `docs/2026-05-25-length-aware-routing-design.md` for the full design.
//
// Phase 1 (current): the gateway computes and surfaces the class on
// RequestEvent so operators can observe real traffic distribution.
// Phase 2: a separate per-class pool with its own TransportOptions /
// concurrency cap.
type RequestLengthClass string

const (
	// LengthClassShort: max_tokens unset (0) or below ShortMaxTokens.
	// Typical use: FAQ, single-shot tool calls, classification tasks.
	LengthClassShort RequestLengthClass = "short"

	// LengthClassNormal: between ShortMaxTokens and LongMinTokens.
	// Typical use: conversational replies, mid-size generation.
	LengthClassNormal RequestLengthClass = "normal"

	// LengthClassLong: max_tokens above LongMinTokens. Typical use: big
	// HTML reports, long-form documents, code batch generation. These
	// are the requests most exposed to the 2026-05-25 long-stream
	// truncation failure mode — they should eventually route through a
	// dedicated long-pool with looser timer budgets, or be steered to a
	// background-job API entirely.
	LengthClassLong RequestLengthClass = "long"
)

// LengthThresholds defines the cut points between the three length classes.
// Zero values fall back to safe defaults (2048 / 16384) — these reflect a
// rough industry midpoint and the typical Anthropic/OpenAI Claude 4 / GPT-4
// "comfortably long" knee. Operators should tune via PlatformConfig once
// real traffic data is in.
type LengthThresholds struct {
	// ShortMaxTokens is the inclusive upper bound for the short class.
	// max_tokens <= ShortMaxTokens → short. Zero → default 2048.
	ShortMaxTokens int

	// LongMinTokens is the exclusive lower bound for the long class.
	// max_tokens > LongMinTokens → long. Zero → default 16384.
	LongMinTokens int
}

// Resolve fills in safe defaults for zero values. Does not mutate; returns
// a copy so the caller can keep the published config canonical.
func (t LengthThresholds) Resolve() LengthThresholds {
	if t.ShortMaxTokens <= 0 {
		t.ShortMaxTokens = 2048
	}
	if t.LongMinTokens <= 0 {
		t.LongMinTokens = 16384
	}
	return t
}

// ClassifyRequestLength maps a max_tokens value to its RequestLengthClass.
// max_tokens == 0 (client didn't declare) is treated as short — most
// clients that omit the field have small default outputs in mind.
//
// The thresholds are resolved through LengthThresholds.Resolve() so zero
// values produce safe defaults; callers can pass LengthThresholds{} to get
// the default classification.
func ClassifyRequestLength(maxTokens int, t LengthThresholds) RequestLengthClass {
	t = t.Resolve()
	if maxTokens <= t.ShortMaxTokens {
		return LengthClassShort
	}
	if maxTokens > t.LongMinTokens {
		return LengthClassLong
	}
	return LengthClassNormal
}
