package providerctl

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
)

type mockCombinedGateRedis struct {
	result    any
	err       error
	calls     int
	args      []any
	keys      []string
	keysCalls [][]string
	argsCalls [][]any
	// resultByName lets multi-entry tests vary the result per call without
	// replacing the global result. The Lua reject path returns the name in
	// values[1] so the gate maps it to mapCombinedProviderGateError.
	// The current call's lookup key is computed from the entry-driven
	// ARGV[4] (name). If a name has no entry, falls through to result.
	resultByName map[string]any
}

func (m *mockCombinedGateRedis) Eval(_ context.Context, _ string, keys []string, args ...any) (any, error) {
	m.calls++
	// keep last-call shape for tests that look at one final snapshot.
	m.args = append([]any(nil), args...)
	m.keys = append([]string(nil), keys...)
	// append per-call traces.
	m.keysCalls = append(m.keysCalls, append([]string(nil), keys...))
	m.argsCalls = append(m.argsCalls, append([]any(nil), args...))
	if m.resultByName != nil && len(args) >= 4 {
		if name, ok := args[3].(string); ok {
			if r, found := m.resultByName[name]; found {
				return r, m.err
			}
		}
	}
	return m.result, m.err
}
func (m *mockCombinedGateRedis) Get(_ context.Context, _ string) (string, error) { return "", nil }
func (m *mockCombinedGateRedis) Set(_ context.Context, _, _ string, _ int) error { return nil }
func (m *mockCombinedGateRedis) Incr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *mockCombinedGateRedis) IncrBy(_ context.Context, _ string, _ int64) (int64, error) {
	return 0, nil
}
func (m *mockCombinedGateRedis) Decr(_ context.Context, _ string) (int64, error) { return 0, nil }
func (m *mockCombinedGateRedis) Ping(_ context.Context) error                    { return nil }
func (m *mockCombinedGateRedis) HGetAll(_ context.Context, _ string) (map[string]string, error) {
	return nil, nil
}
func (m *mockCombinedGateRedis) HGet(_ context.Context, _, _ string) (string, error) { return "", nil }
func (m *mockCombinedGateRedis) HSet(_ context.Context, _, _, _ string) error        { return nil }
func (m *mockCombinedGateRedis) HDel(_ context.Context, _, _ string) error           { return nil }
func (m *mockCombinedGateRedis) Del(_ context.Context, _ string) error                { return nil }
func (m *mockCombinedGateRedis) Subscribe(_ context.Context, _ string) (<-chan string, error) {
	return nil, nil
}
func (m *mockCombinedGateRedis) PTTL(_ context.Context, _ string) (int64, error) { return -1, nil }
func (m *mockCombinedGateRedis) Publish(_ context.Context, _, _ string) error    { return nil }
func (m *mockCombinedGateRedis) Close() error                                    { return nil }

// PR-22AV: model-scope rate-limit policies are dropped during resolution
// (the entire logical-model RPM/TPM dimension was retired). Verify the
// surviving provider + upstream_key reservations still get registered on
// a successful eval.
func TestCombinedProviderGate_Pass_SetsTPMKeys(t *testing.T) {
	redis := &mockCombinedGateRedis{result: []any{int64(1), "", int64(0)}}
	gate := NewCombinedProviderGate(
		redis,
		[]model.EffectivePolicy{
			testutil.RateLimitPolicy("rpm", "provider", "openai", 100),
			testutil.RateLimitPolicy("tpm", "provider", "openai", 100000),
		},
	)
	rc := model.NewRequestContext(60000)
	rc.EstimatedTotal = 321
	plan := model.AttemptPlan{
		ProviderID:   "openai",
		LogicalModel: "gpt-4o",
		KeyID:        "up-key-1",
		RPMLimit:     50,
		TPMLimit:     50000,
	}

	if err := gate.Check(context.Background(), plan, rc); err != nil {
		t.Fatalf("expected pass, got %v", err)
	}
	// PR-22BA (2026-05-27): the gate now issues one EVAL per entry so each
	// can be routed to its own Redis Cluster slot. With one provider RPM +
	// one provider TPM + plan.RPMLimit + plan.TPMLimit there should be 4
	// EVAL calls.
	if redis.calls != 4 {
		t.Fatalf("expected 4 per-entry Evals (rpm,tpm,upstream_rpm,upstream_tpm), got %d", redis.calls)
	}
	if !hasTPMReservation(rc, "provider") || !hasTPMReservation(rc, "upstream_key") {
		t.Fatalf("expected provider+upstream_key TPM reservations populated on pass, got %+v", rc.RateLimitReservations)
	}
	if hasTPMReservation(rc, "model") {
		t.Fatalf("model-scope TPM reservation must be dropped post-PR-22AV, got %+v", rc.RateLimitReservations)
	}
	if rc.ProviderGate.Decision != "pass" {
		t.Fatalf("expected provider gate pass, got %+v", rc.ProviderGate)
	}
}

