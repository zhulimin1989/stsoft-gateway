package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// Audit [F][2] 2026-05-24: end-to-end coverage that the executor
// appends to rc.FallbackReasonChain at every per-attempt failure site,
// preserving the full cascade for RCA. Sibling to the FallbackChain
// (logical-model dimension) tests in executor_test.go.

// statusSeqTransport returns a different StatusCode for each Do() call,
// letting tests exercise mixed-failure cascades (429 → 5xx → 503 etc.).
type statusSeqTransport struct {
	codes []int
	call  int
}

func (s *statusSeqTransport) Do(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	idx := s.call
	if idx >= len(s.codes) {
		idx = len(s.codes) - 1
	}
	s.call++
	code := s.codes[idx]
	if code >= 200 && code < 300 {
		return &model.UpstreamResult{Success: true, StatusCode: code, Body: []byte(`{"choices":[]}`)}
	}
	return &model.UpstreamResult{StatusCode: code}
}

func (s *statusSeqTransport) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return s.Do(nil, model.AttemptPlan{}, nil)
}

func newFallbackChainTestExecutor(t upstream.Transport) *Executor {
	e := NewExecutor(providerctl.NewGateChain(), t,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.minDeadlineMs = 0
	return e
}

func TestExecutor_FallbackReasonChain_GrowsAcrossAttempts(t *testing.T) {
	// 3 plans, all return 503 → cascade of three "upstream_5xx" reasons.
	// Consumer reading the chain can answer "we burned 3 attempts on
	// the same failure mode" — scalar FallbackReason alone would hide
	// the cardinality.
	e := newFallbackChainTestExecutor(&statusSeqTransport{codes: []int{503, 503, 503}})

	rc := model.NewRequestContext(60000)
	plans := makePlans("alpha", "beta", "gamma")

	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	want := []string{"upstream_5xx", "upstream_5xx", "upstream_5xx"}
	if !reflect.DeepEqual(rc.FallbackReasonChain, want) {
		t.Errorf("FallbackReasonChain: want %v, got %v", want, rc.FallbackReasonChain)
	}
	if rc.FallbackReason != "upstream_5xx" {
		t.Errorf("scalar FallbackReason: want upstream_5xx, got %q", rc.FallbackReason)
	}
}

func TestExecutor_FallbackReasonChain_MixedFailureTypes(t *testing.T) {
	// Cascade: 429 (rate-limited) → 503 (server error) → 502.
	// Each must be recorded distinctly so SRE can answer "did we
	// degrade from rate-limit to server-error or vice versa?".
	e := newFallbackChainTestExecutor(&statusSeqTransport{codes: []int{429, 503, 502}})

	rc := model.NewRequestContext(60000)
	plans := makePlans("alpha", "beta", "gamma")

	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	want := []string{"upstream_429", "upstream_5xx", "upstream_5xx"}
	if !reflect.DeepEqual(rc.FallbackReasonChain, want) {
		t.Errorf("FallbackReasonChain: want %v, got %v", want, rc.FallbackReasonChain)
	}
}

func TestExecutor_FallbackReasonChain_FirstAttemptSuccess_EmptyChain(t *testing.T) {
	// Happy path: primary served on first attempt. No fallback reasons
	// were ever appended → chain stays nil/empty. The scalar
	// FallbackReason gets explicitly cleared by the success branch in
	// executor.go (so HTTP gateway_meta doesn't surface a stale value);
	// the chain stays untouched because AppendFallbackReason was never
	// called.
	e := newFallbackChainTestExecutor(&statusSeqTransport{codes: []int{200}})

	rc := model.NewRequestContext(60000)
	plans := makePlans("alpha")

	result := e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if result == nil || !result.Success {
		t.Fatalf("expected success on first attempt; got %+v", result)
	}
	if len(rc.FallbackReasonChain) != 0 {
		t.Errorf("FallbackReasonChain must be empty on first-attempt success; got %v", rc.FallbackReasonChain)
	}
	if rc.FallbackReason != "" {
		t.Errorf("FallbackReason must be cleared on first-attempt success; got %q", rc.FallbackReason)
	}
}
