package dispatch

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// failingPersistRedis embeds the canonical asyncFinalizeRedis stub and
// overrides only Set to inject a persist error. Using embedding (rather
// than rewriting every RedisClient method) keeps this test resilient to
// future interface additions — anything new on RedisClient is satisfied
// by the embedded stub automatically.
type failingPersistRedis struct {
	*asyncFinalizeRedis
	setErr error
}

func (r *failingPersistRedis) Set(ctx context.Context, key, value string, ttlSec int) error {
	if r.setErr != nil {
		return r.setErr
	}
	return r.asyncFinalizeRedis.Set(ctx, key, value, ttlSec)
}

// When persistFinalizeLedger fails the ledger never lands in the pending
// index, so finalize_janitor will never see this request — its release
// path is dead. The only remaining safety net is server.go:552 defer
// dispatcher.ReleaseConcurrency, which iterates rc.ConcurrencyLeases.
// If finalizer.Finalize wipes those leases on the failure branch, that
// defer becomes a no-op and the Redis cc count_key leaks forever (the
// exact failure mode that platform_rpm was masking until 2026-05-25).
func TestFinalize_LedgerPersistFails_RetainsLeasesForServerDefer(t *testing.T) {
	redis := &failingPersistRedis{
		asyncFinalizeRedis: newAsyncFinalizeRedis(),
		setErr:             errors.New("redis down"),
	}

	f := NewRedisRequestFinalizer(redis)
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-persist-fail"
	rc.ConcurrencyLeases = []model.ConcurrencyLease{
		{Scope: "key", ScopeID: "k1", Metric: "cc", CountKey: "gw2:cc:key:k1:cc:count", HolderID: rc.RequestID},
		{Scope: "tenant", ScopeID: "t1", Metric: "cc", CountKey: "gw2:cc:tenant:t1:cc:count", HolderID: rc.RequestID},
	}

	_ = f.Finalize(context.Background(), rc)

	if got := len(rc.ConcurrencyLeases); got != 2 {
		t.Fatalf("ledger persist failed but rc.ConcurrencyLeases cleared: len=%d, want 2.\n"+
			"Server.go:552 defer ReleaseConcurrency would now no-op and Redis cc count_key would leak.\n"+
			"Fix: drop the clearFinalizeFlags(rc) call on the persist-error branch in finalizer.go.",
			got)
	}
	if _, persisted := redis.asyncFinalizeRedis.sets[ledgerKeyFor(rc.RequestID)]; persisted {
		t.Fatalf("setErr stub did not block Set; test wiring broken")
	}
}
