package configsync

import (
	"context"
	"testing"
)

func TestConfigSync_LegacyProviderPayloadRejected(t *testing.T) {
	redis := newMockHashRedis()

	redis.hset(KeyModelCatalog, "gpt-legacy", `{"model_id":"gpt-legacy","display_name":"GPT Legacy","capabilities":["chat"],"context_window":128000,"max_output":4096,"owned_by":"openai"}`)
	redis.hset(KeyRoutes, "gpt-legacy", `{"model_id":"gpt-legacy","providers":[{"provider_id":"openai-legacy","upstream_model":"gpt-legacy-upstream","priority":1,"weight":1,"status":"active"}],"provider_strategy":"priority"}`)
	redis.hset(KeyProviders, "openai-legacy", `{"id":"openai-legacy","api_type":"openai","name":"OpenAI Legacy","base_url":"http://mock-openai","status":"active"}`)
	redis.sset(KeyPlatformConfig, `{"platform_rpm":1000,"platform_cc":100,"default_timeout":60000,"stream_timeout":300000,"max_body_size":1048576}`)

	cfg, err := NewConfigLoader(redis).LoadAll(context.Background())
	if err != nil {
		t.Fatalf("LoadAll should skip invalid legacy provider without crashing: %v", err)
	}
	if _, ok := cfg.Providers["openai-legacy"]; ok {
		t.Fatalf("legacy provider api_type payload must not enter provider snapshot")
	}
}
