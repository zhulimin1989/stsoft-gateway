package providerctl

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

// AUDIT-4 (2026-05-24): UpstreamKeyTPMGate had zero direct tests despite
// being the per-upstream-key TPM enforcement gate. Coverage gap audit
// (docs/2026-05-24-test-coverage-gap-audit.md §3.1) flagged this as P1 —
// any silent break in the engine.RateLimiter API contract would not be
// caught by any test before reaching production.

type tpmFakeLimiter struct {
	allowResult *engine.RateLimitResult
	allowErr    error
	allowNCalls int
	lastKey     string
	lastLimit   int
	lastN       int
}

func (f *tpmFakeLimiter) Allow(_ context.Context, _ string, _ int) (*engine.RateLimitResult, error) {
	return nil, nil
}

func (f *tpmFakeLimiter) AllowN(_ context.Context, key string, limit, n int) (*engine.RateLimitResult, error) {
	f.allowNCalls++
	f.lastKey = key
	f.lastLimit = limit
	f.lastN = n
	if f.allowErr != nil {
		return nil, f.allowErr
	}
	return f.allowResult, nil
}

func TestUpstreamKeyTPMGate_Name(t *testing.T) {
	g := NewUpstreamKeyTPMGate(&tpmFakeLimiter{})
	if got := g.Name(); got != "upstream_key_tpm_gate" {
		t.Fatalf("Name() = %q, want %q", got, "upstream_key_tpm_gate")
	}
}

// 路径 1:plan.TPMLimit <= 0 → 不查 limiter,直接放行(无策略 fast path)
func TestUpstreamKeyTPMGate_Check_NoPolicy_PassWithoutCallingLimiter(t *testing.T) {
	limiter := &tpmFakeLimiter{}
	g := NewUpstreamKeyTPMGate(limiter)
	plan := model.AttemptPlan{KeyID: "key-1", TPMLimit: 0}
	rc := &model.RequestContext{}

	if err := g.Check(context.Background(), plan, rc); err != nil {
		t.Fatalf("zero TPMLimit must pass, got err=%v", err)
	}
	if limiter.allowNCalls != 0 {
		t.Fatalf("expected limiter not consulted when TPMLimit=0, got %d AllowN calls", limiter.allowNCalls)
	}
	if len(rc.RateLimitReservations) != 0 {
		t.Fatalf("no policy → no reservation written; got %d", len(rc.RateLimitReservations))
	}
}

// 路径 2:limit OK → 放行 + 记 reservation
func TestUpstreamKeyTPMGate_Check_BelowLimit_PassAndRecordsReservation(t *testing.T) {
	limiter := &tpmFakeLimiter{allowResult: &engine.RateLimitResult{Allowed: true, Current: 100, Limit: 1000, Remaining: 900}}
	g := NewUpstreamKeyTPMGate(limiter)
	plan := model.AttemptPlan{KeyID: "key-2", TPMLimit: 1000}
	rc := &model.RequestContext{EstimatedTotal: 200}

	if err := g.Check(context.Background(), plan, rc); err != nil {
		t.Fatalf("below limit must pass, got %v", err)
	}
	if limiter.allowNCalls != 1 {
		t.Fatalf("expected 1 AllowN call, got %d", limiter.allowNCalls)
	}
	if limiter.lastLimit != 1000 {
		t.Errorf("limiter saw limit=%d, want 1000", limiter.lastLimit)
	}
	if limiter.lastN != 200 {
		t.Errorf("limiter saw n=%d, want EstimatedTotal=200", limiter.lastN)
	}
	if got := len(rc.RateLimitReservations); got != 1 {
		t.Fatalf("expected 1 reservation recorded, got %d", got)
	}
	res := rc.RateLimitReservations[0]
	if res.Scope != "upstream_key" || res.ScopeID != "key-2" || res.Metric != "tpm" {
		t.Errorf("reservation scope/id/metric wrong: %+v", res)
	}
	if res.Increment != 200 {
		t.Errorf("reservation increment = %d, want 200", res.Increment)
	}
}

// 路径 3:limit 超限 → 返 ErrUpstreamKeyTPMExceeded,不记 reservation
func TestUpstreamKeyTPMGate_Check_AboveLimit_RejectAndNoReservation(t *testing.T) {
	limiter := &tpmFakeLimiter{allowResult: &engine.RateLimitResult{Allowed: false, Current: 1050, Limit: 1000, Remaining: 0}}
	g := NewUpstreamKeyTPMGate(limiter)
	plan := model.AttemptPlan{KeyID: "key-3", TPMLimit: 1000}
	rc := &model.RequestContext{EstimatedTotal: 50}

	err := g.Check(context.Background(), plan, rc)
	if err == nil {
		t.Fatal("expected ErrUpstreamKeyTPMExceeded, got nil")
	}
	if !errors.Is(err, ErrUpstreamKeyTPMExceeded) {
		t.Fatalf("expected ErrUpstreamKeyTPMExceeded, got %v", err)
	}
	if len(rc.RateLimitReservations) != 0 {
		t.Errorf("rejected request must not write reservations, got %d", len(rc.RateLimitReservations))
	}
}

// 路径 4:limiter Redis error → 按 fail-open 放行(per docs §4.3)
func TestUpstreamKeyTPMGate_Check_LimiterError_FailsOpen(t *testing.T) {
	limiter := &tpmFakeLimiter{allowErr: errors.New("redis down")}
	g := NewUpstreamKeyTPMGate(limiter)
	plan := model.AttemptPlan{KeyID: "key-4", TPMLimit: 1000}
	rc := &model.RequestContext{EstimatedTotal: 50}

	err := g.Check(context.Background(), plan, rc)
	if err != nil {
		t.Fatalf("limiter error must fail-open (pass), got err=%v", err)
	}
	// Reservation should NOT be recorded on fail-open path (we don't know the actual
	// consumption state, so don't pretend to reserve).
	if len(rc.RateLimitReservations) != 0 {
		t.Errorf("fail-open must not write reservations, got %d", len(rc.RateLimitReservations))
	}
}

// 路径 5:rc.EstimatedTotal == 0 → fallback to defaultTPMEstimate=500
func TestUpstreamKeyTPMGate_Check_DefaultEstimateWhenRCMissing(t *testing.T) {
	limiter := &tpmFakeLimiter{allowResult: &engine.RateLimitResult{Allowed: true, Current: 500, Limit: 10000, Remaining: 9500}}
	g := NewUpstreamKeyTPMGate(limiter)
	plan := model.AttemptPlan{KeyID: "key-5", TPMLimit: 10000}
	rc := &model.RequestContext{EstimatedTotal: 0}

	if err := g.Check(context.Background(), plan, rc); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if limiter.lastN != defaultTPMEstimate {
		t.Fatalf("expected fallback to defaultTPMEstimate=%d, got n=%d", defaultTPMEstimate, limiter.lastN)
	}
}

// 路径 6:rc == nil → 应当也走 default estimate 且不 panic
func TestUpstreamKeyTPMGate_Check_NilRC_NoPanic(t *testing.T) {
	limiter := &tpmFakeLimiter{allowResult: &engine.RateLimitResult{Allowed: true}}
	g := NewUpstreamKeyTPMGate(limiter)
	plan := model.AttemptPlan{KeyID: "key-6", TPMLimit: 1000}

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("nil rc must not panic, got %v", r)
		}
	}()
	if err := g.Check(context.Background(), plan, nil); err != nil {
		t.Fatalf("nil rc with allowed limiter result should pass, got %v", err)
	}
}
