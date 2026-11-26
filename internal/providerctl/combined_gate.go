package providerctl

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

const providerGateWindowMs int64 = 60000

// luaSingleProviderGate is the cluster-safe per-entry replacement for the
// previous batched luaCombinedProviderGate. Each invocation touches at most
// two Redis keys (KEYS[1] = primary counter, KEYS[2] = aux/settled key for
// budget mode) which are guaranteed by the caller (buildEntries) to share
// a Redis Cluster slot via a common `{<policy_id>}` hash tag.
//
// Atomicity trade-off vs. the batched script (2026-05-27):
//   - The batched version covered all entries in one round-trip and could
//     reject without ever incrementing later entries' pending counters.
//   - This per-entry version loops on the client. If entry N rejects after
//     entries 1..N-1 already INCRBY'd their pending counters, those
//     increments are NOT rolled back here. The finalizer's DECRBY-pending
//     path runs on every reservation regardless of attempt outcome, so the
//     committed pending state still converges. The visible window where a
//     concurrent reader observes "partial reserve" widens from microseconds
//     to a few round-trips — fail-closed semantics on the first reject are
//     preserved (returned error wins; no later entries are evaluated).
//   - The batched version was never actually atomic on Cluster: KEYS=nil
//     routed the call to a random node, and any cross-slot redis.call() in
//     the script returned MOVED (no auto-redirect from inside Lua). So the
//     previous "atomicity" was theoretical on single-node Redis only.
//
// Return shape kept identical: {1,'',0} on pass; {0, name, current} on reject.
const luaSingleProviderGate = `
local key = KEYS[1]
local aux_key = KEYS[2] or ''
local limit = tonumber(ARGV[1])
local incr = tonumber(ARGV[2])
local ttl_ms = tonumber(ARGV[3])
local name = ARGV[4]
local mode = ARGV[5]

local function align_counter_ttl(k, t)
    if k == '' then
        return
    end
    if t > 0 then
        redis.call('PEXPIRE', k, t)
    else
        redis.call('PERSIST', k)
    end
end

if limit <= 0 then
    return {1, '', 0}
end

if mode == 'budget' then
    local pending = tonumber(redis.call('GET', key) or '0')
    local settled = 0
    if aux_key ~= '' then
        settled = tonumber(redis.call('GET', aux_key) or '0')
    end
    if pending + settled + incr > limit then
        return {0, name, pending + settled}
    end
    if incr > 0 then
        redis.call('INCRBY', key, incr)
        align_counter_ttl(key, ttl_ms)
        if aux_key ~= '' then
            align_counter_ttl(aux_key, ttl_ms)
        end
    end
else
    local cur = tonumber(redis.call('GET', key) or '0')
    if cur + incr > limit then
        return {0, name, cur}
    end
    cur = redis.call('INCRBY', key, incr)
    if ttl_ms > 0 and cur == incr then
        redis.call('PEXPIRE', key, ttl_ms)
    end
end
return {1, '', 0}
`

type providerGateEntry struct {
	key        string
	limit      int64
	incr       int64
	ttlMs      int64
	name       string
	mode       string
	auxKey     string
	failClosed bool
}

type combinedProviderGateEval struct {
	entries               []providerGateEntry
	tpmKeys               providerGateTPMKeys
	budgetReservations    []model.BudgetReservation
	rateLimitReservations []model.RateLimitReservation
	providerGate          model.PolicyGateResult
}

// CombinedProviderGate merges provider-side budget/RPM/TPM checks into one Redis Eval.
// Provider concurrency acquire remains in Executor because its release is tied to attempt lifetime.
type CombinedProviderGate struct {
	redis infra.RedisClient
	rt    atomic.Pointer[combinedProviderGateRuntime]
}

type combinedProviderGateRuntime struct {
	platformPolicies []model.EffectivePolicy
}

func NewCombinedProviderGate(
	redis infra.RedisClient,
	budgetPolicies []model.EffectivePolicy,
) *CombinedProviderGate {
	g := &CombinedProviderGate{redis: redis}
	g.rt.Store(&combinedProviderGateRuntime{
		platformPolicies: cloneEffectivePolicies(budgetPolicies),
	})
	return g
}

func (g *CombinedProviderGate) Name() string { return "combined_provider_gate" }

func (g *CombinedProviderGate) runtime() *combinedProviderGateRuntime {
	if g == nil {
		return &combinedProviderGateRuntime{}
	}
	if rt := g.rt.Load(); rt != nil {
		return rt
	}
	return &combinedProviderGateRuntime{}
}

