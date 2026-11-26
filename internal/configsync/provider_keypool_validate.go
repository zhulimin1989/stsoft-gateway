package configsync

import (
	"fmt"

	"github.com/tokenplatform/gateway/internal/model"
)

func ValidateProviderKeyPools(providers map[string]ProviderInfo, keyPools map[string][]model.PoolKey) error {
	for providerID, provider := range providers {
		if provider.Status != "" && provider.Status != "active" {
			continue
		}
		if provider.CredentialSource == model.CredentialSourceProviderEntitlement {
			continue
		}
		if len(keyPools[providerID]) == 0 {
			return fmt.Errorf("provider %s missing keypool", providerID)
		}
	}
	return nil
}
