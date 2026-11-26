// Package tokencount estimates token counts when an upstream provider returns
// missing or zero usage. Used as a fallback by the response usage extractor so
// the downstream consumer always sees non-zero billable counts.
//
// Text the gateway actually holds (full prompts, non-stream bodies, SSE
// samples) uses family-weighted estimation (estimate.go, 2026-10-15); raw
// byte sizes without text keep the byte/4 floor. tiktoken-go stays removed:
// it only models OpenAI BPE tables and systematically mis-counts Chinese /
// non-OpenAI model families; billing must not pretend those estimates are
// tokenizer-accurate. All values remain TokenSource=estimated.
package tokencount

import (
	"context"
	"unicode/utf8"
)

const (
	DefaultMaxEstimateBytes   = 64 * 1024
	DefaultEstimateChunkBytes = 4 * 1024
)

// Counter exposes CountText for callers/tests. Implementation is byte/4.
type Counter interface {
	CountText(model, text string) int
}

// BoundedOptions caps how much request/response text is sampled for the
// byte/4 estimate (admission path). Zero values use package defaults.
type BoundedOptions struct {
	MaxBytes   int
	ChunkBytes int
}

// Result describes a bounded estimate attempt. Fallback is always true for
// the byte/4 path so callers treat the value as unsafe for provider reconcile.
type Result struct {
	Tokens         int
	BytesTokenized int
	BytesTotal     int
	Capped         bool
	Fallback       bool
	Err            error
}

// DefaultCounter is a stateless byte/4 estimator kept for API compatibility.
type DefaultCounter struct{}

// NewDefaultCounter constructs the shared byte/4 counter.
func NewDefaultCounter() *DefaultCounter { return &DefaultCounter{} }

var shared = NewDefaultCounter()

// Shared returns the package-level singleton counter.
func Shared() *DefaultCounter { return shared }

// CountText returns the family-weighted estimate for text (see estimate.go).
// Empty text returns 0.
func (c *DefaultCounter) CountText(model, text string) int {
	return Estimate(model, text)
}

// CountTextBounded estimates over at most maxBytes of text. Chunking is
// retained only as a sampling bound for huge payloads. The weighted sample
// estimate is extrapolated by byte ratio and never drops below the full-body
// byte/4 floor, so long CJK-heavy payloads cannot undercount vs the legacy
// estimator.
func (c *DefaultCounter) CountTextBounded(ctx context.Context, model, text string, maxBytes, chunkBytes int) Result {
	_ = chunkBytes
	result := Result{BytesTotal: len(text), Fallback: true}
	if text == "" {
		return result
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			result.Tokens = ByteEstimate(result.BytesTotal)
			result.Err = err
			return result
		}
	}
	maxBytes, _ = normalizeBounds(maxBytes, chunkBytes)
	limit := result.BytesTotal
	if maxBytes < limit {
		limit = maxBytes
		result.Capped = true
	}
	if result.Capped && limit > 0 && limit < result.BytesTotal {
		for limit > 0 && !utf8.RuneStart(text[limit]) {
			limit--
		}
	}
	result.BytesTokenized = limit
	sample := text[:limit]
	if !result.Capped {
		result.Tokens = Estimate(model, sample)
		return result
	}
	// Extrapolate the weighted sample over the full payload by byte ratio,
	// never below the full-body byte/4 floor.
	sampleTokens := Estimate(model, sample)
	ratio := ceilMulDiv(sampleTokens, result.BytesTotal, result.BytesTokenized)
	floor := ByteEstimate(result.BytesTotal)
	if ratio < floor {
		ratio = floor
	}
	result.Tokens = ratio
	return result
}

// ByteEstimate is the gateway's byte/4 estimate with a non-zero floor.
func ByteEstimate(byteCount int) int {
	n := byteCount / 4
	if n < 1 {
		n = 1
	}
	return n
}

// ConservativeEstimate returns the byte/4 estimate for result.
func ConservativeEstimate(result Result) int {
	if result.Tokens > 0 {
		return result.Tokens
	}
	return ByteEstimate(result.BytesTotal)
}

func normalizeBounds(maxBytes, chunkBytes int) (int, int) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxEstimateBytes
	}
	if chunkBytes <= 0 {
		chunkBytes = DefaultEstimateChunkBytes
	}
	if chunkBytes > maxBytes {
		chunkBytes = maxBytes
	}
	return maxBytes, chunkBytes
}

func ceilMulDiv(a, b, div int) int {
	if a <= 0 || b <= 0 || div <= 0 {
		return 0
	}
	n := int64(a)*int64(b) + int64(div) - 1
	return int(n / int64(div))
}
