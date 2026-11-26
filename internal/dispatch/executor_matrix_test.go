package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// --------------------------------------------------------------------------
// PR-22T.1: executor-level matrix gate.
//
// The matrix unit tests cover the lookup table in isolation; these tests
// prove that the wire-up inside TryPlans actually:
//   1. Computes the previous attempt's ErrorClass.
//   2. Classifies the (prev → next) plan transition.
//   3. Calls MatrixPermits and skips the upstream call on denial.
//   4. Emits a "recovery_matrix" decision step describing the skip.
//
// Without these tests the matrix could land but the executor could
// silently ignore it — the regression we're protecting against is a
// future refactor that breaks lastPlan/lastErrorClass tracking and
// reverts to the implicit ShouldFallback bool path.
// --------------------------------------------------------------------------

// classifiedTransport is a transport stub that lets the test author hand
// each call a fully-formed UpstreamResult, including Normalized.Class so
// the matrix-gate path can be exercised without going through the keyword
// fallback in ClassifyError.
type classifiedTransport struct {
	results []*model.UpstreamResult
	calls   int
}

func (t *classifiedTransport) Do(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	idx := t.calls
	t.calls++
	if idx >= len(t.results) {
		return &model.UpstreamResult{Success: true, StatusCode: http.StatusOK}
	}
	return t.results[idx]
}

func (t *classifiedTransport) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return &model.UpstreamResult{Success: true, StatusCode: http.StatusOK, Streamed: true}
}

func newMatrixExecutor(transport *classifiedTransport) *Executor {
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.minDeadlineMs = 0
	return e
}

func findMatrixDecisionSteps(steps []model.RequestEventDecisionStep) []model.RequestEventDecisionStep {
	out := make([]model.RequestEventDecisionStep, 0, 2)
	for _, s := range steps {
		if s.Component == "recovery_matrix" {
			out = append(out, s)
		}
	}
	return out
}

// Bug it prevents: after RateLimitProvider (whole-provider throttle), the
// executor walks the sibling-key plan list and burns budget on the same
// throttle. Matrix says: deny DimChangeKey on RateLimitProvider. Wire-up
// must skip plan 2 without an upstream call.
func TestExecutor_MatrixGate_RateLimitProvider_DeniesChangeKey(t *testing.T) {
	rateLimited := &model.UpstreamResult{
		StatusCode: 429,
		Body:       []byte(`{"error":"some body"}`),
		Normalized: &model.NormalizedError{Class: model.ErrClassRateLimitProvider},
	}
	transport := &classifiedTransport{results: []*model.UpstreamResult{rateLimited}}
	e := newMatrixExecutor(transport)

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{
		{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA", BaseURL: "http://p1"},
		{ProviderID: "p1", KeyID: "k2", LogicalModel: "modelA", BaseURL: "http://p1"},
	}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if transport.calls != 1 {
		t.Errorf("matrix must block plan2; got %d transport calls", transport.calls)
	}
	matrixSteps := findMatrixDecisionSteps(rc.EventDecisionSteps)
	if len(matrixSteps) != 1 {
		t.Fatalf("want exactly 1 recovery_matrix step, got %d", len(matrixSteps))
	}
	step := matrixSteps[0]
	if step.Result != "reject" {
		t.Errorf("step.Result: want reject, got %q", step.Result)
	}
	if got := step.Attributes["transition"]; got != "change_key" {
		t.Errorf("step.Attributes[transition]: want change_key, got %v", got)
	}
	if got := step.Attributes["prev_error_class"]; got != "rate_limit_provider" {
		t.Errorf("step.Attributes[prev_error_class]: want rate_limit_provider, got %v", got)
	}
}

// Bug it prevents: matrix accidentally blocks productive cross-provider
// fallback. RateLimitProvider → DimChangeProvider IS allowed; the gate
// must let plan2 through.
func TestExecutor_MatrixGate_RateLimitProvider_AllowsChangeProvider(t *testing.T) {
	rateLimited := &model.UpstreamResult{
		StatusCode: 429,
		Body:       []byte(`{"error":"some body"}`),
		Normalized: &model.NormalizedError{Class: model.ErrClassRateLimitProvider},
	}
	success := &model.UpstreamResult{Success: true, StatusCode: http.StatusOK}
	transport := &classifiedTransport{results: []*model.UpstreamResult{rateLimited, success}}
	e := newMatrixExecutor(transport)

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{
		{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA", BaseURL: "http://p1"},
		{ProviderID: "p2", KeyID: "k2", LogicalModel: "modelA", BaseURL: "http://p2"},
	}
	res := e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if transport.calls != 2 {
		t.Errorf("matrix must allow cross-provider; got %d transport calls (want 2)", transport.calls)
	}
	if res == nil || !res.Success {
		t.Errorf("expected success on plan2; got %+v", res)
	}
	if len(findMatrixDecisionSteps(rc.EventDecisionSteps)) != 0 {
		t.Errorf("no recovery_matrix step should be emitted when matrix permits")
	}
}

// Bug it prevents: client sets RoutePolicy.AllowFallback=false but the
// gateway still rerouted on 5xx because the kill-switch wasn't wired
// into MatrixPermits. After T.1 the kill-switch must deny EVERY
// transition regardless of class.
func TestExecutor_MatrixGate_AllowFallbackFalse_BlocksEvenTransientServer(t *testing.T) {
	transientServer := &model.UpstreamResult{
		StatusCode: 503,
		Body:       []byte(`{"error":"server"}`),
		Normalized: &model.NormalizedError{Class: model.ErrClassTransientServer},
	}
	transport := &classifiedTransport{results: []*model.UpstreamResult{transientServer}}
	e := newMatrixExecutor(transport)

	rc := model.NewRequestContext(5000)
	deny := false
	rc.RoutePolicy = &model.RoutePolicy{AllowFallback: &deny}
	plans := []model.AttemptPlan{
		{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA", BaseURL: "http://p1"},
		{ProviderID: "p2", KeyID: "k2", LogicalModel: "modelA", BaseURL: "http://p2"},
	}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if transport.calls != 1 {
		t.Errorf("AllowFallback=false must block plan2; got %d transport calls", transport.calls)
	}
}

// Bug it prevents: matrix evaluated on the FIRST plan (where prev is
// nil), causing every request to either fail-open or be classified
// against a default-zero ErrorClass.
func TestExecutor_MatrixGate_FirstAttempt_NoGate(t *testing.T) {
	success := &model.UpstreamResult{Success: true, StatusCode: http.StatusOK}
	transport := &classifiedTransport{results: []*model.UpstreamResult{success}}
	e := newMatrixExecutor(transport)

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{
		{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA", BaseURL: "http://p1"},
	}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if transport.calls != 1 {
		t.Errorf("first plan must go through unconditionally; got %d transport calls", transport.calls)
	}
	if len(findMatrixDecisionSteps(rc.EventDecisionSteps)) != 0 {
		t.Errorf("first attempt must not emit a recovery_matrix step")
	}
}
