package ingress

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBillingOutletMiddleware_BlocksBusinessTrafficAfterDualFailure(t *testing.T) {
	ConfigureBillingOutlet(true, true)
	t.Cleanup(func() { ConfigureBillingOutlet(false, true) })
	MarkBillingOutletUnavailable()

	called := false
	h := BillingOutletMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))

	if called {
		t.Fatal("business handler ran while the billing outlet was unavailable")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if IsReady() {
		t.Fatal("readiness must be false while the required billing outlet is unavailable")
	}
}

func TestBillingOutletMiddleware_ProbePathsRemainAvailable(t *testing.T) {
	ConfigureBillingOutlet(true, false)
	t.Cleanup(func() { ConfigureBillingOutlet(false, true) })

	h := BillingOutletMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, path := range []string{"/live", "/ready", "/health", "/metrics", "/control/v1/kill_switches", "/admindebug/events", "/debug/pprof/"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("probe %s status = %d", path, rec.Code)
		}
	}
}

func TestBillingOutletMiddleware_BestEffortDoesNotGateTraffic(t *testing.T) {
	ConfigureBillingOutlet(false, false)
	t.Cleanup(func() { ConfigureBillingOutlet(false, true) })

	h := BillingOutletMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
}
