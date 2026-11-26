# Redis Key 命名规范 v1

**Status**: Draft, awaiting cross-repo agreement
**Authors**: gateway / publisher / control-server 联合
**Date**: 2026-05-15
**Related**: TODO.md T44 / T50

---

## 起源

2026-05-15 跨仓审计发现 gateway + publisher + control-server 三方共用的 ~25 个 Redis key
存在多维度不一致：前缀（`gw:` 混 `gw2:`）、分隔符（`:` 混 `_`）、维度顺序、订阅频道与 key 名脱钩、
4 个 hot config key 没有事件通道兜底（kill_switches / allow / cfg_limit / key_spend_state）。

本规范定义命名铁律、订阅频道与 revision 水位约定，并给出现状→目标的迁移表（T50）。

---

## 一、铁律（6 条）

### R1 — 前缀统一 `gw:`，废 `gw2:`
所有 gateway 数据平面 key 必须以 `gw:` 开头。历史遗留的 `gw2:idempotent` / `gw2:req:*`
属命名漂移，T50 一并 rename 回 `gw:`。

### R2 — 三层结构：`gw:<entity>[:<param>...]`
- **Layer 1**：固定 `gw:`（namespace）
- **Layer 2**：**entity 名**，单实体一个 token（如 `keymeta`），多 token 实体用 `snake_case`
  连成**一个 token**（如 `model_catalog` / `revoked_keys` / `platform_config`）。
- **Layer 3+**：参数（id / scope / period 等），每个参数一层 `:` 分隔。

举例：
- `gw:keymeta`（entity=keymeta，无参数）
- `gw:keypool:{provider_id}`（entity=keypool，参数=provider_id）
- `gw:allow:{scope}:{scope_id}:{period}`（entity=allow，三个参数）
- `gw:config_rev:topology`（entity=config_rev，参数=domain）

**反例**：
- ❌ `gw:platform:config` — `platform:config` 应作为单一 entity `platform_config`
- ❌ `gw:routing:overrides` — 应为 `gw:routing_overrides`
- ❌ `gw:config:rev:topology` — 应为 `gw:config_rev:topology`

### R3 — 分隔符
- **层与层之间用 `:`**（Layer 1 / 2 / 3+ 之间）
- **entity 内多 token 用 `_`**（如 `revoked_keys` / `key_balance` / `key_cooling`）
- 参数值内本身有多 token 时（如 `provider_account`），同样用 `_`

不允许：
- 同层混用（如 `gw:health-states` / `gw:keyMetaStore`）
- `:` 用在 entity 内部（这是历史 bug，T50 修）

### R4 — 不在 key 名中暗示 Redis 类型
不写 `gw:keymeta_hash` / `gw:revoked_keys_set` / `gw:rpm_counter` 等后缀。
Redis 类型由代码常量定义文件（`internal/configsync/redis_keys.go` 等）的注释说明。
理由：类型未来可能变（如 String → Hash 拆分），名字跟着改成本更高。

### R5 — 每个 hot config 必须有对应事件通道
凡是 control-server 或 publisher 写入、gateway 内存预热并随时间变化的 key，
**必须**有一个 Pub/Sub 频道用于失效通知。频道命名规则：

```
<entity 对应的 channel> = "gw:" + <entity> + "_update"
```

举例：
- `gw:keymeta` → `gw:keymeta_update`（现状是 `gw:config:update` 里 type 区分，T50 评估是否拆分到独立频道）
- `gw:allow:*` → `gw:allow_update`（**当前缺失，T50 补**）
- `gw:kill_switches` → `gw:kill_switches_update`（**当前缺失，T50 补**）
- `gw:cfg_limit:*` → `gw:cfg_limit_update`（**当前缺失，T50 补**）
- `gw:key_spend_state` → `gw:key_spend_state_update`（**当前缺失，T50 补**）

事件 payload 的 schema 见 `internal/runtime/config_subscriber.go` 的 `ChannelMessage` 类型；
新频道必须延用同一 envelope（`type` / `revision` / 实体特定字段）。

### R6 — 配置类必须有 revision 水位 key
所有 hot config 必须挂在四大"域"之一（topology / credential / platform / security），
每域对应一个 String 水位 key：

