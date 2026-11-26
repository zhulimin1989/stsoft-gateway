package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	respkg "github.com/tokenplatform/gateway/internal/response"
	"github.com/tokenplatform/gateway/internal/runtime"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// stubTransport returns success with optional body
type stubTransport struct {
	failFirst int // fail the first N attempts with 500
	calls     int
}

type clientCancelTransport struct {
	calls int
}

func (s *clientCancelTransport) Do(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	s.calls++
	return &model.UpstreamResult{StatusCode: 499, Error: context.Canceled, NoRetry: true, Latency: 25 * time.Millisecond}
}

func (s *clientCancelTransport) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return s.Do(context.Background(), model.AttemptPlan{}, nil)
}

type attemptIdentityTransport struct {
	calls               int
	secondAttemptSawID  string
	secondAttemptSawRID string
	secondAttemptSawHdr map[string]string
	secondAttemptTTFBMs int64
	secondAttemptRetry  int64
}

type attemptUsageResetTransport struct {
	calls                      int
	secondInputTokens          int
	secondOutputTokens         int
	secondTotalTokens          int
	secondTokenSource          string
	secondStreamEndReason      string
	secondDisconnectStage      string
	secondSSEOutputChars       int
	secondProviderUsage        *model.ProviderUsageSnapshot
	secondSSETerminalUsage     *model.SSETerminalUsageSnapshot
	secondTerminalFrameSeen    bool
	secondInvalidCoreFields    uint8
	secondCacheReadTokens      int64
	secondAttemptOnlyTokens    int64
	secondRequestBaselineToken int64
	secondServiceTier          string
	secondRequestCacheTTL      string
}

func (s *attemptUsageResetTransport) Do(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	return &model.UpstreamResult{Success: true, StatusCode: http.StatusOK}
}

func (s *attemptUsageResetTransport) Stream(_ context.Context, _ model.AttemptPlan, rc *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	s.calls++
	if s.calls == 1 {
		rc.InputTokens = 101
		rc.OutputTokens = 17
		rc.TotalTokens = 118
		rc.TokenSource = "provider"
		rc.StreamEndReason = model.StreamEndTransformError
		rc.DisconnectStage = "stream_start"
		rc.SSEOutputChars = 68
		rc.SetTokenExtra("cache_read_input_tokens", 91)
		rc.SetTokenExtra("attempt_only_tokens", 5)
		rc.SetVendorExtra("service_tier", "priority")
		snapshot := &model.ProviderUsageSnapshot{
			OutboundProtocol:             "anthropic",
			Source:                       "provider_terminal",
			InputTokens:                  10,
			InputTokensReported:          true,
			OutputTokens:                 17,
			OutputTokensReported:         true,
			CacheReadInputTokens:         91,
			CacheReadInputTokensReported: true,
			ProviderUsageComplete:        false,
		}
		rc.ProviderUsage = snapshot
		rc.SSETerminalUsage = snapshot
		rc.SSETerminalFrameSeen = true
		rc.SSEInvalidCoreUsageFields = 1
		// This models the real transform-error-before-first-write path: an
		// SSE frame was parsed (including usage), but no client bytes were
		// committed, so Executor is allowed to fallback.
		return &model.UpstreamResult{StatusCode: http.StatusBadGateway, Streamed: false, Error: errors.New("retry after pre-write transform failure")}
	}

	s.secondInputTokens = rc.InputTokens
	s.secondOutputTokens = rc.OutputTokens
	s.secondTotalTokens = rc.TotalTokens
	s.secondTokenSource = rc.TokenSource
	s.secondStreamEndReason = rc.StreamEndReason
	s.secondDisconnectStage = rc.DisconnectStage
	s.secondSSEOutputChars = rc.SSEOutputChars
	s.secondProviderUsage = rc.ProviderUsage
	s.secondSSETerminalUsage = rc.SSETerminalUsage
	s.secondTerminalFrameSeen = rc.SSETerminalFrameSeen
	s.secondInvalidCoreFields = rc.SSEInvalidCoreUsageFields
	s.secondCacheReadTokens = rc.TokenExtra("cache_read_input_tokens")
	s.secondAttemptOnlyTokens = rc.TokenExtra("attempt_only_tokens")
	s.secondRequestBaselineToken = rc.TokenExtra("request_baseline_tokens")
	s.secondServiceTier = rc.VendorExtras["service_tier"]
	s.secondRequestCacheTTL = rc.VendorExtras["cache_write_ttl"]

	rc.InputTokens = 7
	rc.OutputTokens = 3
	rc.TotalTokens = 10
	rc.TokenSource = "provider"
	return &model.UpstreamResult{Success: true, StatusCode: http.StatusOK, Streamed: true}
}

func (s *attemptIdentityTransport) Do(_ context.Context, _ model.AttemptPlan, rc *model.RequestContext) *model.UpstreamResult {
	s.calls++
	if s.calls == 1 {
		rc.UpstreamRequestID = "request-failed-attempt"
		rc.ResponseID = "response-failed-attempt"
		rc.ProviderResponseHeaders = map[string]string{"Anthropic-Request-Id": "request-failed-attempt"}
		rc.TTFBMs = 91
		rc.UpstreamRetryAfterMs = 2_000
		return &model.UpstreamResult{StatusCode: http.StatusInternalServerError, Error: errors.New("retry me")}
	}
	s.secondAttemptSawID = rc.UpstreamRequestID
	s.secondAttemptSawRID = rc.ResponseID
	s.secondAttemptSawHdr = rc.ProviderResponseHeaders
	s.secondAttemptTTFBMs = rc.TTFBMs
	s.secondAttemptRetry = rc.UpstreamRetryAfterMs
	rc.UpstreamRequestID = "request-success-attempt"
	rc.ResponseID = "response-success-attempt"
	rc.ProviderResponseHeaders = map[string]string{"Request-Id": "request-success-attempt"}
	return &model.UpstreamResult{Success: true, StatusCode: http.StatusOK}
}

func (s *attemptIdentityTransport) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return &model.UpstreamResult{Success: true, StatusCode: http.StatusOK, Streamed: true}
}

func (s *stubTransport) Do(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	s.calls++
	if s.calls <= s.failFirst {
		return &model.UpstreamResult{StatusCode: 500, Error: fmt.Errorf("upstream error")}
	}
	return &model.UpstreamResult{Success: true, StatusCode: 200, Body: []byte(`{"choices":[]}`)}
}

func (s *stubTransport) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return &model.UpstreamResult{Success: true, StatusCode: 200, Streamed: true}
}

func makePlans(ids ...string) []model.AttemptPlan {
	plans := make([]model.AttemptPlan, len(ids))
	for i, id := range ids {
		plans[i] = model.AttemptPlan{
			ProviderID:    "openai",
			KeyID:         "key-" + id,
			LogicalModel:  "gpt-4o",
			UpstreamModel: "gpt-4o",
			BaseURL:       "http://localhost",
			APIKey:        "secret",
		}
	}
	return plans
}

