package conformance

import (
	"strings"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
)

func TestConfigValidationFixtures(t *testing.T) {
	paths := []string{
		"testdata/validation_provider_binding_valid.json",
		"testdata/validation_unknown_profile_reject.json",
		"testdata/validation_unknown_request_param_policy_action_reject.json",
		"testdata/validation_unknown_field_disposition_action_reject.json",
		"testdata/validation_unknown_combination_field_reject.json",
		"testdata/validation_fixed_policy_missing_value_reject.json",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			fixture := loadFixtureForTest(t, path)
			err := configsync.ValidateProviderProtocolBindingsRegistry(fixture.Validation.Provider)
			if fixture.Validation.ExpectedValid {
				if err != nil {
					t.Fatalf("expected valid provider binding, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected validation error")
			}
			if !strings.Contains(err.Error(), fixture.Validation.ExpectedErrorContains) {
				t.Fatalf("validation error=%q, want contains %q", err.Error(), fixture.Validation.ExpectedErrorContains)
			}
		})
	}
}

func TestFixtureValidator_CoversConfigValidationFixtures(t *testing.T) {
	result := ValidateFixtureDir("testdata", ValidationOptions{
		RequireFixtures:   true,
		RequiredProviders: []string{"validation"},
		RequiredScenarios: []string{"config_validation_valid", "config_validation_reject"},
	})
	if len(result.Failures) != 0 {
		t.Fatalf("fixture validation failures: %v", result.Failures)
	}
}
