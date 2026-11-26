package upstream

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// DNSCache caches hostname → []net.IP for use in Dialer.DialContext.
// Reduces DNS lookup latency on each new connection establishment (cold
// start, new provider rotation, idle-pool eviction). Once a HTTP/2 conn is
// established, the connection is reused — so the cache pays off mostly
// during the warm-up burst and after long idle periods, not steady state.
//
// Behaviour:
//   - Positive entries expire after TTL.
//   - Failed lookups cache for NegativeTTL to avoid hammering a broken host.
//   - Multi-A records are returned round-robin so a cached entry still spreads
//     load across upstream IPs (don't pin to one IP for the whole TTL).
//   - DialContext bypasses the cache for IP-literal addresses.
//
// Concurrency: refresh under a write lock; concurrent misses for the same
// host may issue multiple lookups (last writer wins). We do NOT use
// singleflight because (a) DNS results are idempotent so duplicates are
// cheap, (b) singleflight adds latency on miss when the leader is slow,
// and (c) miss bursts only happen on cold start / rare refresh.
type DNSCache struct {
	ttl         time.Duration
	negativeTTL time.Duration
	lookup      func(ctx context.Context, host string) ([]net.IP, error)
	now         func() time.Time
	mu          sync.RWMutex
	entries     map[string]*dnsEntry
}

type dnsEntry struct {
	ips       []net.IP
	err       error
	expiresAt time.Time
	nextIdx   atomic.Uint32
}

// NewDNSCache builds a cache with the given positive/negative TTL.
// Production callers use the default resolver-backed lookup; tests inject
// a fake via the exported `lookup` field hook in dns_cache_test.go.
func NewDNSCache(ttl, negativeTTL time.Duration) *DNSCache {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	if negativeTTL <= 0 {
		negativeTTL = 5 * time.Second
	}
	return &DNSCache{
		ttl:         ttl,
		negativeTTL: negativeTTL,
		lookup:      defaultDNSLookup,
		now:         time.Now,
		entries:     make(map[string]*dnsEntry),
	}
}

func defaultDNSLookup(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("dns: no IP for %s", host)
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		ips = append(ips, a.IP)
	}
	return ips, nil
}

// Resolve returns one IP for the host, picking round-robin across multiple
// A records on cache hits. Cached entries are reused until TTL; failures
// cache for NegativeTTL. Errors are returned alongside the cached state.
func (c *DNSCache) Resolve(ctx context.Context, host string) (net.IP, error) {
	c.mu.RLock()
	entry, ok := c.entries[host]
	c.mu.RUnlock()
	now := c.now()
	if ok && now.Before(entry.expiresAt) {
		return entry.pick(), entry.err
	}

	ips, err := c.lookup(ctx, host)
	e := &dnsEntry{ips: ips, err: err}
	if err == nil {
		e.expiresAt = now.Add(c.ttl)
	} else {
		e.expiresAt = now.Add(c.negativeTTL)
	}
	c.mu.Lock()
	c.entries[host] = e
	c.mu.Unlock()
	return e.pick(), err
}

func (e *dnsEntry) pick() net.IP {
	if e == nil || len(e.ips) == 0 {
		return nil
	}
	if len(e.ips) == 1 {
		return e.ips[0]
	}
	idx := e.nextIdx.Add(1) - 1
	return e.ips[int(idx)%len(e.ips)]
}

// ResolveAll returns the full ordered candidate list for the host (IPv4
// first) instead of the single IP that Resolve picks. Same cache / TTL /
// negative-cache semantics as Resolve. DialContext uses this so it can fall
// back to the next candidate when a dial fails — e.g. an unreachable AAAA on
// a pod with no IPv6 egress.
func (c *DNSCache) ResolveAll(ctx context.Context, host string) ([]net.IP, error) {
	c.mu.RLock()
	entry, ok := c.entries[host]
	c.mu.RUnlock()
	now := c.now()
	if ok && now.Before(entry.expiresAt) {
		return entry.ordered(), entry.err
	}

	ips, err := c.lookup(ctx, host)
	e := &dnsEntry{ips: ips, err: err}
	if err == nil {
		e.expiresAt = now.Add(c.ttl)
	} else {
		e.expiresAt = now.Add(c.negativeTTL)
	}
	c.mu.Lock()
	c.entries[host] = e
	c.mu.Unlock()
	return e.ordered(), err
}

