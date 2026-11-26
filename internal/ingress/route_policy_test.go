package ingress

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseRoutePolicy(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set(headerRouteProviderOrder, "openai, azure")
	req.Header.Set(headerRouteAllowFallback, "false")
	req.Header.Set(headerRouteMaxAttempts, "2")
	req.Header.Set(headerRouteStrategy, "weight")

	policy := parseRoutePolicy(req)
	if policy == nil {
		t.Fatal("expected route policy")
	}
	if len(policy.PreferredProviders) != 2 || policy.PreferredProviders[0] != "openai" || policy.PreferredProviders[1] != "azure" {
		t.Fatalf("unexpected provider order: %v", policy.PreferredProviders)
	}
	if policy.AllowFallback == nil || *policy.AllowFallback {
		t.Fatalf("expected allow_fallback=false, got %+v", policy.AllowFallback)
	}
	if policy.MaxAttempts != 2 {
		t.Fatalf("expected max_attempts=2, got %d", policy.MaxAttempts)
	}
	if policy.Strategy != "weight" {
		t.Fatalf("expected strategy=weight, got %q", policy.Strategy)
	}
}

func TestParseRoutePolicy_EmptyHeaders(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	if policy := parseRoutePolicy(req); policy != nil {
		t.Fatalf("expected nil policy, got %+v", policy)
	}
}

// ---- M-3 / M-9: legacy header aliases (X-Provider, X-Gateway-Routing-Strategy) ----

// X-Provider 是 probe-027 (M-3) 测的 header,代码以 X-Route-Provider-Order 为 canonical;
// 为旧 SDK 兼容加 alias 解析。Verify alias 单独使用时能正确填充 PreferredProviders。
func TestParseRoutePolicy_XProvider_Alias_PopulatesProviderOrder(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("X-Provider", "anthropic, openai")
	policy := parseRoutePolicy(req)
	if policy == nil {
		t.Fatal("expected non-nil policy from X-Provider alias")
	}
	if len(policy.PreferredProviders) != 2 ||
		policy.PreferredProviders[0] != "anthropic" ||
		policy.PreferredProviders[1] != "openai" {
		t.Fatalf("alias did not populate PreferredProviders correctly: %+v", policy.PreferredProviders)
	}
}

// X-Gateway-Routing-Strategy alias for X-Route-Strategy.
func TestParseRoutePolicy_XGatewayRoutingStrategy_Alias_PopulatesStrategy(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("X-Gateway-Routing-Strategy", "cheapest")
	policy := parseRoutePolicy(req)
	if policy == nil {
		t.Fatal("expected non-nil policy from X-Gateway-Routing-Strategy alias")
	}
	if policy.Strategy != "cheapest" {
		t.Fatalf("expected strategy=cheapest, got %q", policy.Strategy)
	}
}

// Canonical wins when both canonical and alias headers present.
func TestParseRoutePolicy_Canonical_WinsOverAlias(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set(headerRouteProviderOrder, "openai")
	req.Header.Set("X-Provider", "anthropic")
	req.Header.Set(headerRouteStrategy, "priority")
	req.Header.Set("X-Gateway-Routing-Strategy", "cheapest")
	policy := parseRoutePolicy(req)
	if policy == nil {
		t.Fatal("expected non-nil policy")
	}
	if len(policy.PreferredProviders) != 1 || policy.PreferredProviders[0] != "openai" {
		t.Fatalf("canonical X-Route-Provider-Order should win, got %+v", policy.PreferredProviders)
	}
	if policy.Strategy != "priority" {
		t.Fatalf("canonical X-Route-Strategy should win, got %q", policy.Strategy)
	}
}

// deprecatedRoutingHeaders identifies which legacy aliases the client used,
// for surfacing Warning: 299 ... headers back to the client.
func TestDeprecatedRoutingHeaders_None(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set(headerRouteProviderOrder, "openai")
	if got := deprecatedRoutingHeaders(req); len(got) != 0 {
		t.Fatalf("expected no deprecation warnings, got %v", got)
	}
}

func TestDeprecatedRoutingHeaders_XProvider(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("X-Provider", "openai")
	got := deprecatedRoutingHeaders(req)
	if len(got) != 1 {
		t.Fatalf("expected 1 deprecation, got %v", got)
	}
	if !strings.Contains(got[0], "X-Provider") {
		t.Errorf("expected warning to mention X-Provider, got %q", got[0])
	}
	if !strings.Contains(got[0], "X-Route-Provider-Order") {
		t.Errorf("expected migration target X-Route-Provider-Order in warning, got %q", got[0])
	}
}

func TestDeprecatedRoutingHeaders_XGatewayRoutingStrategy(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("X-Gateway-Routing-Strategy", "cheapest")
	got := deprecatedRoutingHeaders(req)
	if len(got) != 1 {
		t.Fatalf("expected 1 deprecation, got %v", got)
	}
	if !strings.Contains(got[0], "X-Gateway-Routing-Strategy") {
		t.Errorf("expected warning to mention X-Gateway-Routing-Strategy, got %q", got[0])
	}
}

func TestDeprecatedRoutingHeaders_Both(t *testing.T) {
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("X-Provider", "anthropic")
	req.Header.Set("X-Gateway-Routing-Strategy", "fastest")
	got := deprecatedRoutingHeaders(req)
	if len(got) != 2 {
		t.Fatalf("expected 2 deprecation warnings, got %v", got)
	}
}
