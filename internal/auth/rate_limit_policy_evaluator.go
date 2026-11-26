package auth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tokenplatform/gateway/internal/engine"
	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// derivePrevCountKey computes the previous window's CountKey for a
// rate-limit policy by re-running buildRuntimeKey with the
// `window_id` placeholder bound to (now - windowDuration). Used by
// the sliding-window-counter algorithm in luaRateLimitWindow.
//
// Returns "" when the policy has no CountSuffix template (i.e.
// CountKey was provided pre-materialized without a {window_id}
// placeholder, in which case there is no notion of "previous window"
// and the Lua treats prev_count as 0). #51-1 / #59 2026-05-26.
func derivePrevCountKey(policy model.EffectivePolicy, now time.Time) string {
	d := parseWindowDuration(policy.Window)
	if d <= 0 {
		return ""
	}
	suffix := policy.RuntimeKeys.CountSuffix
	if suffix == "" {
		return ""
	}
	prevWindowID := computeWindowID(policy.Window, now.Add(-d))
	if prevWindowID == "" {
		return ""
	}
	periodID := policy.PeriodID
	if periodID == "" {
		periodID = computePeriodID(policy, now)
	}
	replacements := map[string]string{
		"scope":     policy.Scope,
		"scope_id":  policy.ScopeID,
		"metric":    policy.Metric,
		"window":    policy.Window,
		"period_id": periodID,
		"window_id": prevWindowID,
		"holder_id": "",
	}
	return buildRuntimeKey(policy.RuntimeKeys.Family, suffix, replacements)
}

// luaRateLimitWindow is the canonical evaluator-side rate-limit script,
// implementing a sliding-window-counter algorithm (Cloudflare-style).
//
// 2026-05-27 cluster-compat: this script now runs PER POLICY (one EVAL
// per policy). The previous "combined" multi-policy form built KEYS with
// 2N entries spanning N policies — and on Redis Cluster, keys from
// different policies (different `scope_id`s) routed to different hash
// slots, so the combined EVAL hit CROSSSLOT. Per-policy EVAL guarantees
// the two keys involved (curr+prev) hash to the same slot because they
// share the {<scope_id>} hashtag injected by pinSlotHashtag (see
// evaluator code below); the trade-off is N round-trips instead of one,
// acceptable because N is typically ≤ a handful per request.
//
// KEYS layout: exactly 2 keys, with shared hashtag for slot pinning.
//
//	KEYS[1] = current window counter key
//	KEYS[2] = previous window counter key
//
// ARGV layout: 5 args.
//
//	ARGV[1] = limit      (int, 0 = no-op)
//	ARGV[2] = incr       (int)
//	ARGV[3] = window_ms  (int)
//	ARGV[4] = name       (string, evaluator name — "rpm"/"tpm"/...)
//	ARGV[5] = policy_id
//
// Returns {1, "", 0, ""} on pass.
// Returns {0, name, effective_attempted, policy_id} on reject
// where effective_attempted = round(prev * prev_weight) + cur + incr.
//
// Sliding-window algorithm:
//
//	now_ms = redis TIME
//	elapsed = now_ms mod window_ms
//	prev_weight = (window_ms - elapsed) / window_ms
//	effective = round(prev_count * prev_weight) + curr_count
//	if effective + incr > limit: reject (do NOT incr)
//	else: INCRBY curr, PEXPIRE curr to 2*window_ms (so prev window
//	      survives one more cycle for the next bucket's weighting)
//
// 2026-05-26 #51-1 / #59 invariants preserved:
//   - Sliding-window replaces fixed-window 2× burst at boundary.
//
// 2026-05-26 #55 invariant preserved:
//   - Rejected requests do NOT increment curr counter.
//
// Atomicity note (cluster-compat trade-off): per-policy EVAL means the
// rejection of policy K does NOT roll back increments already committed
// by policies 1..K-1 in the same request. With the pre-fix combined
// EVAL, all-or-nothing semantics held inside one Lua call. Now a
// request that passes RPM but fails TPM will leave the RPM counter
// incremented. This matches user-perception (the request was rejected
// once, not twice) but slightly over-counts RPM. The over-count is
// bounded to incr (typically 1 for RPM, ≤max_tokens for TPM) and the
// window TTL bounds the staleness. The alternative — two-phase commit
// across slots — would multiply round-trips and reintroduce correctness
// risk on partial failures. We accept the over-count for now.
const luaRateLimitWindow = `
local curr_key  = KEYS[1]
local prev_key  = KEYS[2]
local limit     = tonumber(ARGV[1])
local incr      = tonumber(ARGV[2])
local window_ms = tonumber(ARGV[3])
local name      = ARGV[4]
local pid       = ARGV[5]

if limit <= 0 then
    return {1, '', 0, ''}
end

local server_time = redis.call('TIME')
local now_ms = tonumber(server_time[1]) * 1000 + math.floor(tonumber(server_time[2]) / 1000)
local curr_count = tonumber(redis.call('GET', curr_key) or '0')
local prev_count = tonumber(redis.call('GET', prev_key) or '0')
local effective  = curr_count
if window_ms > 0 then
    local elapsed = now_ms % window_ms
    local prev_weight = (window_ms - elapsed) / window_ms
    effective = math.floor(prev_count * prev_weight + 0.5) + curr_count
end
if effective + incr > limit then
    return {0, name, effective + incr, pid}
end
local new = redis.call('INCRBY', curr_key, incr)
if window_ms > 0 and new == incr then
    -- 2× window TTL so the curr key survives long enough to
    -- serve as the prev key in the next window cycle.
    redis.call('PEXPIRE', curr_key, window_ms * 2)
end
return {1, '', 0, ''}
`

