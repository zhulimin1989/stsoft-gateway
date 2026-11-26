package auth

import (
	"context"

	"github.com/tokenplatform/gateway/internal/engine"
)

// mockRateLimiter implements engine.RateLimiter for tests in this package.
// Was previously defined inline in rpm_checker_test.go; moved here after
// the standalone RPM/TPM checkers were retired 2026-05-26 so the surviving
// preauth_limiter_test.go can still share the same fake limiter shape.
type mockRateLimiter struct {
	allowed bool
	err     error
}

func (m *mockRateLimiter) Allow(_ context.Context, _ string, _ int) (*engine.RateLimitResult, error) {
	if m.err != nil {
		return nil, m.err
	}
	return &engine.RateLimitResult{Allowed: m.allowed, Limit: 100, Remaining: 50}, nil
}

func (m *mockRateLimiter) AllowN(_ context.Context, _ string, _ int, _ int) (*engine.RateLimitResult, error) {
	if m.err != nil {
		return nil, m.err
	}
	return &engine.RateLimitResult{Allowed: m.allowed, Limit: 100, Remaining: 50}, nil
}

// errRedisDown / simpleErr are shared test fixtures for "Redis returns
// an error" code paths. Same source as mockRateLimiter — extracted from
// the deleted rpm_checker_test.go so preauth_limiter_test.go still has
// the symbol available.
var errRedisDown = simpleErr("redis down")

type simpleErr string

func (e simpleErr) Error() string { return string(e) }
