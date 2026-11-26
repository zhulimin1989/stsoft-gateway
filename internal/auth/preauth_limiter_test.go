package auth

import (
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

func TestPreAuthIPLimiter_Allowed(t *testing.T) {
	c := NewPreAuthIPLimiter(&mockRateLimiter{allowed: true}, 60)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "1.2.3.4"
	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Errorf("expected nil, got %v", err)
	}
}

func TestPreAuthIPLimiter_Exceeded(t *testing.T) {
	c := NewPreAuthIPLimiter(&mockRateLimiter{allowed: false}, 60)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "1.2.3.4"
	err := c.Check(httptest.NewRequest("POST", "/", nil), rc)
	if err == nil {
		t.Error("expected error when rate limited")
	}
	apiErr, ok := err.(*model.APIError)
	if !ok || apiErr.HTTPStatus != 429 {
		t.Errorf("expected 429 APIError, got %v", err)
	}
}

func TestPreAuthIPLimiter_ZeroLimit_NoCheck(t *testing.T) {
	c := NewPreAuthIPLimiter(&mockRateLimiter{allowed: false}, 0)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "1.2.3.4"
	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Errorf("expected nil when limit=0, got %v", err)
	}
}

func TestPreAuthIPLimiter_EmptyIP_Skip(t *testing.T) {
	c := NewPreAuthIPLimiter(&mockRateLimiter{allowed: false}, 60)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = ""
	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Errorf("expected nil for empty IP, got %v", err)
	}
}

func TestPreAuthIPLimiter_RedisError_FailOpen(t *testing.T) {
	c := NewPreAuthIPLimiter(&mockRateLimiter{err: errRedisDown}, 60)
	rc := model.NewRequestContext(60000)
	rc.ClientIP = "1.2.3.4"
	if err := c.Check(httptest.NewRequest("POST", "/", nil), rc); err != nil {
		t.Errorf("expected fail-open, got %v", err)
	}
}

func TestPreAuthIPLimiter_Name(t *testing.T) {
	if NewPreAuthIPLimiter(nil, 60).Name() != "preauth_ip_limiter" {
		t.Error("wrong name")
	}
}
