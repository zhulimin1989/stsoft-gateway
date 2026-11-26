package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// Test-Audit-Findings #17: pre-auth IP blocklist had only skipped TODOs.
// This is a security-sensitive surface — regressions in deny logic, CIDR
// parsing, RemoteAddr fallback, or X-Forwarded-For handling could silently
// ship.

func newReqWithIP(rc *model.RequestContext, remoteAddr string, xff string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.RemoteAddr = remoteAddr
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	return req
}

func TestIPBlocklist_NoEntries_PassesThrough(t *testing.T) {
	c := NewIPBlocklistChecker()
	rc := &model.RequestContext{ClientIP: "1.2.3.4"}
	if err := c.Check(newReqWithIP(rc, "1.2.3.4:5555", ""), rc); err != nil {
		t.Fatalf("empty blocklist must pass through, got %v", err)
	}
}

func TestIPBlocklist_ExactIPRejected(t *testing.T) {
	c := NewIPBlocklistChecker()
	c.UpdateBlocklist([]string{"10.0.0.5", "1.2.3.4"})
	rc := &model.RequestContext{ClientIP: "1.2.3.4"}
	err := c.Check(newReqWithIP(rc, "1.2.3.4:5555", ""), rc)
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError on blocked IP, got %T %v", err, err)
	}
	if apiErr.HTTPStatus != http.StatusForbidden || apiErr.Code != "ip_blocked" {
		t.Fatalf("unexpected APIError shape: %+v", apiErr)
	}
}

func TestIPBlocklist_CIDRRangeBlocked(t *testing.T) {
	c := NewIPBlocklistChecker()
	c.UpdateBlocklist([]string{"192.168.1.0/24"})
	cases := []struct {
		ip      string
		blocked bool
	}{
		{"192.168.1.10", true},
		{"192.168.1.250", true},
		{"192.168.2.1", false},
		{"10.0.0.1", false},
	}
	for _, tc := range cases {
		rc := &model.RequestContext{ClientIP: tc.ip}
		err := c.Check(newReqWithIP(rc, tc.ip+":80", ""), rc)
		if tc.blocked && err == nil {
			t.Fatalf("ip %s in CIDR 192.168.1.0/24 must be blocked", tc.ip)
		}
		if !tc.blocked && err != nil {
			t.Fatalf("ip %s OUTSIDE blocked CIDR must pass, got %v", tc.ip, err)
		}
	}
}

func TestIPBlocklist_UpdateBlocklist_RebuildsFromScratch(t *testing.T) {
	c := NewIPBlocklistChecker()
	c.UpdateBlocklist([]string{"1.1.1.1"})
	// Replace with a different set; previous entry must NO LONGER block.
	c.UpdateBlocklist([]string{"2.2.2.2"})
	rc := &model.RequestContext{ClientIP: "1.1.1.1"}
	if err := c.Check(newReqWithIP(rc, "1.1.1.1:80", ""), rc); err != nil {
		t.Fatalf("update should have cleared 1.1.1.1 from blocklist, got %v", err)
	}
	rc = &model.RequestContext{ClientIP: "2.2.2.2"}
	if err := c.Check(newReqWithIP(rc, "2.2.2.2:80", ""), rc); err == nil {
		t.Fatal("2.2.2.2 should be blocked after update")
	}
}

func TestIPBlocklist_UpdateBlocklist_SkipsEmptyAndInvalidCIDR(t *testing.T) {
	c := NewIPBlocklistChecker()
	// Whitespace-only / empty / invalid CIDR (port suffix isn't a CIDR) —
	// must not panic, must not register.
	c.UpdateBlocklist([]string{"", "   ", "not-an-ip/garbage", "10.0.0.0/8"})
	rc := &model.RequestContext{ClientIP: "10.5.5.5"}
	if err := c.Check(newReqWithIP(rc, "10.5.5.5:80", ""), rc); err == nil {
		t.Fatal("10.0.0.0/8 should block 10.5.5.5 (valid entry survived noise)")
	}
}

func TestIPBlocklist_RemoteAddrFallback_WhenClientIPEmpty(t *testing.T) {
	// rc.ClientIP is the canonical source (set by RealIP middleware). When
	// it's empty (e.g., never ran), the checker MUST fall back to
	// r.RemoteAddr instead of silently passing the request through.
	c := NewIPBlocklistChecker()
	c.UpdateBlocklist([]string{"203.0.113.5"})
	rc := &model.RequestContext{} // ClientIP empty
	if err := c.Check(newReqWithIP(rc, "203.0.113.5:54321", ""), rc); err == nil {
		t.Fatal("blocked IP from RemoteAddr fallback must reject")
	}
}

// X-Forwarded-For must NOT bypass the blocklist. The checker reads from
// rc.ClientIP, which is set by the gateway's own RealIP layer per the
// configured trusted-proxy policy — NOT by reading XFF here. A request
// from a non-trusted source spoofing XFF: 1.1.1.1 should still match
// against its actual RemoteAddr (or whatever ClientIP resolution
// concluded), not the spoofed header.
func TestIPBlocklist_XFFCannotBypass(t *testing.T) {
	c := NewIPBlocklistChecker()
	c.UpdateBlocklist([]string{"203.0.113.5"})
	// rc.ClientIP set by RealIP to the actual blocked source. XFF lies
	// about being 1.1.1.1 (a non-blocked address); the blocker must still
	// fire because it reads rc.ClientIP, not the header.
	rc := &model.RequestContext{ClientIP: "203.0.113.5"}
	err := c.Check(newReqWithIP(rc, "203.0.113.5:54321", "1.1.1.1"), rc)
	if err == nil {
		t.Fatal("X-Forwarded-For must not bypass the blocklist when ClientIP is the real blocked address")
	}
}