func newTestExecutor(transport upstream.Transport) *Executor {
	return NewExecutor(
		providerctl.NewGateChain(),
		transport,
		nil, // adapters
		nil, // formatters
		nil, // ccLimiter
		nil, // providerCCLimits
	)
}

type stubLeaseConcurrencyLimiter struct {
	acquired       []string
	acquiredLimits []int
	released       []string
	failKey        string
	failKeys       map[string]bool
}

func (s *stubLeaseConcurrencyLimiter) shouldFail(key string) bool {
	if key == s.failKey {
		return true
	}
	return s.failKeys != nil && s.failKeys[key]
}

func (s *stubLeaseConcurrencyLimiter) Acquire(_ context.Context, key string, limit int) (int64, error) {
	s.acquired = append(s.acquired, key)
	s.acquiredLimits = append(s.acquiredLimits, limit)
	if s.shouldFail(key) {
		return 0, engine.ErrConcurrencyExceeded
	}
	return int64(len(s.acquired)), nil
}

func (s *stubLeaseConcurrencyLimiter) Release(_ context.Context, key string) error {
	s.released = append(s.released, key)
	return nil
}

func (s *stubLeaseConcurrencyLimiter) AcquireWithLease(_ context.Context, key string, _ string, limit int) (int64, error) {
	return s.Acquire(context.Background(), key, limit)
}

func (s *stubLeaseConcurrencyLimiter) ReleaseWithLease(_ context.Context, key string, _ string) error {
	return s.Release(context.Background(), key)
}

func sliceEq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

type rejectingGate struct{}

func (g *rejectingGate) Check(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) error {
	return errors.New("blocked by gate")
}

func (g *rejectingGate) Name() string { return "rejecting_gate" }

// PR-22AU+AW+AY: TestExecutor_AccountConcurrencyReject_ReleasesProviderSlot
// was removed alongside SetAccountCCLimits. The provider-total + per-key
// counters still ladder release order; PR-22AT tests cover the new
// behaviour.
func TestExecutor_AttemptConcurrency_ReleasesProviderAndPerKeySlots(t *testing.T) {
	transport := &stubTransport{}
	e := newTestExecutor(transport)
	limiter := &stubLeaseConcurrencyLimiter{}
	e.ccLimiter = limiter
	e.SetProviderCCLimits(map[string]int{"openai": 2})

	rc := model.NewRequestContext(60000)
	plans := makePlans("alpha")

	result := e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())
	if result == nil || !result.Success {
		t.Fatalf("expected success")
	}

	wantProviderKey := "gw2:cc:provider:openai:cc:count"
	wantProviderKeyKey := "gw2:cc:provider_key:openai:key-alpha:cc:count"
	wantAcquired := []string{wantProviderKey, wantProviderKeyKey}
	wantReleased := []string{wantProviderKeyKey, wantProviderKey}
	if !sliceEq(limiter.acquired, wantAcquired) {
		t.Fatalf("unexpected acquired keys: %+v want %+v", limiter.acquired, wantAcquired)
	}
	if !sliceEq(limiter.released, wantReleased) {
		t.Fatalf("unexpected released keys: %+v want %+v", limiter.released, wantReleased)
	}
	if rc.ProviderGate.Decision != "pass" {
		t.Fatalf("expected provider gate pass, got %+v", rc.ProviderGate)
	}
}

// Design ref: Task 3 — UpstreamKeyID copied on first success
func TestExecutor_FirstAttempt_SetsUpstreamKeyID(t *testing.T) {
	transport := &stubTransport{}
	e := newTestExecutor(transport)

	rc := model.NewRequestContext(60000)
	plans := makePlans("alpha")

	w := httptest.NewRecorder()
	result := e.TryPlans(context.Background(), plans, rc, w)

	if result == nil || !result.Success {
		t.Fatalf("expected success")
	}
	if rc.UpstreamKeyID != "key-alpha" {
		t.Errorf("expected UpstreamKeyID=key-alpha, got %q", rc.UpstreamKeyID)
	}
}

func TestExecutor_EmitsAttemptEventOnSuccess(t *testing.T) {
	transport := &stubTransport{}
	e := newTestExecutor(transport)
	emitter := &captureEventEmitter{}
	e.SetEmitter(emitter)

	rc := model.NewRequestContext(60000)
	plans := makePlans("alpha")

	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if len(rc.EventAttempts) != 1 {
		t.Fatalf("expected 1 attempt record, got %d", len(rc.EventAttempts))
	}
	if rc.EventAttempts[0].Status != "success" || rc.EventAttempts[0].AttemptIndex != 1 {
		t.Fatalf("expected first attempt success record, got %+v", rc.EventAttempts[0])
	}
}

func TestExecutor_ResetsAttemptScopedProviderIdentityBeforeFallbackCall(t *testing.T) {
	transport := &attemptIdentityTransport{}
	e := newTestExecutor(transport)
	rc := model.NewRequestContext(60_000)

	result := e.TryPlans(context.Background(), makePlans("first", "second"), rc, httptest.NewRecorder())
	if result == nil || !result.Success {
		t.Fatalf("expected fallback success, got %+v", result)
	}
	if transport.secondAttemptSawID != "" || transport.secondAttemptSawRID != "" || transport.secondAttemptSawHdr != nil {
		t.Fatalf("second attempt inherited stale identity: request=%q response=%q headers=%v",
			transport.secondAttemptSawID, transport.secondAttemptSawRID, transport.secondAttemptSawHdr)
	}
	if transport.secondAttemptTTFBMs != 0 || transport.secondAttemptRetry != 0 {
		t.Fatalf("second attempt inherited timing/retry state: ttfb_ms=%d retry_after_ms=%d",
			transport.secondAttemptTTFBMs, transport.secondAttemptRetry)
	}
	if rc.UpstreamRequestID != "request-success-attempt" || rc.ResponseID != "response-success-attempt" {
		t.Fatalf("request-level identity does not describe successful attempt: request=%q response=%q",
			rc.UpstreamRequestID, rc.ResponseID)
	}
	if len(rc.EventAttempts) != 2 {
		t.Fatalf("attempt records=%d, want 2", len(rc.EventAttempts))
	}
	if got := rc.EventAttempts[0]; got.UpstreamRequestID != "request-failed-attempt" ||
		got.UpstreamResponseID != "response-failed-attempt" ||
		got.ProviderResponseHeaders["Anthropic-Request-Id"] != "request-failed-attempt" {
		t.Fatalf("failed attempt identity was not preserved before reset: %+v", got)
	}
	if got := rc.EventAttempts[1]; got.UpstreamRequestID != "request-success-attempt" ||
		got.UpstreamResponseID != "response-success-attempt" ||
		got.ProviderResponseHeaders["Request-Id"] != "request-success-attempt" {
		t.Fatalf("successful attempt identity mismatch: %+v", got)
	}
}