func TestCombinedProviderGate_BudgetRedisError_FailClosed(t *testing.T) {
	redis := &mockCombinedGateRedis{err: errors.New("redis down")}
	gate := NewCombinedProviderGate(redis, []model.EffectivePolicy{testutil.BudgetPolicy("provider", "openai", 100)})

	err := gate.Check(context.Background(), model.AttemptPlan{ProviderID: "openai"}, nil)
	if !errors.Is(err, ErrOverBudget) {
		t.Fatalf("expected ErrOverBudget, got %v", err)
	}
}

func TestCombinedProviderGate_RedisErrorWithoutBudget_FailOpen(t *testing.T) {
	redis := &mockCombinedGateRedis{err: errors.New("redis down")}
	gate := NewCombinedProviderGate(redis, []model.EffectivePolicy{testutil.RateLimitPolicy("rpm", "provider", "openai", 100)})

	err := gate.Check(context.Background(), model.AttemptPlan{ProviderID: "openai"}, nil)
	if err != nil {
		t.Fatalf("expected fail-open nil, got %v", err)
	}
}

func TestCombinedProviderGate_SetLimits_ClonesPublishedPolicies(t *testing.T) {
	policies := []model.EffectivePolicy{testutil.RateLimitPolicy("rpm", "provider", "openai", 100)}
	gate := NewCombinedProviderGate(nil, nil)
	gate.SetLimits(policies)

	policies[0].LimitValue = 1
	eval := gate.buildEntries(gate.runtime().platformPolicies, model.AttemptPlan{ProviderID: "openai"}, model.NewRequestContext(60000))
	if len(eval.entries) != 1 {
		t.Fatalf("expected one entry, got %+v", eval.entries)
	}
	if eval.entries[0].limit != 100 {
		t.Fatalf("expected runtime snapshot to preserve original limit 100, got %d", eval.entries[0].limit)
	}
}

func TestCombinedProviderGate_RejectsMappedErrors(t *testing.T) {
	plan := model.AttemptPlan{ProviderID: "openai", LogicalModel: "gpt-4o", KeyID: "k1"}
	cases := []struct {
		name string
		err  error
	}{
		// PR-22AU+AW+AY: provider_account_{rpm,tpm} branches were retired
		// alongside the rest of the account dimension.
		// PR-22AV: model_{rpm,tpm} branches retired alongside the
		// logical-model rate-limit dimension.
		{name: "budget", err: ErrOverBudget},
		{name: "provider_rpm", err: ErrProviderRPMExceeded},
		{name: "upstream_key_rpm", err: ErrUpstreamKeyRPMExceeded},
		{name: "provider_tpm", err: ErrProviderTPMExceeded},
		{name: "upstream_key_tpm", err: ErrUpstreamKeyTPMExceeded},
	}

	for _, tc := range cases {
		redis := &mockCombinedGateRedis{result: []any{int64(0), tc.name, int64(0)}}
		gate := NewCombinedProviderGate(redis, []model.EffectivePolicy{
			testutil.BudgetPolicy("provider", "openai", 100),
			testutil.RateLimitPolicy("rpm", "provider", "openai", 100),
			testutil.RateLimitPolicy("tpm", "provider", "openai", 100),
		})
		err := gate.Check(context.Background(), plan, model.NewRequestContext(60000))
		if !errors.Is(err, tc.err) {
			t.Fatalf("%s: expected %v, got %v", tc.name, tc.err, err)
		}
	}
}

