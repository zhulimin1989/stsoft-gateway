# 移除 GATEWAY_RESPONSES_COMPATIBLE_STRICT

2026-05-26

## 动机

`/v1/responses` 入站打到 Compatible binding(provider 不声明 `openai_responses` api_type)时,原行为由 `GATEWAY_RESPONSES_COMPATIBLE_STRICT` env 控制:

- `=false`(默认): silent strip stateful 字段 + critical decision event,客户端收 200 OK
- `=true`: 400 `responses_native_required`

设计意图就是过渡 escape hatch(`internal/dispatch/dispatch.go` 注释自承:"Once operators have migrated stateful clients to openai_responses-backed providers, the env can be flipped on globally")。删它的理由:

1. **silent strip 在产品语义上是 bug**。客户端发 `previous_response_id` 期望服务器 resume 之前的会话,但 Compatible 上游(chat completions)没那个 state。silent 通过让客户端以为成功了实际状态没接续 — 在调试场景下这是最坏的失败模式。
2. **不破 sticky-key 路由**(PR-22S.4)。affinity 用 `rc.Hints.PreviousResponseID`(decoder 阶段独立 set),路由发生在 planner.Plan 阶段,**远在 enforceResponsesContract 之前**。如果 affinity 把请求落回声明 `openai_responses` 的 provider,走 Native passthrough;落到 Compatible-only provider 时,本来就是错配,400 surface 错配比 silent 掩盖好。
3. **少一个生产 env**。用户反馈:"别整那么多环境变量"。

## 变更

### `internal/dispatch/dispatch.go::enforceResponsesContract`

- 删 `responsesCompatibleStrict()` 函数 + `GATEWAY_RESPONSES_COMPATIBLE_STRICT` env 读取
- 删 `requestHasStatefulResponsesFields` 函数(跟 `statefulFieldsPresent` 重复)
- Compatible 路径下 `statefulFieldsPresent(rc.Std)` 返回非空 → 直接 400 `responses_native_required`
- 保留 decision event 记录被 reject 的字段(`step_code` 由 `compatible_silent_strip` 改为 `compatible_stateful_rejected`,`result` 由 `pass_with_warning` 改为 `reject`)

### 收窄 stateful 字段判定

`statefulFieldsPresent` 现在只返回**真**stateful 字段:

| 字段 | 旧分类 | 新分类 | 原因 |
|---|---|---|---|
| `previous_response_id` | stateful | stateful | 必须服务器 state |
| `store` | stateful | stateful | 控制服务器存不存这次响应 |
| `truncation` | stateful | stateful | Responses-only 处理选项 |
| `reasoning` | stateful | **非 stateful** | `reasoning_effort` 在 chat completions 也支持,Compatible 能正常透传 |

### 文档

- `CLAUDE.md`: 更新 `enforceResponsesContract` 描述
- `docs/2026-05-24-gateway-config-inventory.md`: 删 env 条目
- `docs/2026-05-25-three-service-deployment-runbook.md`: feature flag 列表 + checklist 删 env

### 测试

- `internal/dispatch/responses_contract_test.go`: 删 `t.Setenv` / `requestHasStatefulResponsesFields` 测试;新增 reasoning-only 必须 pass
- `internal/dispatch/responses_silent_strip_test.go`: 整体语义反转 — silent strip → reject,decision step `step_code` 改名,attributes `dropped_fields` 改为 `rejected_fields`
- `internal/e2e/multi_binding_e2e_test.go`: 删 `TestE2E_Responses_CompatibleDefault_TolerantOfStatefulFields`(行为变了);改 `TestE2E_Responses_CompatibleStrict_RejectsStatefulFields` 为 `TestE2E_Responses_Compatible_RejectsStatefulFields`(不再设 env);新增 reasoning-only 必须 pass

## 兼容性

**生产影响**:`/v1/responses` 入站落到 Compatible-only provider 且请求体包含 `previous_response_id`/`store`/`truncation` 之一的请求,**之前 200 OK silent**,**现在 400 `responses_native_required`**。

客户端处理:
- **正确客户端**(只想 chat completions 兼容场景): 不发 stateful 字段,本变更透明
- **Codex CLI / Responses SDK 用户**: 要么 (a) 配 provider 声明 `openai_responses` api_type 走 Native passthrough,要么 (b) 客户端去掉 `previous_response_id` 用 stateless 模式

decision event(`step_code=compatible_stateful_rejected`)继续在 admindebug / RequestEvent 暴露被 reject 的字段名,运维定位"哪个客户端踩坑"不需要解上游 payload。

## 验证

- `go build ./...`: 干净
- `go vet ./internal/dispatch/...`: 干净
- `go test ./internal/dispatch/... ./internal/routing/... ./internal/configsync/... ./internal/providerprofile/... ./internal/ingress/... ./cmd/gateway/... ./internal/admindebug/...`: 全过
- e2e 包整体 build 不过是用户 WIP 文件冲突,与本变更无关
