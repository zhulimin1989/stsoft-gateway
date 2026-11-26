package auth

import (
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tokenplatform/gateway/internal/model"
)

// suspiciousLowTPMWarned dedupes the "TPM limit looks like RPM" warn so
// the production slog isn't churned by every request that matches the
// same misconfigured policy. Key shape: policy_id + ":" + limit_value.
// If publisher rewrites the same policy_id with a different limit, the
// new tuple warns again — exactly the desired "warn on each distinct
// misconfiguration" semantic.
var suspiciousLowTPMWarned sync.Map

// suspiciousLowTPMThreshold is the limit_value below which a TPM policy
// almost certainly came from an operator typing an RPM number into a TPM
// field. estimateTokens (tpm_checker.go) floors a default Chat Completions
// request without explicit max_tokens at bodySize/4 + 4096/2 = ~2048
// output + ≥ 1 input. Any TPM below 4096 effectively rejects every
// default request — usually not what the operator intended.
const suspiciousLowTPMThreshold = 4096

func resolveRateLimitPolicies(rc *model.RequestContext) []model.EffectivePolicy {
	matched := ensureMatchedPolicies(rc)
	if matched == nil {
		return nil
	}
	return matched.RateLimit
}

func resolveConcurrencyPolicies(rc *model.RequestContext) []model.EffectivePolicy {
	if rc == nil || rc.Meta == nil {
		return nil
	}
	matched := ensureMatchedPolicies(rc)
	if matched == nil {
		return nil
	}
	return matched.Concurrency
}

func ensureMatchedPolicies(rc *model.RequestContext) *model.PolicyMatchSet {
	if rc == nil || rc.Meta == nil {
		return nil
	}
	if rc.MatchedPolicies.Resolved {
		return &rc.MatchedPolicies
	}
	now := time.Now().UTC()
	var rateLimitPolicies []model.EffectivePolicy
	var concurrencyPolicies []model.EffectivePolicy
	seenRateLimit := map[string]struct{}{}
	seenConcurrency := map[string]struct{}{}

	for _, policy := range rc.Meta.Policies {
		switch policy.PolicyType {
		case "rate_limit":
			if !matchesRateLimitPolicy(policy, rc, now) {
				continue
			}
			resolved := materializeEffectivePolicy(policy, now, rc.RequestID)
			if !isRateLimitEffectivePolicy(resolved) {
				continue
			}
			if policyAlreadyAdded(seenRateLimit, resolved.PolicyID, resolved.RuntimeKeys.CountKey, "") {
				continue
			}
			rateLimitPolicies = append(rateLimitPolicies, resolved)
		case "concurrency":
			if !matchesConcurrencyPolicy(policy, rc, now) {
				continue
			}
			resolved := materializeEffectivePolicy(policy, now, rc.RequestID)
			if !isConcurrencyEffectivePolicy(resolved) {
				continue
			}
			if policyAlreadyAdded(seenConcurrency, resolved.PolicyID, resolved.RuntimeKeys.CountKey, "") {
				continue
			}
			concurrencyPolicies = append(concurrencyPolicies, resolved)
		}
	}

	rc.MatchedPolicies = model.PolicyMatchSet{
		Resolved:    true,
		RateLimit:   rateLimitPolicies,
		Concurrency: concurrencyPolicies,
	}
	return &rc.MatchedPolicies
}

func matchesRateLimitPolicy(policy model.EffectivePolicy, rc *model.RequestContext, now time.Time) bool {
	metric := normalizeRateLimitMetric(policy.Metric)
	switch metric {
	case "rpm", "tpm":
	default:
		return false
	}
	if policy.Unlimited || policy.LimitValue <= 0 {
		return false
	}
	if strings.TrimSpace(policy.Window) == "" {
		return false
	}
	if !matchesCommonPolicyConditions(policy, rc, now) {
		return false
	}
	warnIfSuspiciousLowTPM(policy, metric)
	return true
}

// warnIfSuspiciousLowTPM logs once per (policy_id, limit_value) tuple when
// a TPM policy's limit is below suspiciousLowTPMThreshold (4096). The
// canonical cause is an operator typing an RPM-style request count
// (e.g. 60) into a TPM field — TPM=60 cannot admit any real call because
// estimateTokens floors at bodySize/4 + 4096/2 for default requests.
// Logging at the matcher (rather than KeyMeta-load time) means the warn
// fires for every reachable misconfigured policy without depending on
// publisher tooling.
func warnIfSuspiciousLowTPM(policy model.EffectivePolicy, metric string) {
	if metric != "tpm" || policy.LimitValue <= 0 || policy.LimitValue >= suspiciousLowTPMThreshold {
		return
	}
	key := policy.PolicyID + ":" + strconv.FormatInt(policy.LimitValue, 10)
	if _, loaded := suspiciousLowTPMWarned.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	slog.Warn("suspiciously low TPM limit — unit is tokens, not requests",
		"policy_id", policy.PolicyID,
		"limit_value", policy.LimitValue,
		"scope", policy.Scope,
		"scope_id", policy.ScopeID,
		"threshold", suspiciousLowTPMThreshold,
		"hint", "TPM counts tokens per window; a default Chat Completions request estimates ≥ 2048 output tokens. Did you mean RPM?",
	)
}

