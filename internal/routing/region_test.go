package routing

import (
	"strings"
	"testing"
)

func TestResolveRegion_EnvWinsOverYAML(t *testing.T) {
	got, err := ResolveRegion("cn-hz-a", "us-east-1", ShadowModeEnforce)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got != "cn-hz-a" {
		t.Fatalf("region = %q, want %q (env should win)", got, "cn-hz-a")
	}
}

func TestResolveRegion_YAMLUsedWhenEnvEmpty(t *testing.T) {
	got, err := ResolveRegion("", "ap-southeast-1", ShadowModeEnforce)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got != "ap-southeast-1" {
		t.Fatalf("region = %q, want yaml value", got)
	}
}

func TestResolveRegion_EnvTrimsWhitespace(t *testing.T) {
	got, err := ResolveRegion("   cn-hz-a   ", "", ShadowModeEnforce)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if got != "cn-hz-a" {
		t.Fatalf("region = %q, want trimmed value", got)
	}
}

func TestResolveRegion_MissingFailsCloseInObserveOrEnforce(t *testing.T) {
	for _, mode := range []ShadowMode{ShadowModeObserve, ShadowModeEnforce} {
		_, err := ResolveRegion("", "", mode)
		if err == nil {
			t.Fatalf("mode=%v: missing region must fail-close, got nil err", mode)
		}
		// Error message must mention the env var name so operators can fix.
		if !strings.Contains(err.Error(), "GATEWAY_REGION") {
			t.Fatalf("mode=%v: error should mention GATEWAY_REGION, got %q", mode, err.Error())
		}
	}
}

func TestResolveRegion_MissingAllowedInOffMode(t *testing.T) {
	got, err := ResolveRegion("", "", ShadowModeOff)
	if err != nil {
		t.Fatalf("mode=off must allow missing region, got err: %v", err)
	}
	if got != "" {
		t.Fatalf("mode=off should return empty region, got %q", got)
	}
}

func TestResolveRegion_RejectsPseudoValues(t *testing.T) {
	// Reject sentinel values that look like 'a region' but are actually
	// fallback markers — design doc §5.2.1 explicitly forbids these because
	// they would cause multi-region pods to write into the same bucket.
	bogus := []string{
		"unknown",
		"UNKNOWN",
		"default",
		"global",
		"auto",
		"none",
		"n/a",
	}
	for _, v := range bogus {
		if _, err := ResolveRegion(v, "", ShadowModeEnforce); err == nil {
			t.Fatalf("region %q must be rejected", v)
		}
	}
}

func TestResolveRegion_AcceptsConcreteRegionStrings(t *testing.T) {
	valid := []string{
		"cn-hz-a",
		"us-east-1",
		"ap-southeast-1",
		"eu-west-1",
		"private-dc-1",
	}
	for _, v := range valid {
		got, err := ResolveRegion(v, "", ShadowModeEnforce)
		if err != nil {
			t.Fatalf("region %q: unexpected err: %v", v, err)
		}
		if got != v {
			t.Fatalf("region %q: got %q after resolve", v, got)
		}
	}
}