```
gw:config_rev:topology       — model_catalog / routes / providers
gw:config_rev:credential     — keypool / keypool_meta
gw:config_rev:platform       — platform_config
gw:config_rev:security       — revoked_keys / ip_blocklist
```

- **写方**（publisher / control-server）：每次提交对应域时 `INCR` 水位
- **读方**（gateway）：30s 周期 ticker `GET` 水位，本地落后即触发全量 reload
- **新加配置类**：决定它属于哪个域、写方在哪一步 INCR，规范不允许"无域"的 hot config

T50 之后新增 hot config 类型（如 `gw:allow:*`）必须明确所属域；当前 4 个域不够时
**先扩域，再加 key**，反向不行。

---

## 二、Pub/Sub 频道命名

| 频道 | 触发 | 说明 |
|---|---|---|
| `gw:config_update` | model/route/provider/keypool/keymeta/platform/override 任一变更 | 主通道，事件 envelope 带 `type` 字段区分 |
| `gw:security_update` | revoked_keys / ip_blocklist 变更 | P0 通道（独立于主通道，优先级保障） |
| `gw:health_update` | 跨节点 ScopedCB 状态转移 | 节点间健康广播 |
| `gw:key_cooling_update` | 跨节点 429 / 503 触发的 key 冷却广播 | 节点间冷却广播 |
| `gw:allow_update` | **T50 新增** | control-server 写 `gw:allow:*` 后发布 |
| `gw:kill_switches_update` | **T50 新增** | 任意节点 Set switch 后广播给其他 pod |
| `gw:cfg_limit_update` | **T50 新增** | control-server 改 limit 后通知 gateway InvalidateAll |
| `gw:key_spend_state_update` | **T50 新增** | 余额结算后通知 gateway 清 LRU |

---

## 三、现状审计 + Rename 对照表

### A. 已合规（不动）

| Key | Redis 类型 | 备注 |
|---|---|---|
| `gw:keymeta` | Hash | ✅ |
| `gw:model_catalog` | Hash | ✅ |
| `gw:routes` | Hash | ✅ |
| `gw:providers` | Hash | ✅ |
| `gw:keypool:{provider_id}` | Hash | ✅ |
| `gw:keypool_meta` | Hash | ✅ |
| `gw:revoked_keys` | Set | ✅（T44 切到这个） |
| `gw:ip_blocklist` | Set | ✅（T44 切到这个） |
| `gw:allow:{scope}:{scope_id}:{period}` | String | ✅ |
| `gw:allow_reason:{scope}:{scope_id}:{period}` | String | ✅ |
| `gw:key_balance` | Hash | ✅ |
| `gw:key_balance_reason` | Hash | ✅ |
| `gw:key_spend_state` | Hash | ✅ |
| `gw:cc:key:{key_id}:count` | counter | ✅ |
| `gw:cc:key:{key_id}:lease:{req_id}` | String + TTL | ✅ |
| `gw:cc:provider:{provider_id}:count` | counter | ✅ |
| `gw:rpm:key:{key_id}:{window}` | counter | ✅ |
| `gw:tpm:key:{key_id}:1m:{window}` | counter | ✅ |
| `gw:rt:amount:{scope_type}:{scope_id}:{metric}:{period_id}` | String JSON | ✅ |
| `gw:abuse:auth_fail:{ip}:{window}` | counter | ✅ |
| `gw:block:ip:{ip}` | String | ✅ |
| `gw:key_cooling:{key_id}` | String + TTL | ✅ |
| `gw:kill_switches` | Hash | ✅ |

### B. 需要 rename（T50）

