# Publisher Service API 文档

**日期**：2026-05-13
**版本**：v1
**服务名**：`publisher`
**协议**：HTTP/1.1，`Content-Type: application/json`，UTF-8

> Publisher 是网关数据面（Redis）的**唯一**写入服务。本平台任何模块要把状态变更推送给网关，**只能**通过本文档列出的 HTTP 接口。
>
> 章节按**部署/使用先后顺序**组织：接入配置（§3）→ 平台策略（§4）→ 用户 key（§5）→ billing 余额（§6）→ 运维与紧急（§7）。从零搭建平台时按此顺序逐章调用。

---

## 0. 目录

- [1. 接口分类与命名空间](#1-接口分类与命名空间)
- [2. 通用约定](#2-通用约定)
- [3. 接入与供应链配置（运营）](#3-接入与供应链配置运营)（11 个接口，运营 /ops/ ）
- [4. 平台策略配置（运营）](#4-平台策略配置运营)（1 个接口，运营 /ops/）
- [5. 用户 Key 配置（portal）](#5-用户-key-配置)（9 个接口）
- [6. Billing 可用性（billing）](#6-billing-可用性)（3 个接口）
- [7. 运维与紧急控制（运维 / SRE）](#7-运维与紧急控制运维--sre)（14 个接口，运维 /sre/ + public）
- [8. 错误码总表](#8-错误码总表)
- [9. 变更历史](#9-变更历史)

---

## 1. 接口分类与命名空间

### 1.1 五个 Namespace

按 **数据域 + 调用方 role** 切分。每个 namespace 对应一个写入身份；token 锁定 namespace，跨 namespace 调返 `403 FORBIDDEN`。

| Namespace | 前缀 | 物理写入服务 | 调用方 Role | 数据域语义 |
|---|---|---|---|---|
| **portal** | `/portal/api/v1/*` | portal-server | `portal-server` token | 用户域：用户 key 的创建 / 修改 / 撤销 |
| **billing** | `/billing/api/v1/*` | billing 服务 | `billing-service` token | 计费域：key 余额可用 flag |
| **ops** | `/ops/api/v1/*` | ops-server（运营 role）| `ops-admin` token | **运营**（业务战略配置）：Provider / ModelCatalog / ModelRoute / KeyPool / PlatformConfig |
| **sre** | `/sre/api/v1/*` | ops-server（SRE role）| `sre-oncall` token | **运维**（运行时调控）：紧急 Key 止血 / IP 封禁 / Override / Replay |
| **public** | `/healthz` | 任意 | 无鉴权 | 健康探针 |

> 命名与架构图（`新版token转发网关设计图类.drawio`）对齐：ops-server 即"运营平台"，技术运维侧用 `/sre/*` 表达。物理上仍是同一个 ops-server 进程，但持两套 token、角色分离。

**运营（/ops/）vs 运维（/sre/）边界**：

| 维度 | 运营（/ops/）| 运维（/sre/）|
|---|---|---|
| 思考视角 | "卖什么、怎么卖、合规怎么过" | "怎么不挂、挂了怎么救" |
| 操作性质 | 长效战略变更 | 运行时紧急 / 战术调整 |
| 频率 | 周 / 月 / 季度 | 分钟 / 小时 |
| 单次影响 | 大（影响整模型 / 整 provider）| 小（单 key / 单 IP / 单 scope）|
| 典型操作 | 接 Provider、上下线模型、轮换上游 key、调超时 / disclosure | 紧急冻结 key、封 IP、熔断 scope、回放故障窗口 |
| 权限模型 | 少数 owner / 架构师 / 业务运营 | 值班工程师团队 |
| 变更流程 | 走变更评审、需业务对齐 | 走 oncall runbook、单人决策即可 |

### 1.2 接口总览（按部署顺序）

#### 阶段 1：接入与供应链（§3，运营 /ops/，11 个）

| § | 方法 | 路径 | 功能 |
|---|---|---|---|
| 3.1 | PUT | `/ops/api/v1/providers/{provider_id}` | 注册 / 更新 Provider |
| 3.2 | DELETE | `/ops/api/v1/providers/{provider_id}` | 删除 Provider |
| 3.3 | PUT | `/ops/api/v1/models/{model_id}/catalog` | 写入模型元数据 |
| 3.4 | POST | `/ops/api/v1/models/catalog/bulk` | 批量写入模型元数据 |
| 3.5 | DELETE | `/ops/api/v1/models/{model_id}/catalog` | 删除模型元数据 |
| 3.6 | PUT | `/ops/api/v1/models/{model_id}/route` | 写入模型路由表 |
| 3.7 | POST | `/ops/api/v1/models/routes/bulk` | 批量写入路由 |
| 3.8 | DELETE | `/ops/api/v1/models/{model_id}/route` | 删除路由 |
| 3.9 | PUT | `/ops/api/v1/key-pools/{provider_id}` | 写入凭证池 |
| 3.10 | POST | `/ops/api/v1/key-pools/bulk` | 批量写入凭证池 |
| 3.11 | DELETE | `/ops/api/v1/key-pools/{provider_id}` | 删除凭证池 |

> 接入阶段必须**按顺序**做：先 Provider 入库 → 再 ModelCatalog / ModelRoute（Route 引用 Provider）→ 再 KeyPool（KeyPool 按 provider 聚合）。

#### 阶段 2：平台策略（§4，运营 /ops/，1 个）

| § | 方法 | 路径 | 功能 |
|---|---|---|---|
| 4.1 | PUT | `/ops/api/v1/platform-config` | 写入全平台默认参数 |

> 任何业务请求都需要 PlatformConfig 提供超时 / 默认策略 / 信息披露等兜底；部署时必须有一份 baseline。

#### 阶段 3：用户 Key 配置（§5，portal，9 个）

| § | 方法 | 路径 | 功能 |
|---|---|---|---|
| 5.1 | PUT | `/portal/api/v1/keys` | 写入单 KeyMeta |
| 5.2 | POST | `/portal/api/v1/keys/bulk` | 批量写入 KeyMeta |
| 5.3 | DELETE | `/portal/api/v1/keys/{key_hash}` | 删除单 KeyMeta |
| 5.4 | DELETE | `/portal/api/v1/keys/bulk` | 批量删除 |
| 5.5 | POST | `/portal/api/v1/revoked-keys` | 用户主动撤销单 key |
| 5.6 | POST | `/portal/api/v1/revoked-keys/bulk` | 批量撤销 |
| 5.7 | DELETE | `/portal/api/v1/revoked-keys/{key_hash}` | 撤销回滚（恢复）|
| 5.8 | DELETE | `/portal/api/v1/revoked-keys/bulk` | 批量回滚 |
| 5.9 | PUT | `/portal/api/v1/revoked-keys` | 整集合替换 |

> 用户在 portal 创建 key 后 portal-server 调本章接口，KeyMeta 是网关 admission 的核心准入档案。

#### 阶段 4：Billing 可用性（§6，billing，3 个）

| § | 方法 | 路径 | 功能 |
|---|---|---|---|
| 6.1 | PUT | `/billing/api/v1/key-balance/{key_id}` | 翻单 key 余额开关 |
| 6.2 | PUT | `/billing/api/v1/key-balance/bulk` | 批量翻 |
| 6.3 | DELETE | `/billing/api/v1/key-balance/{key_id}` | 删除余额记录 |

> KeyBalance 单元依赖 §5 已经存在的 KeyMeta（共享 `key_id`），所以排在用户 key 之后。

#### 阶段 5：运维与紧急控制（§7，运维 /sre/ + public，14 个）

**5.A 紧急 Key 止血**（4 个）

| § | 方法 | 路径 | 功能 |
|---|---|---|---|
| 7.1 | POST | `/sre/api/v1/keys/{key_hash}/disable` | 单 key 紧急冻结 |
| 7.2 | POST | `/sre/api/v1/keys/{key_hash}/enable` | 单 key 解冻 |
| 7.3 | POST | `/sre/api/v1/keys/bulk/disable` | 批量冻结 |
| 7.4 | POST | `/sre/api/v1/keys/bulk/enable` | 批量解冻 |

**5.B BlockedIPs**（5 个）

| § | 方法 | 路径 | 功能 |
|---|---|---|---|
| 7.5 | POST | `/sre/api/v1/blocked-ips` | 加单 IP |
| 7.6 | POST | `/sre/api/v1/blocked-ips/bulk` | 批量加 |
| 7.7 | DELETE | `/sre/api/v1/blocked-ips/{ip}` | 移除单 IP |
| 7.8 | DELETE | `/sre/api/v1/blocked-ips/bulk` | 批量移除 |
| 7.9 | PUT | `/sre/api/v1/blocked-ips` | 整集合替换 |

**5.C ProviderOverride（运行时调控）**（4 个）

| § | 方法 | 路径 | 功能 |
|---|---|---|---|
| 7.10 | PUT | `/sre/api/v1/overrides` | 写入单 override |
| 7.11 | POST | `/sre/api/v1/overrides/bulk` | 批量写入 |
| 7.12 | DELETE | `/sre/api/v1/overrides` | 删除单 override |
| 7.13 | DELETE | `/sre/api/v1/overrides/bulk` | 批量删除 |

**5.D 运维操作**（2 个）

| § | 方法 | 路径 | 功能 |
|---|---|---|---|
| 7.14 | POST | `/sre/api/v1/replay` | 重投历史批次 |
| 7.15 | GET | `/healthz` | 健康检查（无鉴权）|

### 1.3 接口总数

|  | portal | billing | ops（运营）| sre（运维）| public | 合计 |
|---|---|---|---|---|---|---|
| 阶段 1 接入 | — | — | 11 | — | — | 11 |
| 阶段 2 平台 | — | — | 1 | — | — | 1 |
| 阶段 3 用户 key | 9 | — | — | — | — | 9 |
| 阶段 4 billing | — | 3 | — | — | — | 3 |
| 阶段 5 运维 | — | — | — | 13 | 1 | 14 |
| **合计** | **9** | **3** | **12** | **13** | **1** | **38** |

---

## 2. 通用约定

### 2.1 协议

- 所有请求 / 响应 body 都是 **JSON**
- 请求头必须含 `Content-Type: application/json`
- 响应头一律 `Content-Type: application/json; charset=utf-8`
- 数字字段（如 unix 时间戳）一律 **integer**；浮点用 **number**；布尔用 **true/false**

### 2.2 鉴权

所有非 `/healthz` 接口必须带：

| Header | 必填 | 说明 |
|---|---|---|
| `Authorization` | 是 | `Bearer <SERVICE_TOKEN>`；token 由 publisher 配置文件预置，每个调用方一份 |
| `X-Service-Name` | 是 | `portal-server` / `billing-service` / `ops-admin`（运营）/ `sre-oncall`（运维），写进 outbox 审计 |
| `X-Request-ID` | 否 | uuid，透传到 outbox.caller_trace_id |
| `Idempotency-Key` | 否 | 见 §2.5 |

鉴权失败：`401 UNAUTHORIZED`；跨 namespace：`403 FORBIDDEN`。

### 2.3 成功响应包络

所有写接口同步返回（投递到 Redis 异步进行）：

```json
{
  "batch_id": "9f1c4b78-0b89-4e1d-8f2a-3e0d8a72b1f4",
  "status": "accepted"
}
```

- HTTP 状态 `202 Accepted`
- `batch_id`：本次调用的 outbox 批次 UUID，可用于 `/sre/api/v1/replay` 精准重投
- `status`：永远 `"accepted"`

### 2.4 错误响应包络

```json
{
  "error": {
    "code": "INVALID_ARGUMENT",
    "message": "key_hash must be 64-hex string",
    "details": { "field": "key_hash", "got_len": 32 }
  }
}
```

### 2.5 幂等

任何写接口都可带 `Idempotency-Key`（自由字符串）：

- 24 小时内重复 + 入参完全一致 → 返回上一次的 `batch_id`，不重复写
- 24 小时内重复 + 入参不一致 → `409 IDEMPOTENCY_CONFLICT`

### 2.6 Bulk 限制

所有 `*/bulk` 接口：

- 请求 body 数组上限 **100** 项；超出 `413 PAYLOAD_TOO_LARGE`
- 整批原子：要么全部入 outbox，要么全部拒
- 数组顺序 = Redis 投递顺序

### 2.7 Revision 字段

写入对象含 `revision` 字段的，必须传 **unix 微秒**（`time.Now().UnixMicro()`）。同秒并发更新会撞 → 后到的 silent-skip。**禁止**用秒级时间戳。

### 2.8 标识符校验

| 字段 | 形态 | publisher 校验 |
|---|---|---|
| `key_hash` | HMAC-SHA256 hex（64 小写字符）| 长度 = 64；hex 字符；前缀**不**为 `tk-` / `sk-` |
| `key_id` | UUID v4 | 形态校验 |
| `provider_id` | string | 非空 |
| `model_id` | string | 非空 |
| `ip` | IPv4 / IPv6 | `net.ParseIP` 必须返回非 nil |
| `override_scope` | `provider_code\|base_url\|upstream_model` | 三段以 `\|` 分隔 |

**绝对禁止**在 body 中传用户的 raw API key（`tk-xxx`）。任何 key 相关接口只接受 `key_hash` 和 `key_id`。

---

## 3. 接入与供应链配置（运营）

**Namespace**：`ops`（运营）
**调用方**：ops-server（运营 role，`ops-admin` token）
**阶段定位**：从零搭平台 / 增加供应商时的第一步——网关只有拿到这些数据才能路由请求
**前缀**：`/ops/api/v1/`

### 3.0 本章接口总览

| § | 方法 | 路径（前缀略） | 功能 |
|---|---|---|---|
| 3.1 | PUT | `/providers/{provider_id}` | 注册 / 更新 Provider |
| 3.2 | DELETE | `/providers/{provider_id}` | 删除 Provider |
| 3.3 | PUT | `/models/{model_id}/catalog` | 写入模型元数据 |
| 3.4 | POST | `/models/catalog/bulk` | 批量写入模型元数据 |
| 3.5 | DELETE | `/models/{model_id}/catalog` | 删除模型元数据 |
| 3.6 | PUT | `/models/{model_id}/route` | 写入模型路由表 |
| 3.7 | POST | `/models/routes/bulk` | 批量写入路由 |
| 3.8 | DELETE | `/models/{model_id}/route` | 删除路由 |
| 3.9 | PUT | `/key-pools/{provider_id}` | 写入凭证池 |
| 3.10 | POST | `/key-pools/bulk` | 批量写入凭证池 |
| 3.11 | DELETE | `/key-pools/{provider_id}` | 删除凭证池 |

> 推荐调用顺序：先注册 Provider → 再注册 ModelCatalog → 再写 ModelRoute（引用 Provider）→ 再写 KeyPool（按 provider 聚合上游 key）。

---

### 3.1 Provider 写入

**功能**：注册 / 更新一家上游 provider 的接入信息。

**Method + Path**

```
PUT /ops/api/v1/providers/{provider_id}
```

**Path 参数**：

| 名称 | 类型 | 说明 |
|---|---|---|
| `provider_id` | string | UUID |

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `revision` | integer | 是 | unix 微秒 |
| `id` | string | 是 | UUID（与 path 一致）|
| `code` | string | 是 | canonical 小写代码（`openai` / `anthropic` / `azure` ...）|
| `api_type` | string | 是 | 决定 adapter：`openai_compat` / `azure_openai` / `anthropic_messages` / `gemini_generate` |
| `name` | string | 是 | 展示名 |
| `base_url` | string | 是 | 请求 URL 基址 |
| `auth_type` | string | 是 | 决定鉴权头拼接：`bearer` / `api_key_header` / `jwt_hs256` / `google_oauth2` |
| `status` | string | 是 | `active` / `maintenance`（软下线）/ `disabled`（全平台禁）|

**Body 样例**：

```json
{
  "revision": 1731494400123456,
  "id": "prv-001",
  "code": "openai",
  "api_type": "openai_compat",
  "name": "OpenAI",
  "base_url": "https://api.openai.com/v1",
  "auth_type": "bearer",
  "status": "active"
}
```

**成功响应**：`202 Accepted` + §2.3 包络

---

### 3.2 Provider 删除

**Method + Path**

```
DELETE /ops/api/v1/providers/{provider_id}
```

**Body**：无

**成功响应**：`202 Accepted` + §2.3 包络

> publisher 不做引用检查；删 provider 前调用方需自行确认无 ModelRoute / KeyPool 引用它。

---

### 3.3 ModelCatalog 写入

**功能**：写入或更新一个逻辑模型的元数据。

**Method + Path**

```
PUT /ops/api/v1/models/{model_id}/catalog
```

**Path 参数**：`model_id` 逻辑模型名

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `revision` | integer | 是 | unix 微秒 |
| `model_id` | string | 是 | 与 path 一致 |
| `display_name` | string | 是 | UI 展示名 |
| `capabilities` | string[] | 是 | 能力集合，例：`["chat","vision","tools"]` |
| `context_window` | integer | 是 | 上下文 token 数 |
| `max_output` | integer | 是 | 输出上限 token |
| `owned_by` | string | 是 | `/v1/models` 的 owner 字段 |

**Body 样例**：

```json
{
  "revision": 1731494400123456,
  "model_id": "gpt-4o",
  "display_name": "GPT-4o",
  "capabilities": ["chat", "vision", "tools"],
  "context_window": 128000,
  "max_output": 16384,
  "owned_by": "openai"
}
```

**成功响应**：`202 Accepted` + §2.3 包络

---

### 3.4 ModelCatalog 批量写入

**Method + Path**

```
POST /ops/api/v1/models/catalog/bulk
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `items` | object[] | 是 | 长度 1~100；每项同 §3.3 |

**成功响应**：`202 Accepted` + §2.3 包络

---

### 3.5 ModelCatalog 删除

**Method + Path**

```
DELETE /ops/api/v1/models/{model_id}/catalog
```

**Body**：无

**成功响应**：`202 Accepted` + §2.3 包络

---

### 3.6 ModelRoute 写入

**功能**：写入或更新某逻辑模型的路由表（候选 provider 与算法）。

**Method + Path**

```
PUT /ops/api/v1/models/{model_id}/route
```

**Path 参数**：`model_id`

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `revision` | integer | 是 | unix 微秒 |
| `model_id` | string | 是 | 与 path 一致 |
| `providers` | object[] | 是 | RouteEntry 数组 |
| `fallback_model` | string | 否 | 主模型全候选 503 时回退用 |
| `provider_strategy` | string | 否 | `weighted_capacity` / `fixed_priority`；空 = 用 PlatformConfig.default_provider_strategy |
| `default_policy` | object | 否 | 过滤策略 |

**`providers[]` 元素 (RouteEntry)**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `provider_id` | string | 是 | 关联 §3.1 Provider |
| `upstream_model` | string | 是 | 上游真实模型名 |
| `priority` | integer | 是 | 数字越小越先 |
| `weight` | integer | 是 | 加权随机用 |
| `status` | string | 是 | `healthy` / `degraded` / `circuit_open` |
| `api_version` | string | 否 | adapter 拼 URL 用 |
| `adapter` | string | 否 | 非空 = 覆盖 ApiType 推导的默认 adapter |
| `tags` | string[] | 否 | 自由标签 |
| `compliance_tags` | string[] | 否 | 合规标签 |
| `compliance` | object | 否 | `{region, zero_data_retention, no_training}` |

**`default_policy`（RoutePolicyConfig）**：

| 字段 | 类型 | 说明 |
|---|---|---|
| `preferred_providers` | string[] | 优先这些 provider |
| `required_capabilities` | string[] | 候选 ProviderInfo 必有 |
| `required_params` | string[] | 候选 provider 必须支持 |
| `compliance_tags` | string[] | 候选必须包含全部 |
| `compliance` | object | 同 RouteEntry.compliance |

**Body 样例**：

```json
{
  "revision": 1731494400123456,
  "model_id": "gpt-4o",
  "providers": [
    {
      "provider_id": "prv-001",
      "upstream_model": "gpt-4o",
      "priority": 0,
      "weight": 100,
      "status": "healthy"
    },
    {
      "provider_id": "prv-002",
      "upstream_model": "gpt-4o",
      "priority": 1,
      "weight": 50,
      "status": "healthy"
    }
  ],
  "fallback_model": "gpt-4o-mini",
  "provider_strategy": "weighted_capacity"
}
```

**成功响应**：`202 Accepted` + §2.3 包络

---

### 3.7 ModelRoute 批量写入

**Method + Path**

```
POST /ops/api/v1/models/routes/bulk
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `items` | object[] | 是 | 长度 1~100；每项同 §3.6 |

---

### 3.8 ModelRoute 删除

**Method + Path**

```
DELETE /ops/api/v1/models/{model_id}/route
```

---

### 3.9 KeyPool 写入

**功能**：写入某 provider 的上游 API key 凭证池（聚合所有 account 的 key）。

**Method + Path**

```
PUT /ops/api/v1/key-pools/{provider_id}
```

**Path 参数**：`provider_id`

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `revision` | integer | 是 | unix 微秒 |
| `provider_id` | string | 是 | 与 path 一致 |
| `strategy` | string | 否 | `fixed_priority` / `weighted_capacity`；空 = 用 PlatformConfig.default_keypool_strategy |
| `keys` | object[] | 是 | KeyPoolEntry 数组 |

**`keys[]` 元素 (KeyPoolEntry)**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `key_id` | string | 是 | 上游 key 内部 UUID |
| `alias` | string | 否 | 备注 |
| `allowed_models` | string[] | 否 | 空 = 该 key 不限模型；非空 = 仅可调用这些 upstream_model |
| `ciphertext` | string | 是 | KMS 加密后的上游 API key（base64）|
| `priority` | integer | 是 | fixed_priority 算法用 |
| `weight` | integer | 是 | weighted_capacity 算法用 |
| `rpm_limit` | integer | 是 | 该上游 key 的 RPM 上限 |
| `tpm_limit` | integer | 是 | 同上 TPM |
| `status` | string | 是 | `healthy` / `rate_limited` / `circuit_open` |

**Body 样例**：

```json
{
  "revision": 1731494400123456,
  "provider_id": "openai",
  "strategy": "weighted_capacity",
  "keys": [
    {
      "key_id": "uk-001",
      "alias": "openai-acct-a-key-1",
      "allowed_models": [],
      "ciphertext": "kms:eyJhbGciOi...",
      "priority": 0,
      "weight": 100,
      "rpm_limit": 10000,
      "tpm_limit": 1000000,
      "status": "healthy"
    }
  ]
}
```

**成功响应**：`202 Accepted` + §2.3 包络

---

### 3.10 KeyPool 批量写入

**Method + Path**

```
POST /ops/api/v1/key-pools/bulk
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `items` | object[] | 是 | 长度 1~100；每项同 §3.9 |

---

### 3.11 KeyPool 删除

**Method + Path**

```
DELETE /ops/api/v1/key-pools/{provider_id}
```

---

## 4. 平台策略配置（运营）

**Namespace**：`ops`（运营）
**调用方**：ops-server（运营 role，`ops-admin` token）
**阶段定位**：阶段 1 接入完成后铺平台基线——任何业务请求都需要 PlatformConfig 提供超时 / 默认策略 / 信息披露兜底
**前缀**：`/ops/api/v1/`

### 4.0 本章接口总览

| § | 方法 | 路径（前缀略） | 功能 |
|---|---|---|---|
| 4.1 | PUT | `/platform-config` | 写入全平台默认参数 |

---

### 4.1 PlatformConfig 写入

**功能**：写入全平台默认配置（整体替换语义，省略字段视为清空）。

**Method + Path**

```
PUT /ops/api/v1/platform-config
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `revision` | integer | 是 | unix 微秒 |
| `platform_rpm` | integer | 是 | 平台层 RPM 上限 |
| `platform_cc` | integer | 是 | 平台层并发上限 |
| `default_provider_strategy` | string | 是 | `weighted_capacity` / `fixed_priority`；§3.6 RouteConfig 兜底 |
| `default_keypool_strategy` | string | 是 | 同上；§3.9 KeyPoolConfig 兜底 |
| `default_timeout_ms` | integer | 是 | 总超时（ms）|
| `stream_timeout_ms` | integer | 是 | SSE 总时长（ms）|
| `first_token_timeout_ms` | integer | 是 | TTFB 上限（ms）|
| `attempt_timeout_ms` | integer | 是 | 单次尝试超时（ms）|
| `max_body_size` | integer | 是 | 请求 body 上限（bytes）|
| `max_fallback_depth` | integer | 是 | 0 = 禁 fallback；N = 主+N 候选 |
| `disclosure_policy` | object | 否 | 见下 |

**`disclosure_policy`**：

| 字段 | 类型 | 说明 |
|---|---|---|
| `mode` | string | `anonymized`（默认全隐藏）/ `debug`（全透明）/ `transparent`（OpenRouter 风）/ `custom`（用 overrides）|
| `overrides` | object | 仅 mode=`custom` 生效；逐字段 bool 控制各类上游信息是否透出 |

**Body 样例**：

```json
{
  "revision": 1731494400123456,
  "platform_rpm": 100000,
  "platform_cc": 5000,
  "default_provider_strategy": "weighted_capacity",
  "default_keypool_strategy": "weighted_capacity",
  "default_timeout_ms": 60000,
  "stream_timeout_ms": 300000,
  "first_token_timeout_ms": 30000,
  "attempt_timeout_ms": 60000,
  "max_body_size": 10485760,
  "max_fallback_depth": 2,
  "disclosure_policy": { "mode": "anonymized" }
}
```

**成功响应**：`202 Accepted` + §2.3 包络

---

## 5. 用户 Key 配置

**调用方**：portal-server
**阶段定位**：阶段 1+2 完成后用户可在 portal 创建 key——本章接口让网关认识这把 key
**前缀**：`/portal/api/v1/`

### 5.0 本章接口总览

| § | 方法 | 路径（前缀略） | 功能 |
|---|---|---|---|
| 5.1 | PUT | `/keys` | 写入单 KeyMeta |
| 5.2 | POST | `/keys/bulk` | 批量写入 |
| 5.3 | DELETE | `/keys/{key_hash}` | 删除单 KeyMeta |
| 5.4 | DELETE | `/keys/bulk` | 批量删除 |
| 5.5 | POST | `/revoked-keys` | 用户主动撤销 |
| 5.6 | POST | `/revoked-keys/bulk` | 批量撤销 |
| 5.7 | DELETE | `/revoked-keys/{key_hash}` | 撤销回滚 |
| 5.8 | DELETE | `/revoked-keys/bulk` | 批量回滚 |
| 5.9 | PUT | `/revoked-keys` | 整集合替换 |

---

### 5.1 写入 KeyMeta

**功能**：创建或更新一把 API key 的网关侧元数据。
**何时调用**：用户在 portal 创建 key 后、修改 key 的 alias / IP 白名单 / allowed_models / 限流策略时。

**Method + Path**

```
PUT /portal/api/v1/keys
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `schema_version` | integer | 是 | 当前 = 2 |
| `revision` | integer | 是 | unix 微秒，单调递增 |
| `key_id` | string | 是 | 内部 UUID v4 |
| `key_hash` | string | 是 | HMAC-SHA256 hex（64 字符）|
| `alias` | string | 否 | 人类可读名 |
| `scope_attrs` | object | 否 | 业务标签 map；key 必须以 `usr.` / `ops.` 前缀或预留系统名（`tenant_id`/`workspace_id`/`app_id`/`workspace_ancestors`）|
| `status` | string | 是 | 枚举：`active` / `suspended` / `expired` / `revoked` |
| `expires_at` | integer | 是 | unix 秒；0 表示永不过期 |
| `ip_whitelist` | string[] | 是 | 空数组 = 不限；非空 = 必含 client IP |
| `allowed_models` | string[] | 是 | 空数组 = 全模型；非空 = 白名单 |
| `sse_concurrency` | integer | 否 | SSE 并发上限；0 = 不限 |
| `policies` | object[] | 否 | 限流契约数组 |
| `max_tokens_per_call` | integer | 否 | 单次请求 token 上限；0 = 不限 |
| `guardrails` | object | 否 | 内容护栏 |

**`policies[]` 元素 (EffectivePolicy)**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `version` | integer | 是 | schema 版本 |
| `policy_id` | string | 是 | 控制面策略 ID |
| `policy_type` | string | 是 | `rate` / `concurrency` |
| `control_semantic` | string | 是 | `hard_cutoff` 超限拒 / `settle_only` 超限只记 |
| `metric` | string | 是 | `rpm` / `tpm` / `cc` |
| `scope` | string | 是 | `key` / `workspace` / `tenant` / `provider` / `provider_account` |
| `scope_id` | string | 是 | 对应 scope 的 ID |
| `period_kind` | string | 否 | `minute` / `hour` / `day` / `month` / `""`（无周期）|
| `period_id` | string | 否 | period 字符串 |
| `window` | string | 否 | rate 类窗口（`"60s"`）|
| `limit_value` | integer | 是 | 阈值 |
| `unlimited` | boolean | 否 | true = 旁路 |
| `enforcement_mode` | string | 是 | `enforce` 真拒 / `shadow` 只记不拒 |
| `runtime_keys` | object | 是 | `{family, pending_suffix, settled_suffix, ...}` |

**`guardrails`**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `max_messages` | integer | 否 | 请求 body messages 数上限；0 = 不限 |
| `max_max_tokens` | integer | 否 | 请求 `max_tokens` 字段最大允许值；0 = 不限 |
| `allow_tools` | boolean | 否 | null = 默认允许；false = 拒带 tools 的请求 |
| `allow_vision` | boolean | 否 | 同上，针对 vision |

**Body 样例**：

```json
{
  "schema_version": 2,
  "revision": 1731494400123456,
  "key_id": "9f1c4b78-0b89-4e1d-8f2a-3e0d8a72b1f4",
  "key_hash": "5b8a3f7e2c9d1a4b6e8f0c2d4a6b8e0c1d3e5f7a9b1c3d5e7f9a1b3c5d7e9f1a",
  "alias": "team-alpha-prod",
  "scope_attrs": {
    "tenant_id": "t-001",
    "workspace_id": "w-007",
    "usr.env": "prod",
    "ops.cost_center": "CC-7"
  },
  "status": "active",
  "expires_at": 0,
  "ip_whitelist": ["10.0.0.0/8"],
  "allowed_models": ["gpt-4o", "claude-3-5-sonnet"],
  "sse_concurrency": 100,
  "policies": [
    {
      "version": 1,
      "policy_id": "pol-rpm-key",
      "policy_type": "rate",
      "control_semantic": "hard_cutoff",
      "metric": "rpm",
      "scope": "key",
      "scope_id": "9f1c4b78-0b89-4e1d-8f2a-3e0d8a72b1f4",
      "period_kind": "minute",
      "window": "60s",
      "limit_value": 600,
      "enforcement_mode": "enforce",
      "runtime_keys": { "family": "gw:rate" }
    }
  ],
  "max_tokens_per_call": 8192,
  "guardrails": {
    "max_messages": 50,
    "max_max_tokens": 8192,
    "allow_tools": true
  }
}
```

**成功响应**：`202 Accepted` + §2.3 包络

**特定错误**：

| HTTP | code | 触发场景 |
|---|---|---|
| 400 | INVALID_ARGUMENT | key_hash 非 64-hex 或前缀 tk-/sk-；key_id 非 UUID v4；status 不在枚举内；scope_attrs key 未带规定前缀 |

---

### 5.2 批量写入 KeyMeta

**Method + Path**

```
POST /portal/api/v1/keys/bulk
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `items` | object[] | 是 | KeyMeta 数组，每项形态同 §5.1；上限 100 项 |

---

### 5.3 删除 KeyMeta

**Method + Path**

```
DELETE /portal/api/v1/keys/{key_hash}
```

**Path 参数**：`key_hash` 64-hex

**Body**：无

**成功响应**：`202 Accepted` + §2.3 包络（key 不存在也返 202，幂等）

---

### 5.4 批量删除 KeyMeta

**Method + Path**

```
DELETE /portal/api/v1/keys/bulk
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `key_hashes` | string[] | 是 | 长度 1~100；每项 64-hex |

---

### 5.5 添加撤销 key

**功能**：把 key 加入"撤销集合"。网关侧 admission 会立即拒该 key。
**何时调用**：用户主动注销 key（永久语义；如果是临时止血 ops 走 §7.1）。

**Method + Path**

```
POST /portal/api/v1/revoked-keys
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `key_hash` | string | 是 | 64-hex |

**典型调用顺序**（撤销 key 完整三步）：

1. `POST /portal/api/v1/revoked-keys`（加入撤销集合）
2. `DELETE /portal/api/v1/keys/{key_hash}`（删 KeyMeta）
3. `DELETE /billing/api/v1/key-balance/{key_id}`（删 balance，§6.3）

---

### 5.6 批量添加撤销

**Method + Path**

```
POST /portal/api/v1/revoked-keys/bulk
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `key_hashes` | string[] | 是 | 长度 1~100 |

---

### 5.7 移除撤销（恢复 key）

**Method + Path**

```
DELETE /portal/api/v1/revoked-keys/{key_hash}
```

**Path 参数**：`key_hash`

---

### 5.8 批量移除撤销

**Method + Path**

```
DELETE /portal/api/v1/revoked-keys/bulk
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `key_hashes` | string[] | 是 | 长度 1~100 |

---

### 5.9 全量替换撤销集合

**功能**：用给定集合**整体覆盖**撤销集合。**慎用**——错调会清空已有撤销列表。

**Method + Path**

```
PUT /portal/api/v1/revoked-keys
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `key_hashes` | string[] | 是 | 可为空数组（=清空）；上限 100 项 |

---

## 6. Billing 可用性

**调用方**：billing 服务
**阶段定位**：阶段 3 用户 key 已存在；本章接口在结算事件时翻可用 flag
**前缀**：`/billing/api/v1/`

### 6.0 本章接口总览

| § | 方法 | 路径（前缀略） | 功能 |
|---|---|---|---|
| 6.1 | PUT | `/key-balance/{key_id}` | 翻单 key 余额开关 |
| 6.2 | PUT | `/key-balance/bulk` | 批量翻 |
| 6.3 | DELETE | `/key-balance/{key_id}` | 删除余额记录（撤销 key 时配套）|

---

### 6.1 设置单 key 余额开关

**功能**：把一把 key 的余额可用 flag 翻为 true 或 false。网关收到 false 后立即拒该 key。
**何时调用**：billing 完成扣减 / 充值 / 配额耗尽判断后。

**Method + Path**

```
PUT /billing/api/v1/key-balance/{key_id}
```

**Path 参数**：

| 名称 | 类型 | 说明 |
|---|---|---|
| `key_id` | string | UUID v4，与 §5.1 KeyMeta.key_id 一致 |

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `has_balance` | boolean | 是 | true → 网关放行；false → 拒（带 reason）|
| `reason` | string | `has_balance=false` 时必填 | 见下表 |
| `revision` | integer | 是 | unix 微秒，单调递增 |

**`reason` 枚举值**：

| 值 | 含义 |
|---|---|
| `balance_depleted` | 余额耗尽 |
| `key_spend_limit_exhausted` | key 级配额耗尽 |
| `workspace_budget_exhausted` | workspace 级预算耗尽 |

> ops 紧急冻结请走 §7.1，不要通过 billing 接口写 `manual_freeze`。

**Body 样例**：

```json
{
  "has_balance": false,
  "reason": "balance_depleted",
  "revision": 1731494400123456
}
```

**成功响应**：`202 Accepted` + §2.3 包络

**特定错误**：

| HTTP | code | 触发场景 |
|---|---|---|
| 400 | INVALID_ARGUMENT | `has_balance=false` 但 `reason` 空；`reason` 不在枚举；revision 非微秒级 |

---

### 6.2 批量设置余额开关

**功能**：一次性翻多把 key 的余额开关。
**何时调用**：topup 后该 tenant 名下所有 key 翻 `true`；workspace 预算耗尽时整体翻 `false`。

**Method + Path**

```
PUT /billing/api/v1/key-balance/bulk
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `items` | object[] | 是 | 长度 1~100；每项含 `key_id` / `has_balance` / `revision` |
| `reason` | string | 仅当存在 `has_balance=false` 项时必填 | 作用于本批所有 false 项 |

**Body 样例**：

```json
{
  "items": [
    { "key_id": "9f1c...", "has_balance": true, "revision": 1731494400123456 },
    { "key_id": "8e0b...", "has_balance": true, "revision": 1731494400123456 }
  ],
  "reason": ""
}
```

**成功响应**：`202 Accepted` + §2.3 包络

---

### 6.3 删除余额记录

**功能**：清理某 key 的 balance 记录。
**何时调用**：撤销 key 时（与 §5.3 配对）。

**Method + Path**

```
DELETE /billing/api/v1/key-balance/{key_id}
```

**Body**：无

**成功响应**：`202 Accepted` + §2.3 包络

---

## 7. 运维与紧急控制（运维 / SRE）

**Namespace**：`sre`（运维 / SRE） + public（healthz）
**调用方**：ops-server（SRE role，`sre-oncall` token） + 任意（healthz）
**阶段定位**：常态运营 / 紧急止血 / 故障演练 / 探活
**前缀**：`/sre/api/v1/`（部分含 `/healthz`）

### 7.0 本章子分类与接口总览

| 子类 | § 范围 | 数量 | 用途 |
|---|---|---|---|
| **7.A 紧急 Key 止血** | §7.1 ~ §7.4 | 4 | 秒级冻结 / 解冻用户 key |
| **7.B BlockedIPs** | §7.5 ~ §7.9 | 5 | IP 封禁集合 |
| **7.C ProviderOverride** | §7.10 ~ §7.13 | 4 | 运行时熔断 / pin / 权重调控 |
| **7.D 运维操作** | §7.14 ~ §7.15 | 2 | Replay + Healthz |

---

### 7.1 紧急 Key 禁用（止血）

**功能**：立即让某把 key 在网关侧被拒（不需要等 portal 重编译 KeyMeta，秒级生效）。
**何时调用**：合规事件 / 异常滥用 / 客诉等需要立刻止血的场景；可随时通过 §7.2 解冻恢复。

**Method + Path**

```
POST /sre/api/v1/keys/{key_hash}/disable
```

**Path 参数**：`key_hash` 64-hex

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `reason` | string | 是 | 自由文本（写进审计；例 `"compliance_review_abc"` / `"abuse_detected"`）|
| `operator` | string | 是 | 操作者标识（`user:<ops_id>` / `system:<watcher>`）|

**Body 样例**：

```json
{
  "reason": "compliance_review_2026Q2",
  "operator": "user:ops-alice"
}
```

**成功响应**：`202 Accepted` + §2.3 包络

> 实现：底层与 §5.5 用户撤销 key 共用 `gw:revoked_keys` Set，但走 ops namespace 触发审计 trail 标记。

---

### 7.2 紧急 Key 启用（解冻）

**功能**：解除 §7.1 的禁用。

**Method + Path**

```
POST /sre/api/v1/keys/{key_hash}/enable
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `reason` | string | 是 | 解冻理由 |
| `operator` | string | 是 | 操作者标识 |

**成功响应**：`202 Accepted` + §2.3 包络

---

### 7.3 批量禁用 Key

**Method + Path**

```
POST /sre/api/v1/keys/bulk/disable
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `key_hashes` | string[] | 是 | 长度 1~100 |
| `reason` | string | 是 | 同 §7.1 |
| `operator` | string | 是 | 同 §7.1 |

**Body 样例**：

```json
{
  "key_hashes": ["abc...", "def..."],
  "reason": "attack_pattern_match",
  "operator": "system:abuse_detector"
}
```

---

### 7.4 批量启用 Key

**Method + Path**

```
POST /sre/api/v1/keys/bulk/enable
```

**Body**：同 §7.3。

---

### 7.5 BlockedIPs 添加

**Method + Path**

```
POST /sre/api/v1/blocked-ips
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `ip` | string | 是 | IPv4 / IPv6 字符串（精确 IP，不支持 CIDR）|

**Body 样例**：

```json
{ "ip": "192.0.2.1" }
```

---

### 7.6 BlockedIPs 批量添加

**Method + Path**

```
POST /sre/api/v1/blocked-ips/bulk
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `ips` | string[] | 是 | 长度 1~100 |

---

### 7.7 BlockedIPs 移除

**Method + Path**

```
DELETE /sre/api/v1/blocked-ips/{ip}
```

**Path 参数**：`ip`

---

### 7.8 BlockedIPs 批量移除

**Method + Path**

```
DELETE /sre/api/v1/blocked-ips/bulk
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `ips` | string[] | 是 | 长度 1~100 |

---

### 7.9 BlockedIPs 全量替换

**Method + Path**

```
PUT /sre/api/v1/blocked-ips
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `ips` | string[] | 是 | 可为空数组；上限 100 项 |

---

### 7.10 ProviderOverride 写入

**功能**：对特定 (provider, base_url, upstream_model) scope 应用一条运行时 override（紧急熔断 / pin / 权重调）。

**Method + Path**

```
PUT /sre/api/v1/overrides
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `revision` | integer | 是 | unix 微秒 |
| `scope` | string | 是 | `<provider_code>\|<base_url>\|<upstream_model>` |
| `action` | string | 是 | `disable` / `pin` / `weight_boost` / `weight_reduce` |
| `param` | object | 视 action | `disable` → `{}`；`pin` → `{"target_scope": "..."}`；`weight_*` → `{"factor": 1.5}` |
| `effective_from` | integer | 是 | unix 秒 |
| `effective_until` | integer | 否 | unix 秒；省略或 null = 永久 |
| `reason` | string | 是 | 触发理由 |
| `created_by` | string | 是 | `system:<watcher>` / `user:<ops_id>` |

**Body 样例**：

```json
{
  "revision": 1731494400123456,
  "scope": "openai|https://api.openai.com/v1|gpt-4o",
  "action": "disable",
  "param": {},
  "effective_from": 1731494400,
  "reason": "budget_exhausted_auto",
  "created_by": "system:budget_monitor"
}
```

**成功响应**：`202 Accepted` + §2.3 包络

---

### 7.11 ProviderOverride 批量写入

**Method + Path**

```
POST /sre/api/v1/overrides/bulk
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `items` | object[] | 是 | 长度 1~100；每项同 §7.10 |

---

### 7.12 ProviderOverride 删除

**Method + Path**

```
DELETE /sre/api/v1/overrides
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `scope` | string | 是 | 见 §7.10 scope 形态 |

> 用 body 而非 path 是因为 scope 含 `|` 和 `/`，path encoding 复杂。

---

### 7.13 ProviderOverride 批量删除

**Method + Path**

```
DELETE /sre/api/v1/overrides/bulk
```

**Body 参数**：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `scopes` | string[] | 是 | 长度 1~100 |

---

### 7.14 Replay

**功能**：重投 outbox 中已记录但未投递（或失败）的批次。
**何时调用**：故障演练 / 灾备恢复 / Redis 短暂不可用恢复后。

**Method + Path**

```
POST /sre/api/v1/replay
```

**Body 参数**（两种模式互斥）：

模式 A（精准重投单批）：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `batch_id` | string | 是 | UUID |
| `dry_run` | boolean | 否 | true = 只统计不重发，默认 false |

模式 B（时间窗口扫描）：

| 字段 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `since` | string | 是 | RFC3339 时间戳 |
| `until` | string | 是 | RFC3339 时间戳 |
| `status` | string | 否 | `pending` / `failed` / `undelivered`（默认；含 pending+failed）/ `all` |
| `limit` | integer | 否 | 默认 100；最大 10000 |
| `dry_run` | boolean | 否 | 同上 |

**Body 样例**（模式 B）：

```json
{
  "since": "2026-05-13T10:00:00Z",
  "until": "2026-05-13T11:00:00Z",
  "status": "undelivered",
  "limit": 1000
}
```

**成功响应**：`200 OK`

```json
{
  "attempted": 42,
  "succeeded": 40,
  "failed": 2,
  "batch_ids": ["9f1c...", "8e0b..."]
}
```

**特定错误**：

| HTTP | code | 触发场景 |
|---|---|---|
| 400 | REPLAY_CONFLICT | `batch_id` 与时间窗同时指定 |
| 400 | REPLAY_LIMIT_EXCEEDED | `limit > 10000` |

---

### 7.15 健康检查

**功能**：探针接口，不需要鉴权。
**何时调用**：Kubernetes liveness / readiness probe；负载均衡探活。

**Method + Path**

```
GET /healthz
```

**Headers**：无

**Body**：无

**成功响应**：`200 OK`

```json
{
  "status": "ok",
  "pg": "ok",
  "redis": "ok",
  "outbox_pending": 0,
  "outbox_dead_letter": 0
}
```

**失败响应**：`503 Service Unavailable`

```json
{
  "status": "degraded",
  "pg": "fail",
  "redis": "ok",
  "outbox_pending": 1234,
  "outbox_dead_letter": 5
}
```

---

## 8. 错误码总表

所有错误响应统一形态：

```json
{
  "error": {
    "code": "<ERROR_CODE>",
    "message": "<人类可读说明>",
    "details": { /* code-specific 字段 */ }
  }
}
```

| code | HTTP | 含义 | 典型 details 字段 |
|---|---|---|---|
| `INVALID_ARGUMENT` | 400 | 入参违反契约（JSON 解析 / 字段缺失 / 格式 / 长度 / 枚举越界）| `field`, `got` |
| `UNAUTHORIZED` | 401 | `Authorization` 缺失或 token 无效 | — |
| `FORBIDDEN` | 403 | token 有效但本服务不允许访问该 namespace | `expected_service`, `got_service` |
| `NOT_FOUND` | 404 | DELETE 目标不存在；幂等场景可忽略 | — |
| `IDEMPOTENCY_CONFLICT` | 409 | `Idempotency-Key` 存在但 payload 不一致 | `existing_batch_id` |
| `PAYLOAD_TOO_LARGE` | 413 | Bulk 数组超过 100 项 | `got_count`, `max_count` |
| `REPLAY_CONFLICT` | 400 | Replay 入参冲突 | — |
| `REPLAY_LIMIT_EXCEEDED` | 400 | Replay limit 超限 | `got_limit`, `max_limit` |
| `OUTBOX_UNAVAILABLE` | 500 | PG INSERT 失败；调用方必须中止上游事务 | `pg_error` |
| `SERVICE_UNAVAILABLE` | 503 | publisher 整体不可用 | — |

**错误响应样例**（参数校验失败）：

```json
{
  "error": {
    "code": "INVALID_ARGUMENT",
    "message": "key_hash must be 64-hex string",
    "details": {
      "field": "key_hash",
      "got_len": 32
    }
  }
}
```

**错误响应样例**（鉴权失败）：

```json
{
  "error": {
    "code": "UNAUTHORIZED",
    "message": "missing or invalid Authorization header"
  }
}
```

**错误响应样例**（跨 namespace）：

```json
{
  "error": {
    "code": "FORBIDDEN",
    "message": "token belongs to 'billing-service' but endpoint is in /ops/api/v1",
    "details": {
      "expected_service": "ops-server",
      "got_service": "billing-service"
    }
  }
}
```

**错误响应样例**（bulk 超长）：

```json
{
  "error": {
    "code": "PAYLOAD_TOO_LARGE",
    "message": "bulk array exceeds maximum",
    "details": {
      "got_count": 250,
      "max_count": 100
    }
  }
}
```

---

## 9. 变更历史

| 日期 | 版本 | 变更 |
|---|---|---|
| 2026-05-13 | v1 | 首版 |