func TestExecutor_ResetsAllAttemptScopedUsageBeforeFallbackCall(t *testing.T) {
	transport := &attemptUsageResetTransport{}
	e := newTestExecutor(transport)
	rc := model.NewRequestContext(60_000)
	rc.Stream = true
	// Request-derived facts must survive every attempt reset; only response
	// usage facts from the failed attempt are discarded.
	rc.SetTokenExtra("request_baseline_tokens", 9)
	rc.SetVendorExtra("cache_write_ttl", "5m")

	result := e.TryPlans(context.Background(), makePlans("first", "second"), rc, httptest.NewRecorder())
	if result == nil || !result.Success {
		t.Fatalf("expected fallback success, got %+v", result)
	}
	if transport.calls != 2 {
		t.Fatalf("transport calls=%d, want 2", transport.calls)
	}
	if transport.secondInputTokens != 0 || transport.secondOutputTokens != 0 || transport.secondTotalTokens != 0 {
		t.Fatalf("second attempt inherited core usage: input=%d output=%d total=%d",
			transport.secondInputTokens, transport.secondOutputTokens, transport.secondTotalTokens)
	}
	if transport.secondTokenSource != "" || transport.secondStreamEndReason != "" ||
		transport.secondDisconnectStage != "" || transport.secondSSEOutputChars != 0 {
		t.Fatalf("second attempt inherited streaming usage state: source=%q end=%q disconnect=%q chars=%d",
			transport.secondTokenSource, transport.secondStreamEndReason,
			transport.secondDisconnectStage, transport.secondSSEOutputChars)
	}
	if transport.secondProviderUsage != nil || transport.secondSSETerminalUsage != nil ||
		transport.secondTerminalFrameSeen || transport.secondInvalidCoreFields != 0 {
		t.Fatalf("second attempt inherited evidence: provider=%+v terminal=%+v seen=%v invalid=%d",
			transport.secondProviderUsage, transport.secondSSETerminalUsage,
			transport.secondTerminalFrameSeen, transport.secondInvalidCoreFields)
	}
	if transport.secondCacheReadTokens != 0 || transport.secondAttemptOnlyTokens != 0 || transport.secondServiceTier != "" {
		t.Fatalf("second attempt inherited response extras: cache=%d attempt_only=%d service_tier=%q",
			transport.secondCacheReadTokens, transport.secondAttemptOnlyTokens, transport.secondServiceTier)
	}
	if transport.secondRequestBaselineToken != 9 || transport.secondRequestCacheTTL != "5m" {
		t.Fatalf("request-derived extras lost across reset: token=%d cache_ttl=%q",
			transport.secondRequestBaselineToken, transport.secondRequestCacheTTL)
	}
	if rc.InputTokens != 7 || rc.OutputTokens != 3 || rc.TotalTokens != 10 || rc.TokenSource != "provider" {
		t.Fatalf("final usage does not belong to successful attempt: input=%d output=%d total=%d source=%q",
			rc.InputTokens, rc.OutputTokens, rc.TotalTokens, rc.TokenSource)
	}
}

// Design ref: Task 3 — IsFallback and FallbackCount on first attempt
func TestExecutor_FirstAttempt_IsFallbackFalse(t *testing.T) {
	transport := &stubTransport{}
	e := newTestExecutor(transport)

	rc := model.NewRequestContext(60000)
	plans := makePlans("alpha")

	w := httptest.NewRecorder()
	e.TryPlans(context.Background(), plans, rc, w)

	if rc.IsFallback {
		t.Error("expected IsFallback=false on first-attempt success")
	}
	if rc.FallbackCount != 0 {
		t.Errorf("expected FallbackCount=0, got %d", rc.FallbackCount)
	}
}

// Same-model key retry must NOT mark IsFallback. Only a transition to a
// different LogicalModel (an entry from ModelCatalog.FallbackModels)
// counts as a model-level fallback under the new semantics.
//
// Design ref: 主链路设计审视 — IsFallback corresponds to model fallback,
// not key retry within one model.
func TestExecutor_KeyRetry_DoesNotMarkIsFallback(t *testing.T) {
	transport := &stubTransport{failFirst: 1}
	e := newTestExecutor(transport)

	rc := model.NewRequestContext(60000)
	// Two plans share the same LogicalModel ("alpha"); first fails 500,
	// second succeeds. This is a same-model key retry — IsFallback stays false.
	plans := makePlans("alpha", "beta")

	w := httptest.NewRecorder()
	result := e.TryPlans(context.Background(), plans, rc, w)

	if result == nil || !result.Success {
		t.Fatalf("expected success after key retry")
	}
	if rc.IsFallback {
		t.Error("expected IsFallback=false for same-model key retry")
	}
	if rc.FallbackCount != 0 {
		t.Errorf("expected FallbackCount=0 (no model transition), got %d", rc.FallbackCount)
	}
	if rc.ActualModel == "" || rc.ActualModel != plans[1].LogicalModel {
		t.Errorf("expected ActualModel=%q, got %q", plans[1].LogicalModel, rc.ActualModel)
	}
	if rc.UpstreamKeyID != "key-beta" {
		t.Errorf("expected UpstreamKeyID=key-beta (winning plan), got %q", rc.UpstreamKeyID)
	}
}

// Model-level fallback (a plan with IsFallback=true wins) must mark
// rc.IsFallback and bump FallbackCount.
func TestExecutor_ModelFallback_SetsFallbackFields(t *testing.T) {
	transport := &stubTransport{failFirst: 1}
	e := newTestExecutor(transport)

	rc := model.NewRequestContext(60000)
	// First plan = primary "gpt-4o" (will 500). Second plan = fallback model
	// "gpt-4o-mini" (succeeds). Distinct LogicalModel + IsFallback flag.
	plans := []model.AttemptPlan{
		{ProviderID: "openai", KeyID: "key-primary", LogicalModel: "gpt-4o", BaseURL: "u1"},
		{ProviderID: "openai", KeyID: "key-fallback", LogicalModel: "gpt-4o-mini", BaseURL: "u2", IsFallback: true},
	}

	w := httptest.NewRecorder()
	result := e.TryPlans(context.Background(), plans, rc, w)

	if result == nil || !result.Success {
		t.Fatalf("expected success after model fallback")
	}
	if !rc.IsFallback {
		t.Error("expected IsFallback=true after landing on fallback model")
	}
	if rc.FallbackCount != 1 {
		t.Errorf("expected FallbackCount=1 (one model transition), got %d", rc.FallbackCount)
	}
	if rc.ActualModel != "gpt-4o-mini" {
		t.Errorf("expected ActualModel=gpt-4o-mini, got %q", rc.ActualModel)
	}
	if rc.FallbackReason != "primary_exhausted" {
		t.Errorf("expected FallbackReason=primary_exhausted, got %q", rc.FallbackReason)
	}
	if len(rc.FallbackChain) != 2 || rc.FallbackChain[0] != "gpt-4o" || rc.FallbackChain[1] != "gpt-4o-mini" {
		t.Errorf("expected FallbackChain=[gpt-4o gpt-4o-mini], got %v", rc.FallbackChain)
	}
}

