package ingress

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// AUDIT [A][4] regression. Before the fix, /readyz always returned 200
// even while draining or pre-startup, so k8s could not remove the pod
// from the LB rotation during rolling deploys. Body status field carried
// the state, but k8s ignores body — only HTTP status drives the probe.
//
// New contract:
//   - ready              → 200 {"status":"ok"}
//   - draining           → 503 {"status":"draining"}
//   - not_ready (startup incomplete) → 503 {"status":"not_ready"}
// /livez is left at 200 unless a custom probe func is wired (see
// Server.SetLivenessProbe). Liveness wedge detection is a future hook;
// the test just verifies it stays 200 by default.

func TestHandleReady_OK_When_Ready(t *testing.T) {
	resetReadinessForTest()
	MarkReady()

	rec := httptest.NewRecorder()
	(&Server{}).handleReady(rec, httptest.NewRequest("GET", "/readyz", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 when ready, got %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["status"] != "ok" {
		t.Fatalf("status field = %q, want ok", body["status"])
	}
}

func TestHandleReady_503_When_Draining(t *testing.T) {
	resetReadinessForTest()
	MarkReady()
	MarkDraining()

	rec := httptest.NewRecorder()
	(&Server{}).handleReady(rec, httptest.NewRequest("GET", "/readyz", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when draining (k8s must remove pod from LB), got %d", rec.Code)
	}
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["status"] != "draining" {
		t.Fatalf("status field = %q, want draining", body["status"])
	}
}

func TestHandleReady_503_When_NotReady_Before_Startup(t *testing.T) {
	resetReadinessForTest()
	// Don't call MarkReady — simulate cold start before config loads.

	rec := httptest.NewRecorder()
	(&Server{}).handleReady(rec, httptest.NewRequest("GET", "/readyz", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 before startup completes, got %d", rec.Code)
	}
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["status"] != "not_ready" {
		t.Fatalf("status field = %q, want not_ready", body["status"])
	}
}

func TestHandleLive_OK_Default(t *testing.T) {
	rec := httptest.NewRecorder()
	(&Server{}).handleLive(rec, httptest.NewRequest("GET", "/livez", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 by default, got %d", rec.Code)
	}
}

func TestHandleLive_503_When_CustomProbe_Reports_Unhealthy(t *testing.T) {
	s := &Server{}
	s.SetLivenessProbe(func() error {
		return livenessProbeError{msg: "wedged"}
	})

	rec := httptest.NewRecorder()
	s.handleLive(rec, httptest.NewRequest("GET", "/livez", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when probe reports unhealthy, got %d", rec.Code)
	}
}

// livenessProbeError is a sentinel for tests. Real callers can use any
// error implementation; the handler only checks for non-nil.
type livenessProbeError struct{ msg string }

func (e livenessProbeError) Error() string { return e.msg }

// resetReadinessForTest puts the readiness gate back into the pristine
// pre-MarkReady state. Without this, test order would leak (MarkReady
// from one test stays set for the next).
func resetReadinessForTest() {
	ReadinessGate.Store(false)
	startupComplete.Store(false)
}
