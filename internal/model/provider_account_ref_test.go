package model

import (
	"strings"
	"testing"
)

func TestIsValidProviderAccountRefOpaqueStableIDContract(t *testing.T) {
	valid := []string{
		"",
		"provider-account-zhipu-overseas-1",
		"A",
		"acct.v1_region:cn-north-1",
		"a" + strings.Repeat("b", 127),
	}
	for _, ref := range valid {
		if !IsValidProviderAccountRef(ref) {
			t.Errorf("valid opaque provider account ref rejected (len=%d)", len(ref))
		}
	}

	invalid := []string{
		" provider-account-zhipu-overseas-1",
		"provider-account-zhipu-overseas-1 ",
		"_provider-account",
		"provider/account",
		"provider account",
		"供应商账户",
		"a" + strings.Repeat("b", 128),
		"provider\naccount",
	}
	for _, ref := range invalid {
		if IsValidProviderAccountRef(ref) {
			t.Errorf("invalid provider account ref accepted: len=%d value_class=%q", len(ref), ref[:1])
		}
	}
}

func TestProviderAccountRefMatchesSecretUsesExactNonEmptyComparison(t *testing.T) {
	if !ProviderAccountRefMatchesSecret("provider-secret", "provider-secret") {
		t.Fatal("exact provider account ref / credential conflict was not detected")
	}
	for _, tc := range []struct {
		ref    string
		secret string
	}{
		{ref: "", secret: ""},
		{ref: "", secret: "provider-secret"},
		{ref: "provider-secret", secret: ""},
		{ref: " provider-secret", secret: "provider-secret"},
		{ref: "provider-secret", secret: "provider-secret "},
		{ref: "Provider-secret", secret: "provider-secret"},
	} {
		if ProviderAccountRefMatchesSecret(tc.ref, tc.secret) {
			t.Errorf("non-exact or empty values conflicted: ref_len=%d secret_len=%d", len(tc.ref), len(tc.secret))
		}
	}
}
