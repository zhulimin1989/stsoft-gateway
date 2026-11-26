package auth

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// suspiciousLowTPMCapture is a slog handler that records every log
// record emitted while installed as the default logger. Pairs with
// installSuspiciousLowTPMLogger to give each subtest its own clean
// capture buffer.
type suspiciousLowTPMCapture struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *suspiciousLowTPMCapture) Enabled(_ context.Context, _ slog.Level) bool { return true }

func (h *suspiciousLowTPMCapture) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r)
	return nil
}

func (h *suspiciousLowTPMCapture) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *suspiciousLowTPMCapture) WithGroup(_ string) slog.Handler      { return h }

func (h *suspiciousLowTPMCapture) findByMsg(substr string) (slog.Record, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, r := range h.records {
		if strings.Contains(r.Message, substr) {
			return r, true
		}
	}
	return slog.Record{}, false
}

func (h *suspiciousLowTPMCapture) countByMsg(substr string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, r := range h.records {
		if strings.Contains(r.Message, substr) {
			n++
		}
	}
	return n
}

func installSuspiciousLowTPMLogger(t *testing.T) *suspiciousLowTPMCapture {
	t.Helper()
	h := &suspiciousLowTPMCapture{}
	old := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(old) })
	return h
}

// resetSuspiciousLowTPMWarned clears the package-level dedupe map so
// each subtest starts with a clean "haven't warned yet" state.
func resetSuspiciousLowTPMWarned(t *testing.T) {
	t.Helper()
	suspiciousLowTPMWarned.Range(func(k, _ any) bool {
		suspiciousLowTPMWarned.Delete(k)
		return true
	})
}

func recordAttrMapTPM(r slog.Record) map[string]any {
	out := make(map[string]any)
	r.Attrs(func(a slog.Attr) bool {
		out[a.Key] = a.Value.Any()
		return true
	})
	return out
}

func tpmPolicyWithLimit(id string, limit int64) model.EffectivePolicy {
	return model.EffectivePolicy{
		Version:    model.PolicySchemaVersion,
		PolicyID:   id,
		PolicyType: "rate_limit",
		Metric:     "tpm",
		Scope:      "key",
		ScopeID:    "k-low-tpm",
		Window:     "60s",
		LimitValue: limit,
		RuntimeKeys: model.PolicyRuntimeKeys{
			Family:      "rl",
			CountSuffix: "key:{scope_id}:tpm:{window}:{window_id}",
		},
	}
}

func resolveOnceWithKey(rc *model.RequestContext, keyID string) {
	rc.KeyID = keyID
	rc.MatchedPolicies = model.PolicyMatchSet{} // force re-resolution
	_ = resolveRateLimitPolicies(rc)
}

// TestWarnSuspiciousLowTPM_BelowThresholdLogsOnce locks the canonical
// behavior: a TPM policy with limit_value < 4096 emits exactly one
// Warn-level slog record per process per (policy_id, limit) tuple,
// no matter how many requests hit the same policy.
func TestWarnSuspiciousLowTPM_BelowThresholdLogsOnce(t *testing.T) {
	resetSuspiciousLowTPMWarned(t)
	cap := installSuspiciousLowTPMLogger(t)

	policy := tpmPolicyWithLimit("rl.tpm.under-threshold", 60)
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-1"
	rc.Meta = &model.KeyMeta{SchemaVersion: model.PolicySchemaVersion, Policies: []model.EffectivePolicy{policy}}

	// Drive 5 requests through the matcher — only one warn record must land.
	for range 5 {
		resolveOnceWithKey(rc, "k-low-tpm")
	}

	rec, ok := cap.findByMsg("suspiciously low TPM")
	if !ok {
		t.Fatal("expected slog Warn record containing 'suspiciously low TPM'")
	}
	if rec.Level != slog.LevelWarn {
		t.Errorf("Level: want LevelWarn, got %v", rec.Level)
	}
	attrs := recordAttrMapTPM(rec)
	if attrs["policy_id"] != "rl.tpm.under-threshold" {
		t.Errorf("policy_id: want rl.tpm.under-threshold, got %v", attrs["policy_id"])
	}
	if v, ok := attrs["limit_value"].(int64); !ok || v != 60 {
		t.Errorf("limit_value: want int64 60, got %T %v", attrs["limit_value"], attrs["limit_value"])
	}
	if v, ok := attrs["threshold"].(int64); !ok || v != 4096 {
		t.Errorf("threshold: want int64 4096, got %T %v", attrs["threshold"], attrs["threshold"])
	}
	if got := cap.countByMsg("suspiciously low TPM"); got != 1 {
		t.Errorf("dedupe broken: want 1 warn record across 5 calls, got %d", got)
	}
}

