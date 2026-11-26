package auth

import (
	"fmt"
	"strings"

	"github.com/tokenplatform/gateway/internal/model"
)

func validateKeyMetaContract(meta *model.KeyMeta) error {
	if meta == nil {
		return fmt.Errorf("%w: keymeta is nil", model.ErrInvalidKeyPolicy)
	}
	if meta.SchemaVersion != model.PolicySchemaVersion {
		return fmt.Errorf("%w: schema_version=%d is unsupported", model.ErrInvalidKeyPolicy, meta.SchemaVersion)
	}
	for _, policy := range meta.Policies {
		if err := policy.Validate(); err != nil {
			return fmt.Errorf("%w: %v", model.ErrInvalidKeyPolicy, err)
		}
	}
	for _, binding := range meta.ResourceBindings {
		if err := binding.Validate(); err != nil {
			return fmt.Errorf("%w: %v", model.ErrInvalidKeyPolicy, err)
		}
	}
	return nil
}

func validatePlatformPolicies(policies []model.EffectivePolicy) error {
	for _, policy := range policies {
		if err := policy.Validate(); err != nil {
			return err
		}
		if strings.TrimSpace(policy.PolicyType) != "budget" {
			return fmt.Errorf("platform policy %s must be budget", policy.PolicyID)
		}
	}
	return nil
}