type captureLatencyRecorder struct {
	calls []capturedLatency
}

type clientCancelMetricsRecorder struct {
	providerRequests int
}

func (r *clientCancelMetricsRecorder) RecordRequest(_, _ string, _ float64) {}
func (r *clientCancelMetricsRecorder) IncInflight()                         {}
func (r *clientCancelMetricsRecorder) DecInflight()                         {}
func (r *clientCancelMetricsRecorder) IncSSEActive()                        {}
func (r *clientCancelMetricsRecorder) DecSSEActive()                        {}
func (r *clientCancelMetricsRecorder) RecordProviderRequest(_, _ string, _ float64) {
	r.providerRequests++
}
func (r *clientCancelMetricsRecorder) RecordTokenUsage(_ string, _, _ int)    {}
func (r *clientCancelMetricsRecorder) SetCircuitBreakerState(_ string, _ int) {}
func (r *clientCancelMetricsRecorder) RecordSSEDisconnect(_, _ string)        {}

type capturedLatency struct {
	route   model.ModelRoute
	latency time.Duration
}

func (c *captureLatencyRecorder) Record(route model.ModelRoute, latency time.Duration) {
	c.calls = append(c.calls, capturedLatency{route: route, latency: latency})
}

// TestExecutor_LatencyRecorderFedFromAttempt verifies every completed attempt
// (success or upstream failure) feeds the latency recorder so the EWMA stays
// aware of failure-mode tail latency.
func TestExecutor_LatencyRecorderFedFromAttempt(t *testing.T) {
	transport := &upstream.StaticResultTransport{
		Result: &model.UpstreamResult{Success: true, StatusCode: 200, Latency: 42 * time.Millisecond},
	}
	rec := &captureLatencyRecorder{}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetLatencyRecorder(rec)
	e.minDeadlineMs = 0

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{{ProviderID: "openai", BaseURL: "http://o", UpstreamModel: "gpt-4o"}}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if len(rec.calls) != 1 {
		t.Fatalf("expected 1 latency record on success, got %d", len(rec.calls))
	}
	got := rec.calls[0]
	if got.route.ProviderID != "openai" || got.route.BaseURL != "http://o" || got.route.UpstreamName != "gpt-4o" {
		t.Fatalf("recorded route mismatch: %+v", got.route)
	}
	if got.latency != 42*time.Millisecond {
		t.Fatalf("expected 42ms latency recorded, got %v", got.latency)
	}
}

func TestExecutor_ClientCancellationSkipsProviderHealthAndPreservesClassification(t *testing.T) {
	transport := &clientCancelTransport{}
	metrics := &clientCancelMetricsRecorder{}
	latency := &captureLatencyRecorder{}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetMetrics(metrics)
	e.SetLatencyRecorder(latency)
	e.minDeadlineMs = 0

	rc := model.NewRequestContext(5000)
	result := e.TryPlans(context.Background(), makePlans("primary", "backup"), rc, httptest.NewRecorder())

	if result == nil || result.StatusCode != 499 || !errors.Is(result.Error, context.Canceled) {
		t.Fatalf("result=%+v, want 499 with original context.Canceled", result)
	}
	if transport.calls != 1 {
		t.Fatalf("transport calls=%d, want 1 (client cancellation must not fallback)", transport.calls)
	}
	if metrics.providerRequests != 0 {
		t.Fatalf("provider metrics calls=%d, want 0 for downstream cancellation", metrics.providerRequests)
	}
	if len(latency.calls) != 0 {
		t.Fatalf("provider latency samples=%d, want 0 for downstream cancellation", len(latency.calls))
	}
	if rc.FailureStage != "client" || rc.FailureCode != "client_cancelled" || rc.FailureMessage != context.Canceled.Error() {
		t.Fatalf("failure=%s/%s message=%q, want client/client_cancelled with original cause",
			rc.FailureStage, rc.FailureCode, rc.FailureMessage)
	}
	if len(rc.EventAttempts) != 1 || rc.EventAttempts[0].EndReason != "client_cancelled" || rc.EventAttempts[0].StatusCode != 0 {
		t.Fatalf("attempts=%+v, want one client_cancelled attempt without invented upstream status", rc.EventAttempts)
	}
	if rc.FallbackReason != "" || len(rc.FallbackReasonChain) != 0 {
		t.Fatalf("fallback reason=%q chain=%v, want none", rc.FallbackReason, rc.FallbackReasonChain)
	}
}

func TestExecutor_GateReject_EmitsStageDecision(t *testing.T) {
	gates := providerctl.NewGateChain()
	gates.Register(&rejectingGate{})
	e := NewExecutor(gates, &stubTransport{}, nil, nil, nil, nil)
	emitter := &captureEventEmitter{}
	e.SetEmitter(emitter)
	e.minDeadlineMs = 0

	rc := model.NewRequestContext(60000)
	plans := makePlans("alpha")

	result := e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if result != nil {
		t.Fatalf("expected no result after gate rejection, got %+v", result)
	}
	if len(rc.EventDecisionSteps) == 0 {
		t.Fatal("expected decision steps")
	}
	first := rc.EventDecisionSteps[0]
	if first.Component != "provider_gate_chain" || first.Result != "reject" {
		t.Fatalf("expected gate reject stage decision, got %+v", first)
	}
}

type nilTransport struct{}

func (n *nilTransport) Do(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	return nil
}
func (n *nilTransport) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return nil
}

func TestExecutor_NilTransportResult_DoesNotPanic(t *testing.T) {
	e := newTestExecutor(&nilTransport{})
	rc := model.NewRequestContext(60000)
	plans := makePlans("alpha")
	w := httptest.NewRecorder()
	// Must not panic
	e.TryPlans(context.Background(), plans, rc, w)
}

// makePlansForProviders builds one plan per provider id in the given order.
// Used by retry-budget tests where the distribution of plans across
// providers matters (vs the single-provider helper makePlans).
func makePlansForProviders(providers ...string) []model.AttemptPlan {
	plans := make([]model.AttemptPlan, len(providers))
	for i, p := range providers {
		plans[i] = model.AttemptPlan{
			ProviderID:    p,
			KeyID:         fmt.Sprintf("key-%s-%d", p, i),
			LogicalModel:  "gpt-4o",
			UpstreamModel: "gpt-4o",
			BaseURL:       "http://" + p,
			APIKey:        "secret",
		}
	}
	return plans
}

