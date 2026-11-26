package auth

import (
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/tokenplatform/gateway/internal/model"
)

// IPBlocklistChecker rejects requests from blocked IPs/CIDRs.
// Reads from SecurityPolicy.BlockedIPs, updated via Pub/Sub.
// Runs before KeyValidator — no identity needed.
// Design ref: 网关核心关注点 五-4 — 异常 IP 封禁
type IPBlocklistChecker struct {
	mu       sync.RWMutex
	blocked  []*net.IPNet // parsed CIDR blocks
	blockedSet map[string]bool // exact IP match
}

func NewIPBlocklistChecker() *IPBlocklistChecker {
	return &IPBlocklistChecker{
		blockedSet: make(map[string]bool),
	}
}

func (c *IPBlocklistChecker) Name() string { return "ip_blocklist" }

// UpdateBlocklist refreshes the blocked IP list. Thread-safe.
// Called by ConfigSubscriber when SecurityPolicy is updated.
func (c *IPBlocklistChecker) UpdateBlocklist(ips []string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.blocked = nil
	c.blockedSet = make(map[string]bool)

	for _, entry := range ips {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		// Try as CIDR
		if strings.Contains(entry, "/") {
			_, ipNet, err := net.ParseCIDR(entry)
			if err == nil {
				c.blocked = append(c.blocked, ipNet)
				continue
			}
		}
		// Exact IP
		c.blockedSet[entry] = true
	}
}

func (c *IPBlocklistChecker) Check(r *http.Request, rc *model.RequestContext) error {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if len(c.blocked) == 0 && len(c.blockedSet) == 0 {
		return nil // no blocklist configured
	}

	// Get client IP (use ClientIP if set by RealIP, fallback to RemoteAddr)
	clientIP := rc.ClientIP
	if clientIP == "" {
		clientIP = extractIPFromAddr(r.RemoteAddr)
	}
	if clientIP == "" {
		return nil
	}

	// Exact match
	if c.blockedSet[clientIP] {
		return &model.APIError{
			HTTPStatus: http.StatusForbidden,
			Type:       "auth_error",
			Code:       "ip_blocked",
			Message:    "Access denied",
		}
	}

	// CIDR match
	ip := net.ParseIP(clientIP)
	if ip == nil {
		return nil
	}
	for _, cidr := range c.blocked {
		if cidr.Contains(ip) {
			return &model.APIError{
				HTTPStatus: http.StatusForbidden,
				Type:       "auth_error",
				Code:       "ip_blocked",
				Message:    "Access denied",
			}
		}
	}

	return nil
}

func extractIPFromAddr(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return host
}
