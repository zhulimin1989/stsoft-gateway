package ingress

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/auth"
	"github.com/tokenplatform/gateway/internal/model"
)

// Audit #43 regression — PRODUCTION BUG, not just test gap:
//
// /v1/models hit the auth chain via handleModels(), but on 401/403 it
// returned the error envelope WITHOUT calling abuseDetector.RecordAuthFailure.
// authAndDispatch (the chat/messages/responses path) did call it. Net
// effect: an attacker probing for valid API keys could switch from
// /v1/chat/completions to /v1/models and bypass the brute-force ban
// while still getting a clean 401-on-bad vs 200-on-good signal — the
// AbuseDetector's "N failures → ban X seconds" was completely useless
// on a public-facing OpenAI-compat endpoint.
//
// Fix: mirror authAndDispatch's RecordAuthFailure path verbatim in
// handleModels (server.go ~315). This test pins the behavior so future
// refactors can't silently re-open the hole.

type recordingAbuseDetector struct {
	mu    sync.Mutex
	calls []string // client IPs recorded
}

func (r *recordingAbuseDetector) RecordAuthFailure(_ context.Context, ip string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, ip)
}

func (r *recordingAbuseDetector) RecordAuthFailureWithRequest(_ context.Context, ip, _, _, _ string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, ip)
}

func (r *recordingAbuseDetector) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.calls))
	copy(out, r.calls)
	return out
}

// rejecting401Checker is a minimal auth.Checker that always returns 401.
// Different from rejectChecker (in contracts_test.go) — uses an HTTPStatus
// we can vary case-by-case.
type rejecting401Checker struct{}

func (rejecting401Checker) Name() string { return "rejecting_401" }
func (rejecting401Checker) Check(_ *http.Request, _ *model.RequestContext) error {
	return &model.APIError{
		HTTPStatus: http.StatusUnauthorized,
		Type:       "authentication_error",
		Code:       "invalid_api_key",
		Message:    "Invalid API key",
	}
}

type rejecting403Checker struct{}

func (rejecting403Checker) Name() string { return "rejecting_403" }
func (rejecting403Checker) Check(_ *http.Request, _ *model.RequestContext) error {
	return &model.APIError{
		HTTPStatus: http.StatusForbidden,
		Type:       "permission_error",
		Code:       "key_suspended",
		Message:    "API key is suspended",
	}
}

type passingChecker struct{}

func (passingChecker) Name() string                                         { return "pass" }
func (passingChecker) Check(_ *http.Request, _ *model.RequestContext) error { return nil }

func newModelsAbuseServer(t *testing.T, checker auth.AdmissionChecker) (*Server, *recordingAbuseDetector) {
	t.Helper()
	SetTrustedProxies([]string{"192.0.2.1"})
	t.Cleanup(func() { SetTrustedProxies(nil) })

	chain := auth.NewChain()
	chain.Register(checker)
	recorder := &recordingAbuseDetector{}
	srv := NewServer(testConfig(), nil, chain)
	srv.abuseDetector = recorder // inject after construction (avoids exporting the interface)
	return srv, recorder
}

// 401 from chain MUST trigger RecordAuthFailure on /v1/models.
// Without the fix (commit before this one): recorder.calls stays empty.
func TestHandleModels_AuthFailure401_TriggersAbuseRecord(t *testing.T) {
	srv, recorder := newModelsAbuseServer(t, rejecting401Checker{})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "192.0.2.1:1234"
	req.Header.Set("X-Forwarded-For", "203.0.113.50")
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d body=%s", w.Code, w.Body.String())
	}
	got := recorder.snapshot()
	if len(got) != 1 {
		t.Fatalf("RecordAuthFailure must fire once on 401 via /v1/models; got %d calls (BUG re-introduced?)", len(got))
	}
	if got[0] != "203.0.113.50" {
		t.Errorf("ClientIP recorded: got %q want 203.0.113.50", got[0])
	}
}

// Bug#3 (2026-05-22): 403 with code=key_suspended is a legitimate-key /
// admin-paused signal, NOT a brute-force scanner indicator. The old
// behavior recorded it indiscriminately, causing perf-test traffic with
// a temporarily-suspended key (or wrong-model rejections, or IP-whitelist
// drift) to rack up 20 hits in 5 min and ban the source IP for an hour
// — even though the key itself was fine. The selectivity policy (see
// auth.ShouldRecordAuthFailure + abuse_feedback_selectivity_test.go) now
// excludes 403/permission_error codes; only credential-invalid 401 codes
// feed the counter.
func TestHandleModels_AuthFailure403_KeySuspended_DoesNotTriggerAbuseRecord(t *testing.T) {
	srv, recorder := newModelsAbuseServer(t, rejecting403Checker{})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "192.0.2.1:1234"
	req.Header.Set("X-Forwarded-For", "203.0.113.51")
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", w.Code)
	}
	if got := recorder.snapshot(); len(got) != 0 {
		t.Errorf("key_suspended 403 must NOT trigger abuse record (legit key, admin-paused); got %v", got)
	}
}

// Authenticated request MUST NOT trigger RecordAuthFailure — Record is
// for brute-force detection on failures only. Differentiator that
// proves the previous tests aren't always-charging false positives.
func TestHandleModels_AuthSuccess_DoesNotTriggerAbuseRecord(t *testing.T) {
	srv, recorder := newModelsAbuseServer(t, passingChecker{})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.RemoteAddr = "192.0.2.1:1234"
	req.Header.Set("X-Forwarded-For", "203.0.113.52")
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, req)

	// Catalog is empty (we passed nil dispatcher, no catalog setup) but
	// auth.passingChecker lets the chain through and handleModels then
	// just returns the (empty) model list.
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on successful auth, got %d body=%s", w.Code, w.Body.String())
	}
	if got := recorder.snapshot(); len(got) != 0 {
		t.Errorf("Successful auth MUST NOT trigger abuse record; got %v", got)
	}
}

// Repeated failures from the same IP MUST each be recorded — the
// AbuseDetector's threshold logic (Eval-side) relies on every failure
// being seen. Pins that the production loop "401 → record → repeat" is
// 1-to-1, not deduped/throttled at the server layer.
func TestHandleModels_RepeatedAuthFailures_AllRecorded(t *testing.T) {
	srv, recorder := newModelsAbuseServer(t, rejecting401Checker{})

	const attempts = 5
	for i := 0; i < attempts; i++ {
		req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
		req.RemoteAddr = "192.0.2.1:1234"
		req.Header.Set("X-Forwarded-For", "203.0.113.99")
		w := httptest.NewRecorder()
		srv.mux.ServeHTTP(w, req)
	}

	got := recorder.snapshot()
	if len(got) != attempts {
		t.Fatalf("expected %d RecordAuthFailure calls (one per request); got %d", attempts, len(got))
	}
	for i, ip := range got {
		if ip != "203.0.113.99" {
			t.Errorf("call %d: ip=%q want 203.0.113.99", i, ip)
		}
	}
}