// TestExecutor_RetryBudget_MaxKeysPerProvider_SkipsProviderAfterCap confirms
// that once a provider's key allotment is exhausted, the loop skips its
// remaining plans and proceeds to the next provider. This is the §13.11.5
// "single provider has 5 dead keys, don't burn the whole retry pool on it".
func TestExecutor_RetryBudget_MaxKeysPerProvider_SkipsProviderAfterCap(t *testing.T) {
	transport := &stubTransport{failFirst: 100}
	e := newTestExecutor(transport)
	e.SetRetryBudget(1, 0, 0) // 1 key per provider; other budgets disabled

	rc := model.NewRequestContext(60000)
	// 3 plans from openai, then 1 from azure. Budget should stop openai
	// after 1 attempt and try azure once.
	plans := makePlansForProviders("openai", "openai", "openai", "azure")

	rec := httptest.NewRecorder()
	_ = e.TryPlans(context.Background(), plans, rc, rec)

	if transport.calls != 2 {
		t.Fatalf("expected 2 forward attempts (1 per provider), got %d", transport.calls)
	}
}

// TestExecutor_RetryBudget_MaxKeysPerProvider_EmitsDecisionStep is the
// EV-5 regression: the max_keys_per_provider skip used to silently
// `continue` without leaving any decision-event trail, so post-hoc
// audits couldn't explain why a specific (provider, key) was passed
// over. After the fix the executor emits a retry_budget reject step
// carrying the budget type + provider + key context.
func TestExecutor_RetryBudget_MaxKeysPerProvider_EmitsDecisionStep(t *testing.T) {
	transport := &stubTransport{failFirst: 100}
	e := newTestExecutor(transport)
	e.SetRetryBudget(1, 0, 0)

	rc := model.NewRequestContext(60000)
	plans := makePlansForProviders("openai", "openai", "openai", "azure")

	rec := httptest.NewRecorder()
	_ = e.TryPlans(context.Background(), plans, rc, rec)

	// Find at least one retry_budget reject with our new step code.
	found := false
	for _, step := range rc.EventDecisionSteps {
		if step.Component == "retry_budget" && step.Result == "reject" && step.Detail == "max_keys_per_provider_exhausted" {
			found = true
			if budgetType, _ := step.Attributes["budget_type"].(string); budgetType != "max_keys_per_provider" {
				t.Errorf("expected budget_type=max_keys_per_provider, got %v", step.Attributes["budget_type"])
			}
			break
		}
	}
	if !found {
		t.Fatalf("expected a retry_budget reject with detail=max_keys_per_provider_exhausted; got steps %+v", rc.EventDecisionSteps)
	}
}

// TestExecutor_RetryBudget_MaxProviders_BreaksAfterCap confirms the
// second budget axis: don't keep walking across providers indefinitely.
// 5 different providers; cap = 2 → only first two attempted.
func TestExecutor_RetryBudget_MaxProviders_BreaksAfterCap(t *testing.T) {
	transport := &stubTransport{failFirst: 100}
	e := newTestExecutor(transport)
	e.SetRetryBudget(0, 2, 0) // disable keys-per-provider; max 2 distinct providers

	rc := model.NewRequestContext(60000)
	plans := makePlansForProviders("openai", "azure", "anthropic", "deepseek", "kimi")

	rec := httptest.NewRecorder()
	_ = e.TryPlans(context.Background(), plans, rc, rec)

	if transport.calls != 2 {
		t.Fatalf("expected 2 forward attempts (2 providers), got %d", transport.calls)
	}
}

// TestExecutor_RetryBudget_ZeroBackwardCompat: when none of the three
// budget fields are set, the legacy maxAttempts=3 behavior must still
// apply so existing deployments aren't silently changed.
func TestExecutor_RetryBudget_ZeroBackwardCompat(t *testing.T) {
	transport := &stubTransport{failFirst: 100}
	e := newTestExecutor(transport)
	// Don't call SetRetryBudget — all three remain zero.

	rc := model.NewRequestContext(60000)
	plans := makePlansForProviders("openai", "openai", "openai", "openai", "openai")

	rec := httptest.NewRecorder()
	_ = e.TryPlans(context.Background(), plans, rc, rec)

	if transport.calls != 3 {
		t.Fatalf("expected legacy maxAttempts=3 to cap calls at 3, got %d", transport.calls)
	}
}

// TestExecutor_RetryBudget_TotalWallTime_BreaksOnElapsed uses an injected
// fake clock so we don't sleep. The fake clock is advanced past the wall
// budget after the first attempt, so the loop should break before the
// second attempt fires.
func TestExecutor_RetryBudget_TotalWallTime_BreaksOnElapsed(t *testing.T) {
	transport := &stubTransport{failFirst: 100}
	e := newTestExecutor(transport)

	// Inject a fake clock. The first two calls return base (loop init +
	// first iter wall check), letting one attempt fire. The third call
	// (second iter wall check) returns base+200ms, breaching the 100ms
	// budget and breaking the loop.
	calls := 0
	base := time.Now()
	e.nowFn = func() time.Time {
		calls++
		if calls <= 2 {
			return base
		}
		return base.Add(200 * time.Millisecond)
	}
	e.SetRetryBudget(0, 0, 100) // 100ms total wall time

	rc := model.NewRequestContext(60000)
	plans := makePlansForProviders("openai", "openai", "openai")

	rec := httptest.NewRecorder()
	_ = e.TryPlans(context.Background(), plans, rc, rec)

	if transport.calls != 1 {
		t.Fatalf("expected 1 forward attempt before wall time exhausts, got %d", transport.calls)
	}
}

// calcRetryDelay tests removed: backoff sleep between fallback attempts
// was deleted (2026-05-26). Different (provider, key) plans don't need to
// wait on each other; 429 Retry-After flows through coolingRecorder for
// cross-request key skipping, not in-request sleep.

// slowTransport simulates a slow upstream that respects context cancellation.
type slowTransport struct {
	delay time.Duration
}

func (s *slowTransport) Do(ctx context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	select {
	case <-time.After(s.delay):
		return &model.UpstreamResult{Success: true, StatusCode: 200}
	case <-ctx.Done():
		return &model.UpstreamResult{Success: false, StatusCode: 503, Error: ctx.Err()}
	}
}

func (s *slowTransport) Stream(ctx context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return s.Do(ctx, model.AttemptPlan{}, &model.RequestContext{})
}

type stagedStreamTransport struct {
	firstChunkAfter time.Duration
	totalDuration   time.Duration
}

func (s *stagedStreamTransport) Do(ctx context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	return waitForContext(ctx, s.totalDuration)
}

func (s *stagedStreamTransport) Stream(ctx context.Context, _ model.AttemptPlan, _ *model.RequestContext, w http.ResponseWriter) *model.UpstreamResult {
	start := time.Now()
	if result := waitForContext(ctx, s.firstChunkAfter); result != nil {
		result.Latency = time.Since(start)
		return result
	}
	if _, err := w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")); err != nil {
		return &model.UpstreamResult{Success: false, StatusCode: http.StatusServiceUnavailable, Error: err, Latency: time.Since(start)}
	}
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	remaining := s.totalDuration - s.firstChunkAfter
	if result := waitForContext(ctx, remaining); result != nil {
		result.Latency = time.Since(start)
		return result
	}
	if _, err := w.Write([]byte("data: [DONE]\n\n")); err != nil {
		return &model.UpstreamResult{Success: false, StatusCode: http.StatusServiceUnavailable, Error: err, Latency: time.Since(start)}
	}
	return &model.UpstreamResult{Success: true, StatusCode: http.StatusOK, Streamed: true, Latency: time.Since(start)}
}