// pinSlotHashtag injects a Redis Cluster hashtag `{tag}` into key so
// that two distinct keys sharing the same tag land in the same hash
// slot. Redis takes the FIRST `{...}` segment in a key as the slot
// hashtag.
//
// Insertion strategy: place the `{tag}` segment immediately after the
// `gw2:<family>:` prefix (e.g. `gw2:rl:` or `gw2:budget:`). Keys that
// already contain a `{...}` hashtag are returned unchanged (the first
// hashtag wins). Keys that don't fit the `gw2:<family>:` shape are
// returned with the hashtag prepended.
//
// Why mid-key insertion instead of prepend: existing infrastructure
// (KEYS pattern scanners, ExpireRateLimitCounters test mock, ops dump
// tooling) keys off the `gw2:rl:` / `gw2:budget:` prefix. Mid-insertion
// preserves that prefix so downstream consumers don't need to be
// retaught.
//
// The tag itself is sourced from a field IDENTICAL across the keys we
// want to co-locate (curr+prev for one rate-limit policy share the
// same scope_id; pending+settled for one budget policy share the same
// policy_id), so the resulting two keys reliably hash to the same slot.
//
// 2026-05-27 cluster-compat fix: pre-fix code emitted bare keys with
// `{scope_id}` placeholders that were Go-template artifacts, not
// Redis hashtags — different scope_ids hashed to different slots, so
// the combined per-request EVAL on N policies tripped CROSSSLOT.
func pinSlotHashtag(tag, key string) string {
	if tag == "" || key == "" {
		return key
	}
	// If the key already carries a hashtag, leave it alone — the first
	// `{...}` wins and re-injection would be redundant/confusing.
	if i := indexOfHashtagOpen(key); i >= 0 {
		return key
	}
	// Insert after `gw2:<family>:` when present, else prepend.
	if rest, ok := stripGw2FamilyPrefix(key); ok {
		prefix := key[:len(key)-len(rest)]
		return prefix + "{" + tag + "}:" + rest
	}
	return "{" + tag + "}:" + key
}

// indexOfHashtagOpen returns the first index of a Redis-style hashtag
// `{x}` opening brace where the matching `}` comes before any later
// chars (i.e. a non-empty, non-trivially-malformed hashtag). Returns -1
// if no hashtag is present.
func indexOfHashtagOpen(s string) int {
	open := -1
	for i := 0; i < len(s); i++ {
		if s[i] == '{' {
			open = i
			continue
		}
		if s[i] == '}' && open >= 0 && i > open+1 {
			return open
		}
	}
	return -1
}

// stripGw2FamilyPrefix returns the remainder of key after `gw2:<word>:`
// (e.g. `gw2:rl:` or `gw2:budget:`) and true on match; "", false otherwise.
func stripGw2FamilyPrefix(key string) (string, bool) {
	const head = "gw2:"
	if len(key) <= len(head) || key[:len(head)] != head {
		return "", false
	}
	rest := key[len(head):]
	// Find the next ':' which closes the family segment.
	for i := 0; i < len(rest); i++ {
		if rest[i] == ':' {
			return rest[i+1:], true
		}
	}
	return "", false
}

