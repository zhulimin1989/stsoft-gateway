package auth

import (
	"net"
	"net/http"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

// IPWhitelistChecker validates the client IP against the key's whitelist.
// Supports single IPs and CIDR notation.
// Design ref: 网关功能.md 二-5 IP 白名单检查
type IPWhitelistChecker struct{}

func NewIPWhitelistChecker() *IPWhitelistChecker { return &IPWhitelistChecker{} }

func (c *IPWhitelistChecker) Name() string { return "ip_whitelist" }

func (c *IPWhitelistChecker) Check(r *http.Request, rc *model.RequestContext) error {
	if rc.Meta == nil {
		return model.ErrInternal
	}

	// Empty whitelist = no restriction
	if len(rc.Meta.IPWhitelist) == 0 {
		return nil
	}

	// Use rc.ClientIP set by the ingress decoder via trusted-proxy-aware RealIP().
	// Never re-parse X-Forwarded-For here — callers can spoof it.
	clientIP := rc.ClientIP
	if clientIP == "" {
		// rc.ClientIP not set (e.g. test without decoder); fall back to RemoteAddr.
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			clientIP = r.RemoteAddr
		} else {
			clientIP = host
		}
	}

	ip := net.ParseIP(clientIP)
	if ip == nil {
		return model.ErrIPNotAllowed
	}

	for _, entry := range rc.Meta.IPWhitelist {
		if strings.Contains(entry, "/") {
			_, cidr, err := net.ParseCIDR(entry)
			if err != nil {
				continue
			}
			if cidr.Contains(ip) {
				return nil
			}
		} else {
			if entry == clientIP {
				return nil
			}
		}
	}

	return model.ErrIPNotAllowed
}
