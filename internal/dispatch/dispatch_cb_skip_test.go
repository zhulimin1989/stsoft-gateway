package dispatch

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/providerctl"
	"github.com/tokenplatform/gateway/internal/routing"
	"github.com/tokenplatform/gateway/internal/upstream"
)

// Audit #107 regression: when TryPlans returns nil because every plan
// was short-circuited by the CB / recovery matrix (no real upstream
// attempt made), the dispatcher must NOT collapse this into a generic
// 502 upstream_unavailable response. The actual cause is the gateway's
// own CB state — clients hitting "upstream_unavailable" repeatedly
// would chase upstream health when the real problem is local circuit
// state recovery.
//
// Fix in dispatch.go: when result==nil and len(rc.EventAttempts)==0
// and (CBSkippedCount>0 || MatrixSkippedCount>0), surface a 503
// "provider_circuit_open" code instead.

func TestDispatch_AllPlansCBSkipped_Returns503ProviderCircuitOpen(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID:   "openai",
		UpstreamName: "gpt-4o",
		BaseURL:      "http://localhost:9", // never reached
		Priority:     1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "x", Status: "enabled", Priority: 1},
	})

	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	gates := providerctl.NewGateChain()
	adapters := testAdapterRegistry()
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 1000}, adapters)
	d := NewDispatcher(planner, gates, transport, catalog, pool, nil, nil, adapters, nil)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()
	// Simulate the executor's "every plan got CB-skipped" outcome by
	// pre-populating the counters that the dispatcher's nil-result
	// branch reads. The executor does this in production whenever a
	// half-open probe lease blocks each plan or the recovery matrix
	// vetoes every (provider, key, model) combination. PlansExhausted
	// flag and CBSkippedCount are the public surface dispatch.go uses
	// to detect the state — directly fixturing them is the cheapest
	// way to pin the dispatch-layer decision logic in isolation from
	// the CB / probe-lease machinery.
	rc.PlansExhausted = true
	rc.CBSkippedCount = 1
	// EventAttempts stays empty (no real upstream call was made).

	// Force TryPlans to return nil immediately by giving the planner
	// no chance to reach upstream. Easiest: empty mux on baseURL:9
	// dial-refuse + zero retries... but simplest is to call the
	// dispatch-level branch via a synthetic nil result via direct
	// helper exposure. Since TryPlans isn't easy to stub here, hit
	// the dispatch handler directly with a setup that produces 0
	// plans? — actually planner will produce 1 plan, transport will
	// fail to connect (port 9 closed), result will be non-nil 503.
	//
	// To isolate the audit-#107 branch we test the helper directly:
	// the only branch we want to pin is "result==nil && CBSkipped>0".
	// Use the package-level helper exposed below for that.

	// Re-emit the dispatch behavior: result=nil + CBSkipped>0 → must
	// pick provider_circuit_open path, NOT upstream_unavailable.
	d.writeNilResultError(w, rc)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status: want 503, got %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "provider_circuit_open") {
		t.Errorf("body must carry provider_circuit_open code; got %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "upstream_unavailable") {
		t.Errorf("body must NOT collapse to upstream_unavailable code; got %s", w.Body.String())
	}
}

func TestDispatch_AllPlansMatrixSkipped_Returns503ProviderCircuitOpen(t *testing.T) {
	d, w, rc := dispatchTestHarness(t)
	rc.PlansExhausted = true
	rc.MatrixSkippedCount = 2 // pretend recovery matrix vetoed every plan

	d.writeNilResultError(w, rc)

	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status: want 503, got %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "provider_circuit_open") {
		t.Errorf("matrix-skipped path must surface provider_circuit_open; got %s", w.Body.String())
	}
}

// CB-open response body MUST NOT leak internal FilterReason names —
// "key_route_cb_open" / "provider_model_cb_open" are routing-package
// enum values; surfacing them in a client-visible message both confuses
// the client (they have no admin context to act on it) and leaks
// gateway-internal reliability topology. Pre-2026-05-26 the message
// template was `"Provider temporarily unavailable (" + pe.Reason + ")"`
// and the sanitize layer's keyword scrubber couldn't strip the
// snake_case id from inside the parentheses.
func TestDispatch_AllPlansCBSkipped_MessageDoesNotLeakInternalReason(t *testing.T) {
	d, w, rc := dispatchTestHarness(t)
	rc.PlansExhausted = true
	rc.CBSkippedCount = 1

	d.writeNilResultError(w, rc)

	body := w.Body.String()
	leakedTokens := []string{
		"key_route_cb_open",
		"provider_model_cb_open",
		"circuit-open",
		"all candidates in circuit-open state",
	}
	for _, tok := range leakedTokens {
		if strings.Contains(body, tok) {
			t.Errorf("response body must not contain internal token %q; got %s", tok, body)
		}
	}
}