func TestCombinedProviderGate_UsesUnifiedBudgetPolicies(t *testing.T) {
	redis := &mockCombinedGateRedis{result: []any{int64(1), "", int64(0)}}
	gate := NewCombinedProviderGate(
		redis,
		[]model.EffectivePolicy{testutil.BudgetPolicy("provider", "openai", 1000)},
	)
	rc := model.NewRequestContext(60000)
	plan := model.AttemptPlan{ProviderID: "openai"}

	if err := gate.Check(context.Background(), plan, rc); err != nil {
		t.Fatalf("expected pass, got %v", err)
	}
	if len(rc.BudgetReservations) != 1 {
		t.Fatalf("expected 1 budget reservation, got %d", len(rc.BudgetReservations))
	}
	if rc.BudgetReservations[0].PolicyID != "budget.provider.openai.monthly" {
		t.Fatalf("expected unified budget policy id, got %s", rc.BudgetReservations[0].PolicyID)
	}
	if rc.BudgetReservations[0].SettledKey == "" {
		t.Fatal("expected settled key to be materialized")
	}
}

func TestCombinedProviderGate_BudgetLifetimePersistsCounters(t *testing.T) {
	redis := &mockCombinedGateRedis{result: []any{int64(1), "", int64(0)}}
	gate := NewCombinedProviderGate(
		redis,
		[]model.EffectivePolicy{{
			Version:         model.PolicySchemaVersion,
			PolicyID:        "budget.provider.openai.lifetime",
			PolicyType:      "budget",
			ControlSemantic: "hard_cutoff",
			SubjectSide:     "procurement",
			Metric:          "tokens_total",
			Scope:           "provider",
			ScopeID:         "openai",
			PeriodKind:      "lifetime",
			LimitValue:      1000,
			RuntimeKeys: model.PolicyRuntimeKeys{
				Family:        "budget",
				PendingSuffix: "provider:{scope_id}:tokens_total:{period_id}:pending",
				SettledSuffix: "provider:{scope_id}:tokens_total:{period_id}:settled",
			},
		}},
	)
	rc := model.NewRequestContext(60000)
	rc.EstimatedTotal = 123
	plan := model.AttemptPlan{ProviderID: "openai"}

	if err := gate.Check(context.Background(), plan, rc); err != nil {
		t.Fatalf("expected pass, got %v", err)
	}
	// PR-22BA (2026-05-27): per-entry EVAL → ARGV layout is now
	//   [limit, incr, ttl_ms, name, mode]
	// (was [n, key, limit, incr, ttl_ms, name, mode, aux_key, ...] under
	// the batched version). The test still verifies that lifetime budgets
	// produce ttl_ms=0 so the Lua align_counter_ttl PERSISTs the counter.
	if len(redis.args) < 5 {
		t.Fatalf("expected per-entry gate args, got %+v", redis.args)
	}
	ttlMillis, ok := redis.args[2].(int64)
	if !ok {
		t.Fatalf("expected ttl ms arg to be int64, got %T", redis.args[2])
	}
	if ttlMillis != 0 {
		t.Fatalf("expected lifetime budget ttl=0, got %d", ttlMillis)
	}
	if len(rc.BudgetReservations) != 1 {
		t.Fatalf("expected one budget reservation, got %+v", rc.BudgetReservations)
	}
	if rc.BudgetReservations[0].RetentionTTLSeconds != 0 {
		t.Fatalf("expected lifetime reservation ttl=0, got %d", rc.BudgetReservations[0].RetentionTTLSeconds)
	}
}

// PR-22AV: published model-scope rate-limit policies are silently
// dropped — the logical-model RPM/TPM dimension was retired. Verify the
// gate evaluates to a clean pass (no entries, no Eval call) when only
// model-scope rate-limit policies are present.
func TestCombinedProviderGate_DropsPublishedModelRateLimitPolicy(t *testing.T) {
	redis := &mockCombinedGateRedis{result: []any{int64(1), "", int64(0)}}
	gate := NewCombinedProviderGate(
		redis,
		[]model.EffectivePolicy{
			testutil.RateLimitPolicy("rpm", "model", "gpt-4o", 200),
			testutil.RateLimitPolicy("tpm", "model", "gpt-4o", 200000),
		},
	)
	rc := model.NewRequestContext(60000)
	rc.EstimatedTotal = 444
	plan := model.AttemptPlan{LogicalModel: "gpt-4o"}

	if err := gate.Check(context.Background(), plan, rc); err != nil {
		t.Fatalf("expected pass, got %v", err)
	}
	if hasTPMReservation(rc, "model") {
		t.Fatalf("model-scope TPM reservation must be dropped post-PR-22AV, got %+v", rc.RateLimitReservations)
	}
	if redis.calls != 0 {
		t.Fatalf("model-scope policies should produce zero Lua entries → no Eval call; got calls=%d", redis.calls)
	}
}

