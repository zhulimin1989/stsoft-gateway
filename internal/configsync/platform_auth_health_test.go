package configsync

import (
	"encoding/json"
	"testing"
)

// --------------------------------------------------------------------------
// PlatformConfig.AuthHealth — 2026-05-22 PoolKey 运行时健康配置
//
// AuthHealthConfig 控制 internal/runtime/auth_health 的行为:
//   - FailureThreshold:多少次连续 401 触发降级
//   - CoolingSec:降级后 Redis 标记 TTL,过期后允许 half-open 重试
//   - CacheRefreshSec:各 gateway 实例从 Redis 拉取 auth_degraded 列表的间隔
//
// 通过 PlatformConfig 下发,可热更。零值 = 用代码侧 production defaults,
// 不强制 publisher 设置(老部署不破)。
// --------------------------------------------------------------------------

func TestPlatformConfig_AuthHealth_RoundTrip(t *testing.T) {
	payload := []byte(`{
		"platform_rpm": 1,
		"default_provider_strategy": "weight",
		"auth_health": {
			"failure_threshold": 5,
			"cooling_sec": 1800,
			"cache_refresh_sec": 60
		}
	}`)

	var pc PlatformConfig
	if err := json.Unmarshal(payload, &pc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if pc.AuthHealth.IsZero() {
		t.Fatal("AuthHealth IsZero=true after unmarshal — wire tag drifted?")
	}
	if pc.AuthHealth.FailureThreshold != 5 {
		t.Errorf("FailureThreshold: got %d want 5", pc.AuthHealth.FailureThreshold)
	}
	if pc.AuthHealth.CoolingSec != 1800 {
		t.Errorf("CoolingSec: got %d want 1800", pc.AuthHealth.CoolingSec)
	}
	if pc.AuthHealth.CacheRefreshSec != 60 {
		t.Errorf("CacheRefreshSec: got %d want 60", pc.AuthHealth.CacheRefreshSec)
	}
}

func TestAuthHealthConfig_IsZero_EmptyStruct(t *testing.T) {
	if !(AuthHealthConfig{}).IsZero() {
		t.Error("empty AuthHealthConfig must report IsZero=true")
	}
	if (AuthHealthConfig{FailureThreshold: 1}).IsZero() {
		t.Error("non-zero AuthHealthConfig must report IsZero=false")
	}
}

func TestPlatformConfig_AuthHealth_OmittedDefaultZero(t *testing.T) {
	// Bug it prevents: publisher 没设 auth_health 时不该 break unmarshal —
	// 老部署也要无痛升级,IsZero 用于让 applier 跳过 SetXxx 用代码默认值。
	payload := []byte(`{"platform_rpm": 1}`)
	var pc PlatformConfig
	if err := json.Unmarshal(payload, &pc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !pc.AuthHealth.IsZero() {
		t.Errorf("missing auth_health must yield IsZero=true, got %+v", pc.AuthHealth)
	}
}
