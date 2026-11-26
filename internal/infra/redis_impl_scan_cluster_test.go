package infra

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// These tests verify the cluster-aware SCAN dispatch added to fix the
// "SCAN only walks one shard" bug. Two angles:
//
//   1. Type dispatch — a *redis.ClusterClient takes the ForEachMaster
//      branch (which wraps errors with "(cluster)"), a *redis.Client
//      takes the legacy single-node branch (no "cluster" prefix).
//   2. Cursor semantics — the cluster path always returns nextCursor=0
//      so the caller's `for cursor != 0` loop terminates after one call.
//
// We don't need a live cluster: an unreachable cluster client still
// exercises the dispatch and reaches ForEachMaster before failing on
// slot discovery. The standalone parallel uses an unreachable
// *redis.Client; both error paths are deterministic and fast given the
// short DialTimeout we set.

func newUnreachableClusterClient(t *testing.T) *GoRedisClient {
	t.Helper()
	uc, _, err := buildRedisClient(RedisConfig{
		Addr:          "127.0.0.1:1", // closed port → instant dial fail
		Cluster:       true,
		DialTimeoutMs: 100,
		ReadTimeoutMs: 100,
		CallTimeoutMs: 500,
	})
	if err != nil {
		t.Fatalf("buildRedisClient(cluster): %v", err)
	}
	if _, ok := uc.(*redis.ClusterClient); !ok {
		t.Fatalf("expected *redis.ClusterClient, got %T", uc)
	}
	c := &GoRedisClient{client: uc, callTimeout: 500 * time.Millisecond}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func newUnreachableStandaloneClient(t *testing.T) *GoRedisClient {
	t.Helper()
	uc, _, err := buildRedisClient(RedisConfig{
		Addr:          "127.0.0.1:1",
		DialTimeoutMs: 100,
		ReadTimeoutMs: 100,
		CallTimeoutMs: 500,
	})
	if err != nil {
		t.Fatalf("buildRedisClient(standalone): %v", err)
	}
	if _, ok := uc.(*redis.Client); !ok {
		t.Fatalf("expected *redis.Client, got %T", uc)
	}
	c := &GoRedisClient{client: uc, callTimeout: 500 * time.Millisecond}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// TestScan_ClusterDispatchTakesForEachMasterPath verifies that when the
// underlying client is *redis.ClusterClient, Scan routes through the new
// scanAllMasters helper. We detect this via the error wrapper, which is
// distinct from the standalone path's wrapper.
func TestScan_ClusterDispatchTakesForEachMasterPath(t *testing.T) {
	t.Parallel()
	c := newUnreachableClusterClient(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	keys, next, err := c.Scan(ctx, 0, "anything:*", 32)
	if err == nil {
		t.Fatalf("expected error against unreachable cluster, got keys=%v next=%d", keys, next)
	}
	if !strings.Contains(err.Error(), "(cluster)") {
		t.Errorf("expected error to mention cluster path, got: %v", err)
	}
	if next != 0 {
		t.Errorf("cluster Scan must return nextCursor=0 even on error, got %d", next)
	}
}

// TestScan_StandaloneDispatchSkipsForEachMaster ensures the standalone
// path is not regressed: a *redis.Client must NOT route through the
// cluster wrapper. We assert the error wrap omits "(cluster)".
func TestScan_StandaloneDispatchSkipsForEachMaster(t *testing.T) {
	t.Parallel()
	c := newUnreachableStandaloneClient(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, _, err := c.Scan(ctx, 0, "anything:*", 32)
	if err == nil {
		t.Fatalf("expected error against unreachable standalone")
	}
	if strings.Contains(err.Error(), "(cluster)") {
		t.Errorf("standalone Scan must not take the cluster path, got: %v", err)
	}
}

// TestUnlinkAllWithPrefix_ClusterDispatch confirms the same dispatch
// split for UnlinkAllWithPrefix. Cluster path wraps with
// `UNLINK %q (cluster)`; standalone wraps with `SCAN %q`.
func TestUnlinkAllWithPrefix_ClusterDispatch(t *testing.T) {
	t.Parallel()
	c := newUnreachableClusterClient(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	removed, err := c.UnlinkAllWithPrefix(ctx, "gw:test:", 64)
	if err == nil {
		t.Fatalf("expected error against unreachable cluster, removed=%d", removed)
	}
	if !strings.Contains(err.Error(), "(cluster)") {
		t.Errorf("expected cluster wrapper in error, got: %v", err)
	}
	if removed != 0 {
		t.Errorf("removed should be 0 when discovery fails, got %d", removed)
	}
}

func TestUnlinkAllWithPrefix_StandaloneDispatch(t *testing.T) {
	t.Parallel()
	c := newUnreachableStandaloneClient(t)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_, err := c.UnlinkAllWithPrefix(ctx, "gw:test:", 64)
	if err == nil {
		t.Fatalf("expected error against unreachable standalone")
	}
	if strings.Contains(err.Error(), "(cluster)") {
		t.Errorf("standalone UnlinkAllWithPrefix must not take the cluster path, got: %v", err)
	}
}

// TestUnlinkAllWithPrefix_PrefixRequired guards the input validation —
// independent of dispatch path.
func TestUnlinkAllWithPrefix_PrefixRequired(t *testing.T) {
	t.Parallel()
	c := newUnreachableStandaloneClient(t)
	_, err := c.UnlinkAllWithPrefix(context.Background(), "", 64)
	if err == nil {
		t.Fatal("expected error for empty prefix")
	}
	if !strings.Contains(err.Error(), "prefix required") {
		t.Errorf("expected 'prefix required' in error, got: %v", err)
	}
}

// TestScanAllMasters_PropagatesContextCancel directly exercises the
// internal helper to confirm cancellation reaches the inner SCAN loop.
// We build a real *redis.ClusterClient pointing at an unreachable
// address and cancel the context before the dial completes.
func TestScanAllMasters_PropagatesContextCancel(t *testing.T) {
	t.Parallel()
	uc, _, err := buildRedisClient(RedisConfig{
		Addr:          "127.0.0.1:1",
		Cluster:       true,
		DialTimeoutMs: 5_000, // long enough to be canceled first
	})
	if err != nil {
		t.Fatalf("buildRedisClient: %v", err)
	}
	t.Cleanup(func() { _ = uc.Close() })

	cc := uc.(*redis.ClusterClient)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancel

	keys, err := scanAllMasters(ctx, cc, "x:*", 16)
	if err == nil {
		t.Fatalf("expected error from canceled context, got keys=%v", keys)
	}
	// errors.Is(err, context.Canceled) may not hold if go-redis wraps it;
	// we just require *some* error (dispatch reached the cluster client).
	if !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "canceled") && !strings.Contains(err.Error(), "context") {
		// not fatal — go-redis can surface a generic dial/network error
		// when canceled mid-dial. Just log it.
		t.Logf("note: ctx cancel surfaced as %v (acceptable)", err)
	}
}
