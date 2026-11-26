package routing

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
)

func TestProviderAccountRefForAttemptUsesOnlyLaneAuthoritativeSource(t *testing.T) {
	const keyPoolRef = "provider-account-zhipu-overseas-1"
	const entitlementRef = "provider-account-zhipu-entitlement-1"
	key := model.PoolKey{ID: "credential-1", Plaintext: "provider-secret", ProviderAccountRef: keyPoolRef}

	if got := providerAccountRefForAttempt(configsync.ProviderInfo{
		CredentialSource:   model.CredentialSourceKeyPool,
		ProviderAccountRef: entitlementRef,
	}, key); got != keyPoolRef {
		t.Fatalf("keypool lane ref=%q, want entry ref %q", got, keyPoolRef)
	}
	if got := providerAccountRefForAttempt(configsync.ProviderInfo{
		CredentialSource:   model.CredentialSourceProviderEntitlement,
		ProviderAccountRef: entitlementRef,
	}, key); got != entitlementRef {
		t.Fatalf("provider_entitlement lane ref=%q, want ProviderInfo ref %q", got, entitlementRef)
	}
	if got := providerAccountRefForAttempt(configsync.ProviderInfo{
		CredentialSource: model.CredentialSourceProviderEntitlement,
	}, key); got != "" {
		t.Fatalf("missing provider_entitlement ref fell back to credential entry: %q", got)
	}
	if got := providerAccountRefForAttempt(configsync.ProviderInfo{
		CredentialSource:   model.CredentialSourceProviderEntitlement,
		ProviderAccountRef: "https://provider.example/v1",
	}, key); got != "" {
		t.Fatalf("unsafe provider_entitlement ref escaped to plan: %q", got)
	}
	if got := providerAccountRefForAttempt(configsync.ProviderInfo{
		CredentialSource: model.CredentialSourceKeyPool,
	}, model.PoolKey{ID: "credential-1", Plaintext: "provider-secret", ProviderAccountRef: "credential-1"}); got != "" {
		t.Fatalf("credential id escaped as keypool account ref: %q", got)
	}
	if got := providerAccountRefForAttempt(configsync.ProviderInfo{
		CredentialSource: model.CredentialSourceKeyPool,
	}, model.PoolKey{ID: "credential-1", Plaintext: "provider-secret", ProviderAccountRef: "provider-secret"}); got != "" {
		t.Fatalf("credential plaintext escaped as keypool account ref: %q", got)
	}
	if got := providerAccountRefForAttempt(configsync.ProviderInfo{
		ID:                 "zhipu-entitlement",
		BaseURL:            "provider-base.internal:8443",
		CredentialSource:   model.CredentialSourceProviderEntitlement,
		ProviderAccountRef: "zhipu-entitlement",
	}, key); got != "" {
		t.Fatalf("provider id escaped as entitlement account ref: %q", got)
	}
	if got := providerAccountRefForAttempt(configsync.ProviderInfo{
		ID:                 "zhipu-entitlement",
		BaseURL:            "provider-base.internal:8443",
		CredentialSource:   model.CredentialSourceProviderEntitlement,
		ProviderAccountRef: "provider-base.internal:8443",
	}, key); got != "" {
		t.Fatalf("provider BaseURL escaped as entitlement account ref: %q", got)
	}
}
