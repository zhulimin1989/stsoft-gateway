package auth

import (
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Design ref: 测试用例 2.5.1 白名单为空（不限制）
func TestIPWhitelist_EmptyList(t *testing.T) {
	c := NewIPWhitelistChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{IPWhitelist: []string{}}

	req := httptest.NewRequest("POST", "/", nil)
	req.RemoteAddr = "192.168.1.1:12345"

	err := c.Check(req, rc)
	if err != nil {
		t.Errorf("expected nil for empty whitelist, got: %v", err)
	}
}

// Design ref: 测试用例 2.5.2 IP 在白名单中
func TestIPWhitelist_ExactMatch(t *testing.T) {
	c := NewIPWhitelistChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{IPWhitelist: []string{"10.0.0.1"}}
	rc.ClientIP = "10.0.0.1"

	req := httptest.NewRequest("POST", "/", nil)
	req.RemoteAddr = "10.0.0.1:12345"

	err := c.Check(req, rc)
	if err != nil {
		t.Errorf("expected nil for matching IP, got: %v", err)
	}
}

// Design ref: 测试用例 2.5.3 CIDR 匹配
func TestIPWhitelist_CIDRMatch(t *testing.T) {
	c := NewIPWhitelistChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{IPWhitelist: []string{"10.0.0.0/24"}}
	rc.ClientIP = "10.0.0.99"

	req := httptest.NewRequest("POST", "/", nil)
	req.RemoteAddr = "10.0.0.99:12345"

	err := c.Check(req, rc)
	if err != nil {
		t.Errorf("expected nil for CIDR match, got: %v", err)
	}
}

// Design ref: 测试用例 2.5.4 IP 不在白名单
func TestIPWhitelist_NotInList(t *testing.T) {
	c := NewIPWhitelistChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{IPWhitelist: []string{"10.0.0.1"}}
	rc.ClientIP = "192.168.1.1"

	req := httptest.NewRequest("POST", "/", nil)
	req.RemoteAddr = "192.168.1.1:12345"

	err := c.Check(req, rc)
	if err != model.ErrIPNotAllowed {
		t.Errorf("expected ErrIPNotAllowed, got: %v", err)
	}
}

// Design ref: 测试用例 2.5.5 CIDR 不匹配
func TestIPWhitelist_CIDRNoMatch(t *testing.T) {
	c := NewIPWhitelistChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{IPWhitelist: []string{"10.0.0.0/24"}}
	rc.ClientIP = "10.0.1.1"

	req := httptest.NewRequest("POST", "/", nil)
	req.RemoteAddr = "10.0.1.1:12345"

	err := c.Check(req, rc)
	if err != model.ErrIPNotAllowed {
		t.Errorf("expected ErrIPNotAllowed, got: %v", err)
	}
}

// After the fix: auth reads rc.ClientIP (set by ingress decoder, not from XFF here).
func TestIPWhitelist_ClientIPPreSet(t *testing.T) {
	c := NewIPWhitelistChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{IPWhitelist: []string{"203.0.113.50"}}
	rc.ClientIP = "203.0.113.50" // ingress decoder resolved the real client IP

	req := httptest.NewRequest("POST", "/", nil)
	req.RemoteAddr = "10.0.0.1:12345" // proxy IP

	err := c.Check(req, rc)
	if err != nil {
		t.Errorf("expected nil for whitelisted ClientIP, got: %v", err)
	}
}

// Security: XFF spoofing must NOT bypass IP whitelist.
func TestIPWhitelist_CannotBypassViaXFFSpoof(t *testing.T) {
	c := NewIPWhitelistChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{IPWhitelist: []string{"203.0.113.50"}}
	rc.ClientIP = "10.99.99.99" // attacker's real IP (not whitelisted)

	req := httptest.NewRequest("POST", "/", nil)
	req.RemoteAddr = "10.99.99.99:1234"
	req.Header.Set("X-Forwarded-For", "203.0.113.50") // attacker spoofs whitelisted IP

	err := c.Check(req, rc)
	if err != model.ErrIPNotAllowed {
		t.Errorf("expected ErrIPNotAllowed (XFF spoof must not bypass whitelist), got: %v", err)
	}
}

// TestIPWhitelist_RemoteAddrFallback tests the fallback when rc.ClientIP is empty.
// This happens when the ingress decoder did not set ClientIP (e.g., in tests).
func TestIPWhitelist_RemoteAddrFallback(t *testing.T) {
	c := NewIPWhitelistChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{IPWhitelist: []string{"192.168.1.100"}}
	// rc.ClientIP is NOT set (empty string) — should fall back to r.RemoteAddr

	req := httptest.NewRequest("POST", "/", nil)
	req.RemoteAddr = "192.168.1.100:54321"

	err := c.Check(req, rc)
	if err != nil {
		t.Errorf("expected nil for matching RemoteAddr fallback, got: %v", err)
	}
}

// TestIPWhitelist_RemoteAddrFallback_Mismatch tests fallback rejection.
func TestIPWhitelist_RemoteAddrFallback_Mismatch(t *testing.T) {
	c := NewIPWhitelistChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{IPWhitelist: []string{"10.0.0.1"}}
	// rc.ClientIP not set (empty)

	req := httptest.NewRequest("POST", "/", nil)
	req.RemoteAddr = "192.168.1.100:54321" // different IP

	err := c.Check(req, rc)
	if err != model.ErrIPNotAllowed {
		t.Errorf("expected ErrIPNotAllowed, got: %v", err)
	}
}

// TestIPWhitelist_InvalidRemoteAddr tests malformed RemoteAddr.
// SplitHostPort will fail, so clientIP = r.RemoteAddr as-is.
func TestIPWhitelist_InvalidRemoteAddr(t *testing.T) {
	c := NewIPWhitelistChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{IPWhitelist: []string{"192.168.1.1"}}

	req := httptest.NewRequest("POST", "/", nil)
	req.RemoteAddr = "invalid-addr-no-port"

	err := c.Check(req, rc)
	if err != model.ErrIPNotAllowed {
		t.Errorf("expected ErrIPNotAllowed for unparseable IP, got: %v", err)
	}
}

// TestIPWhitelist_ClientIPPriority verifies that rc.ClientIP takes precedence over RemoteAddr.
// This is the key security property: ingress decoder sets the true client IP,
// which is used regardless of what RemoteAddr shows.
func TestIPWhitelist_ClientIPPriority(t *testing.T) {
	c := NewIPWhitelistChecker()
	rc := model.NewRequestContext(60000)
	rc.Meta = &model.KeyMeta{IPWhitelist: []string{"203.0.113.50"}}
	rc.ClientIP = "203.0.113.50" // true client IP (from RealIP/ingress decoder)

	req := httptest.NewRequest("POST", "/", nil)
	req.RemoteAddr = "10.0.0.1:12345" // proxy/intermediary IP (should be ignored)

	err := c.Check(req, rc)
	if err != nil {
		t.Errorf("expected nil when rc.ClientIP is in whitelist (RemoteAddr irrelevant), got: %v", err)
	}
}