func waitForContext(ctx context.Context, d time.Duration) *model.UpstreamResult {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return &model.UpstreamResult{Success: false, StatusCode: http.StatusGatewayTimeout, Error: ctx.Err()}
	}
}

func TestExecutor_AttemptTimeout_CancelsSingleAttempt(t *testing.T) {
	transport := &slowTransport{delay: 500 * time.Millisecond}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetAttemptTimeoutMs(100) // 100ms per attempt; transport takes 500ms
	// Lower minDeadlineMs so a 5s total deadline passes the guard check.
	// Lower maxAttempts to 1 so no backoff delay is applied after the single attempt.
	e.minDeadlineMs = 100
	e.maxAttempts = 1

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{{ProviderID: "test", BaseURL: "http://test"}}
	w := httptest.NewRecorder()

	start := time.Now()
	result := e.TryPlans(context.Background(), plans, rc, w)
	elapsed := time.Since(start)

	// The attempt should be cancelled by the 100ms per-attempt timeout,
	// not run for the full 500ms transport delay.
	if elapsed > 300*time.Millisecond {
		t.Errorf("attempt should have been cancelled at 100ms, took %v", elapsed)
	}
	if result == nil || result.Success {
		t.Fatalf("expected non-streaming attempt timeout failure, got %+v", result)
	}
}

func TestExecutor_ClientTimeoutOverrideBypassesAttemptCap(t *testing.T) {
	transport := &slowTransport{delay: 150 * time.Millisecond}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetAttemptTimeoutMs(50)
	e.minDeadlineMs = 0
	e.maxAttempts = 1

	rc := model.NewRequestContext(500)
	rc.ClientTimeoutOverride = true
	plans := []model.AttemptPlan{{ProviderID: "test", BaseURL: "http://test"}}
	result := e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if result == nil || !result.Success {
		t.Fatalf("client timeout override should bypass attempt cap, got %+v", result)
	}
}

func TestExecutor_StreamAttemptTimeout_DoesNotCapWholeStream(t *testing.T) {
	transport := &stagedStreamTransport{
		firstChunkAfter: 20 * time.Millisecond,
		totalDuration:   250 * time.Millisecond,
	}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetAttemptTimeoutMs(100)
	e.minDeadlineMs = 0
	e.maxAttempts = 1

	rc := model.NewRequestContext(1000)
	rc.Stream = true
	plans := []model.AttemptPlan{{ProviderID: "test", BaseURL: "http://test"}}
	w := httptest.NewRecorder()

	result := e.TryPlans(context.Background(), plans, rc, w)

	if result == nil || !result.Success {
		t.Fatalf("stream should complete after attempt_timeout but before stream/request timeout, got %+v", result)
	}
	if body := w.Body.String(); !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("stream did not reach terminal frame; body=%q", body)
	}
}

func TestExecutor_StreamFirstTokenTimeout_NotAttemptTimeoutControlsTTFB(t *testing.T) {
	released := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		<-released
	}))
	defer up.Close()
	defer close(released)

	transport := upstream.NewHTTPTransport(upstream.TransportOptions{
		StreamTimeoutMs:     1000,
		FirstTokenTimeoutMs: 120,
	}, upstream.NewDefaultAdapterRegistry(nil))
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewDefaultAdapterRegistry(nil), respkg.NewFormatterRegistry(), nil, nil)
	e.SetAttemptTimeoutMs(30)
	e.minDeadlineMs = 0
	e.maxAttempts = 1

	rc := model.NewRequestContext(1000)
	rc.Stream = true
	rc.Std = &model.StandardRequest{
		Model:    "gpt-4o",
		Messages: []model.StandardMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		Stream:   true,
	}
	plans := []model.AttemptPlan{{
		ProviderID:    "openai",
		BaseURL:       up.URL,
		UpstreamModel: "gpt-4o",
		APIKey:        "test",
		OutboundSpec: &model.OutboundSpec{
			BindingName:      "openai-chat-test",
			OutboundProtocol: "openai",
			PathPrefix:       "/v1",
			Method:           "POST",
			PathTemplate:     "/chat/completions",
			AuthScheme:       "bearer",
			TranslatorKey:    "passthrough",
		},
	}}
	w := httptest.NewRecorder()

	start := time.Now()
	result := e.TryPlans(context.Background(), plans, rc, w)
	elapsed := time.Since(start)

	// 2026-10-15 early-flush contract: upstream answered 2xx (headers
	// committed to the client immediately), so a first-token watchdog fire
	// can no longer synthesize a 504 envelope — the attempt ends as a
	// first_token_timeout truncation on the committed 200 stream. The 504
	// envelope survives only for "upstream never produced a 2xx".
	if result == nil || result.StatusCode != http.StatusOK || !result.Streamed {
		t.Fatalf("expected first-token watchdog to truncate the committed 200 stream, got %+v", result)
	}
	if !result.NoRetry {
		t.Fatalf("first-token timeout must not retry (upstream may be generating), got %+v", result)
	}
	if elapsed < 100*time.Millisecond {
		t.Fatalf("stream returned before first_token_timeout fired; elapsed=%v", elapsed)
	}
	// StreamEndReason is the canonical sticky evidence (executor flattens
	// FailureCode to non_retryable_upstream for any non-fallback result,
	// same as pre-change mid-stream read errors).
	if rc.StreamEndReason != model.StreamEndFirstTokenTimeout {
		t.Fatalf("expected first_token_timeout stream-end evidence, reason=%q failure_code=%q", rc.StreamEndReason, rc.FailureCode)
	}
	if strings.Contains(w.Body.String(), "data:") {
		t.Fatalf("first-token timeout should not emit partial stream data frames, got %q", w.Body.String())
	}
}

func TestExecutor_FallbackReason_5xx(t *testing.T) {
	transport := &upstream.StaticResultTransport{
		Result: &model.UpstreamResult{Success: false, StatusCode: 503},
	}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.minDeadlineMs = 0

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{{ProviderID: "p1", BaseURL: "http://p1"}}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if rc.FallbackReason != "upstream_5xx" {
		t.Errorf("expected FallbackReason=upstream_5xx, got %q", rc.FallbackReason)
	}
}

func TestExecutor_FallbackReason_429(t *testing.T) {
	transport := &upstream.StaticResultTransport{
		Result: &model.UpstreamResult{Success: false, StatusCode: 429},
	}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.minDeadlineMs = 0

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{{ProviderID: "p1", BaseURL: "http://p1"}}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if rc.FallbackReason != "upstream_429" {
		t.Errorf("expected FallbackReason=upstream_429, got %q", rc.FallbackReason)
	}
}

type mockCoolingRecorder struct {
	keyID    string
	cooldown time.Duration
}