// TestWarnSuspiciousLowTPM_AtThreshold pins the boundary: limit_value
// exactly equal to the threshold does NOT warn. Operators who have
// deliberately accepted "barely covers one default request" don't get
// nagged.
func TestWarnSuspiciousLowTPM_AtThreshold(t *testing.T) {
	resetSuspiciousLowTPMWarned(t)
	cap := installSuspiciousLowTPMLogger(t)

	policy := tpmPolicyWithLimit("rl.tpm.at-threshold", suspiciousLowTPMThreshold)
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-2"
	rc.Meta = &model.KeyMeta{SchemaVersion: model.PolicySchemaVersion, Policies: []model.EffectivePolicy{policy}}

	resolveOnceWithKey(rc, "k-low-tpm")

	if _, ok := cap.findByMsg("suspiciously low TPM"); ok {
		t.Fatal("limit == threshold (4096) must NOT warn; got a warn record anyway")
	}
}

// TestWarnSuspiciousLowTPM_DistinctLimitsBothWarn pins the dedupe key
// shape: same policy_id with a different limit_value warns once for
// each distinct limit (rare but possible if publisher rewrites the
// same policy_id at runtime). Important so a fresh misconfiguration
// isn't silenced by a previous warn against the same ID.
func TestWarnSuspiciousLowTPM_DistinctLimitsBothWarn(t *testing.T) {
	resetSuspiciousLowTPMWarned(t)
	cap := installSuspiciousLowTPMLogger(t)

	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-3"

	// First: limit=60
	rc.Meta = &model.KeyMeta{
		SchemaVersion: model.PolicySchemaVersion,
		Policies:      []model.EffectivePolicy{tpmPolicyWithLimit("rl.tpm.X", 60)},
	}
	resolveOnceWithKey(rc, "k-low-tpm")

	// Second: same PolicyID, different limit. Should warn again.
	rc.Meta = &model.KeyMeta{
		SchemaVersion: model.PolicySchemaVersion,
		Policies:      []model.EffectivePolicy{tpmPolicyWithLimit("rl.tpm.X", 100)},
	}
	resolveOnceWithKey(rc, "k-low-tpm")

	if got := cap.countByMsg("suspiciously low TPM"); got != 2 {
		t.Errorf("want 2 warns (one per distinct limit), got %d", got)
	}
}

// TestWarnSuspiciousLowTPM_RPMLowValueNoWarn pins that RPM=low does not
// trigger the TPM-specific warn (the warn is about token-vs-request
// unit confusion; an RPM=60 is a perfectly normal configuration).
func TestWarnSuspiciousLowTPM_RPMLowValueNoWarn(t *testing.T) {
	resetSuspiciousLowTPMWarned(t)
	cap := installSuspiciousLowTPMLogger(t)

	policy := model.EffectivePolicy{
		Version:    model.PolicySchemaVersion,
		PolicyID:   "rl.rpm.normal",
		PolicyType: "rate_limit",
		Metric:     "rpm",
		Scope:      "key",
		ScopeID:    "k-low-tpm",
		Window:     "60s",
		LimitValue: 60,
		RuntimeKeys: model.PolicyRuntimeKeys{
			Family:      "rl",
			CountSuffix: "key:{scope_id}:rpm:{window}:{window_id}",
		},
	}
	rc := model.NewRequestContext(60000)
	rc.RequestID = "req-4"
	rc.Meta = &model.KeyMeta{SchemaVersion: model.PolicySchemaVersion, Policies: []model.EffectivePolicy{policy}}

	resolveOnceWithKey(rc, "k-low-tpm")

	if _, ok := cap.findByMsg("suspiciously low TPM"); ok {
		t.Fatal("RPM=60 must NOT trigger the TPM low-limit warn; got a warn anyway")
	}
}
