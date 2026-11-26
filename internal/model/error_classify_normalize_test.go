package model

import "testing"

// --------------------------------------------------------------------------
// PR-22S.2: ClassifyError prefers Normalized.Class when set.
//
// Tests the precedence rules between the new normalizer-driven path
// (res.Normalized) and the legacy keyword-based fallback. Stream-mid-abort
// edge case must always win regardless of Normalized — the response is
// already on wire, no point retrying.
// --------------------------------------------------------------------------

// Bug it prevents: normalizer correctly identified RateLimitProvider but
// ClassifyError fell back to the keyword path and called it RateLimitKey
// (or anything else). The whole point of S.2 is that normalizer wins.
func TestClassifyError_NormalizedClassWins(t *testing.T) {
	res := &UpstreamResult{
		StatusCode: 429,
		Body:       []byte(`{"error":"some random body"}`),
		Normalized: &NormalizedError{Class: ErrClassRateLimitProvider},
	}
	if got := ClassifyError(res, nil); got != ErrClassRateLimitProvider {
		t.Errorf("Normalized.Class should win; got %q want RateLimitProvider", got)
	}
}

// Bug it prevents: removing Normalized field breaks every existing call
// site that synthesizes UpstreamResult without going through transport
// (legacy tests, adapter early-error path, etc.). The keyword fallback
// must still produce identical classifications when Normalized is nil.
func TestClassifyError_NoNormalized_FallsBackToKeyword(t *testing.T) {
	res := &UpstreamResult{
		StatusCode: 429,
		Body:       []byte(`{"error":{"message":"organization rate limit exceeded"}}`),
		// Normalized: nil
	}
	got := ClassifyError(res, nil)
	// PR-22AU+AW+AY: org-scoped throttle wording rolls up to
	// RateLimitProvider now that the account class is gone.
	if got != ErrClassRateLimitProvider {
		t.Errorf("fallback keyword path: want RateLimitProvider, got %q", got)
	}
}

// Bug it prevents: Streamed response that failed mid-flight gets classified
// by the normalizer's view of the partial body as e.g. RateLimitKey, but
// the response is already on wire — retrying would write to a half-closed
// connection. StreamMidAbort must override Normalized.
func TestClassifyError_StreamedOverridesNormalized(t *testing.T) {
	res := &UpstreamResult{
		StatusCode: 500,
		Streamed:   true,
		Body:       []byte(`{"error":"oops"}`),
		Normalized: &NormalizedError{Class: ErrClassTransientServer},
	}
	if got := ClassifyError(res, nil); got != ErrClassStreamMidAbort {
		t.Errorf("Streamed=true must force StreamMidAbort; got %q", got)
	}
}

// Same protection via rc.DisconnectStage instead of res.Streamed (covers
// the SSE-specific path that sets DisconnectStage at sse_transport).
func TestClassifyError_DisconnectStageOverridesNormalized(t *testing.T) {
	res := &UpstreamResult{
		StatusCode: 500,
		Body:       []byte(`{"error":"oops"}`),
		Normalized: &NormalizedError{Class: ErrClassTransientServer},
	}
	rc := &RequestContext{DisconnectStage: "stream_mid"}
	if got := ClassifyError(res, rc); got != ErrClassStreamMidAbort {
		t.Errorf("DisconnectStage=stream_mid must force StreamMidAbort; got %q", got)
	}
}

// Bug it prevents: empty Normalized.Class (struct present but Class field
// unset — happens when normalizer ran but decoder failed) shouldn't be
// silently treated as ErrClassNone. We fall back to the keyword path so
// classification still happens via status code.
func TestClassifyError_NormalizedEmptyClass_FallsBackToKeyword(t *testing.T) {
	res := &UpstreamResult{
		StatusCode: 500,
		Body:       []byte(`{"error":"upstream broke"}`),
		Normalized: &NormalizedError{Class: ""}, // empty
	}
	got := ClassifyError(res, nil)
	if got != ErrClassTransientServer {
		t.Errorf("empty Normalized.Class must fall back to status-based classify; want TransientServer, got %q", got)
	}
}