| 现状 | 目标 | 类型 | 写方 | 备注 |
|---|---|---|---|---|
| `gw:platform:config` | `gw:platform_config` | String | publisher | R2 违规 |
| `gw:routing:overrides` | `gw:routing_overrides` | Hash | publisher | R2 违规 |
| `gw:config:rev:topology` | `gw:config_rev:topology` | String | publisher | R2 违规 |
| `gw:config:rev:credential` | `gw:config_rev:credential` | String | publisher | 同上 |
| `gw:config:rev:platform` | `gw:config_rev:platform` | String | publisher | 同上 |
| `gw:config:rev:security` | `gw:config_rev:security` | String | publisher | 同上 |
| `gw:key_balance:revision` | `gw:key_balance_rev` | Hash | publisher | R3 违规 |
| `gw:health:states:{scope}` | `gw:health_states:{scope}` | Hash | gateway 自己 | R2 违规 |
| `gw:responses:owner:{response_id}` | `gw:responses_owner:{response_id}` | String | gateway 自己 | R2 违规 |
| `gw2:idempotent:{...}` | `gw:idempotent:{...}` | String | gateway 自己 | R1 违规 |
| `gw2:req:finalize:pending:{request_id}` | `gw:req_finalize_pending:{request_id}` | Hash | gateway 自己 | R1 + R2 违规 |
| `gw2:req:finalized:{request_id}` | `gw:req_finalized:{request_id}` | String | gateway 自己 | R1 + R2 违规 |
| `gw:security:policy` | (废) | String | publisher | T44 已决定切到 Set 方案 |

### C. Pub/Sub 频道 rename

| 现状 | 目标 | 写方 |
|---|---|---|
| `gw:config:update` | `gw:config_update` | publisher / control-server |
| `gw:security:update` | `gw:security_update` | publisher |
| `gw:health:update` | `gw:health_update` | gateway 节点之间 |
| `gw:key_cooling:update` | `gw:key_cooling_update` | gateway 节点之间 |

### D. 新增频道（T50 一并）

| 频道 | 触发方 | 用途 |
|---|---|---|
| `gw:allow_update` | control-server billing | `gw:allow:*` / `gw:allow_reason:*` 变化通知 |
| `gw:kill_switches_update` | 任意 gateway 节点 / 控制面 | 切换 kill switch 后广播 |
| `gw:cfg_limit_update` | control-server | `gw:cfg_limit:*` 变化通知 |
| `gw:key_spend_state_update` | control-server billing | `gw:key_spend_state` 变化通知 |

---

## 四、迁移步骤（T50 执行剧本）

### Phase 1：双写期（publisher / control-server 同时写新旧名）
对**控制面写、gateway 读**的 9 个 key（B 表前 7 项 + Pub/Sub 4 个频道）：
1. publisher / control-server 双写新旧 key；发布到新旧两个频道
2. 上线后 7 天观察新名读取量上升、旧名零写入冲突

### Phase 2：gateway 切读
1. gateway 修改 `redis_keys.go` 常量为新名
2. gateway 同时订阅新旧频道一段时间（4 个老频道 + 4 个新频道 + 4 个新增频道）
3. 全仓测试 + 灰度（1 / 3 / 全量）

### Phase 3：删旧名
1. publisher / control-server 停止写旧 key 与旧频道
2. gateway 删除旧名常量、旧频道订阅
3. Redis 管理工具批量 `DEL` 旧 key

### Phase 4：gateway 内部 rename
对**gateway 自己写自己读**的 5 个 key（B 表后 5 项）：
1. 直接 cutover——所有 gateway 节点同步代码升级（滚动重启时短时间内新旧节点共存，可接受）
2. 旧 key 用 redis 管理工具 DEL

### Phase 5：补 4 个新事件通道
1. control-server / publisher 加 `gw:allow_update` / `gw:kill_switches_update` / `gw:cfg_limit_update` / `gw:key_spend_state_update` 频道发布
2. gateway 加订阅 + 失效处理函数
3. 加 schema 回归测试锁定 envelope 形态

---

## 五、跨仓 enforcement

### 防止未来再漂移

1. **常量定义集中在一个文件**：每个仓库的 Redis key 常量集中在 `redis_keys.go`
   （gateway 已有，publisher / control-server 也应有），未来添加 key 必须在该文件
   过 code review。
2. **跨仓 schema 回归测试**：`internal/configsync/publisher_schema_test.go`
   已经覆盖 publisher 写的 JSON 字段；T50 后再加一个 `redis_keys_test.go`
   pin 住所有 key 常量字符串，防止误改。
