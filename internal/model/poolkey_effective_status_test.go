package model

import "testing"

// --------------------------------------------------------------------------
// EffectiveStatusOf — 2026-05-22 PoolKey 运行时降级
//
// 背景:生产 case gpt-5.5 上游 sub2api 把对应 key 吊销,gateway 不知道,
// 后续请求继续打过去拿 401。需要 runtime 层(internal/runtime/auth_health)
// 把这种"上游已吊销"标记下来,planner 跳过。
//
// 但是"admin disabled"vs "gateway 探测出 401 失效"是两件事:
//   - PoolKey.Status (publisher/admin intent) — admin 显式禁/decrypt 失败
//   - runtimeStatus (gateway 运行时观测) — auth_degraded 等等
//
// EffectiveStatusOf 把两者合并出最终决定:admin intent 永远优先,
// 只有 enabled 状态下 runtime 才能进一步降级。
// --------------------------------------------------------------------------

func TestEffectiveStatusOf_EnabledNoRuntime_StaysEnabled(t *testing.T) {
	// C1: 健康 key 没有 runtime 降级 → 直接 enabled
	if got := EffectiveStatusOf(PoolKeyStatusEnabled, ""); got != PoolKeyStatusEnabled {
		t.Errorf("got %q, want enabled", got)
	}
}

func TestEffectiveStatusOf_EnabledPlusAuthDegraded_BecomesDegraded(t *testing.T) {
	// C2: admin 没禁但 runtime 探测出 401 屡屡失败 → auth_degraded
	got := EffectiveStatusOf(PoolKeyStatusEnabled, PoolKeyStatusAuthDegraded)
	if got != PoolKeyStatusAuthDegraded {
		t.Errorf("got %q, want auth_degraded", got)
	}
}

func TestEffectiveStatusOf_DisabledOverridesRuntime(t *testing.T) {
	// C3: admin 显式禁,即使 runtime 标 auth_degraded,admin 意图永远优先
	// 这条很重要 — 防止 runtime 标记把 admin 显式禁的 key "升级"成 auth_degraded
	// (admin disabled 信息比 auth_degraded 更有价值,不能丢)
	got := EffectiveStatusOf(PoolKeyStatusDisabled, PoolKeyStatusAuthDegraded)
	if got != PoolKeyStatusDisabled {
		t.Errorf("got %q, want disabled (admin intent dominates runtime observation)", got)
	}
}

func TestEffectiveStatusOf_DecryptFailedNoRuntime(t *testing.T) {
	// C4: decrypt_failed 是启动期/reload 时 KMS 解密失败 — admin 意图也优先
	got := EffectiveStatusOf(PoolKeyStatusDecryptFailed, "")
	if got != PoolKeyStatusDecryptFailed {
		t.Errorf("got %q, want decrypt_failed", got)
	}
}

func TestEffectiveStatusOf_DecryptFailedPlusRuntime_DecryptFailedWins(t *testing.T) {
	// 同 C3 — admin/configsync 给出的 decrypt_failed 比 runtime 标记更有信息量
	got := EffectiveStatusOf(PoolKeyStatusDecryptFailed, PoolKeyStatusAuthDegraded)
	if got != PoolKeyStatusDecryptFailed {
		t.Errorf("got %q, want decrypt_failed", got)
	}
}

func TestEffectiveStatusOf_EmptyAdmin_PassesThrough(t *testing.T) {
	// 防御:空 admin status 不该被静默升级成 enabled。原样返回让上层暴露 bug。
	if got := EffectiveStatusOf("", ""); got != "" {
		t.Errorf("got %q, want empty (defensive passthrough)", got)
	}
}