// All transient-unavailable 503s (provider_circuit_open / keys_rate_limited)
// must emit a Retry-After header. Without it OpenAI/Anthropic/etc. SDKs
// immediate-retry, hammering a gateway whose candidate pool is already
// known unhealthy. cbRetryAfterSecs (30) matches the default ScopedCB
// half-open timeout.
func TestDispatch_AllPlansCBSkipped_EmitsRetryAfterHeader(t *testing.T) {
	d, w, rc := dispatchTestHarness(t)
	rc.PlansExhausted = true
	rc.CBSkippedCount = 1

	d.writeNilResultError(w, rc)

	got := w.Header().Get("Retry-After")
	if got == "" {
		t.Fatal("Retry-After header missing on provider_circuit_open 503; clients will immediate-retry and hammer the gateway")
	}
	if got != "30" {
		t.Errorf("Retry-After: got %q want %q (cbRetryAfterSecs)", got, "30")
	}
}

func TestDispatch_AllKeysCooling_UsesPlannerRetryAfter(t *testing.T) {
	d, w, rc := dispatchTestHarness(t)
	d.handlePlannerError(w, rc, &routing.PlannerError{
		Reason: routing.ReasonAllKeysCooling,
		Model:  "gpt-4o",
		Attrs:  map[string]any{"retry_after_sec": 47},
	})

	if got := w.Header().Get("Retry-After"); got != "47" {
		t.Fatalf("Retry-After = %q, want actual cooling remainder 47", got)
	}
}

// All keys cooling after an upstream 429 is a rate limit with a known
// recovery time: the client sees 429 + rate_limit_error (not a 503 outage),
// and request.end records the same status so alerts and failure stats agree.
func TestDispatch_AllKeysCooling_Returns429RateLimit(t *testing.T) {
	d, w, rc := dispatchTestHarness(t)
	d.handlePlanError(w, rc, &routing.PlannerError{
		Reason: routing.ReasonAllKeysCooling,
		Model:  "gpt-4o",
		Attrs:  map[string]any{"retry_after_sec": 12},
	})

	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status=%d, want 429 body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if !strings.Contains(body, `"code":"keys_rate_limited"`) || !strings.Contains(body, "rate_limit_error") {
		t.Fatalf("want keys_rate_limited + rate_limit_error, got %s", body)
	}
	if got := w.Header().Get("Retry-After"); got != "12" {
		t.Fatalf("Retry-After=%q, want 12", got)
	}
	if rc.FailureUpstreamStatus != http.StatusTooManyRequests || rc.FailureType != "rate_limit_error" {
		t.Fatalf("request.end failure=%d/%q, want 429/rate_limit_error", rc.FailureUpstreamStatus, rc.FailureType)
	}
}

// Circuit-breaker exhaustion is upstream health, not quota: it stays 503.
func TestDispatch_ProviderCBOpen_Stays503(t *testing.T) {
	d, w, rc := dispatchTestHarness(t)
	d.handlePlanError(w, rc, &routing.PlannerError{
		Reason: routing.ReasonProviderModelCBOpen,
		Model:  "gpt-4o",
	})
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d, want 503 body=%s", w.Code, w.Body.String())
	}
}

// Differentiation: if EventAttempts > 0, it means we DID call upstream
// at least once. nil result in that case is a genuine "upstream gave
// us nothing" situation — keep the legacy upstream_unavailable.
func TestDispatch_HadAttemptsButNilResult_KeepsUpstreamUnavailable(t *testing.T) {
	d, w, rc := dispatchTestHarness(t)
	rc.PlansExhausted = true
	rc.CBSkippedCount = 0
	rc.MatrixSkippedCount = 0
	// Fake one real attempt — gateway did try upstream, just got nil back.
	rc.EventAttempts = []model.RequestEventAttempt{{
		AttemptIndex: 1, ProviderID: "openai", Status: "failure",
	}}

	d.writeNilResultError(w, rc)

	if !strings.Contains(w.Body.String(), "upstream_unavailable") {
		t.Errorf("genuine upstream-gave-nothing must keep upstream_unavailable; got %s", w.Body.String())
	}
}

