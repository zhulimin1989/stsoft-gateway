//go:build integration

package auth

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// Integration test against a real Redis (default localhost:6379, override
// via REDIS_ADDR env). Run with:
//
//	go test ./internal/auth/ -tags=integration -run BalanceGate_RealRedis -v
//
// This is the hard proof that the BalanceGate ⇄ publisher contract works
// end-to-end against the actual Redis client — the unit tests run against
// a hand-rolled stub, and the wire_auth E2E test runs against a mock
// hash store. Both could in principle drift from real Redis behaviour
// (string vs. binary, ErrRedisNil emission, HDel semantics on missing
// fields). This test eliminates that risk.
//
// We deliberately replicate the exact HSET/HDEL sequences emitted by
// publisher.SetKeyBalance (docs/2026-05-13-publisher-interface-spec.md
// §5.3) — if publisher's wire ever drifts and the gateway side keeps
// passing this test against the old sequence, it surfaces the gap.

// publisherSetKeyBalance replicates the exact Redis writes publisher's
// SetKeyBalance emits. Kept verbatim from the spec so a diff against
// publisher's implementation is trivial.
func publisherSetKeyBalance(t *testing.T, c infra.RedisClient, keyID string, hasBalance bool, reason string) {
	t.Helper()
	ctx := context.Background()
	if hasBalance {
		// spec: HSET gw:key_balance field=keyID value="1"
		//       HDEL gw:key_balance_reason field=keyID
		if err := c.HSet(ctx, balanceHashKey, keyID, "1"); err != nil {
			t.Fatalf("HSET balance=1: %v", err)
		}
		if err := c.HDel(ctx, balanceReasonHashKey, keyID); err != nil {
			t.Fatalf("HDEL reason: %v", err)
		}
	} else {
		// spec: HSET gw:key_balance_reason field=keyID value=reason
		//       HSET gw:key_balance        field=keyID value="0"
		if err := c.HSet(ctx, balanceReasonHashKey, keyID, reason); err != nil {
			t.Fatalf("HSET reason: %v", err)
		}
		if err := c.HSet(ctx, balanceHashKey, keyID, "0"); err != nil {
			t.Fatalf("HSET balance=0: %v", err)
		}
	}
}

// publisherDeleteKeyBalance replicates publisher.DeleteKeyBalance (key
// retired) — HDEL on both hashes.
func publisherDeleteKeyBalance(t *testing.T, c infra.RedisClient, keyID string) {
	t.Helper()
	ctx := context.Background()
	if err := c.HDel(ctx, balanceHashKey, keyID); err != nil {
		t.Fatalf("HDEL balance: %v", err)
	}
	if err := c.HDel(ctx, balanceReasonHashKey, keyID); err != nil {
		t.Fatalf("HDEL reason: %v", err)
	}
}

// testRedisClient connects to localhost:6379 and skips the test when
// Redis isn't reachable, so a missing Redis on a contributor's box
// doesn't poison CI.
func testRedisClient(t *testing.T) infra.RedisClient {
	t.Helper()
	c, err := infra.NewGoRedisClient(infra.RedisConfig{Addr: "localhost:6379"})
	if err != nil {
		t.Skipf("Redis not available at localhost:6379: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestBalanceGate_RealRedis_PublisherFlipsToZero_GatewayDenies(t *testing.T) {
	const keyID = "balance-gate-integration-key-001"
	redis := testRedisClient(t)
	// Reset state from prior runs (best-effort).
	publisherDeleteKeyBalance(t, redis, keyID)
	t.Cleanup(func() { publisherDeleteKeyBalance(t, redis, keyID) })

	gate := NewBalanceGate(redis)
	rc := newBalanceRC(keyID)
	req := httptest.NewRequest("POST", "/", nil)

	// Phase 1: nothing written yet → V1 transition admits.
	if err := gate.Check(req, rc); err != nil {
		t.Fatalf("absent field should admit, got %v", err)
	}

	// Phase 2: publisher.SetKeyBalance(KeyID, false, "balance_depleted").
	publisherSetKeyBalance(t, redis, keyID, false, "balance_depleted")
	err := gate.Check(req, rc)
	apiErr, ok := err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError after balance=0, got %T (%v)", err, err)
	}
	if apiErr.HTTPStatus != 402 {
		t.Fatalf("expected 402, got %d", apiErr.HTTPStatus)
	}
	if apiErr.Code != "balance_depleted" {
		t.Fatalf("expected code balance_depleted, got %q", apiErr.Code)
	}

	// Phase 3: publisher.SetKeyBalance(KeyID, true, "") — refill.
	publisherSetKeyBalance(t, redis, keyID, true, "")
	if err := gate.Check(req, rc); err != nil {
		t.Fatalf("after refill, gate should admit; got %v", err)
	}

	// Phase 4: another deny with a different reason — verifies the reason
	// table is read fresh every time (no stale "balance_depleted" survives
	// the previous deny → admit → deny cycle).
	publisherSetKeyBalance(t, redis, keyID, false, "manual_freeze")
	err = gate.Check(req, rc)
	apiErr, ok = err.(*model.APIError)
	if !ok {
		t.Fatalf("expected *model.APIError, got %T", err)
	}
	if apiErr.Code != "manual_freeze" {
		t.Fatalf("expected fresh reason manual_freeze, got %q (stale read?)", apiErr.Code)
	}
}

func TestBalanceGate_RealRedis_GarbageValue_Denies(t *testing.T) {
	const keyID = "balance-gate-integration-key-garbage"
	redis := testRedisClient(t)
	publisherDeleteKeyBalance(t, redis, keyID)
	t.Cleanup(func() { publisherDeleteKeyBalance(t, redis, keyID) })

	// Simulate a rogue / buggy writer emitting non-"1" garbage. The gate
	// must fail-closed even on values that aren't the spec's "0".
	if err := redis.HSet(context.Background(), balanceHashKey, keyID, "true"); err != nil {
		t.Fatalf("HSET garbage: %v", err)
	}
	gate := NewBalanceGate(redis)
	if err := gate.Check(httptest.NewRequest("POST", "/", nil), newBalanceRC(keyID)); err == nil {
		t.Fatal("garbage value 'true' must NOT be treated as admit")
	}
}

func TestBalanceGate_RealRedis_DeleteRestoresAdmit(t *testing.T) {
	const keyID = "balance-gate-integration-key-delete"
	redis := testRedisClient(t)
	t.Cleanup(func() { publisherDeleteKeyBalance(t, redis, keyID) })

	publisherSetKeyBalance(t, redis, keyID, false, "balance_depleted")
	gate := NewBalanceGate(redis)
	req := httptest.NewRequest("POST", "/", nil)
	rc := newBalanceRC(keyID)
	if err := gate.Check(req, rc); err == nil {
		t.Fatal("setup: expected deny before delete")
	}

	// publisher.DeleteKeyBalance(KeyID) wipes both hashes — gate must
	// then admit (back to "no opinion" state).
	publisherDeleteKeyBalance(t, redis, keyID)
	if err := gate.Check(req, rc); err != nil {
		t.Fatalf("after DeleteKeyBalance, gate should admit; got %v", err)
	}
}
