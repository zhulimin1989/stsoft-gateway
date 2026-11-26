package routing

import (
	"context"
	"errors"
	"testing"

	"github.com/tokenplatform/gateway/internal/model"
)

// --------------------------------------------------------------------------
// Planner key-side whitelist — incident 2026-05-20
//
// 上游 key 自身有"允许服务哪些 model"的白名单(KeyPoolEntry.AllowedModels
// + EnforceModelWhitelist)。当 enforce=true 时,该 key 不允许的 model
// 请求必须 skip 这把 key,不能让它转发出去拿一把不对的 key 去打错的
// endpoint。这与 KeyMeta(user 入站 key 的 model 白名单)不同 —— KeyMeta
// 是 auth chain 在 admission 阶段拒;PoolKey.AllowedModels 是 planner 在
// 选 key 时拒,粒度是 (provider, key) × model。
// --------------------------------------------------------------------------

// Bug it prevents: 3 把 key 不同白名单,planner 必须只产出允许当前 model
// 的那把 key 的 plan,不能瞎分。incident 中 kimi key 的 allowed_models=
// ["kimi-for-coding"],但 planner 之前看不到这个字段,把它分给了
// claude-haiku 请求。
func TestDefaultPlanner_KeyWhitelist_FiltersByAllowedModels(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("claude-haiku", []model.ModelRoute{{
		ProviderID: "other", UpstreamName: "claude-haiku", BaseURL: "http://up", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("other", []model.PoolKey{
		// 只有 k1 允许 claude-haiku
		{ID: "k1", ProviderID: "other", Plaintext: "x", Status: "enabled", Priority: 1,
			EnforceModelWhitelist: true,
			AllowedModels:         []string{"claude-haiku", "claude-sonnet"}},
		// k2 只允许 codex 系列
		{ID: "k2", ProviderID: "other", Plaintext: "x", Status: "enabled", Priority: 1,
			EnforceModelWhitelist: true,
			AllowedModels:         []string{"gpt-5.3-codex"}},
		// k3 只允许 kimi
		{ID: "k3", ProviderID: "other", Plaintext: "x", Status: "enabled", Priority: 1,
			EnforceModelWhitelist: true,
			AllowedModels:         []string{"kimi-for-coding"}},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)

	rc := &model.RequestContext{Model: "claude-haiku", APIPath: "/v1/chat/completions", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("expected exactly 1 plan (only k1 allows claude-haiku), got %d", len(plans))
	}
	if plans[0].KeyID != "k1" {
		t.Errorf("expected KeyID=k1, got %q", plans[0].KeyID)
	}
}

// Bug it prevents: 所有 key 都拒当前 model 时,planner 必须报新的
// FilterReason 让 dispatch 输出明确错误码,operator 看 ErrorEvent 时
// 能立即定位"白名单不匹配",不要再走 ReasonAllFiltered 兜底,那条路
// 的诊断字段是空的(incident 2026-05-20 的核心痛点)。
func TestDefaultPlanner_KeyWhitelist_AllRejected_EmitsReasonKeyModelNotAllowed(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("claude-haiku", []model.ModelRoute{{
		ProviderID: "other", UpstreamName: "claude-haiku", BaseURL: "http://up", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("other", []model.PoolKey{
		{ID: "k1", ProviderID: "other", Plaintext: "x", Status: "enabled", Priority: 1,
			EnforceModelWhitelist: true,
			AllowedModels:         []string{"gpt-5.3-codex"}},
		{ID: "k2", ProviderID: "other", Plaintext: "x", Status: "enabled", Priority: 1,
			EnforceModelWhitelist: true,
			AllowedModels:         []string{"kimi-for-coding"}},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)

	rc := &model.RequestContext{Model: "claude-haiku", APIPath: "/v1/chat/completions", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	_, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err == nil {
		t.Fatal("expected error when all keys reject the model")
	}
	var pe *PlannerError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PlannerError, got %T", err)
	}
	if pe.Reason != ReasonKeyModelNotAllowed {
		t.Errorf("Reason: got %q want %q", pe.Reason, ReasonKeyModelNotAllowed)
	}
	// Attrs 必须含 model 名,dispatch 用它构造 message
	if pe.Attrs["requested_model"] != "claude-haiku" {
		t.Errorf("Attrs[requested_model]: got %v", pe.Attrs["requested_model"])
	}
}

// Bug it prevents: enforce=false 的 legacy key 仍要被当作"无限制"对待,
// 不能因为加了字段就让存量数据失效。
func TestDefaultPlanner_KeyWhitelist_EnforceFalse_LegacyKeysStillUsed(t *testing.T) {
	catalog := model.NewModelCatalog()
	catalog.InjectSingleModel("claude-haiku", []model.ModelRoute{{
		ProviderID: "other", UpstreamName: "claude-haiku", BaseURL: "http://up", Priority: 1,
	}})
	pool := model.NewKeyPool()
	pool.SetProviderKeys("other", []model.PoolKey{
		// 非空 list,但 enforce=false → 不强制 → 任何 model 都行
		{ID: "k1", ProviderID: "other", Plaintext: "x", Status: "enabled", Priority: 1,
			EnforceModelWhitelist: false,
			AllowedModels:         []string{"gpt-4o"}},
	})
	planner := NewDefaultPlanner(&PriorityModelSelector{}, &PriorityKeySelector{})
	installProtocolBindingTestSnapshot(planner)

	rc := &model.RequestContext{Model: "claude-haiku", APIPath: "/v1/chat/completions", InboundProtocol: "openai", Capability: "chat", RequestContract: "chat_completions"}
	plans, err := planner.Plan(context.Background(), rc, catalog, pool)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(plans) != 1 || plans[0].KeyID != "k1" {
		t.Errorf("legacy key (enforce=false) must serve claude-haiku, got %+v", plans)
	}
}
