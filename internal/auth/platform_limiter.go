package auth

import (
	"net/http"
	"sync/atomic"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

// engine + model imports stay live via the PlatformLimiter struct fields and
// Check() signature respectively. log/slog dropped because Check is currently
// a noop — restore the import when re-enabling the commented body below.

// PlatformLimiter enforces platform-wide QPS and concurrency limits.
// Runs before KeyValidator — no identity needed, protects the entire gateway.
type PlatformLimiter struct {
	rateLimiter   engine.RateLimiter
	ccLimiter     engine.ConcurrencyLimiter
	rpmFailClosed bool
	rt            atomic.Pointer[platformLimiterRuntime]
}

type platformLimiterRuntime struct {
	rpmLimit int
	ccLimit  int
}

// NewPlatformLimiter creates a platform limiter with fail-open Redis error handling.
func NewPlatformLimiter(rateLimiter engine.RateLimiter, ccLimiter engine.ConcurrencyLimiter, rpmLimit, ccLimit int) *PlatformLimiter {
	return NewPlatformLimiterWithOptions(rateLimiter, ccLimiter, rpmLimit, ccLimit, false)
}

// NewPlatformLimiterWithOptions creates a platform limiter with configurable fail policy.
// rpmFailClosed=true: Redis errors on RPM check reject (fail-closed).
func NewPlatformLimiterWithOptions(rateLimiter engine.RateLimiter, ccLimiter engine.ConcurrencyLimiter, rpmLimit, ccLimit int, rpmFailClosed bool) *PlatformLimiter {
	p := &PlatformLimiter{
		rateLimiter:   rateLimiter,
		ccLimiter:     ccLimiter,
		rpmFailClosed: rpmFailClosed,
	}
	p.rt.Store(&platformLimiterRuntime{rpmLimit: rpmLimit, ccLimit: ccLimit})
	return p
}

func (p *PlatformLimiter) Name() string { return "platform_limiter" }

func (p *PlatformLimiter) runtime() *platformLimiterRuntime {
	if p == nil {
		return &platformLimiterRuntime{}
	}
	if rt := p.rt.Load(); rt != nil {
		return rt
	}
	return &platformLimiterRuntime{}
}

func (p *PlatformLimiter) SetLimits(rpmLimit, ccLimit int) {
	p.rt.Store(&platformLimiterRuntime{rpmLimit: rpmLimit, ccLimit: ccLimit})
}

func (p *PlatformLimiter) Check(r *http.Request, rc *model.RequestContext) error {
	// 2026-05-25: platform-level RPM + CC checks disabled in code.
	//
	// Rationale: the cluster-wide counter (gw2:rl:platform:global:rpm:1m:global
	// / gw2:cc:platform:global:cc:count) was a single 10k/min and 500-CC
	// total闸门 shared across ALL gateway pods. Once any combination of pods
	// pushed the total past those defaults, every NEW request — including
	// fresh sessions like the claude CLI hitting an empty key — got rejected
	// at the auth chain with fail_code=rpm_exceeded / concurrency_exceeded.
	// Per-tenant / per-key / per-provider limits (KeyValidator + providerctl)
	// still run and remain the primary throttle. The platform闸门 was
	// belt-and-suspenders that, in practice, was the only safety net hitting
	// the floor.
	//
	// To re-enable later: remove this early return. The Redis Lua script in
	// engine/rate_limiter.go has an unrelated TTL-leak risk under failover
	// (only `if current == 1 then PEXPIRE` — a main switch between INCR and
	// PEXPIRE strands the key without TTL) that should be fixed first.
	_ = r
	_ = rc
	return nil

	//nolint:govet // dead code intentionally kept for fast re-enable.
	/*
		rt := p.runtime()

		if p.rateLimiter != nil && rt.rpmLimit > 0 {
			result, err := p.rateLimiter.Allow(r.Context(), "gw2:rl:platform:global:rpm:1m:global", rt.rpmLimit)
			if err != nil {
				if p.rpmFailClosed {
					slog.Warn("platform RPM fail-closed, Redis error", "request_id", rc.RequestID, "client_request_id", rc.ClientRequestID, "key_id", rc.KeyID, "error", err)
					return model.ErrLimiterUnavailable
				}
				return nil
			}
			if !result.Allowed {
				slog.Warn("platform RPM exceeded, request rejected",
					"request_id", rc.RequestID,
					"client_request_id", rc.ClientRequestID,
					"current", result.Limit-result.Remaining,
					"limit", result.Limit,
					"remaining", result.Remaining,
					"key", "gw2:rl:platform:global:rpm:1m:global",
				)
				return model.ErrRPMExceeded.WithRetryAfter(60)
			}
		}

		if p.ccLimiter != nil && rt.ccLimit > 0 {
			countKey := "gw2:cc:platform:global:cc:count"
			var err error
			if leaseLimiter, ok := p.ccLimiter.(engine.LeaseConcurrency); ok {
				_, err = leaseLimiter.AcquireWithLease(r.Context(), countKey, rc.RequestID, rt.ccLimit)
				if err == nil {
					engine.StartLeaseHeartbeat(r.Context(), leaseLimiter, countKey, rc.RequestID)
				}
			} else {
				_, err = p.ccLimiter.Acquire(r.Context(), countKey, rt.ccLimit)
			}
			if err != nil {
				return model.ErrConcurrencyExceeded.WithRetryAfter(2)
			}
			rc.ConcurrencyLeases = append(rc.ConcurrencyLeases, model.ConcurrencyLease{
				Scope:    "platform",
				ScopeID:  "global",
				Metric:   "cc",
				CountKey: countKey,
				HolderID: rc.RequestID,
			})
		}

		return nil
	*/
}
