package routing

import (
	"context"
	"errors"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// SampleSignals carries the non-result-struct context the recorder needs to
// classify a sample correctly. TTFBMs and DisconnectStage come from the
// SSE transport's rc fields; other fields will grow as T32 enriches the
// request_event surface.
type SampleSignals struct {
	TTFBMs          int64
	DisconnectStage string // "" | "stream_start" | "stream_mid"
}

// ShadowSampleRecorder is the writer half of the latency shadow. It takes
// per-attempt results from the executor and:
//   1. notes (scope, model_alias) in the AliasRegistry so the flusher /
//      puller know which Redis keys to address;
//   2. classifies the result into a Sample and records it in the local
//      bucket store.
//
// In shadow mode = off the recorder is wired with a noopLocalStore so
// callers can invoke it unconditionally without branching.
type ShadowSampleRecorder struct {
	store   LatencyLocalStore
	aliases *AliasRegistry
}

// NewShadowSampleRecorder constructs a recorder. store is required; aliases
// may be nil (the recorder silently skips alias registration when nil so
// shadow_mode=off callers can pass nil too).
func NewShadowSampleRecorder(store LatencyLocalStore, aliases *AliasRegistry) *ShadowSampleRecorder {
	return &ShadowSampleRecorder{store: store, aliases: aliases}
}

// RecordAttempt is the executor-side hook. plan provides scope identity,
// result provides class/latency, modelAlias is the resolved logical model
// for this request (empty when the planner hasn't resolved one — sample
// still buffered so we don't lose data).
func (r *ShadowSampleRecorder) RecordAttempt(plan model.AttemptPlan, result *model.UpstreamResult, modelAlias string, signals SampleSignals) {
	if r == nil || r.store == nil || result == nil {
		return
	}
	scope := Scope{ProviderID: plan.ProviderID, BaseURL: plan.BaseURL, UpstreamModel: plan.UpstreamModel}
	if r.aliases != nil && modelAlias != "" {
		r.aliases.Note(scope, modelAlias)
	}
	r.store.Record(scope, ClassifySample(result, signals))
}

// ClassifySample maps an UpstreamResult + signals into the canonical
// six-class Sample type. Decision table — see design doc §6.7:
//
//	signal "stream_mid"  -> SampleStreamMidDisconnect (+ TTFB if any)
//	signal "stream_start" -> SampleStreamStartDisconnect
//	result.Success         -> SampleOK (latency + TTFB)
//	timeout (deadline / 504 / 408) -> SampleTimeout
//	4xx (excluding 408/429) -> SampleClientFail
//	429 / 5xx / network    -> SampleProviderFail (TTFB preserved if any)
//	otherwise              -> SampleProviderFail (assume upstream-side)
func ClassifySample(result *model.UpstreamResult, sig SampleSignals) Sample {
	if result == nil {
		return Sample{}
	}
	// Disconnects beat HTTP status — a SSE that fell over mid-stream may
	// still carry StatusCode=200, so we have to inspect signals first.
	switch sig.DisconnectStage {
	case "stream_mid":
		return Sample{Class: SampleStreamMidDisconnect, TTFBMs: sig.TTFBMs}
	case "stream_start":
		return Sample{Class: SampleStreamStartDisconnect}
	}

	if result.Success {
		return Sample{Class: SampleOK, LatencyMs: result.Latency.Milliseconds(), TTFBMs: sig.TTFBMs}
	}

	// Timeout heuristics: context cancellation surfacing as DeadlineExceeded,
	// or upstream 408 / 504 status. Errors that wrap the deadline are also
	// considered timeouts.
	if isTimeoutError(result.Error) || result.StatusCode == 504 || result.StatusCode == 408 {
		return Sample{Class: SampleTimeout}
	}

	// 429 is provider-attributed even though it's a 4xx — the provider
	// throttled us.
	if result.StatusCode == 429 || result.StatusCode >= 500 {
		return Sample{Class: SampleProviderFail, TTFBMs: sig.TTFBMs}
	}
	if result.StatusCode >= 400 {
		return Sample{Class: SampleClientFail}
	}
	// Transport / network failure with no HTTP status — treat as provider.
	return Sample{Class: SampleProviderFail, TTFBMs: sig.TTFBMs}
}

func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	// String match is intentionally tolerant — net.OpError doesn't expose
	// timeout consistently across platforms.
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded")
}