func (m *mockCoolingRecorder) RecordRateLimited(keyID string, cooldown time.Duration) {
	m.keyID = keyID
	m.cooldown = cooldown
}

type mockCoolingState struct {
	mockCoolingRecorder
	cooling map[string]bool
}

func (m *mockCoolingState) RecordRateLimited(keyID string, cooldown time.Duration) {
	m.mockCoolingRecorder.RecordRateLimited(keyID, cooldown)
	if m.cooling == nil {
		m.cooling = make(map[string]bool)
	}
	m.cooling[keyID] = true
}

func (m *mockCoolingState) IsKeyCooling(keyID string) bool {
	return m.cooling[keyID]
}

func TestExecutor_429Cooling_UsesRetryAfter(t *testing.T) {
	transport := &upstream.StaticResultTransport{
		Result: &model.UpstreamResult{Success: false, StatusCode: 429, RetryAfterMs: 2500},
	}
	recorder := &mockCoolingRecorder{}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetCoolingRecorder(recorder)
	e.minDeadlineMs = 0

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{{ProviderID: "p1", KeyID: "key-1", BaseURL: "http://p1"}}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if recorder.keyID != "key-1" {
		t.Fatalf("expected cooled key key-1, got %q", recorder.keyID)
	}
	if recorder.cooldown != 2500*time.Millisecond {
		t.Fatalf("expected cooldown 2500ms, got %v", recorder.cooldown)
	}
}

// A 429 without Retry-After (Tencent ADP sends none) cools the key for the
// yaml-configured default, not the former hard-coded 60s; an upstream
// Retry-After still wins over the configured default.
func TestExecutor_429Cooling_NoRetryAfterUsesConfiguredDefault(t *testing.T) {
	cases := []struct {
		name         string
		retryAfterMs int64
		configured   time.Duration
		want         time.Duration
	}{
		{"unset keeps 60s", 0, 0, 60 * time.Second},
		{"configured default", 0, 10 * time.Second, 10 * time.Second},
		{"upstream retry-after wins", 2500, 10 * time.Second, 2500 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			transport := &upstream.StaticResultTransport{
				Result: &model.UpstreamResult{Success: false, StatusCode: 429, RetryAfterMs: tc.retryAfterMs},
			}
			recorder := &mockCoolingRecorder{}
			e := NewExecutor(providerctl.NewGateChain(), transport,
				upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
			e.SetCoolingRecorder(recorder)
			if tc.configured > 0 {
				e.SetRateLimitDefaultCooldown(tc.configured)
			}
			e.minDeadlineMs = 0

			rc := model.NewRequestContext(5000)
			plans := []model.AttemptPlan{{ProviderID: "p1", KeyID: "key-1", BaseURL: "http://p1"}}
			e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

			if recorder.cooldown != tc.want {
				t.Fatalf("cooldown=%v, want %v", recorder.cooldown, tc.want)
			}
		})
	}
}

func TestExecutor_429Cooling_ProviderScopeDoesNotCoolKey(t *testing.T) {
	transport := &upstream.StaticResultTransport{
		Result: &model.UpstreamResult{
			Success:      false,
			StatusCode:   http.StatusTooManyRequests,
			RetryAfterMs: 120_000,
			Normalized: &model.NormalizedError{
				Class:        model.ErrClassRateLimitProvider,
				Scope:        model.ScopeProvider,
				Retryable:    true,
				RetryAfterMs: 120_000,
			},
		},
	}
	recorder := &mockCoolingRecorder{}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetCoolingRecorder(recorder)
	e.minDeadlineMs = 0

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{{ProviderID: "p1", KeyID: "key-1", BaseURL: "http://p1"}}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if recorder.keyID != "" {
		t.Fatalf("provider-scoped 429 must not cool a concrete key, cooled %q", recorder.keyID)
	}
}

func TestExecutor_429Cooling_LongRetryAfterWithoutNormalizedErrorDoesNotCoolKey(t *testing.T) {
	transport := &upstream.StaticResultTransport{
		Result: &model.UpstreamResult{
			Success:      false,
			StatusCode:   http.StatusTooManyRequests,
			RetryAfterMs: 60_000,
		},
	}
	recorder := &mockCoolingRecorder{}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetCoolingRecorder(recorder)
	e.minDeadlineMs = 0

	rc := model.NewRequestContext(5000)
	e.TryPlans(context.Background(), []model.AttemptPlan{{ProviderID: "p1", KeyID: "key-1"}}, rc, httptest.NewRecorder())

	if recorder.keyID != "" {
		t.Fatalf("429 classified as provider-wide by Retry-After must not cool key, cooled %q", recorder.keyID)
	}
}

func TestExecutor_429Cooling_SkipsSameRequestRetryOnSameKey(t *testing.T) {
	transport := &stubTransport429ThenSuccess{}
	cooling := &mockCoolingState{}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetCoolingRecorder(cooling)
	e.minDeadlineMs = 0

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{
		{ProviderID: "p1", KeyID: "key-1", BaseURL: "http://p1", LogicalModel: "gpt-4o", UpstreamModel: "gpt-4o"},
		{ProviderID: "p1", KeyID: "key-1", BaseURL: "http://p1-fallback", LogicalModel: "gpt-4o-mini", UpstreamModel: "gpt-4o-mini", IsFallback: true},
	}

	result := e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if transport.calls != 1 {
		t.Fatalf("expected cooled key retry to be skipped, got %d upstream calls", transport.calls)
	}
	if result == nil || result.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected last 429 to be returned, got %+v", result)
	}
}

// A key put into cooling by ANOTHER request is still attempted: the planner
// fails open onto it when nothing else is left, and the executor must not
// re-reject it locally. Only keys that answered 429 in this same request are
// skipped.
func TestExecutor_KeyCooledByOtherRequest_IsStillAttempted(t *testing.T) {
	transport := &stubTransport429ThenSuccess{calls: 1} // next call succeeds
	cooling := &mockCoolingState{cooling: map[string]bool{"key-1": true}}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetCoolingRecorder(cooling)
	e.minDeadlineMs = 0

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{{ProviderID: "p1", KeyID: "key-1", BaseURL: "http://p1", LogicalModel: "gpt-4o", UpstreamModel: "gpt-4o"}}
	result := e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if transport.calls != 2 {
		t.Fatalf("globally cooling key must still reach the upstream, upstream calls=%d", transport.calls-1)
	}
	if result == nil || !result.Success {
		t.Fatalf("expected upstream success, got %+v", result)
	}
}

type stubTransport429ThenSuccess struct {
	calls int
}

func (s *stubTransport429ThenSuccess) Do(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	s.calls++
	if s.calls == 1 {
		return &model.UpstreamResult{StatusCode: http.StatusTooManyRequests, RetryAfterMs: 1500}
	}
	return &model.UpstreamResult{Success: true, StatusCode: http.StatusOK}
}

func (s *stubTransport429ThenSuccess) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return &model.UpstreamResult{Success: true, StatusCode: http.StatusOK, Streamed: true}
}