func (g *CombinedProviderGate) SetLimits(
	budgetPolicies []model.EffectivePolicy,
) {
	g.rt.Store(&combinedProviderGateRuntime{
		platformPolicies: cloneEffectivePolicies(budgetPolicies),
	})
}

func (g *CombinedProviderGate) Check(ctx context.Context, plan model.AttemptPlan, rc *model.RequestContext) error {
	eval := g.buildEntries(g.runtime().platformPolicies, plan, rc)
	if len(eval.entries) == 0 || g.redis == nil {
		return nil
	}

	// PR-22BA (2026-05-27): on Redis Cluster, batching unrelated keys into
	// one EVAL with KEYS=nil routes to a random node and any redis.call()
	// against a key outside that node's slot returns MOVED (which Lua does
	// NOT auto-redirect). Even if KEYS were populated, the entries cover
	// independent policies whose keys live on different slots — CROSSSLOT.
	// Fix: per-entry EVAL with KEYS=[entry.key, entry.auxKey] (auxKey may
	// be empty for non-budget modes). buildEntries() guarantees those two
	// keys share a hash tag so the EVAL hits exactly one slot. See
	// luaSingleProviderGate doc for the atomicity trade-off.
	for _, entry := range eval.entries {
		keys := []string{entry.key}
		if entry.auxKey != "" {
			keys = append(keys, entry.auxKey)
		}
		args := []any{entry.limit, entry.incr, entry.ttlMs, entry.name, entry.mode}

		result, err := g.redis.Eval(ctx, luaSingleProviderGate, keys, args...)
		if err != nil {
			if entry.failClosed {
				eval.providerGate.Decision = "reject"
				eval.providerGate.FailedComponent = "budget"
				eval.providerGate = trimProviderGateAfterFailure(eval.providerGate, "budget")
				writeProviderGate(rc, eval.providerGate)
				return fmt.Errorf("%w: redis unavailable", ErrOverBudget)
			}
			// Non-fail-closed entry encountered a transport error: skip and
			// continue. Mirrors the pre-refactor batched-call behaviour where
			// a single transport error on the whole batch only escalated when
			// ANY entry was fail-closed.
			continue
		}

		values, ok := result.([]any)
		if !ok || len(values) == 0 || toInt64(values[0]) != 0 {
			// pass — keep going to the next entry.
			continue
		}

		// reject path — only the first reject is reported (matches the
		// pre-refactor early-return semantics of the batched script).
		name := entry.name
		if len(values) >= 2 {
			if s, ok := values[1].(string); ok && s != "" {
				name = s
			}
		}
		var current int64
		if len(values) >= 3 {
			current = toInt64(values[2])
		}
		failedLimit := entry.limit
		failedKey := entry.key
		// Defensive: if Lua reported a name different from the entry under
		// evaluation (only happens with mocks that return a synthetic name),
		// look up the matching entry so slog + reject attrs surface the
		// correct key/limit. Preserves the pre-refactor lookup behaviour.
		if name != entry.name {
			for _, e := range eval.entries {
				if e.name == name {
					failedLimit = e.limit
					failedKey = e.key
					break
				}
			}
		}
		eval.providerGate.Decision = "reject"
		eval.providerGate.FailedComponent = name
		eval.providerGate = trimProviderGateAfterFailure(eval.providerGate, name)
		writeProviderGate(rc, eval.providerGate)
		var requestID, clientRequestID string
		if rc != nil {
			requestID = rc.RequestID
			clientRequestID = rc.ClientRequestID
		}
		// Mirror the per-key + policy-evaluator reject logs (2026-05-25):
		// every gate path must surface current/limit so an operator
		// looking at "<== 上游尝试完成 status=429" can answer "by how
		// much" without round-tripping to Redis.
		slog.Warn("combined provider gate rejected",
			"request_id", requestID,
			"client_request_id", clientRequestID,
			"component", name,
			"provider", plan.ProviderID,
			"upstream_key_id", plan.KeyID,
			"current", current,
			"limit", failedLimit,
			"key", failedKey,
		)
		// Push evidence into rc.FailureRejectAttrs so RequestEvent.Error.
		// RejectAttrs carries it — request_id reverse-lookup off the event
		// store has the full reject reason. Matches the pattern set by
		// auth.Chain reject + planner reject + executor exhaust.
		if rc != nil {
			if rc.FailureRejectAttrs == nil {
				rc.FailureRejectAttrs = make(map[string]any, 6)
			}
			rc.FailureRejectAttrs["provider_gate_component"] = name
			rc.FailureRejectAttrs["provider_gate_provider"] = plan.ProviderID
			rc.FailureRejectAttrs["provider_gate_upstream_key_id"] = plan.KeyID
			rc.FailureRejectAttrs["provider_gate_current"] = current
			rc.FailureRejectAttrs["provider_gate_limit"] = failedLimit
			if failedKey != "" {
				rc.FailureRejectAttrs["provider_gate_redis_key"] = failedKey
			}
		}
		return mapCombinedProviderGateError(name, plan)
	}

	eval.providerGate.Decision = "pass"
	if rc != nil {
		if len(eval.budgetReservations) > 0 {
			rc.BudgetReservations = append(rc.BudgetReservations, eval.budgetReservations...)
		}
		if len(eval.rateLimitReservations) > 0 {
			rc.RateLimitReservations = append(rc.RateLimitReservations, eval.rateLimitReservations...)
		}
		writeProviderGate(rc, eval.providerGate)
	}
	return nil
}

