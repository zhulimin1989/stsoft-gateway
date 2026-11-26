package main

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/testutil"
)

// TestResolveNodeID_PrefersNODEID asserts NODE_ID wins over hostname so
// k8s downward-API-injected pod names show up in admindebug output even
// when the container hostname differs from the pod name.
func TestResolveNodeID_PrefersNODEID(t *testing.T) {
	t.Setenv("NODE_ID", "explicit-pod-1")
	got := resolveNodeID()
	if got != "explicit-pod-1" {
		t.Fatalf("resolveNodeID: got %q want %q", got, "explicit-pod-1")
	}
}

// TestResolveNodeID_FallsBackToHostname verifies that with NODE_ID unset
// the helper still returns something useful (the OS hostname) so the
// summary response is never silently blank in environments that don't
// inject NODE_ID.
func TestResolveNodeID_FallsBackToHostname(t *testing.T) {
	t.Setenv("NODE_ID", "")
	got := resolveNodeID()
	if got == "" {
		t.Fatalf("resolveNodeID with NODE_ID unset returned empty string; expected os.Hostname() fallback")
	}
}

// TestResolveRegion_PrefersGATEWAYREGION verifies the gateway-specific
// override takes precedence over the generic AWS_REGION, so operators
// can run a multi-tenant deployment with non-AWS region semantics.
func TestResolveRegion_PrefersGATEWAYREGION(t *testing.T) {
	t.Setenv("GATEWAY_REGION", "tenant-a")
	t.Setenv("AWS_REGION", "us-east-1")
	got := resolveRegion()
	if got != "tenant-a" {
		t.Fatalf("resolveRegion: got %q want %q", got, "tenant-a")
	}
}

// TestResolveRegion_FallsBackToAWSREGION exercises the AWS-only path so
// vanilla EKS / ECS deployments work without a gateway-specific override.
func TestResolveRegion_FallsBackToAWSREGION(t *testing.T) {
	t.Setenv("GATEWAY_REGION", "")
	t.Setenv("AWS_REGION", "ap-northeast-1")
	got := resolveRegion()
	if got != "ap-northeast-1" {
		t.Fatalf("resolveRegion: got %q want %q", got, "ap-northeast-1")
	}
}

// TestResolveRegion_EmptyWhenUnset documents that an unconfigured region
// returns "" rather than guessing — admindebug surfaces the blank so
// operators are explicitly aware their region isn't configured.
func TestResolveRegion_EmptyWhenUnset(t *testing.T) {
	t.Setenv("GATEWAY_REGION", "")
	t.Setenv("AWS_REGION", "")
	got := resolveRegion()
	if got != "" {
		t.Fatalf("resolveRegion: got %q want empty", got)
	}
}

func TestParseProviderCCPolicyLimits(t *testing.T) {
	limits := parseProviderCCPolicyLimits([]model.EffectivePolicy{
		testutil.ConcurrencyPolicy("provider", "openai", 5),
		testutil.ConcurrencyPolicy("provider", "anthropic", 2),
		testutil.ConcurrencyPolicy("workspace", "w1", 9),
	})
	if len(limits) != 2 {
		t.Fatalf("expected 2 provider limits, got %d", len(limits))
	}
	if limits["openai"] != 5 || limits["anthropic"] != 2 {
		t.Fatalf("unexpected provider policy limits: %+v", limits)
	}
}

// PR-22AU+AW+AY: TestParseProviderAccountCCPolicyLimits removed alongside
// the parser; gateway no longer enforces account-scoped concurrency.

func TestMergeCCLimits(t *testing.T) {
	merged := mergeCCLimits(
		map[string]int{"acct-1": 2, "openai": 1},
		map[string]int{"acct-1": 5, "acct-2": 3},
	)
	if merged["acct-1"] != 5 || merged["acct-2"] != 3 || merged["openai"] != 1 {
		t.Fatalf("unexpected merged cc limits: %+v", merged)
	}
}