func matchesConcurrencyPolicy(policy model.EffectivePolicy, rc *model.RequestContext, now time.Time) bool {
	if normalizeConcurrencyMetric(policy.Metric) != "cc" {
		return false
	}
	if policy.Unlimited || policy.LimitValue <= 0 {
		return false
	}
	return matchesCommonPolicyConditions(policy, rc, now)
}

func matchesCommonPolicyConditions(policy model.EffectivePolicy, rc *model.RequestContext, now time.Time) bool {
	if !matchesPolicySubject(policy, rc) {
		return false
	}
	if len(policy.Conditions.Models) > 0 && !modelInScope(rc.Model, policy.Conditions.Models) {
		return false
	}
	if len(policy.Conditions.Protocols) > 0 && !valueInScope(rc.InboundProtocol, policy.Conditions.Protocols) {
		return false
	}
	if len(policy.Conditions.CallTypes) > 0 && !valueInScope(rc.CallType, policy.Conditions.CallTypes) {
		return false
	}
	if len(policy.Conditions.Providers) > 0 {
		if rc.ProviderID == "" || !valueInScope(rc.ProviderID, policy.Conditions.Providers) {
			return false
		}
	}
	return withinEffectiveTime(now, policy.Conditions.EffectiveFrom, policy.Conditions.EffectiveTo)
}

// matchesPolicySubject enforces the design §7.3 step "按 Scope + ScopeID 判断是否命中".
// KeyMeta.Policies typically contains policies that the control-server has
// already pre-scoped to this key — but provider/account/model-scoped policies
// only apply when the request is actually routed there.
func matchesPolicySubject(policy model.EffectivePolicy, rc *model.RequestContext) bool {
	scope := strings.TrimSpace(policy.Scope)
	scopeID := strings.TrimSpace(policy.ScopeID)
	if scope == "" || scopeID == "" {
		return true
	}
	// Identity / routing scopes owned by the gateway runtime itself.
	switch scope {
	case "key":
		return rc.KeyID == "" || rc.KeyID == scopeID
	case "provider":
		// Provider not yet bound at admission time → defer match to provider-side gate.
		return rc.ProviderID == "" || rc.ProviderID == scopeID
	case "provider_account":
		return true
	case "model":
		return rc.Model == "" || rc.Model == scopeID
	}
	// Business-side scopes: look up the corresponding key in the opaque
	// ScopeAttrs map. The caller controls which dimensions exist; gateway
	// treats every dimension equally. Empty stored value = "scope undeclared"
	// → treat as match (defensive; admission still goes through the policy).
	v := rc.ScopeAttrs[scopeAttrKey(scope)]
	return v == "" || v == scopeID
}

// scopeAttrKey maps a policy scope name to its lookup key in ScopeAttrs.
// Most caller-side dimensions name themselves with an "_id" suffix
// (tenant_id / workspace_id / app_id / region_id / ...); the policy scope
// strips the suffix for the typed concept ("tenant" / "workspace" / ...).
// scopeAttrKey closes that gap without baking specific dimension names
// into gateway code.
func scopeAttrKey(scope string) string {
	if strings.HasSuffix(scope, "_id") {
		return scope
	}
	return scope + "_id"
}

func valueInScope(value string, scope []string) bool {
	value = strings.TrimSpace(strings.ToLower(value))
	if value == "" {
		return false
	}
	for _, item := range scope {
		if value == strings.ToLower(strings.TrimSpace(item)) {
			return true
		}
	}
	return false
}

func withinEffectiveTime(now time.Time, from, to string) bool {
	if strings.TrimSpace(from) == "" && strings.TrimSpace(to) == "" {
		return true
	}
	start, err := time.Parse(time.RFC3339, from)
	if err != nil {
		return false
	}
	end, err := time.Parse(time.RFC3339, to)
	if err != nil {
		return false
	}
	return !now.Before(start) && !now.After(end)
}

func materializeEffectivePolicy(policy model.EffectivePolicy, now time.Time, holderID string) model.EffectivePolicy {
	out := policy
	periodID := strings.TrimSpace(out.PeriodID)
	if periodID == "" {
		periodID = computePeriodID(out, now)
		out.PeriodID = periodID
	}
	windowID := computeWindowID(out.Window, now)
	replacements := map[string]string{
		"scope":     out.Scope,
		"scope_id":  out.ScopeID,
		"metric":    out.Metric,
		"window":    out.Window,
		"period_id": periodID,
		"window_id": windowID,
		"holder_id": holderID,
	}
	out.RuntimeKeys = materializeRuntimeKeys(out.RuntimeKeys, replacements)
	return out
}

