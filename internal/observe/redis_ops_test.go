package observe

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// RecordRedisOp must increment the counter for exactly the purpose given,
// and the purpose label set must stay the closed enum the dashboards rely
// on. This is the proof metric for the Phase 1 TTL=0 work (config_fallback
// trending to ~0), so its wiring is worth a guard test.
func TestRecordRedisOp_IncrementsPerPurpose(t *testing.T) {
	// Use dedicated purpose values so the test is independent of any
	// increments other tests in this package may have produced.
	const pA = "test_purpose_a"
	const pB = "test_purpose_b"

	before := testutil.ToFloat64(redisOpsTotal.WithLabelValues(pA))
	RecordRedisOp(pA)
	RecordRedisOp(pA)
	RecordRedisOp(pB)

	if got := testutil.ToFloat64(redisOpsTotal.WithLabelValues(pA)); got != before+2 {
		t.Errorf("purpose %q: want %v, got %v", pA, before+2, got)
	}
	if got := testutil.ToFloat64(redisOpsTotal.WithLabelValues(pB)); got != 1 {
		t.Errorf("purpose %q: want 1, got %v", pB, got)
	}
}

// The exported purpose constants must match the documented stable enum
// so callsites and dashboards never drift apart on the label string.
func TestRedisOpPurposeConstants(t *testing.T) {
	if RedisOpConfigRevision != "config_revision" {
		t.Errorf("RedisOpConfigRevision = %q, want config_revision", RedisOpConfigRevision)
	}
	if RedisOpConfigFallback != "config_fallback" {
		t.Errorf("RedisOpConfigFallback = %q, want config_fallback", RedisOpConfigFallback)
	}
}