type providerGateTPMKeys struct {
	provider    string
	upstreamKey string
}

func (g *CombinedProviderGate) buildEntries(platformPolicies []model.EffectivePolicy, plan model.AttemptPlan, rc *model.RequestContext) combinedProviderGateEval {
	entries := make([]providerGateEntry, 0, 8)
	now := time.Now().UTC()
	windowKey := strconv.FormatInt(now.UnixMilli()/providerGateWindowMs, 10)
	var budgetReservations []model.BudgetReservation
	var tpmKeys providerGateTPMKeys
	policyIDsByComponent := make(map[string][]string)

	estimated := int64(defaultTPMEstimate)
	if rc != nil && rc.EstimatedTotal > 0 {
		estimated = int64(rc.EstimatedTotal)
	}

	resolvedBudgetPolicies := resolveBudgetPolicies(platformPolicies, plan, rc)
	if len(resolvedBudgetPolicies) > 0 {
		for _, policy := range resolvedBudgetPolicies {
			reserved := estimated
			retentionTTLMillis := model.PolicyRetentionTTLMillis(policy, now)
			retentionTTLSeconds := model.PolicyRetentionTTLSeconds(policy, now)
			policyIDsByComponent["budget"] = append(policyIDsByComponent["budget"], policy.PolicyID)
			// PR-22BA: pending+settled must share a Redis Cluster slot so
			// the per-entry EVAL hits one node. Publisher-supplied suffix
			// templates don't currently include a hash tag, so inject one
			// derived from policy_id. Both EVAL and the reservation record
			// must use the same rewritten key so finalize reads it back.
			tag := budgetSlotTag(policy)
			pendingKey := ensureSlotTag(policy.RuntimeKeys.PendingKey, tag)
			settledKey := ensureSlotTag(policy.RuntimeKeys.SettledKey, tag)
			entries = append(entries, providerGateEntry{
				key:        pendingKey,
				limit:      policy.LimitValue,
				incr:       reserved,
				ttlMs:      retentionTTLMillis,
				name:       "budget",
				mode:       "budget",
				auxKey:     settledKey,
				failClosed: true,
			})
			budgetReservations = append(budgetReservations, model.BudgetReservation{
				PolicyID:            policy.PolicyID,
				Scope:               policy.Scope,
				ScopeID:             policy.ScopeID,
				Metric:              policy.Metric,
				PeriodID:            policy.PeriodID,
				RetentionTTLSeconds: retentionTTLSeconds,
				PendingKey:          pendingKey,
				SettledKey:          settledKey,
				Reserved:            int(reserved),
			})
		}
	}

	resolvedRateLimitPolicies := resolveProviderRateLimitPolicies(platformPolicies, plan, rc, now)
	var rateLimitReservations []model.RateLimitReservation
	for _, policy := range resolvedRateLimitPolicies {
		component := providerRateLimitEntryName(policy)
		policyIDsByComponent[component] = append(policyIDsByComponent[component], policy.PolicyID)
		entry := providerGateEntry{
			key:   policy.RuntimeKeys.CountKey,
			limit: policy.LimitValue,
			name:  component,
			mode:  "reserve",
			ttlMs: providerGateWindowMs,
		}
		switch normalizeProviderRateLimitMetric(policy.Metric) {
		case "rpm":
			entry.incr = 1
		case "tpm":
			entry.incr = estimated
			if policy.Scope == "provider" {
				tpmKeys.provider = policy.RuntimeKeys.CountKey
			}
		default:
			continue
		}
		entries = append(entries, entry)
		rateLimitReservations = append(rateLimitReservations, model.RateLimitReservation{
			PolicyID:  policy.PolicyID,
			Scope:     policy.Scope,
			ScopeID:   policy.ScopeID,
			Metric:    normalizeProviderRateLimitMetric(policy.Metric),
			CountKey:  policy.RuntimeKeys.CountKey,
			Window:    policy.Window,
			Increment: int(entry.incr),
			TTLMillis: providerGateWindowMs,
		})
	}

	if plan.RPMLimit > 0 {
		upKey := "gw2:rl:upstream_key:" + plan.KeyID + ":rpm:1m:" + windowKey
		entries = append(entries, providerGateEntry{
			key:   upKey,
			limit: int64(plan.RPMLimit),
			incr:  1,
			ttlMs: providerGateWindowMs,
			name:  "upstream_key_rpm",
			mode:  "reserve",
		})
		rateLimitReservations = append(rateLimitReservations, model.RateLimitReservation{
			Scope:     "upstream_key",
			ScopeID:   plan.KeyID,
			Metric:    "rpm",
			CountKey:  upKey,
			Window:    "60s",
			Increment: 1,
			TTLMillis: providerGateWindowMs,
		})
	}

	if plan.TPMLimit > 0 {
		tpmKeys.upstreamKey = "gw2:rl:upstream_key:" + plan.KeyID + ":tpm:1m:" + windowKey
		entries = append(entries, providerGateEntry{
			key:   tpmKeys.upstreamKey,
			limit: int64(plan.TPMLimit),
			incr:  estimated,
			ttlMs: providerGateWindowMs,
			name:  "upstream_key_tpm",
			mode:  "reserve",
		})
		rateLimitReservations = append(rateLimitReservations, model.RateLimitReservation{
			Scope:     "upstream_key",
			ScopeID:   plan.KeyID,
			Metric:    "tpm",
			CountKey:  tpmKeys.upstreamKey,
			Window:    "60s",
			Increment: int(estimated),
			TTLMillis: providerGateWindowMs,
		})
	}

	return combinedProviderGateEval{
		entries:               entries,
		tpmKeys:               tpmKeys,
		budgetReservations:    budgetReservations,
		rateLimitReservations: rateLimitReservations,
		providerGate:          buildProviderGateResult(entries, policyIDsByComponent),
	}
}