func materializeRuntimeKeys(keys model.PolicyRuntimeKeys, replacements map[string]string) model.PolicyRuntimeKeys {
	out := keys
	if out.PendingKey == "" {
		out.PendingKey = buildRuntimeKey(out.Family, out.PendingSuffix, replacements)
	}
	if out.SettledKey == "" {
		out.SettledKey = buildRuntimeKey(out.Family, out.SettledSuffix, replacements)
	}
	if out.CountKey == "" {
		out.CountKey = buildRuntimeKey(out.Family, out.CountSuffix, replacements)
	}
	if out.LeaseKey == "" {
		out.LeaseKey = buildRuntimeKey(out.Family, out.LeaseSuffix, replacements)
	}
	if out.MetaKey == "" {
		out.MetaKey = buildRuntimeKey(out.Family, out.MetaSuffix, replacements)
	}
	return out
}

func buildRuntimeKey(family, suffix string, replacements map[string]string) string {
	suffix = strings.TrimSpace(suffix)
	if suffix == "" {
		return ""
	}
	if strings.HasPrefix(suffix, "gw2:") {
		return suffix
	}
	resolved := suffix
	for key, value := range replacements {
		resolved = strings.ReplaceAll(resolved, "{"+key+"}", value)
	}
	if strings.Contains(resolved, "{") {
		return ""
	}
	family = strings.TrimSpace(family)
	if family == "" {
		return resolved
	}
	return "gw2:" + family + ":" + strings.TrimPrefix(resolved, ":")
}

func computePeriodID(policy model.EffectivePolicy, now time.Time) string {
	switch strings.ToLower(strings.TrimSpace(policy.PeriodKind)) {
	case "", "default":
		return ""
	case "daily":
		return now.UTC().Format("2006-01-02")
	case "monthly", "calendar_month":
		return now.UTC().Format("2006-01")
	case "yearly", "calendar_year":
		return now.UTC().Format("2006")
	case "lifetime":
		return "lifetime"
	case "contract":
		contractID := strings.TrimSpace(policy.Meta["contract_id"])
		if contractID == "" {
			return ""
		}
		return "contract:" + contractID
	default:
		return ""
	}
}

func computeWindowID(window string, now time.Time) string {
	d := parseWindowDuration(window)
	if d <= 0 {
		return ""
	}
	return strconv.FormatInt(now.UTC().Unix()/int64(d.Seconds()), 10)
}

func parseWindowDuration(window string) time.Duration {
	window = strings.TrimSpace(strings.ToLower(window))
	switch window {
	case "1m", "60s":
		return time.Minute
	case "5m", "300s":
		return 5 * time.Minute
	case "15m", "900s":
		return 15 * time.Minute
	case "1h", "60m", "3600s":
		return time.Hour
	case "24h", "1d", "1440m", "86400s":
		return 24 * time.Hour
	default:
		d, err := time.ParseDuration(window)
		if err != nil {
			return 0
		}
		return d
	}
}

func policyAlreadyAdded(seen map[string]struct{}, policyID, pendingKey, settledKey string) bool {
	key := strings.TrimSpace(policyID)
	if key == "" {
		key = pendingKey + "|" + settledKey
	}
	if key == "|" {
		return false
	}
	if _, ok := seen[key]; ok {
		return true
	}
	seen[key] = struct{}{}
	return false
}

func normalizeRateLimitMetric(metric string) string {
	switch strings.ToLower(strings.TrimSpace(metric)) {
	case "request", "requests", "requests_total", "rpm":
		return "rpm"
	case "token", "tokens", "tokens_total", "tpm":
		return "tpm"
	default:
		return metric
	}
}

func normalizeConcurrencyMetric(metric string) string {
	switch strings.ToLower(strings.TrimSpace(metric)) {
	case "cc", "concurrency":
		return "cc"
	default:
		return metric
	}
}

func isRateLimitEffectivePolicy(policy model.EffectivePolicy) bool {
	if policy.LimitValue <= 0 || strings.TrimSpace(policy.RuntimeKeys.CountKey) == "" {
		return false
	}
	switch normalizeRateLimitMetric(policy.Metric) {
	case "rpm", "tpm":
		return true
	default:
		return false
	}
}

func isConcurrencyEffectivePolicy(policy model.EffectivePolicy) bool {
	return policy.LimitValue > 0 && strings.TrimSpace(policy.RuntimeKeys.CountKey) != "" && normalizeConcurrencyMetric(policy.Metric) == "cc"
}