func TestExecutor_ContextCancelledDuringBackoffReturnsLastResult(t *testing.T) {
	transport := &upstream.StaticResultTransport{
		Result: &model.UpstreamResult{Success: false, StatusCode: 500, Error: fmt.Errorf("boom")},
	}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.minDeadlineMs = 0

	rc := model.NewRequestContext(5000)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()

	result := e.TryPlans(ctx, []model.AttemptPlan{
		{ProviderID: "p1", KeyID: "k1", BaseURL: "http://p1"},
		{ProviderID: "p2", KeyID: "k2", BaseURL: "http://p2"},
	}, rc, httptest.NewRecorder())

	if result == nil {
		t.Fatal("expected last upstream result when context is cancelled during backoff")
	}
	if result.StatusCode != 500 {
		t.Fatalf("expected last 500 result, got %+v", result)
	}
}

func TestExecutor_HalfOpenProbeLimit_SkipsConcurrentAttempt(t *testing.T) {
	transport := &upstream.StaticResultTransport{
		Result: &model.UpstreamResult{Success: true, StatusCode: 200},
	}
	plan := model.AttemptPlan{ProviderID: "openai", KeyID: "key-1", BaseURL: "http://p1"}
	scoped := runtime.NewScopedCB(runtime.ScopedCBConfig{})
	// Force key-route into HalfOpen and exhaust its single probe slot. The
	// next TryAcquireProbe inside TryPlans must therefore reject the attempt.
	scoped.SetStateFromRemote("kr", runtime.KeyRouteScope(plan), runtime.StateHalfOpen)
	if !scoped.TryAcquireProbe(plan) {
		t.Fatal("expected first probe acquisition to succeed")
	}

	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetScopedCB(scoped)
	e.minDeadlineMs = 0

	rc := model.NewRequestContext(5000)
	result := e.TryPlans(context.Background(), []model.AttemptPlan{plan}, rc, httptest.NewRecorder())

	if result != nil {
		t.Fatalf("expected no result when half-open probe is saturated, got %+v", result)
	}
}

// TestExecutor_ClientError_DoesNotTripCircuitBreaker verifies that pure client
// errors (400, 422, etc.) do NOT count against the key-route CB. Only 5xx /
// timeouts / 401 / 403 / 404 are CB signals in the ScopedCB error classifier.
func TestExecutor_ClientError_DoesNotTripCircuitBreaker(t *testing.T) {
	transport := &upstream.StaticResultTransport{
		Result: &model.UpstreamResult{Success: false, StatusCode: 400},
	}
	scoped := runtime.NewScopedCB(runtime.ScopedCBConfig{})
	plan := model.AttemptPlan{ProviderID: "openai", KeyID: "k1", BaseURL: "http://openai", UpstreamModel: "gpt-4o"}

	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetScopedCB(scoped)
	e.minDeadlineMs = 0

	for i := 0; i < 10; i++ {
		rc := model.NewRequestContext(5000)
		e.TryPlans(context.Background(), []model.AttemptPlan{plan}, rc, httptest.NewRecorder())
	}

	if !scoped.IsKeyHealthy(model.ModelRoute{ProviderID: plan.ProviderID, BaseURL: plan.BaseURL, UpstreamName: plan.UpstreamModel}, model.PoolKey{ID: plan.KeyID}) {
		t.Error("10 × 400 must not trip circuit breaker — pure client errors are not provider health signals")
	}
}

// TestExecutor_5xx_TripsCircuitBreaker verifies that 5xx failures DO count toward the key-route CB.
func TestExecutor_5xx_TripsCircuitBreaker(t *testing.T) {
	transport := &upstream.StaticResultTransport{
		Result: &model.UpstreamResult{Success: false, StatusCode: 503},
	}
	scoped := runtime.NewScopedCB(runtime.ScopedCBConfig{})
	plan := model.AttemptPlan{ProviderID: "openai", KeyID: "k1", BaseURL: "http://openai", UpstreamModel: "gpt-4o"}

	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)
	e.SetScopedCB(scoped)
	e.minDeadlineMs = 0

	// defaultKeyRouteCfg.FailThreshold = 5; the executor records once per
	// plan attempted, so we need at least 5 invocations to cross the threshold.
	for i := 0; i < 6; i++ {
		rc := model.NewRequestContext(5000)
		e.TryPlans(context.Background(), []model.AttemptPlan{plan}, rc, httptest.NewRecorder())
	}

	if scoped.IsKeyHealthy(model.ModelRoute{ProviderID: plan.ProviderID, BaseURL: plan.BaseURL, UpstreamName: plan.UpstreamModel}, model.PoolKey{ID: plan.KeyID}) {
		t.Error("repeated 503 should trip key-route circuit breaker")
	}
}

func TestExecutor_NoFallbackReason_OnFirstSuccess(t *testing.T) {
	transport := &upstream.StaticResultTransport{
		Result: &model.UpstreamResult{Success: true, StatusCode: 200},
	}
	e := NewExecutor(providerctl.NewGateChain(), transport,
		upstream.NewAdapterRegistry(), respkg.NewFormatterRegistry(), nil, nil)

	rc := model.NewRequestContext(5000)
	plans := []model.AttemptPlan{{ProviderID: "p1", BaseURL: "http://p1"}}
	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if rc.FallbackReason != "" {
		t.Errorf("expected empty FallbackReason on success, got %q", rc.FallbackReason)
	}
}

func TestExecutor_RoutePolicyMaxAttemptsOverridesDefault(t *testing.T) {
	transport := &stubTransport{failFirst: 10}
	e := newTestExecutor(transport)
	e.minDeadlineMs = 0

	rc := model.NewRequestContext(5000)
	rc.RoutePolicy = &model.RoutePolicy{MaxAttempts: 2}
	plans := []model.AttemptPlan{
		{ProviderID: "p1", BaseURL: "http://p1"},
		{ProviderID: "p2", BaseURL: "http://p2"},
		{ProviderID: "p3", BaseURL: "http://p3"},
	}

	e.TryPlans(context.Background(), plans, rc, httptest.NewRecorder())

	if transport.calls != 2 {
		t.Fatalf("expected route policy max attempts to cap tries at 2, got %d", transport.calls)
	}
}

func TestExecutor_RuntimeSettersCloneMaps(t *testing.T) {
	e := newTestExecutor(&stubTransport{})

	providerLimits := map[string]int{"openai": 2}
	e.SetProviderCCLimits(providerLimits)
	e.SetAttemptTimeoutMs(321)

	providerLimits["openai"] = 99

	rt := e.runtime()
	if rt.providerCCLimits["openai"] != 2 {
		t.Fatalf("expected provider limits snapshot to be cloned, got %+v", rt.providerCCLimits)
	}
	if rt.attemptTimeoutMs != 321 {
		t.Fatalf("expected attempt timeout in runtime snapshot, got %d", rt.attemptTimeoutMs)
	}
}
