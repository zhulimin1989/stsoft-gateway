package conformance

import (
	"context"
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/model"
	"github.com/tokenplatform/gateway/internal/routing"
)

func TestConfigToPlannerOutboundSpecFixtures(t *testing.T) {
	t.Setenv("GATEWAY_SAMEWIRE_CAPABILITY_ADMISSION", "enforce")

	paths := []string{
		"testdata/config_kimi_policy_merge_to_outbound_spec.json",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			fixture := loadFixtureForTest(t, path)
			spec := planOutboundSpecFromConfigFixture(t, fixture.Config)
			assertExpectedOutboundSpec(t, spec, fixture.Config.ExpectedOutboundSpec)
		})
	}
}

func TestFixtureValidator_CoversConfigChainFixtures(t *testing.T) {
	result := ValidateFixtureDir("testdata", ValidationOptions{
		RequireFixtures:   true,
		RequiredProviders: []string{"moonshot"},
		RequiredScenarios: []string{"config_policy_merge"},
	})
	if len(result.Failures) != 0 {
		t.Fatalf("fixture validation failures: %v", result.Failures)
	}
}

func planOutboundSpecFromConfigFixture(t *testing.T, cfgFixture ConfigFixture) *model.OutboundSpec {
	t.Helper()
	loader := configsync.NewConfigLoader(nil)
	cfg := &configsync.GatewayConfig{
		ModelCatalog: cfgFixture.ModelCatalog,
		Routes:       cfgFixture.Routes,
		Providers:    cfgFixture.Providers,
		KeyPools:     map[string]configsync.KeyPoolConfig{},
	}
	catalog := loader.BuildModelCatalog(cfg)
	pool := model.NewKeyPool()
	for providerID := range cfgFixture.Providers {
		pool.SetProviderKeys(providerID, []model.PoolKey{{
			ID:         "conformance-key",
			ProviderID: providerID,
			Plaintext:  "sk-conformance",
			Status:     "enabled",
			Priority:   1,
		}})
	}
	planner := routing.NewDefaultPlanner(&routing.PriorityModelSelector{}, &routing.PriorityKeySelector{})
	planner.SetProviderSnapshot(routing.MapProviderSnapshot(cfgFixture.Providers))
	rc := &model.RequestContext{
		Model:           cfgFixture.RequestContext.Model,
		InboundProtocol: cfgFixture.RequestContext.InboundProtocol,
		Capability:      cfgFixture.RequestContext.Capability,
		RequestContract: cfgFixture.RequestContext.RequestContract,
	}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plans) == 0 || plans[0].OutboundSpec == nil {
		t.Fatalf("expected plan with OutboundSpec, got %+v", plans)
	}
	return plans[0].OutboundSpec
}

func assertExpectedOutboundSpec(t *testing.T, got *model.OutboundSpec, want ExpectedOutboundSpec) {
	t.Helper()
	if got.BindingName != want.BindingName {
		t.Fatalf("BindingName=%q, want %q; spec=%+v", got.BindingName, want.BindingName, got)
	}
	if want.OutboundProtocol != "" && got.OutboundProtocol != want.OutboundProtocol {
		t.Fatalf("OutboundProtocol=%q, want %q; spec=%+v", got.OutboundProtocol, want.OutboundProtocol, got)
	}
	if want.PathPrefix != "" && got.PathPrefix != want.PathPrefix {
		t.Fatalf("PathPrefix=%q, want %q; spec=%+v", got.PathPrefix, want.PathPrefix, got)
	}
	if want.PathTemplate != "" && got.PathTemplate != want.PathTemplate {
		t.Fatalf("PathTemplate=%q, want %q; spec=%+v", got.PathTemplate, want.PathTemplate, got)
	}
	if want.AuthScheme != "" && got.AuthScheme != want.AuthScheme {
		t.Fatalf("AuthScheme=%q, want %q; spec=%+v", got.AuthScheme, want.AuthScheme, got)
	}
	if want.TranslatorKey != "" && got.TranslatorKey != want.TranslatorKey {
		t.Fatalf("TranslatorKey=%q, want %q; spec=%+v", got.TranslatorKey, want.TranslatorKey, got)
	}
	for field, expected := range want.RequestFields {
		if got.RequestFieldDisposition[field] != expected {
			t.Fatalf("RequestFieldDisposition[%s]=%q, want %q; all=%+v", field, got.RequestFieldDisposition[field], expected, got.RequestFieldDisposition)
		}
	}
	for field, expected := range want.ResponseFields {
		if got.ResponseFieldDisposition[field] != expected {
			t.Fatalf("ResponseFieldDisposition[%s]=%q, want %q; all=%+v", field, got.ResponseFieldDisposition[field], expected, got.ResponseFieldDisposition)
		}
	}
	for param, expected := range want.RequestParamFixedValues {
		policy, ok := got.RequestParamPolicy[param]
		if !ok {
			t.Fatalf("RequestParamPolicy[%s] missing; all=%+v", param, got.RequestParamPolicy)
		}
		if policy.FixedValue != expected {
			t.Fatalf("RequestParamPolicy[%s].FixedValue=%q, want %q; policy=%+v", param, policy.FixedValue, expected, policy)
		}
	}
	for param, expected := range want.RequestParamActions {
		policy, ok := got.RequestParamPolicy[param]
		if !ok {
			t.Fatalf("RequestParamPolicy[%s] missing; all=%+v", param, got.RequestParamPolicy)
		}
		if policy.OnMismatch != expected && policy.OnEqual != expected {
			t.Fatalf("RequestParamPolicy[%s] actions=(on_equal:%q,on_mismatch:%q), want one %q; policy=%+v", param, policy.OnEqual, policy.OnMismatch, expected, policy)
		}
	}
	if want.OpenAIClientDefaults != nil {
		if got.CompatibilityMode == nil || got.CompatibilityMode.OpenAIClientDefaults == nil {
			t.Fatalf("CompatibilityMode.OpenAIClientDefaults missing; spec=%+v", got)
		}
		if *got.CompatibilityMode.OpenAIClientDefaults != *want.OpenAIClientDefaults {
			t.Fatalf("OpenAIClientDefaults=%v, want %v", *got.CompatibilityMode.OpenAIClientDefaults, *want.OpenAIClientDefaults)
		}
	}
}