// PR-22AU+AW+AY: published provider_account-scope policies are silently
// dropped — the gateway no longer enforces an account dimension. Verify
// only the surviving provider-scope reservation gets registered.
func TestCombinedProviderGate_UsesPublishedProviderTPMPoliciesAndIgnoresAccountScope(t *testing.T) {
	redis := &mockCombinedGateRedis{result: []any{int64(1), "", int64(0)}}
	gate := NewCombinedProviderGate(
		redis,
		[]model.EffectivePolicy{
			testutil.RateLimitPolicy("tpm", "provider", "openai", 200000),
			testutil.RateLimitPolicy("tpm", "provider_account", "acct-1", 150000),
		},
	)
	rc := model.NewRequestContext(60000)
	rc.EstimatedTotal = 222
	plan := model.AttemptPlan{ProviderID: "openai"}

	if err := gate.Check(context.Background(), plan, rc); err != nil {
		t.Fatalf("expected pass, got %v", err)
	}
	if !hasTPMReservation(rc, "provider") {
		t.Fatalf("expected provider TPM reservation, got %+v", rc.RateLimitReservations)
	}
	if hasTPMReservation(rc, "provider_account") {
		t.Fatalf("provider_account scope must be dropped post-cleanup, got %+v", rc.RateLimitReservations)
	}
}

func hasTPMReservation(rc *model.RequestContext, scope string) bool {
	for _, r := range rc.RateLimitReservations {
		if r.Metric == "tpm" && r.Scope == scope {
			return true
		}
	}
	return false
}

// PR-22AU+AW+AY: provider_account scope is gone; the rejection-trim path
// is now validated against the surviving provider scope.
// PR-22AV: same for model-scope rate-limit policies — included in the
// input here only to verify they are dropped without affecting the
// expected error.
func TestCombinedProviderGate_EmbedsStructuredProviderGateResult(t *testing.T) {
	redis := &mockCombinedGateRedis{result: []any{int64(0), "provider_tpm", int64(0)}}
	gate := NewCombinedProviderGate(
		redis,
		[]model.EffectivePolicy{
			testutil.BudgetPolicy("provider", "openai", 1000),
			testutil.RateLimitPolicy("tpm", "provider", "openai", 150000),
			testutil.RateLimitPolicy("rpm", "provider", "openai", 200),
		},
	)
	rc := model.NewRequestContext(60000)
	rc.EstimatedTotal = 123
	plan := model.AttemptPlan{ProviderID: "openai", LogicalModel: "gpt-4o"}

	err := gate.Check(context.Background(), plan, rc)
	if !errors.Is(err, ErrProviderTPMExceeded) {
		t.Fatalf("expected provider TPM error, got %v", err)
	}
	if rc.ProviderGate.Decision != "reject" {
		t.Fatalf("expected provider gate reject, got %+v", rc.ProviderGate)
	}
	if rc.ProviderGate.FailedComponent != "provider_tpm" {
		t.Fatalf("expected failed component provider_tpm, got %q", rc.ProviderGate.FailedComponent)
	}
	if rc.ProviderGate.MatchedPolicyTotal != 3 {
		t.Fatalf("expected 3 matched provider policies, got %d", rc.ProviderGate.MatchedPolicyTotal)
	}
	if len(rc.ProviderGate.CheckedComponents) != 2 {
		t.Fatalf("expected checked components trimmed at failure, got %+v", rc.ProviderGate.CheckedComponents)
	}
}

func (m *mockCombinedGateRedis) XAdd(_ context.Context, _ string, _ int64, _ map[string]string) (string, error) {
	return "", nil
}

func (m *mockCombinedGateRedis) Expire(_ context.Context, _ string, _ int) error { return nil }

func (m *mockCombinedGateRedis) SMembers(_ context.Context, _ string) ([]string, error) { return nil, nil }

