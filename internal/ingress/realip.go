package ingress

import (
	"net"
	"strings"
	"sync/atomic"
)

type trustedProxyRuntime struct {
	nets []*net.IPNet
}

var trustedProxyStore atomic.Pointer[trustedProxyRuntime]

// SetTrustedProxies updates the package-level trusted proxy list used by all
// inbound decoders when resolving rc.ClientIP.
func SetTrustedProxies(cidrs []string) {
	nets := ParseTrustedProxies(cidrs)
	if len(nets) == 0 {
		trustedProxyStore.Store(&trustedProxyRuntime{})
		return
	}
	out := make([]*net.IPNet, len(nets))
	copy(out, nets)
	trustedProxyStore.Store(&trustedProxyRuntime{nets: out})
}

func currentTrustedProxies() []*net.IPNet {
	rt := trustedProxyStore.Load()
	if rt == nil || len(rt.nets) == 0 {
		return nil
	}
	return rt.nets
}

// RealIP extracts the client's real IP address from the request.
// Walks X-Forwarded-For right-to-left, returns the first IP not in trustedProxies.
// If no trusted proxies configured, returns RemoteAddr directly.
// Design ref: 网关功能清单 #10 — trusted proxy 真实 IP 解析
func RealIP(remoteAddr string, xForwardedFor string, trustedProxies []*net.IPNet) string {
	remoteIP := extractIP(remoteAddr)

	if len(trustedProxies) == 0 || xForwardedFor == "" {
		return remoteIP
	}
	if !isTrustedProxy(remoteIP, trustedProxies) {
		return remoteIP
	}

	// Parse X-Forwarded-For: client, proxy1, proxy2
	parts := strings.Split(xForwardedFor, ",")

	// Walk right-to-left (most recent proxy first)
	for i := len(parts) - 1; i >= 0; i-- {
		ip := strings.TrimSpace(parts[i])
		if ip == "" {
			continue
		}

		if net.ParseIP(ip) == nil {
			continue
		}
		if !isTrustedProxy(ip, trustedProxies) {
			return ip // first non-trusted IP = real client IP
		}
	}

	return remoteIP // all IPs in X-Forwarded-For are trusted → use remoteAddr
}

func isTrustedProxy(ip string, trustedProxies []*net.IPNet) bool {
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return false
	}
	for _, cidr := range trustedProxies {
		if cidr.Contains(parsed) {
			return true
		}
	}
	return false
}

// extractIP strips port from "ip:port" format.
func extractIP(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr // already just an IP
	}
	return host
}

// ParseTrustedProxies parses CIDR strings into net.IPNet.
func ParseTrustedProxies(cidrs []string) []*net.IPNet {
	var nets []*net.IPNet
	for _, cidr := range cidrs {
		// Support plain IP (add /32 or /128)
		if !strings.Contains(cidr, "/") {
			if strings.Contains(cidr, ":") {
				cidr += "/128"
			} else {
				cidr += "/32"
			}
		}
		_, ipNet, err := net.ParseCIDR(cidr)
		if err == nil {
			nets = append(nets, ipNet)
		}
	}
	return nets
}
