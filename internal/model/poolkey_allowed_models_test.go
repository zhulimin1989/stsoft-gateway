package model

import "testing"

// --------------------------------------------------------------------------
// PoolKey.AllowedModels — incident 2026-05-20
//
// KeyPoolEntry 在 configsync 层已经有 AllowedModels + EnforceModelWhitelist 字段,
// publisher 也在 gw:keypool:{provider} 里写。但 PoolKey 历史上没这两个字段,导致
// buildKeyPool 在构造 PoolKey 时把它们丢掉。结果:planner 看到的 key 不带白名单
// 信息,kimi 那种"只允许 kimi-for-coding"的上游 key 仍然会被分给 claude-haiku
// 请求,转发出去后上游报 401/不识别 model,排查链路漫长。
//
// 修复:PoolKey 加这两个字段,IsModelAllowed 行为与 KeyMeta.IsModelAllowed 完全
// 对齐(memory feedback_control_semantic:二态原则)。
// --------------------------------------------------------------------------

// Bug it prevents: legacy 数据(无 EnforceModelWhitelist 字段)默认 false,
// 表示"不强制白名单",任何 model 都允许。如果回归到"非空 list 就强制",
// 升级会瞬间把存量数据按白名单拒掉,事故面比 bug 本身更大。
func TestPoolKey_IsModelAllowed_EnforceFalse_AlwaysAllowed(t *testing.T) {
	k := &PoolKey{
		EnforceModelWhitelist: false,
		AllowedModels:         []string{"gpt-4o"}, // 非空但不强制
	}
	if !k.IsModelAllowed("claude-haiku") {
		t.Error("enforce=false must allow any model regardless of list")
	}
	if !k.IsModelAllowed("") {
		t.Error("enforce=false must allow empty model")
	}
}

// Bug it prevents: enforce=true 时, model 在 list 里要放行。
func TestPoolKey_IsModelAllowed_EnforceTrue_InList(t *testing.T) {
	k := &PoolKey{
		EnforceModelWhitelist: true,
		AllowedModels:         []string{"gpt-4o", "claude-haiku"},
	}
	if !k.IsModelAllowed("claude-haiku") {
		t.Error("enforce=true + model in list must allow")
	}
}

// Bug it prevents: enforce=true 时,model 不在 list 必须拒。这是这次修复
// 的核心语义 —— kimi key 不应该被分给 claude-haiku 请求。
func TestPoolKey_IsModelAllowed_EnforceTrue_NotInList(t *testing.T) {
	k := &PoolKey{
		EnforceModelWhitelist: true,
		AllowedModels:         []string{"kimi-for-coding"},
	}
	if k.IsModelAllowed("claude-haiku-4-5-20251001") {
		t.Error("enforce=true + model not in list must reject")
	}
}

// Bug it prevents: nil receiver 时不能 panic。planner 在 key 迭代时可能
// 偶发拿到 nil(虽然按当前代码不应该发生),IsModelAllowed 必须安全降级。
// 选择与 KeyMeta.IsModelAllowed 一致:nil → false(默认不允许)。
func TestPoolKey_IsModelAllowed_NilReceiver(t *testing.T) {
	var k *PoolKey
	if k.IsModelAllowed("anything") {
		t.Error("nil receiver must default to false (deny)")
	}
}

// Bug it prevents: enforce=true 但 list 为空 → 等于"不允许任何 model"。
// publisher 文档里 enforce=true 时 list 必须非空,这里走代码层防御:即使
// publisher 写错了,gateway 也拒,不会因为 list 漏了就把所有 key 当作
// "任何 model 都允许"(那是 enforce=false 的语义)。
func TestPoolKey_IsModelAllowed_EnforceTrue_EmptyList_DenyAll(t *testing.T) {
	k := &PoolKey{EnforceModelWhitelist: true, AllowedModels: nil}
	if k.IsModelAllowed("gpt-4o") {
		t.Error("enforce=true + empty list must deny everything")
	}
}
