package upstream

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeNow returns a deterministic clock for cache TTL tests.
type fakeNow struct {
	mu sync.Mutex
	t  time.Time
}

func (f *fakeNow) get() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}

func (f *fakeNow) advance(d time.Duration) {
	f.mu.Lock()
	f.t = f.t.Add(d)
	f.mu.Unlock()
}

func newTestCache(ttl, negTTL time.Duration, lookup func(ctx context.Context, host string) ([]net.IP, error)) (*DNSCache, *fakeNow) {
	clk := &fakeNow{t: time.Unix(1_700_000_000, 0)}
	c := NewDNSCache(ttl, negTTL)
	c.lookup = lookup
	c.now = clk.get
	return c, clk
}

func TestDNSCache_CacheHit_SkipsLookup(t *testing.T) {
	var calls atomic.Int32
	c, _ := newTestCache(30*time.Second, time.Second, func(ctx context.Context, host string) ([]net.IP, error) {
		calls.Add(1)
		return []net.IP{net.ParseIP("1.2.3.4")}, nil
	})

	for i := 0; i < 5; i++ {
		ip, err := c.Resolve(context.Background(), "api.example.com")
		if err != nil || ip.String() != "1.2.3.4" {
			t.Fatalf("call %d: ip=%v err=%v", i, ip, err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("expected 1 lookup, got %d", got)
	}
}

func TestDNSCache_Expiry_TriggersReLookup(t *testing.T) {
	var calls atomic.Int32
	c, clk := newTestCache(30*time.Second, time.Second, func(ctx context.Context, host string) ([]net.IP, error) {
		calls.Add(1)
		return []net.IP{net.ParseIP("1.2.3.4")}, nil
	})

	_, _ = c.Resolve(context.Background(), "api.example.com")
	clk.advance(29 * time.Second)
	_, _ = c.Resolve(context.Background(), "api.example.com")
	if calls.Load() != 1 {
		t.Fatalf("not yet expired, expected 1 lookup, got %d", calls.Load())
	}

	clk.advance(2 * time.Second) // total 31s, past 30s TTL
	_, _ = c.Resolve(context.Background(), "api.example.com")
	if calls.Load() != 2 {
		t.Errorf("expired, expected 2 lookups, got %d", calls.Load())
	}
}

func TestDNSCache_NegativeCache(t *testing.T) {
	var calls atomic.Int32
	want := errors.New("nxdomain")
	c, clk := newTestCache(30*time.Second, 5*time.Second, func(ctx context.Context, host string) ([]net.IP, error) {
		calls.Add(1)
		return nil, want
	})

	for i := 0; i < 3; i++ {
		_, err := c.Resolve(context.Background(), "broken.example.com")
		if !errors.Is(err, want) {
			t.Fatalf("call %d: err=%v", i, err)
		}
	}
	if calls.Load() != 1 {
		t.Errorf("negative cache: expected 1 lookup within TTL, got %d", calls.Load())
	}

	clk.advance(6 * time.Second)
	_, _ = c.Resolve(context.Background(), "broken.example.com")
	if calls.Load() != 2 {
		t.Errorf("negative cache expired: expected 2 lookups, got %d", calls.Load())
	}
}

func TestDNSCache_RoundRobin(t *testing.T) {
	c, _ := newTestCache(30*time.Second, time.Second, func(ctx context.Context, host string) ([]net.IP, error) {
		return []net.IP{
			net.ParseIP("1.1.1.1"),
			net.ParseIP("2.2.2.2"),
			net.ParseIP("3.3.3.3"),
		}, nil
	})

	seen := map[string]int{}
	for i := 0; i < 9; i++ {
		ip, _ := c.Resolve(context.Background(), "multi.example.com")
		seen[ip.String()]++
	}
	if len(seen) != 3 {
		t.Errorf("expected 3 distinct IPs visited, got %v", seen)
	}
	for ip, n := range seen {
		if n != 3 {
			t.Errorf("IP %s visited %d times, expected 3 (round-robin)", ip, n)
		}
	}
}

func TestDNSCache_Concurrent_SameHost(t *testing.T) {
	var calls atomic.Int32
	c, _ := newTestCache(30*time.Second, time.Second, func(ctx context.Context, host string) ([]net.IP, error) {
		calls.Add(1)
		// Simulate small lookup cost so concurrent goroutines race on the miss.
		time.Sleep(2 * time.Millisecond)
		return []net.IP{net.ParseIP("10.0.0.1")}, nil
	})

	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ip, err := c.Resolve(context.Background(), "same.example.com")
			if err != nil || ip.String() != "10.0.0.1" {
				t.Errorf("concurrent resolve: ip=%v err=%v", ip, err)
			}
		}()
	}
	wg.Wait()

	// Concurrent miss may trigger multiple lookups (not singleflight). The
	// guarantee is correctness, not lookup-count minimality. Cap is generous
	// so a flaky machine doesn't fail the test.
	if c := calls.Load(); c < 1 || c > 30 {
		t.Errorf("unexpected lookup count: %d", c)
	}
}

