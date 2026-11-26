package auth

import (
	"context"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/tokencount"
)

// estimateTokens returns the per-request token reservation that the TPM
// admission gate (UnifiedPolicyGate.runRateLimit → AllowN) increments
// against the bucket. The same value is written to rc.EstimatedTotal so
// TPMCorrector can compute (actual - estimated) on response.
//
// Input side (bounded BPE tokenizer, 2026-06-10):
//   - Pull text out of rc.Std.Messages[].Content + Tools[] schema
//   - tokencount.Shared().CountTextBounded with rc.Model, then conservative
//     extrapolation when the request exceeds the configured sample cap
//   - Hot-path cost is dominated by encoder lookup (cached singleton);
//     measured ~50-200µs for typical Chat Completions bodies (see
//     BenchmarkEstimateTokens_Input). Negligible against upstream LLM
//     RTT in the hundreds of ms.
//   - Fallback to bodySize/4 when rc.Std is nil (e.g. decoder didn't
//     populate, embeddings endpoints, etc.) so the gate never gets 0
//     for a non-empty request.
//
// Output side (still heuristic):
//   - estimated_output = min(max_tokens, 4096) × 0.5
//   - Real outputs span 0.1% (short answer) to 100% (hit cap) of
//     max_tokens, so this is the dominant remaining error source.
//   - TPMCorrector adjusts post-response: delta = actual − estimated
//     INCRBYs the counter so cumulative error converges over time.
//     Within a single burst, however, output estimate can over- or
//     under-shoot 2-5x. Operators concerned about absolute accuracy
//     should pair TPM with concurrency policy (CC) to bound the burst.
//
// Both sides floor at 1 so a zero-byte request still reserves ≥ 2 total.
//
// Lives in its own file so the legacy RPM/TPM standalone checkers
// (rpm_checker.go / tpm_checker.go, retired 2026-05-26 in favor of
// UnifiedPolicyGate) could be deleted without taking this helper with
// them — UnifiedPolicyGate.runRateLimit imports it.
func estimateTokens(rc *model.RequestContext) int {
	return estimateTokensWithOptions(context.Background(), rc, tokencount.BoundedOptions{})
}

func estimateTokensWithOptions(ctx context.Context, rc *model.RequestContext, opts tokencount.BoundedOptions) int {
	if rc == nil {
		return 2
	}
	inputTokens := estimateInputTokensWithOptions(ctx, rc, opts)
	rc.EstimatedInputTokens = inputTokens
	if rc.MaxTokens > 0 {
		rc.EstimatedOutputBudget = rc.MaxTokens
	} else {
		rc.EstimatedOutputBudget = 0
	}

	maxOutput := rc.MaxTokens
	if maxOutput <= 0 {
		maxOutput = 4096
	} else if maxOutput > 4096 {
		maxOutput = 4096
	}

	estimatedOutput := maxOutput / 2 // 50% factor — see doc comment for trade-off
	if estimatedOutput < 1 {
		estimatedOutput = 1
	}

	total := inputTokens + estimatedOutput
	// 2026-05-26: hot-path slog.Debug 关闭(每请求触发,生产无价值,
	// 重新启用时取消注释即可)。
	// slog.Debug("TPM estimate",
	// 	"input", inputTokens,
	// 	"estimated_output", estimatedOutput,
	// 	"total", total,
	// 	"input_source", inputSourceLabel(rc),
	// )
	return total
}

// estimateInputTokens runs BPE tokenization over the parsed request text
// when rc.Std is available. Falls through to bodySize/4 otherwise.
func estimateInputTokens(rc *model.RequestContext) int {
	return estimateInputTokensWithOptions(context.Background(), rc, tokencount.BoundedOptions{})
}

func estimateInputTokensWithOptions(ctx context.Context, rc *model.RequestContext, opts tokencount.BoundedOptions) int {
	return tokencount.EstimateRequestInput(ctx, rc, opts)
}

// concatStdRequestText flattens the parts of a StandardRequest that the
// LLM will actually tokenize: text content in every message, plus tools
// schema (name + description + parameters JSON, which the upstream
// includes in its prompt formatting). Mirrors response/usage_extractor.go
// concatRequestText for the messages side and additionally walks tools —
// tool schemas can be hundreds of tokens and dominate input cost on
// agentic workloads.
func concatStdRequestText(std *model.StandardRequest) string {
	return tokencount.StandardRequestText(std)
}

// inputSourceLabel reports whether the input estimate used the
// tokenizer or fell back to byte/4. Exposed on the slog line so log
// queries can split "real tokenized" admission decisions from fallback
// cases when triaging unexpected reject patterns.
func inputSourceLabel(rc *model.RequestContext) string {
	if rc == nil || rc.Std == nil {
		return "bytes_over_4"
	}
	if concatStdRequestText(rc.Std) == "" {
		return "bytes_over_4"
	}
	return "tokenizer"
}