3. **lint 规则（可选 T51）**：grep 检查代码里直接拼接 `"gw:..."` 字符串，强制走常量。
4. **审计周期**：每季度跨三仓做一次 audit（grep `gw:` / `gw2:` 找出新 key，对照本规范）。

---

## 六、规范例外（暂时保留）

无。若运行后发现某条铁律影响落地，按以下流程修订规范：
1. 改本文件提议（PR 形式跨三仓评审）
2. 通过后改对照表、迁移步骤
3. 落地代码

---

## 七、字段演进流程（T62）

### 7.1 核心原则

- **`schema_version` 用于不兼容的语义变更**——拒绝未知版本是 contract check 的最后防线
- **JSON `omitempty`** 用于字段加减——旧 publisher 不写 / gateway 不读都不会破
- **`UnmarshalJSON` alias** 用于改字段名——旧名读、新名写并存一段时间
- **域级 revision watermark**（`gw:config_rev:*`）用于增量更新乱序去重——和字段演进无关，但 reload 时机靠它

### 7.2 字段变更的 4 种场景

#### A. 加字段（最简单）
```
1. publisher / control-server：types/dataplane.go 加新字段（json:"new_field,omitempty"）
2. gateway：configsync/types.go 同步加字段（同名 json tag），代码用零值就当不存在
3. 加 publisher_schema_test.go 用例覆盖新字段反序列化
4. 任意顺序部署 —— 旧 publisher 不写时 gateway 默认值；新 publisher 写时 gateway 解析
```

无需双写期。

#### B. 删字段
```
1. gateway 先停读 —— struct 字段保留（避免 publisher 仍在写时报 unknown field 错），
   但 gateway 代码里所有该字段的引用都移除（包括 admission 逻辑、event builder、测试）
2. 部署 gateway —— 此时旧字段仍能反序列化但不被消费
3. 几个发布周期后（确认线上 gateway 全是新版），publisher 端停写
4. 又一两个发布周期后，gateway struct 删字段（unknown JSON field 反序列化自动忽略）
```

如果字段还出现在 event 中（如 `KeyType` 透传到 UsageEvent），event consumer 端也要同步：
- 先 consumer 加 omitempty 容忍空值
- 再 gateway 停写
- 最后 consumer struct 删字段

#### C. 改字段名
```
1. gateway 加 UnmarshalJSON alias，支持新旧两个名 —— 例：
       type keyMetaAlias KeyMeta
       aux := struct {
           *keyMetaAlias
           LegacyFooField string `json:"foo_field,omitempty"`  // 旧名
       }{ ... }
       if m.NewFooField == "" && aux.LegacyFooField != "" {
           m.NewFooField = aux.LegacyFooField
       }
2. 部署 gateway —— 此时两个名都接受
3. publisher 切换写新名
4. 几个发布周期后，gateway 删 alias 代码
```

参考 `internal/model/keymeta.go::KeyMeta.UnmarshalJSON` 当前已有的 `effective_policies → policies`
兼容。

#### D. 改字段语义（不兼容）
```
1. 升 schema_version（PolicySchemaVersion）
2. gateway 加双版本支持：旧版本走旧路径，新版本走新路径
3. publisher 切到新 version 写入
4. 几个发布周期后，gateway 删旧版本路径
```

如果业务上无法支持双版本，必须**先 disable 该 feature → 升版本 → 重新 enable** 的零下线
流程（绝大多数场景不需要）。

### 7.3 Deprecated 字段表

下表列出网关当前**仍兼容但已标 deprecated** 的字段名，按 T 任务的废弃时间排序。Gateway
仍能反序列化这些字段，但已标记将来移除。Publisher 应停止写入这些字段；control-server 编译路径
应改用新字段。