// BUG-7 regression: when every real attempt failed with auth_invalid_key
// (upstream actively returned 401/403 because gateway sent the wrong
// key — typically a billing-side relay pool with mismatched key/vendor),
// the response must surface upstream_key_invalid, NOT upstream_unavailable.
//
// Pre-BUG-7 these requests collapsed into upstream_unavailable, which
// led SRE to chase healthy vendor status pages instead of looking at
// the gateway-side key pool composition. The 2026-05-21 incident with
// Sub2api-claude (Claude key) being handed to gpt-5.4 requests in the
// "other" relay pool is the canonical example.
func TestDispatch_AllAttemptsAuthRejected_Returns502UpstreamKeyInvalid(t *testing.T) {
	d, w, rc := dispatchTestHarness(t)
	rc.PlansExhausted = true
	// Two real attempts — both upstream calls actually happened, both
	// were rejected at the auth layer (classifier folds 401 and 403
	// into ErrClassAuthInvalidKey per error_classify.go:72-82).
	rc.EventAttempts = []model.RequestEventAttempt{
		{AttemptIndex: 1, ProviderID: "other", Status: "failure", StatusCode: 401, ErrorClass: string(model.ErrClassAuthInvalidKey)},
		{AttemptIndex: 2, ProviderID: "other", Status: "failure", StatusCode: 403, ErrorClass: string(model.ErrClassAuthInvalidKey)},
	}

	d.writeNilResultError(w, rc)

	if w.Code != http.StatusBadGateway {
		t.Errorf("status: want 502, got %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "upstream_key_invalid") {
		t.Errorf("all-auth-rejected must surface upstream_key_invalid code; got %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "upstream_unavailable") {
		t.Errorf("must NOT collapse to upstream_unavailable when cause is auth; got %s", w.Body.String())
	}
	// 2026-05-26: client-visible message stays generic; the BUG-7
	// distinction ("vendor down" vs "gateway credentials") is now
	// carried by Code (upstream_key_invalid) — which ops dashboards
	// switch on — not by leaking "credentials" in the client message.
	// The internal/SRE detail still lives on rc.FailureMessage +
	// admindebug. The body MUST NOT mention credentials, since the
	// fact that we're behind a relay is a supply-chain leak.
	if strings.Contains(w.Body.String(), "credentials") {
		t.Errorf("client message must not mention credentials (supply-chain leak); ops uses Code instead; got %s", w.Body.String())
	}
}

// BUG-7 negative guard: a mixed batch (one auth reject + one 5xx)
// must NOT trip the key_invalid branch — vendor health is in question
// once any non-auth failure shows up, and upstream_unavailable stays
// honest in that case.
func TestDispatch_MixedAuthAnd5xx_KeepsUpstreamUnavailable(t *testing.T) {
	d, w, rc := dispatchTestHarness(t)
	rc.PlansExhausted = true
	rc.EventAttempts = []model.RequestEventAttempt{
		{AttemptIndex: 1, ProviderID: "other", Status: "failure", StatusCode: 401, ErrorClass: string(model.ErrClassAuthInvalidKey)},
		{AttemptIndex: 2, ProviderID: "openai", Status: "failure", StatusCode: 503, ErrorClass: string(model.ErrClassTransientServer)},
	}

	d.writeNilResultError(w, rc)

	if !strings.Contains(w.Body.String(), "upstream_unavailable") {
		t.Errorf("mixed batch must NOT promote to key_invalid; got %s", w.Body.String())
	}
}

// BUG-7 negative guard: an attempt with successful status (e.g., one
// recorded after a partial-stream success) must not be treated as a
// rejection. Only EVERY attempt being a failure + auth class qualifies.
func TestDispatch_AnyNonFailureAttempt_KeepsUpstreamUnavailable(t *testing.T) {
	d, w, rc := dispatchTestHarness(t)
	rc.PlansExhausted = true
	rc.EventAttempts = []model.RequestEventAttempt{
		{AttemptIndex: 1, ProviderID: "other", Status: "success", StatusCode: 200},
	}

	d.writeNilResultError(w, rc)

	if !strings.Contains(w.Body.String(), "upstream_unavailable") {
		t.Errorf("non-failure attempt in batch must not promote to key_invalid; got %s", w.Body.String())
	}
}

// Helper: minimal Dispatcher just enough to exercise the
// nil-result branch in isolation. Avoids spinning a real upstream.
func dispatchTestHarness(t *testing.T) (*Dispatcher, *httptest.ResponseRecorder, *model.RequestContext) {
	t.Helper()
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("gpt-4o", []model.ModelRoute{{
		ProviderID: "openai", UpstreamName: "gpt-4o", BaseURL: "http://localhost:9", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("openai", []model.PoolKey{
		{ID: "k1", ProviderID: "openai", Plaintext: "x", Status: "enabled", Priority: 1},
	})
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	transport := upstream.NewHTTPTransport(upstream.TransportOptions{TimeoutMs: 1000}, testAdapterRegistry())
	d := NewDispatcher(planner, providerctl.NewGateChain(), transport, catalog, pool, nil, nil, testAdapterRegistry(), nil)

	w := httptest.NewRecorder()
	rc := model.NewRequestContext(60000)
	rc.Model = "gpt-4o"
	rc.Std = testStdReq()
	return d, w, rc
}