// ordered returns the cached IPs as [IPv4..., IPv6...], rotating within each
// family by nextIdx so multi-record hosts still spread load (preserving
// pick()'s round-robin behaviour). IPv4 is placed first deliberately: on a
// v4-only egress (common in EKS clusters without IPv6 routing) the reachable
// family becomes the primary and v6 only a fallback, instead of the old
// behaviour of pinning to a single — possibly unreachable — address.
func (e *dnsEntry) ordered() []net.IP {
	if e == nil || len(e.ips) == 0 {
		return nil
	}
	var v4, v6 []net.IP
	for _, ip := range e.ips {
		if ip.To4() != nil {
			v4 = append(v4, ip)
		} else {
			v6 = append(v6, ip)
		}
	}
	idx := int(e.nextIdx.Add(1) - 1)
	out := make([]net.IP, 0, len(e.ips))
	out = append(out, rotateIPs(v4, idx)...)
	out = append(out, rotateIPs(v6, idx)...)
	return out
}

// rotateIPs returns ips rotated left by `by` (mod len) for round-robin load
// spread across multiple records of the same family.
func rotateIPs(ips []net.IP, by int) []net.IP {
	n := len(ips)
	if n <= 1 {
		return ips
	}
	by = ((by % n) + n) % n
	return append(append([]net.IP{}, ips[by:]...), ips[:by]...)
}

// DialContext wraps a Dialer so hostnames go through the cache before the
// underlying TCP dial. IPv4/IPv6 literals bypass the cache entirely; lookup
// failures fall back to the system resolver via the raw addr so the failure
// surface stays consistent with a vanilla net.Dialer.
func (c *DNSCache) DialContext(d *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return d.DialContext(ctx, network, addr)
		}
		if ip := net.ParseIP(host); ip != nil {
			return d.DialContext(ctx, network, addr)
		}
		ips, rerr := c.ResolveAll(ctx, host)
		if rerr != nil || len(ips) == 0 {
			return d.DialContext(ctx, network, addr)
		}
		// Try candidates in order (IPv4 first). Handing net.Dialer a single
		// resolved IP literal disables its built-in dual-stack Happy-Eyeballs
		// fallback, so the old single-pick path hard-failed ~half the dials
		// on an unreachable AAAA when the host published both A and AAAA but
		// the pod had no IPv6 egress. Iterating here restores that fallback
		// generically (any unreachable candidate, not just v6).
		var lastErr error
		for _, ip := range ips {
			if ctx.Err() != nil {
				if lastErr == nil {
					lastErr = ctx.Err()
				}
				break
			}
			conn, derr := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if derr == nil {
				return conn, nil
			}
			lastErr = derr
		}
		if lastErr == nil {
			lastErr = fmt.Errorf("dns: all %d candidate IP(s) failed for %s", len(ips), host)
		}
		return nil, lastErr
	}
}

// DNSEntrySnapshot is a debug view of one cached entry. Used by admin
// diagnostics endpoints; not on the hot path.
type DNSEntrySnapshot struct {
	IPs       []string
	Err       string
	ExpiresAt time.Time
}

// Snapshot returns a copy of the cache contents for admin/debug endpoints.
func (c *DNSCache) Snapshot() map[string]DNSEntrySnapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make(map[string]DNSEntrySnapshot, len(c.entries))
	for host, e := range c.entries {
		ips := make([]string, len(e.ips))
		for i, ip := range e.ips {
			ips[i] = ip.String()
		}
		errStr := ""
		if e.err != nil {
			errStr = e.err.Error()
		}
		out[host] = DNSEntrySnapshot{IPs: ips, Err: errStr, ExpiresAt: e.expiresAt}
	}
	return out
}
