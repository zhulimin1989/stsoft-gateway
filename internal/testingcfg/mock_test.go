package testingcfg

import (
	"testing"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/infra"
)

// backlog #5: mock.yaml keys are friendly codes ("openai") but gw:providers
// HASH is keyed by UUID. ApplyMockOverrides must resolve by ProviderInfo.Code
// so the override actually replaces the right base URL.
func TestApplyMockOverrides_MatchesByCode(t *testing.T) {
	cfg := &infra.Config{
		Testing: infra.TestingConfig{
			Mock: infra.MockConfig{
				Enabled: true,
				Mode:    "override_base_url",
				Providers: map[string]infra.MockProviderConfig{
					"openai": {Enabled: true, BaseURL: "http://127.0.0.1:18080/openai"},
				},
			},
		},
	}
	uuid := "d497baea-1111-2222-3333-444455556666"
	gwCfg := &configsync.GatewayConfig{
		Providers: map[string]configsync.ProviderInfo{
			uuid: {
				ID:      uuid,
				Code:    "openai",
				Name:    "OpenAI",
				BaseURL: "https://api.openai.com",
			},
		},
	}

	if err := ApplyMockOverrides(cfg, gwCfg, "dev"); err != nil {
		t.Fatalf("ApplyMockOverrides: %v", err)
	}

	got := gwCfg.Providers[uuid].BaseURL
	if got != "http://127.0.0.1:18080/openai" {
		t.Errorf("expected mock base_url to be applied; got %q", got)
	}
}

// Backward compat: when ProviderInfo.Code is missing, the case-insensitive
// Name match still resolves the override so older snapshots keep working.
func TestApplyMockOverrides_FallsBackToName(t *testing.T) {
	cfg := &infra.Config{
		Testing: infra.TestingConfig{
			Mock: infra.MockConfig{
				Enabled: true,
				Providers: map[string]infra.MockProviderConfig{
					"anthropic": {Enabled: true, BaseURL: "http://127.0.0.1:18080/anthropic"},
				},
			},
		},
	}
	uuid := "b5c3c64c-aaaa-bbbb-cccc-ddddeeeeffff"
	gwCfg := &configsync.GatewayConfig{
		Providers: map[string]configsync.ProviderInfo{
			uuid: {
				ID:      uuid,
				Name:    "Anthropic", // no Code — must still resolve
				BaseURL: "https://api.anthropic.com",
			},
		},
	}

	if err := ApplyMockOverrides(cfg, gwCfg, "dev"); err != nil {
		t.Fatalf("ApplyMockOverrides: %v", err)
	}
	if got := gwCfg.Providers[uuid].BaseURL; got != "http://127.0.0.1:18080/anthropic" {
		t.Errorf("expected name fallback to apply; got %q", got)
	}
}

// Direct UUID-keyed configs keep working — no regression for existing setups
// that fed the gw:providers UUID directly into mock.yaml.
func TestApplyMockOverrides_DirectUUIDKeyStillWorks(t *testing.T) {
	uuid := "bc66a8ef-1111-2222-3333-444455556666"
	cfg := &infra.Config{
		Testing: infra.TestingConfig{
			Mock: infra.MockConfig{
				Enabled: true,
				Providers: map[string]infra.MockProviderConfig{
					uuid: {Enabled: true, BaseURL: "http://127.0.0.1:18080/zhipu"},
				},
			},
		},
	}
	gwCfg := &configsync.GatewayConfig{
		Providers: map[string]configsync.ProviderInfo{
			uuid: {ID: uuid, Code: "zhipu", Name: "智谱 GLM", BaseURL: "https://api.zhipu.cn"},
		},
	}

	if err := ApplyMockOverrides(cfg, gwCfg, "dev"); err != nil {
		t.Fatalf("ApplyMockOverrides: %v", err)
	}
	if got := gwCfg.Providers[uuid].BaseURL; got != "http://127.0.0.1:18080/zhipu" {
		t.Errorf("expected direct UUID match; got %q", got)
	}
}

// Production-mode safety check stays intact.
func TestApplyMockOverrides_ForbidInProd(t *testing.T) {
	cfg := &infra.Config{
		Testing: infra.TestingConfig{
			Mock: infra.MockConfig{
				Enabled:      true,
				ForbidInProd: true,
				Providers: map[string]infra.MockProviderConfig{
					"openai": {Enabled: true, BaseURL: "http://mock"},
				},
			},
		},
	}
	gwCfg := &configsync.GatewayConfig{Providers: map[string]configsync.ProviderInfo{}}

	if err := ApplyMockOverrides(cfg, gwCfg, "production"); err == nil {
		t.Error("expected error when forbid_in_prod and env=production")
	}
}
