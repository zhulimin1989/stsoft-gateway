package testingcfg

import (
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/tokenplatform/gateway/internal/configsync"
	"github.com/tokenplatform/gateway/internal/infra"
)

// ApplyMockOverrides rewrites provider base URLs so the gateway forwards to mockllm.
// This must run after runtime config is loaded from Redis and before the model catalog is built.
func ApplyMockOverrides(cfg *infra.Config, gwCfg *configsync.GatewayConfig, env string) error {
	if cfg == nil || gwCfg == nil {
		return nil
	}

	mockCfg := cfg.Testing.Mock
	applyEnvOverrides(&mockCfg)

	if !mockCfg.Enabled {
		return nil
	}
	if mockCfg.ForbidInProd && strings.EqualFold(env, "prod") {
		return fmt.Errorf("mock mode is forbidden in prod")
	}
	if mockCfg.ForbidInProd && strings.EqualFold(env, "production") {
		return fmt.Errorf("mock mode is forbidden in production")
	}

	if mockCfg.Mode == "" {
		mockCfg.Mode = "override_base_url"
	}
	if mockCfg.Mode != "override_base_url" {
		return fmt.Errorf("unsupported mock mode: %s", mockCfg.Mode)
	}

	// backlog #5: gw:providers HASH is keyed by provider UUID, but mock.yaml
	// keys are friendly codes (openai/anthropic/gemini). Build a code → UUID
	// index from ProviderInfo.Code (compiler-side fix in B5) and fall back to
	// case-insensitive name match for older snapshots that pre-date the Code
	// field. Direct UUID hits in the map still win, so existing UUID-keyed
	// configs keep working.
	codeIndex := make(map[string]string, len(gwCfg.Providers))
	for id, info := range gwCfg.Providers {
		if c := strings.ToLower(strings.TrimSpace(info.Code)); c != "" {
			codeIndex[c] = id
		}
		if n := strings.ToLower(strings.TrimSpace(info.Name)); n != "" {
			if _, exists := codeIndex[n]; !exists {
				codeIndex[n] = id
			}
		}
	}

	for providerID, p := range mockCfg.Providers {
		if !p.Enabled || p.BaseURL == "" {
			continue
		}
		key := providerID
		info, ok := gwCfg.Providers[key]
		if !ok {
			if mapped, found := codeIndex[strings.ToLower(strings.TrimSpace(providerID))]; found {
				key = mapped
				info = gwCfg.Providers[mapped]
				ok = true
			}
		}
		if !ok {
			slog.Warn("mock override skipped: provider not found", "provider", providerID)
			continue
		}
		oldURL := info.BaseURL
		info.BaseURL = p.BaseURL
		gwCfg.Providers[key] = info
		slog.Warn("provider routed to mock", "provider", providerID, "resolved_id", key, "from", oldURL, "to", p.BaseURL)
	}

	return nil
}

func applyEnvOverrides(cfg *infra.MockConfig) {
	if v := os.Getenv("GATEWAY_MOCK_ENABLED"); v != "" {
		cfg.Enabled = parseBool(v)
	}
	if v := os.Getenv("GATEWAY_MOCK_MODE"); v != "" {
		cfg.Mode = v
	}
	if v := os.Getenv("GATEWAY_MOCK_FORBID_IN_PROD"); v != "" {
		cfg.ForbidInProd = parseBool(v)
	}

	overrideProvider(cfg, "openai")
	overrideProvider(cfg, "anthropic")
	overrideProvider(cfg, "gemini")
}

func overrideProvider(cfg *infra.MockConfig, provider string) {
	if cfg.Providers == nil {
		cfg.Providers = map[string]infra.MockProviderConfig{}
	}

	p := cfg.Providers[provider]
	envPrefix := "GATEWAY_MOCK_" + strings.ToUpper(provider)
	if v := os.Getenv(envPrefix + "_ENABLED"); v != "" {
		p.Enabled = parseBool(v)
	}
	if v := os.Getenv(envPrefix + "_BASE_URL"); v != "" {
		p.BaseURL = v
	}
	cfg.Providers[provider] = p
}

func parseBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "y", "on":
		return true
	default:
		return false
	}
}
