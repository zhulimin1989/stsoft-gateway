package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// --------------------------------------------------------------------------
// Executor auth_health hook — 2026-05-22.
//
// Verifies the executor feeds each attempt result into the runtime PoolKey
// health tracker so dead PoolKeys (upstream-revoked) get pulled out of
// rotation cross-instance.
//
// Hook semantics:
//   - upstream 401 / 403  → RecordFailure(keyID, providerID, requestID)
//   - upstream 2xx success → RecordSuccess(keyID)
//   - other (5xx / 429 / etc.) → no auth_health call (ScopedCB handles those)
// --------------------------------------------------------------------------

type fakeAuthHealthRecorder struct {
	mu        sync.Mutex
	failures  []authHealthFailureCall
	successes []string
}

type authHealthFailureCall struct {
	poolKeyID  string
	providerID string
	requestID  string
}

func (f *fakeAuthHealthRecorder) RecordFailure(_ context.Context, poolKeyID, providerID, requestID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures = append(f.failures, authHealthFailureCall{poolKeyID, providerID, requestID})
}

func (f *fakeAuthHealthRecorder) RecordSuccess(_ context.Context, poolKeyID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.successes = append(f.successes, poolKeyID)
}

type fixedStatusTransport struct {
	status int
}

func (s *fixedStatusTransport) Do(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext) *model.UpstreamResult {
	if s.status == 200 {
		return &model.UpstreamResult{Success: true, StatusCode: 200}
	}
	return &model.UpstreamResult{Success: false, StatusCode: s.status}
}

func (s *fixedStatusTransport) Stream(_ context.Context, _ model.AttemptPlan, _ *model.RequestContext, _ http.ResponseWriter) *model.UpstreamResult {
	return s.Do(context.Background(), model.AttemptPlan{}, nil)
}

// E1: upstream 401 → exactly one RecordFailure for the attempted PoolKey
func TestExecutor_AuthHealth_RecordFailureOn401(t *testing.T) {
	e := newTestExecutor(&fixedStatusTransport{status: 401})
	rec := &fakeAuthHealthRecorder{}
	e.SetAuthHealth(rec)

	rc := model.NewRequestContext(60000)
	e.TryPlans(context.Background(), makePlans("alpha"), rc, httptest.NewRecorder())

	if got := len(rec.failures); got != 1 {
		t.Fatalf("expected exactly 1 RecordFailure on 401, got %d", got)
	}
	if rec.failures[0].poolKeyID != "key-alpha" {
		t.Errorf("poolKeyID: got %q want key-alpha", rec.failures[0].poolKeyID)
	}
	if rec.failures[0].providerID != "openai" {
		t.Errorf("providerID: got %q want openai", rec.failures[0].providerID)
	}
	if rec.failures[0].requestID != rc.RequestID {
		t.Errorf("requestID propagation mismatch")
	}
	if len(rec.successes) != 0 {
		t.Errorf("expected 0 successes on 401, got %d", len(rec.successes))
	}
}

// E2: upstream 403 → RecordFailure (same path as 401)
func TestExecutor_AuthHealth_RecordFailureOn403(t *testing.T) {
	e := newTestExecutor(&fixedStatusTransport{status: 403})
	rec := &fakeAuthHealthRecorder{}
	e.SetAuthHealth(rec)

	e.TryPlans(context.Background(), makePlans("alpha"), model.NewRequestContext(60000), httptest.NewRecorder())

	if got := len(rec.failures); got != 1 {
		t.Fatalf("expected 1 RecordFailure on 403, got %d", got)
	}
}

// E3: upstream 2xx → RecordSuccess (no failure recorded)
func TestExecutor_AuthHealth_RecordSuccessOn200(t *testing.T) {
	e := newTestExecutor(&fixedStatusTransport{status: 200})
	rec := &fakeAuthHealthRecorder{}
	e.SetAuthHealth(rec)

	e.TryPlans(context.Background(), makePlans("alpha"), model.NewRequestContext(60000), httptest.NewRecorder())

	if got := len(rec.successes); got != 1 {
		t.Fatalf("expected 1 RecordSuccess on 200, got %d", got)
	}
	if rec.successes[0] != "key-alpha" {
		t.Errorf("success keyID: got %q want key-alpha", rec.successes[0])
	}
	if len(rec.failures) != 0 {
		t.Errorf("expected 0 failures on 200, got %d", len(rec.failures))
	}
}

// E4: upstream 5xx / 429 are handled by ScopedCB, NOT auth_health.
// Auth-health is for auth-class failures only; mixing 5xx in would
// inflate counters and degrade healthy keys on transient outages.
func TestExecutor_AuthHealth_IgnoresNonAuthFailures(t *testing.T) {
	for _, status := range []int{500, 502, 503, 429} {
		t.Run("", func(t *testing.T) {
			e := newTestExecutor(&fixedStatusTransport{status: status})
			rec := &fakeAuthHealthRecorder{}
			e.SetAuthHealth(rec)

			e.TryPlans(context.Background(), makePlans("alpha"), model.NewRequestContext(60000), httptest.NewRecorder())

			if len(rec.failures) != 0 {
				t.Errorf("status %d: expected 0 auth_health failures, got %d", status, len(rec.failures))
			}
			if len(rec.successes) != 0 {
				t.Errorf("status %d: expected 0 auth_health successes, got %d", status, len(rec.successes))
			}
		})
	}
}

// E5: 401 with multiple plans → RecordFailure called for each attempt
// (each PoolKey tried gets its own failure record). Confirms my #21
// fix (ShouldFallback true on 401) is wired through end-to-end.
func TestExecutor_AuthHealth_RecordsFailurePerAttempt(t *testing.T) {
	e := newTestExecutor(&fixedStatusTransport{status: 401})
	rec := &fakeAuthHealthRecorder{}
	e.SetAuthHealth(rec)

	// 3 plans → 3 attempts before exhausting (maxAttempts default = 3)
	plans := makePlans("alpha", "beta", "gamma")
	e.TryPlans(context.Background(), plans, model.NewRequestContext(60000), httptest.NewRecorder())

	if got := len(rec.failures); got != 3 {
		t.Fatalf("expected 3 RecordFailure (one per attempt), got %d", got)
	}
	seenKeys := map[string]bool{}
	for _, f := range rec.failures {
		seenKeys[f.poolKeyID] = true
	}
	for _, want := range []string{"key-alpha", "key-beta", "key-gamma"} {
		if !seenKeys[want] {
			t.Errorf("missing failure record for %q", want)
		}
	}
}

// E6: nil auth_health recorder must not crash the executor (back-compat
// for code paths / tests that haven't wired SetAuthHealth).
func TestExecutor_AuthHealth_NilRecorderSafe(t *testing.T) {
	e := newTestExecutor(&fixedStatusTransport{status: 401})
	// Deliberately NOT calling SetAuthHealth.
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("executor panicked with nil authHealth: %v", r)
		}
	}()
	e.TryPlans(context.Background(), makePlans("alpha"), model.NewRequestContext(60000), httptest.NewRecorder())
}
