package ingress

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

const (
	headerRouteProviderOrder = "X-Route-Provider-Order"
	headerRouteAllowFallback = "X-Route-Allow-Fallback"
	headerRouteMaxAttempts   = "X-Route-Max-Attempts"
	headerRouteStrategy      = "X-Route-Strategy"

	// Deprecated aliases retained for older SDKs / clients. Each
	// alias maps to a canonical header; canonical wins when both are
	// present. Clients using these get a 'Warning: 299 ...' header back
	// — see deprecatedRoutingHeaders() and the response writer.
	headerRouteProviderOrderAlias = "X-Provider"                 // → X-Route-Provider-Order
	headerRouteStrategyAlias      = "X-Gateway-Routing-Strategy" // → X-Route-Strategy
)

// deprecatedRoutingAliases keeps the alias→canonical mapping in one place
// so parseRoutePolicy and deprecatedRoutingHeaders never drift.
var deprecatedRoutingAliases = [...]struct {
	alias, canonical string
}{
	{headerRouteProviderOrderAlias, headerRouteProviderOrder},
	{headerRouteStrategyAlias, headerRouteStrategy},
}

func parseRoutePolicy(r *http.Request) *model.RoutePolicy {
	if r == nil {
		return nil
	}

	var policy model.RoutePolicy
	hasValues := false

	// Provider order: canonical first, alias only if canonical absent.
	providerOrderRaw := strings.TrimSpace(r.Header.Get(headerRouteProviderOrder))
	if providerOrderRaw == "" {
		providerOrderRaw = strings.TrimSpace(r.Header.Get(headerRouteProviderOrderAlias))
	}
	if providerOrderRaw != "" {
		for _, part := range strings.Split(providerOrderRaw, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			policy.PreferredProviders = append(policy.PreferredProviders, strings.ToLower(part))
		}
		if len(policy.PreferredProviders) > 0 {
			hasValues = true
		}
	}

	if raw := strings.TrimSpace(r.Header.Get(headerRouteAllowFallback)); raw != "" {
		if v, err := strconv.ParseBool(raw); err == nil {
			policy.AllowFallback = &v
			hasValues = true
		}
	}

	if raw := strings.TrimSpace(r.Header.Get(headerRouteMaxAttempts)); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			policy.MaxAttempts = v
			hasValues = true
		}
	}

	// Strategy: canonical first, alias fallback.
	strategyRaw := strings.TrimSpace(r.Header.Get(headerRouteStrategy))
	if strategyRaw == "" {
		strategyRaw = strings.TrimSpace(r.Header.Get(headerRouteStrategyAlias))
	}
	if strategyRaw != "" {
		policy.Strategy = strings.ToLower(strategyRaw)
		hasValues = true
	}

	if !hasValues {
		return nil
	}
	return &policy
}

// deprecatedRoutingHeaders returns RFC 7234 §5.5 Warning values for each
// deprecated routing alias the client supplied. Empty slice when client
// uses only canonical headers. Caller (HTTP handler) writes each entry as
// a separate 'Warning: 299 - "..."' response header before WriteHeader,
// per RFC. SDKs that surface server warnings (curl -v, openai-python ≥
// 1.40 log layer) get a clear migration hint.
func deprecatedRoutingHeaders(r *http.Request) []string {
	if r == nil {
		return nil
	}
	var warnings []string
	for _, m := range deprecatedRoutingAliases {
		if r.Header.Get(m.alias) != "" {
			warnings = append(warnings, fmt.Sprintf("Deprecated header %q — use %q instead", m.alias, m.canonical))
		}
	}
	return warnings
}