func cloneEffectivePolicies(src []model.EffectivePolicy) []model.EffectivePolicy {
	if len(src) == 0 {
		return nil
	}
	dst := make([]model.EffectivePolicy, len(src))
	for i, policy := range src {
		cp := policy
		if len(policy.Conditions.Models) > 0 {
			cp.Conditions.Models = append([]string(nil), policy.Conditions.Models...)
		}
		if len(policy.Conditions.Providers) > 0 {
			cp.Conditions.Providers = append([]string(nil), policy.Conditions.Providers...)
		}
		if len(policy.Conditions.Protocols) > 0 {
			cp.Conditions.Protocols = append([]string(nil), policy.Conditions.Protocols...)
		}
		if len(policy.Conditions.CallTypes) > 0 {
			cp.Conditions.CallTypes = append([]string(nil), policy.Conditions.CallTypes...)
		}
		if len(policy.Meta) > 0 {
			cp.Meta = make(map[string]string, len(policy.Meta))
			for k, v := range policy.Meta {
				cp.Meta[k] = v
			}
		}
		dst[i] = cp
	}
	return dst
}

func mapCombinedProviderGateError(name string, plan model.AttemptPlan) error {
	// PR-22AU+AW+AY: provider_account_{rpm,tpm} branches retired with the
	// rest of the account dimension.
	// PR-22AV: model_{rpm,tpm} branches retired alongside the logical-model
	// rate-limit dimension. Policies at those scopes are dropped by
	// resolveProviderRateLimitPolicies before they can reach this map.
	switch name {
	case "budget":
		return ErrOverBudget
	case "provider_rpm":
		return fmt.Errorf("%w: provider=%s", ErrProviderRPMExceeded, plan.ProviderID)
	case "upstream_key_rpm":
		return fmt.Errorf("%w: key=%s", ErrUpstreamKeyRPMExceeded, plan.KeyID)
	case "provider_tpm":
		return fmt.Errorf("%w: provider=%s", ErrProviderTPMExceeded, plan.ProviderID)
	case "upstream_key_tpm":
		return fmt.Errorf("%w: key=%s", ErrUpstreamKeyTPMExceeded, plan.KeyID)
	default:
		return fmt.Errorf("provider gate rejected: %s", name)
	}
}

