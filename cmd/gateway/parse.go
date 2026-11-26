package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/model"
)

// fatal writes a JSON-formatted fatal record directly to stderr and exits
// with code 1. Bypasses the zap diode buffer so the failure reason is not
// lost to async truncation when os.Exit short-circuits deferred Sync.
// Same JSON shape as the rest of the gateway log stream so CloudWatch
// queries / filters keep working.
func fatal(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	rec := struct {
		Level   string `json:"level"`
		Time    string `json:"time"`
		Msg     string `json:"msg"`
		Service string `json:"service"`
	}{"fatal", time.Now().UTC().Format(time.RFC3339Nano), msg, "gateway"}
	b, _ := json.Marshal(rec)
	fmt.Fprintln(os.Stderr, string(b))
	os.Exit(1)
}

func parseProviderCCPolicyLimits(policies []model.EffectivePolicy) map[string]int {
	return parseScopedCCPolicyLimits(policies, "provider")
}

// PR-22AU+AW+AY: parseProviderAccountCCPolicyLimits was removed alongside
// the entire account-scoped concurrency dimension; the parser below is
// kept for the surviving "provider" scope only.

func parseScopedCCPolicyLimits(policies []model.EffectivePolicy, scope string) map[string]int {
	if len(policies) == 0 {
		return nil
	}
	result := make(map[string]int)
	for _, policy := range policies {
		if policy.PolicyType != "concurrency" || policy.ControlSemantic != "lease" || policy.Scope != scope || policy.Metric != "cc" || policy.LimitValue <= 0 {
			continue
		}
		limit := int(policy.LimitValue)
		if existing, ok := result[policy.ScopeID]; ok && existing > 0 && existing < limit {
			continue
		}
		result[policy.ScopeID] = limit
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

func mergeCCLimits(left map[string]int, right map[string]int) map[string]int {
	if len(left) == 0 && len(right) == 0 {
		return nil
	}
	out := make(map[string]int, len(left)+len(right))
	for key, limit := range left {
		if limit > 0 {
			out[key] = limit
		}
	}
	for key, limit := range right {
		if limit > 0 {
			out[key] = limit
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func splitComma(s string) []string {
	var parts []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}

func getEnvOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// resolveEnv returns the deployment-tier label, with precedence:
//
//   1. GATEWAY_ENV env (production deployment manifest injects here)
//   2. yaml `environment:` field (local gateway.local.yaml sets "dev")
//   3. "production" fallback (safest default — gates plaintext+mock)
//
// PR-22L 2026-05-18: previously this was env-only, so local devs had to
// remember to export GATEWAY_ENV=dev. Now gateway.local.yaml carries
// `environment: "dev"` and no env override is needed for local runs.
func resolveEnv(cfg *infra.Config) string {
	if v := strings.TrimSpace(os.Getenv("GATEWAY_ENV")); v != "" {
		return v
	}
	if cfg != nil && strings.TrimSpace(cfg.Environment) != "" {
		return strings.TrimSpace(cfg.Environment)
	}
	return "production"
}

// resolveNodeID returns the gateway pod identifier, preferring NODE_ID
// env (set by k8s downward API), then os.Hostname() as fallback. Mirrors
// the same precedence already used by wire_infra.go's slog setup.
func resolveNodeID() string {
	if v := strings.TrimSpace(os.Getenv("NODE_ID")); v != "" {
		return v
	}
	if h, err := os.Hostname(); err == nil {
		return h
	}
	return ""
}

// resolveRegion returns the deployment region, preferring GATEWAY_REGION
// (gateway-specific override) then AWS_REGION (the standard env most
// AWS deployments already inject). Empty string when neither is set.
func resolveRegion() string {
	if v := strings.TrimSpace(os.Getenv("GATEWAY_REGION")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("AWS_REGION")); v != "" {
		return v
	}
	return ""
}

func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
