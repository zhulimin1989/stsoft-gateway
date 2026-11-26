package configsync

import (
	"testing"
)

// Bug it prevents: KeyPoolEntry 加了 AllowedModels + EnforceModelWhitelist
// 但 buildKeyPool 在构造 PoolKey 时不 copy,publisher 写的白名单数据全部
// 丢失,planner 当成"无白名单 = 谁都能用"处理。incident 2026-05-20 中
// 这种数据丢失直接导致 kimi key 被分给 claude-haiku 请求。
func TestBuildKeyPool_PropagatesAllowedModelsAndEnforce(t *testing.T) {
	loader := NewConfigLoader(newMockHashRedis())
	cfg := &GatewayConfig{
		KeyPools: map[string]KeyPoolConfig{
			"other": {
				Entries: []KeyPoolEntry{
					{
						KeyID:                 "k1",
						Plaintext:             "sk-1",
						Status:                "enabled",
						EnforceModelWhitelist: true,
						AllowedModels:         []string{"claude-haiku", "claude-sonnet"},
					},
					{
						KeyID:                 "k2",
						Plaintext:             "sk-2",
						Status:                "enabled",
						EnforceModelWhitelist: false, // legacy / unrestricted
						AllowedModels:         nil,
					},
				},
			},
		},
	}
	pool := loader.BuildKeyPool(cfg)
	keys := pool.GetKeys("other")
	if len(keys) != 2 {
		t.Fatalf("expected 2 keys loaded, got %d", len(keys))
	}
	var k1, k2 = keys[0], keys[1]
	if k1.ID == "k2" {
		k1, k2 = k2, k1
	}
	if !k1.EnforceModelWhitelist {
		t.Errorf("k1 EnforceModelWhitelist must be true after propagation")
	}
	if len(k1.AllowedModels) != 2 || k1.AllowedModels[0] != "claude-haiku" {
		t.Errorf("k1 AllowedModels not propagated: %+v", k1.AllowedModels)
	}
	if k2.EnforceModelWhitelist {
		t.Errorf("k2 EnforceModelWhitelist must remain false")
	}
	if len(k2.AllowedModels) != 0 {
		t.Errorf("k2 AllowedModels should be empty, got %+v", k2.AllowedModels)
	}
}