// hashTag extracts the {...} content from a Redis key. Returns "" when no
// hash tag exists. Mirrors the Redis Cluster slot-routing spec — only the
// substring between the FIRST '{' and the FIRST '}' after it counts.
func extractHashTag(key string) string {
	openIdx := strings.Index(key, "{")
	if openIdx < 0 {
		return ""
	}
	closeIdx := strings.Index(key[openIdx+1:], "}")
	if closeIdx < 0 {
		return ""
	}
	return key[openIdx+1 : openIdx+1+closeIdx]
}

// PR-22BA (2026-05-27): the combined provider gate previously issued one
// Lua EVAL with KEYS=nil and all entry keys packed into ARGV. On Redis
// Cluster this routed to a random node and any redis.call() against a key
// on a different slot returned MOVED (Lua does not auto-redirect). The
// fix is per-entry EVAL with KEYS=[entry.key, entry.auxKey], where
// buildEntries() pins pending+settled to a shared {<policy_id>} hash tag.
//
// This test verifies the wire invariant: for every EVAL the budget gate
// emits, both keys are non-empty and share the same Redis Cluster hash
// tag (i.e. would land on the same slot).
func TestCombinedProviderGate_BudgetKeysShareHashTag_NotCrossSlot(t *testing.T) {
	redis := &mockCombinedGateRedis{result: []any{int64(1), "", int64(0)}}
	gate := NewCombinedProviderGate(
		redis,
		[]model.EffectivePolicy{
			testutil.BudgetPolicy("provider", "openai", 1000),
			testutil.BudgetPolicy("provider", "anthropic", 2000),
		},
	)
	rc := model.NewRequestContext(60000)
	rc.EstimatedTotal = 100
	plan := model.AttemptPlan{ProviderID: "openai"}

	if err := gate.Check(context.Background(), plan, rc); err != nil {
		t.Fatalf("expected pass, got %v", err)
	}
	if len(redis.keysCalls) == 0 {
		t.Fatal("expected at least one EVAL")
	}
	for i, keys := range redis.keysCalls {
		if len(keys) < 1 {
			t.Errorf("call[%d]: KEYS is empty — cluster client would route to a random node", i)
			continue
		}
		if len(keys) >= 2 {
			tag1 := extractHashTag(keys[0])
			tag2 := extractHashTag(keys[1])
			if tag1 == "" || tag2 == "" {
				t.Errorf("call[%d]: at least one key missing hash tag (would CROSSSLOT): %v", i, keys)
			}
			if tag1 != tag2 {
				t.Errorf("call[%d]: pending+settled hash tags differ — would CROSSSLOT: %q vs %q in %v",
					i, tag1, tag2, keys)
			}
		}
	}
}

// Per-entry key construction must embed the policy_id (or another stable
// per-policy token) inside the hash tag so multiple budget reservations
// against the same policy converge to the same slot across requests.
func TestCombinedProviderGate_BudgetKeyEmbedsPolicyIDInHashTag(t *testing.T) {
	gate := NewCombinedProviderGate(nil,
		[]model.EffectivePolicy{testutil.BudgetPolicy("provider", "openai", 1000)})
	eval := gate.buildEntries(gate.runtime().platformPolicies,
		model.AttemptPlan{ProviderID: "openai"}, model.NewRequestContext(60000))
	if len(eval.entries) != 1 {
		t.Fatalf("expected one entry, got %d", len(eval.entries))
	}
	entry := eval.entries[0]
	if !strings.Contains(entry.key, "{budget.provider.openai.monthly}") {
		t.Errorf("pending key missing {<policy_id>} hash tag: %s", entry.key)
	}
	if !strings.Contains(entry.auxKey, "{budget.provider.openai.monthly}") {
		t.Errorf("settled key missing {<policy_id>} hash tag: %s", entry.auxKey)
	}
	// The reservation record must mirror the rewritten keys so the
	// finalizer reads back the same Redis key the gate wrote to.
	if len(eval.budgetReservations) != 1 {
		t.Fatalf("expected one reservation, got %d", len(eval.budgetReservations))
	}
	res := eval.budgetReservations[0]
	if res.PendingKey != entry.key {
		t.Errorf("reservation.PendingKey %q != entry.key %q — finalizer would touch the wrong slot",
			res.PendingKey, entry.key)
	}
	if res.SettledKey != entry.auxKey {
		t.Errorf("reservation.SettledKey %q != entry.auxKey %q", res.SettledKey, entry.auxKey)
	}
}