| 仓库 | 类型 / 文件 | Deprecated 字段 | 替代 | 引入 deprecate 的 T | 计划真删 |
|---|---|---|---|---|---|
| gateway | `model.KeyMeta.UnmarshalJSON` | `effective_policies` (旧) | `policies` | T-pre-v0.1 | 留 alias 兼容 |
| gateway | `configsync.RouteConfig` | `default_strategy` (旧) | `provider_strategy` | T41 | 已删（旧 tag 不再 unmarshal） |
| gateway | `configsync.PlatformConfig` | `default_strategy` (旧) | `default_provider_strategy` | T41 | 已删 |
| gateway | `configsync.SecurityPolicy` | `gw:security:policy` String JSON | `gw:revoked_keys` + `gw:ip_blocklist` Set | T44 | T50 双写期后删 |
| gateway / publisher | `model.KeyMeta` | `key_hash` | (无 — Redis Hash field IS the hash) | T52 | ✅ gateway 端已删 |
| gateway / publisher | `model.KeyMeta` | `key_type` | (无 — admission 不消费) | T52 | ✅ gateway struct 已删；RC 字段保留 |
| gateway / publisher | `model.KeyMeta` | `parent_key_id` | (无) | T52 | 同上 |
| gateway / publisher | `model.KeyMeta` | `policy_ids` | `policies`（运行时 UnifiedPolicyGate 填 RC.PolicyIDs） | T52 | 同上 |
| gateway | `configsync.RouteEntry` | `tags` | (无 — TagFilter 一直 fail-open) | T60 | ✅ 已删 |
| gateway | `configsync.PlatformConfig` | `tenant_bucket_enabled` | (无 — V2 spec §23.1 retired) | publisher V2 | wire 字段保留 decode 兼容 |
| gateway | `configsync.PlatformConfig` | `model_limits` | `provider_budget_policies` | 前置任务 | 留 json.RawMessage 兼容 |
| gateway | `configsync.PlatformConfig` | `expose_actual_model_header` | `disclosure_policy.mode="debug"` | 前置任务 | DisclosurePolicy.Resolve 提升 |
| gateway | `configsync.AllowanceBinding` | `gw:allow:{scope}:{scope_id}:{period}` 多维 | `gw:allow:{key_id}` per-key 单 flag | T54 计划 | T54 落地后删 |
| gateway | `model.ResponseAffinity` | `account_id` | (无 — provider_account 概念 retire) | T55 计划 | T55 落地后删 |
| gateway / control-server | `model.PolicyConditions` etc | `provider_account` scope | `provider` scope | T55 计划 | 同上 |

### 7.4 加新字段的 checklist

每次跨仓加新字段，PR 检查项：

- [ ] `internal/configsync/types.go` 或 `internal/model/*.go` 添加字段 + json tag + `omitempty`
- [ ] publisher `internal/types/dataplane.go` 同步加字段 + 同 json tag
- [ ] `internal/configsync/publisher_schema_test.go` 加用例：
  - 反序列化新字段：值正确
  - 反序列化缺失新字段：默认零值
  - 反序列化旧名（如果改名）：解析到正确字段
- [ ] 字段如果进入 event 链路，evnet schema 跨仓 contract 同步
- [ ] commit message 标明：字段加在哪个 schema、用途、谁来填、谁来读

### 7.5 字段命名 contract

- 字段命名风格：`snake_case`（与 R3 一致）
- 单一信号字段：`xxx_enabled` (bool) / `xxx_value` (int/int64) / `xxx_at` (timestamp) / `xxx_ms` (duration)
- 列表字段：复数名，如 `allowed_models` 而非 `allowed_model`
- 引用 ID：`{entity}_id`（如 `tenant_id`、`workspace_id`），不要用 `{entity}` 当 ID
- 货币字段加单位后缀：`amount_micro_usd` / `cost_nano_usd`
- bool 字段统一加 `_enabled` / `_required` / `_allowed` 后缀，避免歧义

---

## 附录：与 T41-T49 的关系

| TODO | 与本规范的关系 |
|---|---|
| T41 | 已完成（字段名对齐，不涉及 key 名） |
| T42 | 已完成（字段名对齐，不涉及 key 名） |
| T43 | 已完成（字段名对齐，不涉及 key 名） |
| T44 | 受本规范影响——T44 切到 `gw:revoked_keys` + `gw:ip_blocklist`（已合规），可以推进 |
| T45 | 受本规范影响——`gw:allow_update` 频道命名需符合 R5 |
| T46-T49 | 不涉及 key 名 |
| **T50（新）** | 执行本规范的 rename / 频道补齐 |
| **T51（可选）** | lint 规则防漂移 |