// redisRateLimitPolicyEvaluator implements RateLimitAdmissionEvaluator on top of Redis.
// It is the canonical evaluator the registry now points at; the legacy
// the legacy CombinedRateLimiter has been deleted as part of the unified
// Policy refactor.
type redisRateLimitPolicyEvaluator struct {
	redis infra.RedisClient
	// nowFn returns the wall-clock used to derive the previous-window
	// key for sliding-window-counter math. Default time.Now in
	// production; tests inject a fake clock so the gateway-derived
	// prev_key and the Lua's TIME-derived elapsed compute against the
	// same reference frame. #51-1 / #59 2026-05-26.
	nowFn func() time.Time
}

func newRedisRateLimitPolicyEvaluator(redis infra.RedisClient) *redisRateLimitPolicyEvaluator {
	return &redisRateLimitPolicyEvaluator{redis: redis, nowFn: time.Now}
}

func (e *redisRateLimitPolicyEvaluator) Name() string { return "redis_rate_limit_policy_evaluator" }

func (e *redisRateLimitPolicyEvaluator) Supports(policy model.EffectivePolicy) bool {
	return isRateLimitEffectivePolicy(policy)
}

func (e *redisRateLimitPolicyEvaluator) EvaluateRateLimit(ctx context.Context, req RateLimitAdmissionRequest) (*RateLimitAdmissionResult, error) {
	result := &RateLimitAdmissionResult{}
	if len(req.Policies) == 0 || e.redis == nil {
		return result, nil
	}

	windowMs := req.WindowMillis
	if windowMs <= 0 {
		windowMs = 60000
	}
	// Server-side now anchors prev-key derivation. Lua uses redis TIME
	// for the elapsed-in-window weight; using the same now here keeps
	// the gateway-derived prev_key aligned with the boundary the Lua
	// will compute. nowFn defaults to time.Now in production, injected
	// in tests via the fake-clock fixture.
	nowFn := e.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	// 2026-05-27 cluster-compat: EVAL once per policy. Pre-fix code
	// batched all policies into one EVAL with 2N keys, which on Redis
	// Cluster tripped CROSSSLOT because different policies' scope_ids
	// hashed to different slots. Per-policy EVAL with hashtag pinning
	// (pinSlotHashtag below) keeps each EVAL's two keys in the same
	// slot. See luaRateLimitWindow comments for atomicity trade-off
	// across policies in one request.
	planned := make([]model.RateLimitReservation, 0, len(req.Policies))
	decisions := make([]model.PolicyDecision, 0, len(req.Policies))

	for _, policy := range req.Policies {
		incr := 1
		metric := normalizeRateLimitMetric(policy.Metric)
		switch metric {
		case "tpm":
			if req.Estimated <= 0 {
				continue
			}
			incr = req.Estimated
		}

		// Slot pinning: tag = scope_id so curr+prev for THIS policy
		// share the same hashtag. Falls back to policy_id if scope_id
		// is empty (defensive — Validate() rejects empty scope_id, but
		// a forgiving fallback costs nothing).
		tag := policy.ScopeID
		if tag == "" {
			tag = policy.PolicyID
		}
		currKey := pinSlotHashtag(tag, policy.RuntimeKeys.CountKey)
		prevKey := pinSlotHashtag(tag, derivePrevCountKey(policy, now))

		args := []any{policy.LimitValue, incr, windowMs, metric, policy.PolicyID}
		raw, err := e.redis.Eval(ctx, luaRateLimitWindow, []string{currKey, prevKey}, args...)
		if err != nil {
			// #67 (2026-05-27): observability — distinguish "evaluator
			// couldn't run" from "limit exceeded" in PolicyDecision[] so
			// the RequestEvent downstream can answer "was the request
			// rejected because limit X actually fired, or because Redis
			// timed out / errored evaluating limit X?". Pre-fix the err
			// returned with no per-policy detail; events only showed
			// "context deadline exceeded" + matched_policy_ids set
			// (the matched set, not the failed-on-this-one).
			//
			// Fail-closed behaviour unchanged: still returns err so the
			// gate rejects. Whether to fail-open on rate-limiter Redis
			// outage is a separate policy question.
			decisionBasis := "evaluator_error"
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				decisionBasis = "evaluator_timeout"
			}
			decisions = append(decisions, model.PolicyDecision{
				PolicyID:        policy.PolicyID,
				PolicyType:      policy.PolicyType,
				ControlSemantic: policy.ControlSemantic,
				Result:          "reject",
				DecisionBasis:   decisionBasis,
				LimitValue:      policy.LimitValue,
				AdditionalContext: map[string]any{
					"limit_dimension": metric,
					"scope":           policy.Scope,
					"scope_id":        policy.ScopeID,
					"error":           err.Error(),
				},
			})
			result.Decisions = decisions

			var requestID, clientRequestID, keyID string
			if req.RequestContext != nil {
				requestID = req.RequestContext.RequestID
				clientRequestID = req.RequestContext.ClientRequestID
				keyID = req.RequestContext.KeyID
			}
			slog.Warn("rate limit evaluator failed",
				"request_id", requestID,
				"client_request_id", clientRequestID,
				"key_id", keyID,
				"policy_id", policy.PolicyID,
				"metric", metric,
				"scope", policy.Scope,
				"scope_id", policy.ScopeID,
				"decision_basis", decisionBasis,
				"error", err,
			)
			return result, err
		}
		values, ok := raw.([]any)
		if !ok || len(values) < 1 {
			return result, fmt.Errorf("unexpected rate limit eval result")
		}

		if engine.ToInt64(values[0]) == 0 {
			// First-policy rejection: short-circuit. Earlier policies in
			// this iteration already passed (and their counters were
			// incremented inside Lua); we accept that as a known
			// cluster-compat trade-off (see luaRateLimitWindow atomicity
			// note). Build a synthesized decisions[] that marks ALL
			// pending policies as not-yet-evaluated except the failed one
			// — we don't fabricate "pass" decisions for policies we
			// didn't check after the failed one.
			failedName := metric
			current := int64(0)
			failedPolicyID := policy.PolicyID
			if len(values) >= 2 {
				if s, ok := values[1].(string); ok && s != "" {
					failedName = s
				}
			}
			if len(values) >= 3 {
				current = engine.ToInt64(values[2])
			}
			if len(values) >= 4 {
				if s, ok := values[3].(string); ok && s != "" {
					failedPolicyID = s
				}
			}
			decisions = append(decisions, model.PolicyDecision{
				PolicyID:        policy.PolicyID,
				PolicyType:      policy.PolicyType,
				ControlSemantic: policy.ControlSemantic,
				Result:          "reject",
				DecisionBasis:   "limit_exceeded",
				LimitValue:      policy.LimitValue,
				UsedAfter:       current,
				AdditionalContext: map[string]any{
					"limit_dimension": failedName,
					"current_count":   current,
				},
			})
			result.Decisions = decisions

			var requestID, clientRequestID, keyID string
			if req.RequestContext != nil {
				requestID = req.RequestContext.RequestID
				clientRequestID = req.RequestContext.ClientRequestID
				keyID = req.RequestContext.KeyID
			}
			slog.Warn("policy-driven rate limit exceeded",
				"request_id", requestID,
				"client_request_id", clientRequestID,
				"key_id", keyID,
				"metric", failedName,
				"scope", policy.Scope,
				"scope_id", policy.ScopeID,
				"policy_id", failedPolicyID,
				"current", current,
				"limit", policy.LimitValue,
			)
			return result, rateLimitErrorFor(failedName)
		}

		// Pass — record reservation + decision and continue.
		planned = append(planned, model.RateLimitReservation{
			PolicyID:  policy.PolicyID,
			Scope:     policy.Scope,
			ScopeID:   policy.ScopeID,
			Metric:    metric,
			CountKey:  currKey,
			Window:    policy.Window,
			Increment: incr,
			TTLMillis: windowMs,
		})
		decisions = append(decisions, model.PolicyDecision{
			PolicyID:        policy.PolicyID,
			PolicyType:      policy.PolicyType,
			ControlSemantic: policy.ControlSemantic,
			Result:          "pass",
			LimitValue:      policy.LimitValue,
		})
	}

	result.Decisions = decisions
	result.Reservations = planned
	return result, nil
}

func rateLimitErrorFor(name string) error {
	switch name {
	case "tpm", "tenant_tpm":
		return model.ErrTPMExceeded
	default:
		return model.ErrRateLimited
	}
}
