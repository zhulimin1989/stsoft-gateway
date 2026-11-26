package tokencount

// Family-weighted token estimation (2026-10-15). Replaces flat byte/4 for
// text we actually hold (full prompts, non-stream bodies, SSE samples).
// Weights are tokens-per-feature calibrated by new-api's tokenkit against
// real upstream usage on agent traffic; the zhipu family starts uncalibrated
// (CJK 1.0) and is tuned from reconciliation data after rollout.
//
// Semantics unchanged: every value produced here is TokenSource=estimated /
// estimated_local — never tokenizer-accurate, never provider authority.

import (
	"math"
	"strings"
	"unicode"
)

// Family groups models that tokenize text alike.
type Family string

const (
	FamilyOpenAI  Family = "openai"
	FamilyClaude  Family = "claude"
	FamilyGemini  Family = "gemini"
	FamilyZhipu   Family = "zhipu" // GLM series; CJK-heavy traffic
	FamilyUnknown Family = "unknown"
)

// ModelFamily classifies a model name, case-insensitively; vendor prefixes
// and date/version suffixes are tolerated.
func ModelFamily(model string) Family {
	m := strings.ToLower(model)
	switch {
	case strings.Contains(m, "gemini"):
		return FamilyGemini
	case strings.Contains(m, "claude"):
		return FamilyClaude
	case strings.Contains(m, "glm") || strings.Contains(m, "zhipu") || strings.Contains(m, "chatglm"):
		return FamilyZhipu
	case isOpenAITextModel(m):
		return FamilyOpenAI
	default:
		return FamilyUnknown
	}
}

func isOpenAITextModel(model string) bool {
	for _, marker := range []string{"gpt-", "o1", "o3", "o4", "chatgpt"} {
		if strings.Contains(model, marker) {
			return true
		}
	}
	return false
}

// featureWeights are estimated tokens per text feature.
type featureWeights struct {
	Word       float64 // each run of Latin letters
	Number     float64 // each run of digits
	CJK        float64 // each Chinese/Japanese/Korean character
	Symbol     float64 // each ordinary punctuation mark
	MathSymbol float64 // each math symbol
	URLDelim   float64 // each URL delimiter (/ : ? & = ; # %)
	AtSign     float64 // each @
	Emoji      float64 // each emoji
	Newline    float64 // each newline or tab
	Space      float64 // each other whitespace
}

var familyWeights = map[Family]featureWeights{
	FamilyOpenAI: {
		Word: 0.75, Number: 1.86, CJK: 0.96, Symbol: 0.6, MathSymbol: 2.68,
		URLDelim: 0.77, AtSign: 2.0, Emoji: 2.12, Newline: 0.95, Space: 0.17,
	},
	FamilyClaude: {
		Word: 1.24, Number: 1.53, CJK: 1.38, Symbol: 0.66, MathSymbol: 4.52,
		URLDelim: 0.74, AtSign: 2.82, Emoji: 2.6, Newline: 1.19, Space: 0.14,
	},
	FamilyGemini: {
		Word: 0.89, Number: 2.42, CJK: 0.93, Symbol: 0.65, MathSymbol: 1.05,
		URLDelim: 1.3, AtSign: 2.5, Emoji: 1.08, Newline: 1.28, Space: 0,
	},
	// Uncalibrated: starts near the OpenAI row with CJK raised to 1.0 (GLM
	// emits roughly one token per Chinese character). Tune from provider-bill
	// reconciliation during the estimated_local grayscale.
	FamilyZhipu: {
		Word: 0.9, Number: 1.86, CJK: 1.0, Symbol: 0.6, MathSymbol: 2.68,
		URLDelim: 0.77, AtSign: 2.0, Emoji: 2.12, Newline: 0.95, Space: 0.17,
	},
	FamilyUnknown: {
		Word: 1.02, Number: 1.55, CJK: 0.85, Symbol: 0.4, MathSymbol: 2.68,
		URLDelim: 1.0, AtSign: 2.0, Emoji: 2.12, Newline: 0.5, Space: 0.42,
	},
}

// Estimate returns the family-weighted token estimate of text for model.
// Non-empty text never returns 0, preserving the byte/4 non-zero floor
// convention callers rely on.
func Estimate(model, text string) int {
	if text == "" {
		return 0
	}
	return EstimateFamily(ModelFamily(model), text)
}

// EstimateFamily returns the weighted estimate for an explicit family.
func EstimateFamily(family Family, text string) int {
	w, ok := familyWeights[family]
	if !ok {
		w = familyWeights[FamilyUnknown]
	}
	var count float64

	type wordType int
	const (
		none wordType = iota
		latin
		number
	)
	current := none

	for _, r := range text {
		if unicode.IsSpace(r) {
			current = none
			if r == '\n' || r == '\t' {
				count += w.Newline
			} else {
				count += w.Space
			}
			continue
		}
		if isCJKRune(r) {
			current = none
			count += w.CJK
			continue
		}
		if isEmojiRune(r) {
			current = none
			count += w.Emoji
			continue
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			next := latin
			if unicode.IsNumber(r) {
				next = number
			}
			if current != next {
				if next == number {
					count += w.Number
				} else {
					count += w.Word
				}
				current = next
			}
			continue
		}
		current = none
		switch {
		case isMathSymbolRune(r):
			count += w.MathSymbol
		case r == '@':
			count += w.AtSign
		case isURLDelimRune(r):
			count += w.URLDelim
		default:
			count += w.Symbol
		}
	}

	n := int(math.Ceil(count))
	if n < 1 {
		n = 1
	}
	return n
}

// EstimateSampled weighted-estimates a (possibly truncated) text sample and
// extrapolates to totalRunes when the full stream/text was larger than the
// sample. sampleRunes == 0 falls back to plain Estimate on the sample.
func EstimateSampled(model, sample string, totalRunes int) int {
	if sample == "" {
		return 0
	}
	base := Estimate(model, sample)
	sampleRunes := len([]rune(sample))
	if totalRunes <= sampleRunes || sampleRunes == 0 {
		return base
	}
	// Linear extrapolation by rune ratio; capped-sample streams should not
	// settle at the sample's token count.
	scaled := int(math.Ceil(float64(base) * float64(totalRunes) / float64(sampleRunes)))
	if scaled < base {
		return base
	}
	return scaled
}

func isCJKRune(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		(r >= 0x3040 && r <= 0x30FF) || // Japanese kana
		(r >= 0xAC00 && r <= 0xD7A3) // Korean Hangul syllables
}

func isEmojiRune(r rune) bool {
	return (r >= 0x1F300 && r <= 0x1F9FF) ||
		(r >= 0x2600 && r <= 0x26FF) ||
		(r >= 0x2700 && r <= 0x27BF) ||
		(r >= 0x1FA00 && r <= 0x1FAFF)
}

func isMathSymbolRune(r rune) bool {
	if strings.ContainsRune("∑∫∂√∞≤≥≠≈±×÷∈∉∋∌⊂⊃⊆⊇∪∩∧∨¬∀∃∄∅∆∇∝∟∠∡∢°′″‴⁺⁻⁼⁽⁾ⁿ₀₁₂₃₄₅₆₇₈₉₊₋₌₍₎²³¹⁴⁵⁶⁷⁸⁹⁰", r) {
		return true
	}
	return (r >= 0x2200 && r <= 0x22FF) ||
		(r >= 0x2A00 && r <= 0x2AFF) ||
		(r >= 0x1D400 && r <= 0x1D7FF)
}

func isURLDelimRune(r rune) bool {
	return strings.ContainsRune("/:?&=;#%", r)
}
