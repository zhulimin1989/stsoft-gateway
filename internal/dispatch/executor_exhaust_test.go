package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// --------------------------------------------------------------------------
// PR-22T.3: fallback exhaust / circuit-breaker amplification observability.
//
// Without these signals operators can't tell from RequestEvent whether the
// gateway:
//   - actually tried every plan and exhausted the list, or
//   - bailed early because the matrix / CB cut everything off, or
//   - succeeded on the first plan (no fallback drama at all).
//
// Each test names the production bug it prevents.
// --------------------------------------------------------------------------

func findDecisionSteps(steps []model.RequestEventDecisionStep, component string) []model.RequestEventDecisionStep {
	out := make([]model.RequestEventDecisionStep, 0, 2)
	for _, s := range steps {
		if s.Component == component {
			out = append(out, s)
		}
	}
	return out
}

// Bug it prevents: loop falls through "all plans tried" without leaving any
// distinct marker — the audit timeline shows attempts and reject steps but
// no single answer to "did we give up?". This causes operators to scan
// every attempt to infer exhaustion.
func TestExecutor_PlansExhausted_EmitsDecisionStep(t *testing.T) {
	transport := &classifiedTransport{results: []*model.UpstreamResult{
		{StatusCode: 503, Body: []byte(`{}`),
			Normalized: &model.NormalizedError{Class: model.ErrClassTransientServer}},
		{StatusCode: 503, Body: []byte(`{}`),
			Normalized: &model.NormalizedError{Class: model.ErrClassTransientServer}},
	}}
	e := newMatrixExecutor(transport)

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{
		{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA", BaseURL: "http://p1"},
		{ProviderID: "p2", KeyID: "k2", LogicalModel: "modelA", BaseURL: "http://p2"},
	}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if !rc.PlansExhausted {
		t.Error("PlansExhausted must be true after loop fell through")
	}
	steps := findDecisionSteps(rc.EventDecisionSteps, "plans_exhausted")
	if len(steps) != 1 {
		t.Fatalf("want exactly 1 plans_exhausted decision step, got %d", len(steps))
	}
	s := steps[0]
	if got := s.Attributes["total_plans"]; got != 2 {
		t.Errorf("total_plans: want 2, got %v", got)
	}
	if got := s.Attributes["upstream_attempts"]; got != 2 {
		t.Errorf("upstream_attempts: want 2, got %v", got)
	}
	if got := s.Attributes["last_error_class"]; got != "transient_server" {
		t.Errorf("last_error_class: want transient_server, got %v", got)
	}
}

// Bug it prevents: PlansExhausted erroneously true on a clean first-plan
// success — operators get false fallback-exhaustion alerts on healthy
// traffic.
func TestExecutor_FirstPlanSuccess_NoExhaustion(t *testing.T) {
	transport := &classifiedTransport{results: []*model.UpstreamResult{
		{Success: true, StatusCode: 200},
	}}
	e := newMatrixExecutor(transport)

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{
		{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA", BaseURL: "http://p1"},
	}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if rc.PlansExhausted {
		t.Error("PlansExhausted must be false after first-plan success")
	}
	if got := findDecisionSteps(rc.EventDecisionSteps, "plans_exhausted"); len(got) != 0 {
		t.Errorf("first-plan-success must not emit plans_exhausted step; got %d", len(got))
	}
}

// Bug it prevents: T.1 matrix denies a plan but RequestEvent shows it as
// nothing happened — operators can't quantify how often the matrix is
// cutting off attempts and have no way to detect mis-tuned matrix rows
// that are silently starving traffic.
func TestExecutor_MatrixSkippedCount_IncrementsOnDenial(t *testing.T) {
	// Plan 1: RateLimitProvider (denies change_key)
	// Plan 2: SAME provider, different key → matrix denies (skip count +1)
	// Plan 3: different provider → matrix allows
	rateLimitedProvider := &model.UpstreamResult{
		StatusCode: 429,
		Body:       []byte(`{}`),
		Normalized: &model.NormalizedError{Class: model.ErrClassRateLimitProvider},
	}
	success := &model.UpstreamResult{Success: true, StatusCode: 200}
	transport := &classifiedTransport{results: []*model.UpstreamResult{rateLimitedProvider, success}}
	e := newMatrixExecutor(transport)

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{
		{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA", BaseURL: "http://p1"},
		{ProviderID: "p1", KeyID: "k2", LogicalModel: "modelA", BaseURL: "http://p1"}, // matrix denies
		{ProviderID: "p2", KeyID: "k3", LogicalModel: "modelA", BaseURL: "http://p2"}, // matrix allows
	}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if rc.MatrixSkippedCount != 1 {
		t.Errorf("MatrixSkippedCount: want 1, got %d", rc.MatrixSkippedCount)
	}
	if transport.calls != 2 {
		t.Errorf("transport calls: want 2 (skip middle), got %d", transport.calls)
	}
}

// Bug it prevents: nothing increments MatrixSkippedCount on a clean run,
// pollutes the metric for healthy traffic.
func TestExecutor_MatrixSkippedCount_ZeroOnCleanRun(t *testing.T) {
	transport := &classifiedTransport{results: []*model.UpstreamResult{
		{Success: true, StatusCode: 200},
	}}
	e := newMatrixExecutor(transport)
	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{
		{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA", BaseURL: "http://p1"},
	}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if rc.MatrixSkippedCount != 0 {
		t.Errorf("MatrixSkippedCount should be 0 on clean run, got %d", rc.MatrixSkippedCount)
	}
}

// Bug it prevents: plans_exhausted step shape regression — operators built
// dashboards on the field names, so once observed in production these are
// part of the contract.
func TestExecutor_PlansExhausted_AttributeShape(t *testing.T) {
	transport := &classifiedTransport{results: []*model.UpstreamResult{
		{StatusCode: 500, Body: []byte(`{}`),
			Normalized: &model.NormalizedError{Class: model.ErrClassTransientServer}},
	}}
	e := newMatrixExecutor(transport)

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{
		{ProviderID: "p1", KeyID: "k1", LogicalModel: "modelA", BaseURL: "http://p1"},
	}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	steps := findDecisionSteps(rc.EventDecisionSteps, "plans_exhausted")
	if len(steps) != 1 {
		t.Fatalf("want 1 plans_exhausted step, got %d", len(steps))
	}
	required := []string{
		"total_plans", "upstream_attempts",
		"matrix_skipped", "cb_skipped",
		"last_error_class", "fallback_count", "reroute_count",
	}
	for _, k := range required {
		if _, ok := steps[0].Attributes[k]; !ok {
			t.Errorf("plans_exhausted step missing attribute %q", k)
		}
	}
}

// Helper assertion: ensure RequestContext exposes the right new fields
// so observe builders can pick them up. Compile-time check via field
// access; if the fields are renamed/removed this test fails.
var _ = func() any {
	rc := &model.RequestContext{}
	_ = rc.PlansExhausted
	_ = rc.MatrixSkippedCount
	_ = rc.CBSkippedCount
	return nil
}

// stubResponse helpers ---
var _ http.Handler = (http.HandlerFunc)(nil)
