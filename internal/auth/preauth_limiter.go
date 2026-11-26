package auth

import (
	"net/http"
	"sync/atomic"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/model"
)

// PreAuthIPLimiter rate-limits requests by source IP before any key validation.
// Prevents unauthenticated high-frequency key scanning. Fail-open on Redis errors.
//
// The per-IP limit is runtime-mutable via SetLimit so platform_update
// Pub/Sub can shift the threshold without a gateway restart. The
// rate limiter's window is owned by the engine.RateLimiter
// implementation — see LocalTokenBucketLimiter.SetWindowMs for that
// half of the runtime config.
type PreAuthIPLimiter struct {
	limiter engine.RateLimiter
	// limit is the per-IP cap stored atomically so hot-path readers
	// stay lock-free under concurrent SetLimit calls. 0 disables the
	// check entirely (legitimate operator choice).
	limit atomic.Int64
}

// NewPreAuthIPLimiter creates an IP rate limiter. limit=0 disables it.
func NewPreAuthIPLimiter(limiter engine.RateLimiter, limit int) *PreAuthIPLimiter {
	p := &PreAuthIPLimiter{limiter: limiter}
	p.limit.Store(int64(limit))
	return p
}

// SetLimit atomically updates the per-IP request cap. 0 disables. Safe
// for concurrent calls from a config-reload goroutine.
func (c *PreAuthIPLimiter) SetLimit(limit int) {
	if limit < 0 {
		limit = 0
	}
	c.limit.Store(int64(limit))
}

func (c *PreAuthIPLimiter) Name() string { return "preauth_ip_limiter" }

func (c *PreAuthIPLimiter) Check(r *http.Request, rc *model.RequestContext) error {
	limit := int(c.limit.Load())
	if limit <= 0 || c.limiter == nil {
		return nil
	}
	ip := rc.ClientIP
	if ip == "" {
		return nil
	}
	key := "gw2:abuse:ip_rpm:" + ip
	result, err := c.limiter.Allow(r.Context(), key, limit)
	if err != nil {
		return nil // fail-open
	}
	if !result.Allowed {
		return &model.APIError{
			HTTPStatus: 429,
			Type:       "rate_limit_error",
			Code:       "ip_rate_limited",
			Message:    "Too many requests from this IP address",
		}
	}
	return nil
}
