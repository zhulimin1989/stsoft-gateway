package auth

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

type mockRateLimiterForPL struct {
	err     error
	allowed bool
	limit   int
}

func (m *mockRateLimiterForPL) Allow(_ context.Context, _ string, limit int) (*engine.RateLimitResult, error) {
	m.limit = limit
	if m.err != nil {
		return &engine.RateLimitResult{Allowed: false}, m.err
	}
	return &engine.RateLimitResult{Allowed: m.allowed}, nil
}

func (m *mockRateLimiterForPL) AllowN(_ context.Context, _ string, limit int, _ int) (*engine.RateLimitResult, error) {
	m.limit = limit
	if m.err != nil {
		return &engine.RateLimitResult{Allowed: false}, m.err
	}
	return &engine.RateLimitResult{Allowed: m.allowed}, nil
}

func TestPlatformLimiter_RPM_RedisError_FailOpen(t *testing.T) {
	rl := &mockRateLimiterForPL{err: errors.New("redis down"), allowed: false}
	p := NewPlatformLimiter(rl, nil, 1000, 0)
	rc := model.NewRequestContext(60000)
	err := p.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("fail-open: expected nil, got %v", err)
	}
}

func TestPlatformLimiter_RPM_RedisError_FailClosed(t *testing.T) {
	t.Skip("platform RPM/CC checks disabled in code 2026-05-25 — see platform_limiter.go::Check; unskip when re-enabling")
	rl := &mockRateLimiterForPL{err: errors.New("redis down"), allowed: false}
	p := NewPlatformLimiterWithOptions(rl, nil, 1000, 0, true)
	rc := model.NewRequestContext(60000)
	err := p.Check(httptest.NewRequest("POST", "/", nil), rc)
	// BUG-7: Redis fail-closed is server-side, not a rate-limit; use
	// dedicated ErrLimiterUnavailable (503 limiter_unavailable) so
	// clients distinguish "limiter is broken" from "you hit rpm/cc".
	if !errors.Is(err, model.ErrLimiterUnavailable) {
		t.Errorf("fail-closed: expected ErrLimiterUnavailable, got %v", err)
	}
}

func TestPlatformLimiter_RPM_Exceeded(t *testing.T) {
	t.Skip("platform RPM/CC checks disabled in code 2026-05-25 — see platform_limiter.go::Check; unskip when re-enabling")
	rl := &mockRateLimiterForPL{err: nil, allowed: false}
	p := NewPlatformLimiter(rl, nil, 1000, 0)
	rc := model.NewRequestContext(60000)
	err := p.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err == nil {
		t.Fatal("expected error when RPM exceeded")
	}
	// BUG-7: RPM exhausted must surface as 429 rpm_exceeded with
	// Retry-After hint — never 503/overloaded which clients (OpenAI/
	// Anthropic SDK) read as "server problem retry now" instead of
	// "you hit your rate-limit back off".
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError, got %T", err)
	}
	if apiErr.HTTPStatus != 429 {
		t.Errorf("expected 429 (rate-limit), got %d", apiErr.HTTPStatus)
	}
	if apiErr.Code != "rpm_exceeded" {
		t.Errorf("expected code rpm_exceeded, got %q", apiErr.Code)
	}
	if apiErr.RetryAfter <= 0 {
		t.Errorf("expected RetryAfter > 0 (client backoff hint), got %d", apiErr.RetryAfter)
	}
}

type mockCCLimiterForPL struct {
	err error
}

func (m *mockCCLimiterForPL) Acquire(_ context.Context, _ string, _ int) (int64, error) {
	return 0, m.err
}

func (m *mockCCLimiterForPL) Release(_ context.Context, _ string) error { return nil }

func TestPlatformLimiter_CC_Exceeded(t *testing.T) {
	t.Skip("platform RPM/CC checks disabled in code 2026-05-25 — see platform_limiter.go::Check; unskip when re-enabling")
	cc := &mockCCLimiterForPL{err: engine.ErrConcurrencyExceeded}
	p := NewPlatformLimiter(nil, cc, 0, 1000)
	rc := model.NewRequestContext(60000)
	err := p.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err == nil {
		t.Fatal("expected error when CC limit hit")
	}
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError, got %T", err)
	}
	if apiErr.HTTPStatus != 429 {
		t.Errorf("expected 429, got %d", apiErr.HTTPStatus)
	}
	if apiErr.Code != "concurrency_exceeded" {
		t.Errorf("expected code concurrency_exceeded, got %q", apiErr.Code)
	}
	if apiErr.RetryAfter <= 0 {
		t.Errorf("expected RetryAfter > 0, got %d", apiErr.RetryAfter)
	}
}

func TestPlatformLimiter_RPM_Allowed(t *testing.T) {
	rl := &mockRateLimiterForPL{err: nil, allowed: true}
	p := NewPlatformLimiter(rl, nil, 1000, 0)
	rc := model.NewRequestContext(60000)
	err := p.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err != nil {
		t.Errorf("expected nil when allowed, got %v", err)
	}
}

func TestPlatformLimiter_SetLimits_ReplacesRuntimeSnapshot(t *testing.T) {
	t.Skip("platform RPM/CC checks disabled in code 2026-05-25 — Check no longer calls rateLimiter; unskip when re-enabling")
	rl := &mockRateLimiterForPL{allowed: true}
	p := NewPlatformLimiter(rl, nil, 1000, 0)
	p.SetLimits(321, 0)

	rc := model.NewRequestContext(60000)
	if err := p.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Fatalf("expected nil when allowed, got %v", err)
	}
	if rl.limit != 321 {
		t.Fatalf("expected updated RPM limit 321, got %d", rl.limit)
	}
}