func TestDNSCache_DialContext_BypassesIPLiteral(t *testing.T) {
	var lookupCalled atomic.Bool
	c, _ := newTestCache(30*time.Second, time.Second, func(ctx context.Context, host string) ([]net.IP, error) {
		lookupCalled.Store(true)
		return []net.IP{net.ParseIP("1.2.3.4")}, nil
	})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, _ := listener.Accept()
		if conn != nil {
			conn.Close()
		}
	}()

	dialer := &net.Dialer{Timeout: time.Second}
	conn, err := c.DialContext(dialer)(context.Background(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("dial IP literal: %v", err)
	}
	conn.Close()
	if lookupCalled.Load() {
		t.Error("IP literal should bypass DNS cache lookup")
	}
}

func TestDNSCache_DialContext_UsesResolvedIP(t *testing.T) {
	// Bind a real local listener; we'll point the cache at it via a fake
	// hostname that resolves to 127.0.0.1.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()

	var lookupCalls atomic.Int32
	c, _ := newTestCache(30*time.Second, time.Second, func(ctx context.Context, host string) ([]net.IP, error) {
		lookupCalls.Add(1)
		return []net.IP{net.ParseIP("127.0.0.1")}, nil
	})

	_, port, _ := net.SplitHostPort(listener.Addr().String())
	dialer := &net.Dialer{Timeout: time.Second}
	dial := c.DialContext(dialer)

	conn, err := dial(context.Background(), "tcp", "fake-host.local:"+port)
	if err != nil {
		t.Fatalf("dial via cache: %v", err)
	}
	conn.Close()
	if lookupCalls.Load() != 1 {
		t.Errorf("expected 1 cache lookup, got %d", lookupCalls.Load())
	}

	// Second dial should reuse the cached IP (no extra lookup).
	conn2, err := dial(context.Background(), "tcp", "fake-host.local:"+port)
	if err != nil {
		t.Fatalf("second dial: %v", err)
	}
	conn2.Close()
	if lookupCalls.Load() != 1 {
		t.Errorf("expected reuse cached IP (still 1 lookup), got %d", lookupCalls.Load())
	}
}

func TestDNSCache_Snapshot(t *testing.T) {
	c, _ := newTestCache(30*time.Second, time.Second, func(ctx context.Context, host string) ([]net.IP, error) {
		if host == "good" {
			return []net.IP{net.ParseIP("1.1.1.1"), net.ParseIP("2.2.2.2")}, nil
		}
		return nil, errors.New("bad")
	})
	_, _ = c.Resolve(context.Background(), "good")
	_, _ = c.Resolve(context.Background(), "bad")

	snap := c.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("expected 2 entries, got %d: %+v", len(snap), snap)
	}
	if snap["good"].Err != "" {
		t.Errorf("good entry should have no err, got %q", snap["good"].Err)
	}
	if len(snap["good"].IPs) != 2 {
		t.Errorf("good entry should have 2 IPs, got %v", snap["good"].IPs)
	}
	if snap["bad"].Err == "" {
		t.Error("bad entry should carry error")
	}
}

// ---- A2: address-family-aware ResolveAll + DialContext fallback ----