// When multiple entries are present and the Nth rejects, entries 1..N-1
// have already INCRBY'd their pending counters via successful EVALs. This
// is the documented atomicity trade-off vs. the batched script. Verify
// the reject is reported for the FIRST failing entry encountered and that
// no later entries are evaluated.
func TestCombinedProviderGate_PerEntryReject_StopsAtFirstFailure(t *testing.T) {
	redis := &mockCombinedGateRedis{
		result: []any{int64(1), "", int64(0)},
		resultByName: map[string]any{
			// First two entries (budget + provider_rpm) pass, third
			// (provider_tpm) rejects, fourth (upstream_key_rpm) would
			// reject too but should never be reached.
			"upstream_key_rpm": []any{int64(0), "upstream_key_rpm", int64(99)},
			"provider_tpm":     []any{int64(0), "provider_tpm", int64(150001)},
		},
	}
	gate := NewCombinedProviderGate(
		redis,
		[]model.EffectivePolicy{
			testutil.BudgetPolicy("provider", "openai", 1000000),
			testutil.RateLimitPolicy("rpm", "provider", "openai", 200),
			testutil.RateLimitPolicy("tpm", "provider", "openai", 150000),
		},
	)
	rc := model.NewRequestContext(60000)
	rc.EstimatedTotal = 222
	plan := model.AttemptPlan{
		ProviderID: "openai",
		KeyID:      "k1",
		RPMLimit:   50, // would add upstream_key_rpm entry after provider_tpm
	}

	err := gate.Check(context.Background(), plan, rc)
	if !errors.Is(err, ErrProviderTPMExceeded) {
		t.Fatalf("expected ErrProviderTPMExceeded, got %v", err)
	}
	// Expect calls only up to and including provider_tpm (3 calls); the
	// upstream_key_rpm entry must NOT be evaluated.
	if redis.calls > 3 {
		t.Errorf("expected gate to short-circuit at first reject; got %d EVAL calls", redis.calls)
	}
	if rc.ProviderGate.FailedComponent != "provider_tpm" {
		t.Errorf("expected FailedComponent=provider_tpm, got %q", rc.ProviderGate.FailedComponent)
	}
	// The current/limit attrs must reflect the actual rejecting entry's
	// limit (150000) even though the entry under iteration when reject
	// arrived was provider_tpm itself.
	if got, _ := rc.FailureRejectAttrs["provider_gate_limit"].(int64); got != 150000 {
		t.Errorf("expected reject limit=150000, got %v", rc.FailureRejectAttrs["provider_gate_limit"])
	}
	if got, _ := rc.FailureRejectAttrs["provider_gate_current"].(int64); got != 150001 {
		t.Errorf("expected reject current=150001, got %v", rc.FailureRejectAttrs["provider_gate_current"])
	}
}

// failClosed semantics: a budget entry's transport error must escalate to
// ErrOverBudget. A rate-limit-only entry's transport error must NOT
// escalate (fail-open). This matches the pre-refactor batched-call
// behaviour where transport errors propagated only when at least one
// fail-closed entry was present.
func TestCombinedProviderGate_PerEntryTransportError_FailClosedSemantics(t *testing.T) {
	// Budget entry first → transport error → ErrOverBudget.
	redis := &mockCombinedGateRedis{err: errors.New("redis transport down")}
	gate := NewCombinedProviderGate(redis,
		[]model.EffectivePolicy{
			testutil.BudgetPolicy("provider", "openai", 1000),
			testutil.RateLimitPolicy("rpm", "provider", "openai", 100),
		})
	err := gate.Check(context.Background(), model.AttemptPlan{ProviderID: "openai"},
		model.NewRequestContext(60000))
	if !errors.Is(err, ErrOverBudget) {
		t.Fatalf("expected ErrOverBudget on budget transport error, got %v", err)
	}

	// Rate-limit only → transport error → nil (fail-open).
	redis2 := &mockCombinedGateRedis{err: errors.New("redis transport down")}
	gate2 := NewCombinedProviderGate(redis2,
		[]model.EffectivePolicy{testutil.RateLimitPolicy("rpm", "provider", "openai", 100)})
	err2 := gate2.Check(context.Background(), model.AttemptPlan{ProviderID: "openai"},
		model.NewRequestContext(60000))
	if err2 != nil {
		t.Fatalf("expected fail-open nil on rpm-only transport error, got %v", err2)
	}
}