func providerRateLimitEntryName(policy model.EffectivePolicy) string {
	return policy.Scope + "_" + normalizeProviderRateLimitMetric(policy.Metric)
}

func buildProviderGateResult(entries []providerGateEntry, policyIDsByComponent map[string][]string) model.PolicyGateResult {
	if len(entries) == 0 {
		return model.PolicyGateResult{}
	}
	result := model.PolicyGateResult{
		Executed: true,
	}
	seen := make(map[string]struct{})
	policyIDsSeen := make(map[string]struct{})
	for _, entry := range entries {
		if _, ok := seen[entry.name]; ok {
			continue
		}
		seen[entry.name] = struct{}{}
		policyIDs := dedupeStrings(policyIDsByComponent[entry.name])
		for _, policyID := range policyIDs {
			policyIDsSeen[policyID] = struct{}{}
		}
		result.CheckedComponents = append(result.CheckedComponents, entry.name)
		result.Components = append(result.Components, model.PolicyGateComponentResult{
			Component:        entry.name,
			Checker:          "combined_provider_gate",
			Decision:         "pass",
			PolicyIDs:        policyIDs,
			ReservationDelta: providerReservationDelta(entry),
		})
	}
	result.MatchedPolicyTotal = len(policyIDsSeen)
	return result
}

func providerReservationDelta(entry providerGateEntry) int {
	if entry.mode == "budget" && entry.incr > 0 {
		return 1
	}
	return 0
}

func trimProviderGateAfterFailure(result model.PolicyGateResult, failedComponent string) model.PolicyGateResult {
	if failedComponent == "" {
		return result
	}
	idx := -1
	for i, component := range result.CheckedComponents {
		if component == failedComponent {
			idx = i
			break
		}
	}
	if idx >= 0 {
		result.CheckedComponents = append([]string(nil), result.CheckedComponents[:idx+1]...)
		result.Components = append([]model.PolicyGateComponentResult(nil), result.Components[:idx+1]...)
		if idx < len(result.Components) {
			result.Components[idx].Decision = "reject"
		}
	}
	return result
}

func writeProviderGate(rc *model.RequestContext, result model.PolicyGateResult) {
	if rc == nil {
		return
	}
	rc.ProviderGate = result
}

func dedupeStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func toInt64(v any) int64 {
	switch val := v.(type) {
	case int64:
		return val
	case int:
		return int64(val)
	case float64:
		return int64(val)
	default:
		return 0
	}
}

// budgetSlotTag returns the Redis Cluster hash-tag content used to pin a
// budget policy's pending + settled counters onto the same slot. Derived
// from policy_id (which is unique per policy and stable across requests),
// falling back to scope:scope_id:period_id when policy_id is empty.
func budgetSlotTag(policy model.EffectivePolicy) string {
	if id := strings.TrimSpace(policy.PolicyID); id != "" {
		return id
	}
	parts := []string{policy.Scope, policy.ScopeID, policy.PeriodID}
	return strings.Join(filterEmpty(parts), ":")
}

func filterEmpty(parts []string) []string {
	out := parts[:0]
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ensureSlotTag injects a `{<tag>}` Redis Cluster hash-tag fragment into
// key if no `{...}` hash tag already exists. Redis Cluster slot routing
// hashes only the substring between the first `{` and the first `}` after
// it, so injecting one anywhere in the key is sufficient. We prepend so
// the rewritten key remains readable at a glance:
//
//	gw2:budget:provider:openai:tokens_total:2026-05:pending
//	→ gw2:budget:{budget.provider.openai.monthly}:provider:openai:...
//
// If the key is empty (no template materialized), return as-is.
func ensureSlotTag(key, tag string) string {
	if key == "" || tag == "" {
		return key
	}
	if strings.Contains(key, "{") && strings.Contains(key, "}") {
		// Already tagged. Trust the publisher's tag (don't double-tag —
		// only the first {...} matters for slot routing anyway).
		return key
	}
	// Inject after the "gw2:<family>:" prefix when present so the tag
	// sits at a stable position; otherwise prepend.
	if idx := strings.Index(key, ":"); idx >= 0 {
		// Find the second `:` so we keep "gw2:budget:" / "gw2:rl:" intact.
		if idx2 := strings.Index(key[idx+1:], ":"); idx2 >= 0 {
			head := key[:idx+1+idx2+1] // includes the second `:`
			return head + "{" + tag + "}:" + key[idx+1+idx2+1:]
		}
	}
	return "{" + tag + "}" + key
}