func TestDNSCache_ResolveAll_IPv4First(t *testing.T) {
	c, _ := newTestCache(30*time.Second, time.Second, func(ctx context.Context, host string) ([]net.IP, error) {
		// Mixed order on purpose: AAAA before A, as LookupIPAddr may return.
		return []net.IP{net.ParseIP("2606:4700::1"), net.ParseIP("1.2.3.4")}, nil
	})
	ips, err := c.ResolveAll(context.Background(), "mixed.example.com")
	if err != nil {
		t.Fatalf("ResolveAll: %v", err)
	}
	if len(ips) != 2 {
		t.Fatalf("want 2 candidates, got %d (%v)", len(ips), ips)
	}
	if ips[0].To4() == nil {
		t.Errorf("expected IPv4 first, got %v", ips[0])
	}
	if ips[1].To4() != nil {
		t.Errorf("expected IPv6 second, got %v", ips[1])
	}
}

func TestDNSCache_ResolveAll_RoundRobinWithinFamily(t *testing.T) {
	c, _ := newTestCache(30*time.Second, time.Second, func(ctx context.Context, host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("1.1.1.1"), net.ParseIP("2.2.2.2"), net.ParseIP("3.3.3.3")}, nil
	})
	// First call: idx 0 -> no rotation. Second: rotate by 1. Confirms the
	// load-spread (old pick() behaviour) survives the ordering change.
	first, _ := c.ResolveAll(context.Background(), "rr.example.com")
	second, _ := c.ResolveAll(context.Background(), "rr.example.com")
	if first[0].String() != "1.1.1.1" {
		t.Errorf("first call head want 1.1.1.1, got %v", first[0])
	}
	if second[0].String() != "2.2.2.2" {
		t.Errorf("second call head want 2.2.2.2 (rotated), got %v", second[0])
	}
}

// TestDNSCache_DialContext_FallsBackToNextCandidate is the core A2 regression:
// the first resolved IP is unreachable (nothing listening on the shared port),
// the second is live — the dialer must fall back instead of hard-failing as it
// did when handed a single pinned IP.
func TestDNSCache_DialContext_FallsBackToNextCandidate(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, e := ln.Accept()
			if e != nil {
				return
			}
			conn.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	c, _ := newTestCache(30*time.Second, time.Second, func(ctx context.Context, host string) ([]net.IP, error) {
		// 127.0.0.9:port is not listening; 127.0.0.1:port is the live
		// listener. Both IPv4, order preserved on the first (idx 0) call.
		return []net.IP{net.ParseIP("127.0.0.9"), net.ParseIP("127.0.0.1")}, nil
	})

	// Short per-dial timeout keeps the test fast even when the first
	// candidate black-holes (e.g. macOS, where only 127.0.0.1 is up by
	// default so 127.0.0.9 silently drops the SYN instead of returning RST).
	// The fallback still reaches 127.0.0.1 well within the budget.
	dialer := &net.Dialer{Timeout: 300 * time.Millisecond}
	conn, err := c.DialContext(dialer)(context.Background(), "tcp", "fallback-host.local:"+port)
	if err != nil {
		t.Fatalf("expected fallback to the reachable candidate, got error: %v", err)
	}
	conn.Close()
}

// ---- B1: per-provider first-token (TTFB) timeout override ----

func TestEffectiveFirstTokenTimeoutMs(t *testing.T) {
	cases := []struct {
		name     string
		opts     TransportOptions
		provider string
		want     int
	}{
		{"nil map falls through to global", TransportOptions{FirstTokenTimeoutMs: 30000}, "zhipu", 30000},
		{"positive override wins", TransportOptions{FirstTokenTimeoutMs: 30000, ProviderFirstTokenTimeoutMs: map[string]int{"zhipu": 60000}}, "zhipu", 60000},
		{"other provider unaffected", TransportOptions{FirstTokenTimeoutMs: 30000, ProviderFirstTokenTimeoutMs: map[string]int{"zhipu": 60000}}, "kimi", 30000},
		{"non-positive override ignored", TransportOptions{FirstTokenTimeoutMs: 30000, ProviderFirstTokenTimeoutMs: map[string]int{"zhipu": 0}}, "zhipu", 30000},
	}
	for _, tc := range cases {
		if got := effectiveFirstTokenTimeoutMs(tc.opts, tc.provider); got != tc.want {
			t.Errorf("%s: got %d, want %d", tc.name, got, tc.want)
		}
	}
}
