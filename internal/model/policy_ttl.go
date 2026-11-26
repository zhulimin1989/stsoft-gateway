package model

import (
	"strconv"
	"strings"
	"time"
)

const (
	legacyPolicyTTL       = 31 * 24 * time.Hour
	defaultPolicyTTLGrace = 14 * 24 * time.Hour
)

// PolicyRetentionTTL returns how long the current period counters should stay
// alive in Redis. The TTL is anchored to the end of the current period plus a
// grace window so late finalize / reconcile still have somewhere to land.
//
// A zero duration means "persist" (lifetime or contract-without-end), which is
// intentionally safer than silently expiring long-period counters.
func PolicyRetentionTTL(policy EffectivePolicy, now time.Time) time.Duration {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}

	grace := policyTTLGrace(policy)
	switch strings.ToLower(strings.TrimSpace(policy.PeriodKind)) {
	case "", "default":
		return legacyPolicyTTL
	case "daily":
		end := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
		return ttlUntil(end, now, grace)
	case "monthly", "calendar_month":
		end := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC)
		return ttlUntil(end, now, grace)
	case "yearly", "calendar_year":
		end := time.Date(now.Year()+1, time.January, 1, 0, 0, 0, 0, time.UTC)
		return ttlUntil(end, now, grace)
	case "lifetime":
		return 0
	case "contract":
		if end, ok := parsePolicyContractEnd(policy); ok {
			return ttlUntil(end.UTC(), now, grace)
		}
		return 0
	default:
		return legacyPolicyTTL
	}
}

func PolicyRetentionTTLSeconds(policy EffectivePolicy, now time.Time) int {
	ttl := PolicyRetentionTTL(policy, now)
	if ttl <= 0 {
		return 0
	}
	secs := int((ttl + time.Second - 1) / time.Second)
	if secs < 1 {
		return 1
	}
	return secs
}

func PolicyRetentionTTLMillis(policy EffectivePolicy, now time.Time) int64 {
	ttl := PolicyRetentionTTL(policy, now)
	if ttl <= 0 {
		return 0
	}
	ms := ttl.Milliseconds()
	if ms < 1 {
		return 1
	}
	return ms
}

func ttlUntil(end, now time.Time, grace time.Duration) time.Duration {
	if grace < 0 {
		grace = 0
	}
	if !end.After(now) {
		return grace
	}
	return end.Sub(now) + grace
}

func policyTTLGrace(policy EffectivePolicy) time.Duration {
	raw := strings.TrimSpace(policy.Meta["rollover_ttl_days"])
	if raw == "" {
		return defaultPolicyTTLGrace
	}
	days, err := strconv.Atoi(raw)
	if err != nil || days <= 0 {
		return defaultPolicyTTLGrace
	}
	return time.Duration(days) * 24 * time.Hour
}

func parsePolicyContractEnd(policy EffectivePolicy) (time.Time, bool) {
	raw := strings.TrimSpace(policy.Meta["contract_end_at"])
	if raw != "" {
		if ts, err := time.Parse(time.RFC3339, raw); err == nil {
			return ts, true
		}
	}
	raw = strings.TrimSpace(policy.Meta["contract_end_unix"])
	if raw != "" {
		if unix, err := strconv.ParseInt(raw, 10, 64); err == nil && unix > 0 {
			return time.Unix(unix, 0).UTC(), true
		}
	}
	return time.Time{}, false
}
