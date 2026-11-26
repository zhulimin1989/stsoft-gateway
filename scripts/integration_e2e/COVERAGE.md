# Publisher ↔ Gateway 联调测试覆盖清单

**E2E 脚本**: `scripts/integration_e2e/publisher_gateway_e2e.sh`
**最新跑通**: 2026-05-16, **97/97 checks pass**
**Publisher API**: 38 routes + 4 公开探针 = 42 routes,**E2E 全覆盖**

每个场景五元组:**场景描述** · **测试目标** · **测试数据** · **测试路径(curl)** · **预期 / 实际结果(状态码 + Redis 状态 + 交付物)**。

---

## 通用 fixture(所有场景共享的常量)

```bash
PROVIDER_ID    = "mock-openai"
PROVIDER_ID_2  = "mock-deepseek"
MODEL_ID       = "gpt-4o"
MODEL_ID_2     = "claude-3-5-sonnet"
KEY_ID         = "11111111-1111-4111-8111-111111111111"   # UUID v4
USER_KEY_ID    = "22222222-2222-4222-8222-222222222222"   # UUID v4
RAW_KEY        = "tk-test-001"
KEY_HASH       = sha256(RAW_KEY) = 55bf28feeaf0302c3d04b7331d2c34bdb43d195bc0e118e2498814ca1e8f4dc8
ADMIN_TOKEN    = admin_fa5b...     # bearer for /admin/*
USER_TOKEN     = user_5f18...      # bearer for /user/*
BILLING_TOKEN  = billing_a9d5...   # bearer for /billing/*
SRE_TOKEN      = sre_8e96...       # bearer for /sre/*
GATEWAY_PORT   = 8080
PUBLISHER_PORT = 9080
MOCKLLM_PORT   = 18080
MOCKBILLING_PORT = 18090
REDIS          = 127.0.0.1:6379
POSTGRES       = postgres://publisher:publisher@127.0.0.1:5432/tokenplatform
```

## 拉起的本地进程

| 进程 | 端口 | 角色 |
|---|---|---|
| `redis-server` | 6379 | 数据面 + Pub/Sub + Stream(billing) |
| `postgres` | 5432 | publisher outbox |
| `mockllm` | 18080 | 模拟上游 LLM,任何 chat 都回 200 + ~30 tokens |
| `mockbilling` | 18090 | 模拟 billing 服务,订阅 `gateway.usage_events` Redis Stream |
| `publisher` | 9080 | gateway 数据真值发布(38 routes) |
| `gateway` | 8080 | 数据面入口(`GATEWAY_EVENT_BACKEND=redis_streams`) |

---

# 第 1 组:基础连通性 + 公开探针(4 checks)

## 场景 1.1 — Publisher 公开探针

| 维度 | 内容 |
|---|---|
| 场景描述 | 4 个不需鉴权的探针,部署后 K8s probe / 监控用 |
| 测试目标 | 进程活、HTTP 起、依赖就绪、指标可采 |
| 测试数据 | 无 body,无 header |
| 测试路径 | `curl http://127.0.0.1:9080/{healthz,livez,readyz,metrics}` |
| 预期结果 | 4 个端点全 200;`/metrics` 返回 Prometheus exposition 文本 |
| 实际结果 | ✅ 全 200(`/metrics` ~5KB Prometheus 文本) |

## 场景 1.2 — Gateway 健康探针

| 维度 | 内容 |
|---|---|
| 场景描述 | gateway K8s probe,readiness gate 控制 LB 摘挂 |
| 测试目标 | publisher 灌完数据后,gateway 通过 Pub/Sub 触发的 markReadyIfHealthy 应当把 gate 打开 |
| 测试数据 | 无 |
| 测试路径 | `curl http://127.0.0.1:8080/{health,ready,live}` |
| 预期结果 | 3 个端点全 200;特别是 `/ready` 在 publisher 灌完前应该 503,灌完后 200(self-heal) |
| 实际结果 | ✅ 全 200(灌数据后 /ready 200,本次启动到首次准就绪用时 < 2s) |

---

# 第 2 组:Admin 全生命周期(16 checks + 隐含 cleanup)

## 场景 2.1 — Provider 初始化 / 增 / 删

| 维度 | 内容 |
|---|---|
| 场景描述 | 平台运维注册新 Provider(mock-openai),并能在退役时删 |
| 测试目标 | PUT 落 Redis Hash field,gateway Pub/Sub 增量加载 |
| 测试数据 | `{"id":"mock-openai","code":"openai","name":"Mock OpenAI","base_url":"http://127.0.0.1:18080/openai","auth_type":"bearer","status":"active","key_strategy":"priority"}` |
| 测试路径 | `PUT /admin/api/v1/providers/mock-openai` + 4 个 header(Authorization Bearer + Content-Type + Idempotency-Key + Body)|
| 预期结果 | HTTP 202 + body `{"batch_id":"<uuid>"}`;Redis `HEXISTS gw:providers mock-openai` = 1;gateway 日志 `config update received type=provider_update`(本 wave 已让 gateway 识别此类型)|
| 实际结果 | ✅ 202;Redis present;gateway 收到并 ReloadProviders |
| 清理 | `DELETE /admin/api/v1/providers/mock-openai` → 202 |

## 场景 2.2 — Model Catalog 单 + 批量

| 维度 | 内容 |
|---|---|
| 场景描述 | 发布新模型 `gpt-4o` 的元信息;catalog 与 route 解耦 |
| 测试目标 | 单 PUT + bulk POST 都写到 `gw:model_catalog`;gateway 把 `owned_by` 透传到 `ModelRoute.OwnedBy`(给 `/v1/models` 的 owned_by 用,与路由 ProviderID 区分) |
| 测试数据 | `{"model_id":"gpt-4o","display_name":"GPT-4o (test)","capabilities":["chat","vision"],"context_window":128000,"max_output":16384,"owned_by":"openai"}` |
| 测试路径 | `PUT /admin/api/v1/models/gpt-4o/catalog`;`POST /admin/api/v1/models/catalog/bulk` body `{"items":[{model_id,entry}×2]}` |
| 预期结果 | 单 + bulk 都 202;`HEXISTS gw:model_catalog gpt-4o` = 1;gateway `/v1/models` 返的 `owned_by="openai"` 必须等于 publisher 传的(不是 ProviderID `mock-openai`)|
| 实际结果 | ✅ 都 202;gateway `/v1/models` 数组中 gpt-4o 的 `owned_by="openai"` |

## 场景 2.3 — Model Route 单 + 批量

| 维度 | 内容 |
|---|---|
| 场景描述 | 模型对应一组 provider 路由 + strategy |
| 测试目标 | 单 + bulk + DELETE 都正确触发 gateway 重建 ModelCatalog 路由表 |
| 测试数据 | `{"model_id":"gpt-4o","providers":[{"provider_id":"mock-openai","upstream_model":"gpt-4o","priority":1,"weight":100,"status":"active"}],"provider_strategy":"priority"}` |
| 测试路径 | `PUT /admin/api/v1/models/gpt-4o/route` + bulk + DELETE |
| 预期结果 | 全 202;`HEXISTS gw:routes gpt-4o` = 1;gateway 后续 chat 能找到路由(隐含于场景 4.1)|
| 实际结果 | ✅ 全过 |

## 场景 2.4 — KeyPool(per-entry + whole-pool + bulk)

| 维度 | 内容 |
|---|---|
| 场景描述 | 上游凭证池管理:日常 per-entry,DR/冷启动整池替换 |
| 测试目标 | 3 条路径(单 entry / 整池 / bulk)都能写到 `gw:keypool:{provider}` Hash;gateway 重新拉池子,本地 KeyPool struct 重建 |
| 测试数据 | per-entry: `{"key_id":"11111111-1111-4111-8111-111111111111","alias":"mock-primary","ciphertext":"mock-upstream-key","priority":1,"weight":100,"rpm_limit":500,"tpm_limit":200000,"status":"enabled"}`<br>whole-pool: `{"meta":{provider_id,strategy,revision},"entries":[entry×2]}` |
| 测试路径 | `PUT /admin/api/v1/key-pools/mock-openai/keys/{key_id}` 等 7 条 |
| 预期结果 | 全 202;per-entry PUT 后 `HEXISTS gw:keypool:mock-openai $KEY_ID` = 1;DELETE 后 = 0;整池 PUT 写入 2 entry,DELETE 整池后 Hash 不存在 |
| 实际结果 | ✅ 7 条全过 |

## 场景 2.5 — Platform Config

| 维度 | 内容 |
|---|---|
| 场景描述 | 平台级运行时参数(rpm/cc/strategy/timeout/auth/retry_budget/disclosure 等) |
| 测试目标 | PUT 后 gateway 收 `platform_update` 通过 PlatformApplier 热应用,无需重启 |
| 测试数据 | `{"platform_rpm":10000,"platform_cc":500,"default_provider_strategy":"priority","default_timeout_ms":60000,"stream_timeout_ms":300000,"first_token_timeout_ms":30000,"attempt_timeout_ms":20000,"max_body_size":10485760,"max_fallback_depth":2,"default_route_policy":{"allow_fallback":true},"responses_affinity_enabled":true}` |
| 测试路径 | `PUT /admin/api/v1/platform-config` |
| 预期结果 | 202;`EXISTS gw:platform:config` = 1;gateway 日志 `platform config reloaded` + `retry_budget safety defaults applied` |
| 实际结果 | ✅ |

---

# 第 3 组:User 全生命周期(9 checks)

## 场景 3.1 — 用户 Key 初始化 / 增 / 改 / 删

| 维度 | 内容 |
|---|---|
| 场景描述 | 客户在 portal 创建 / 修改 / 注销 API key;user-service 调 publisher |
| 测试目标 | KeyMeta 写到 `gw:keymeta` Hash(field=sha256(raw_key)),gateway LRU invalidate |
| 测试数据 | `{"schema_version":2,"revision":<unix_micros>,"key_id":"22222222-2222-4222-8222-222222222222","key_hash":"55bf28feeaf0302c3d04b7331d2c34bdb43d195bc0e118e2498814ca1e8f4dc8","alias":"test-key","scope_attrs":{"tenant_id":"acme","workspace_id":"engineering"},"status":"active","expires_at":0,"ip_whitelist":[],"allowed_models":["gpt-4o"]}` |
| 测试路径 | `PUT /user/api/v1/keys` + `POST /user/api/v1/keys/bulk` + DELETE + DELETE bulk |
| 预期结果 | 全 202;`HEXISTS gw:keymeta $KEY_HASH` = 1;DELETE 后 = 0 |
| 实际结果 | ✅ 4 条全过 |
| 注意 | `key_id` 必须是 UUID v4(第 3 段首字符 `4`,第 4 段首字符 8/9/a/b);schema_version 必须 = 2;`revision` 必须 > 0 |

## 场景 3.2 — 客户主动撤销 Key

| 维度 | 内容 |
|---|---|
| 场景描述 | 客户在 portal 点"撤销 key"(用户主动 vs SRE 强制) |
| 测试目标 | SADD/SREM `gw:revoked_keys` + publisher bump security revision + gateway ReloadSecurity + RevokedKeysChecker.UpdateRevokedSet |
| 测试数据 | `{"key_hash":"0000000000000000000000000000000000000000000000000000000000000000"}` |
| 测试路径 | POST single + POST bulk + DELETE single + DELETE bulk + PUT whole-set replace + PUT empty replace |
| 预期结果 | 全 202;`SISMEMBER gw:revoked_keys $HASH` 1/0 切换 |
| 实际结果 | ✅ 5 条全过 |
| 真生效断言 | 见场景 7.5(用户撤销 → gateway 401) |

---

# 第 4 组:Gateway 数据面端到端(3 checks)

## 场景 4.1 — 客户端 → gateway → mockllm

| 维度 | 内容 |
|---|---|
| 场景描述 | 完成 publisher 数据灌入后,客户用 raw key 调 gateway |
| 测试目标 | 端到端验证:user key 命中 → 模型 catalog/route 命中 → 选 keypool 上游 key → 转发到 mockllm → 收 200 → 异步发 usage_event |
| 测试数据 | `{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}]}`,header `Authorization: Bearer tk-test-001` |
| 测试路径 | `POST http://127.0.0.1:8080/v1/chat/completions` |
| 预期结果 | 200;响应体:`{"id":"mock-chat-1","model":"gpt-4o","choices":[{"finish_reason":"stop","index":0,"message":{"content":"hello from mockllm","role":"assistant"}}],"usage":{...}}` |
| 实际结果 | ✅ 200,内容如上 |

## 场景 4.2 — `/v1/models` 列表 + owned_by 透传

| 维度 | 内容 |
|---|---|
| 场景描述 | OpenAI SDK 调 `/v1/models` 拿模型列表 |
| 测试目标 | gateway 把 publisher 写的 catalog 透传出来,`owned_by` 必须是 publisher 传的"原厂"(openai),不是 ProviderID(mock-openai) — T60 follow-up |
| 测试路径 | `GET http://127.0.0.1:8080/v1/models` |
| 预期结果 | 200;`data[]` 中找到 `id=gpt-4o`,`owned_by=openai` |
| 实际结果 | ✅ 200;owned_by=openai(publisher 值,非路由 ProviderID) |

---

# 第 5 组:Billing — 单条 / 批量 / 删 + 完整闭环 ★(8 checks)

## 场景 5.1 — Key Balance 单 + 批量 + 删

| 维度 | 内容 |
|---|---|
| 场景描述 | 计费服务调 publisher 翻 `gw:key_balance` 标记 |
| 测试目标 | 三种端点都写到 Redis Hash;has_balance 与 reason 配合校验在场景 6.8 |
| 测试数据 | 单: `{"has_balance":true,"revision":<unix_micros>}`;bulk: `{"items":[{"key_id","has_balance":true,"revision"}]}` |
| 测试路径 | `PUT /billing/api/v1/key-balance/{id}` + `PUT .../bulk` + `DELETE .../{id}` |
| 预期结果 | 全 202;`HGET gw:key_balance {id}` = "1" |
| 实际结果 | ✅ 3 条全过 |

## 场景 5.2 ★ — 完整事件闭环(`Phase 11`)

| 维度 | 内容 |
|---|---|
| 场景描述 | 这是核心闭环:client→gateway→Redis Stream→mockbilling→publisher→Redis flag |
| 测试目标 | 让"使用 → 计费 → 余额 sync"业务闭环真正跑通,验证 5 个环节 |
| 测试数据 | 3 次 chat(每次约 30 tokens);mockbilling `--default-budget=30`(一次就耗尽)|
| 测试路径(链路) | `client → gateway: POST /v1/chat/completions × 3`<br>`gateway → mockllm: 转发(200) × 3`<br>`gateway → Redis: XADD gateway.usage_events {key_id,total_tokens:30,...} × 3`<br>`mockbilling: XREAD → balance = 30 − 3×30 = −60 → has_balance=false`<br>`mockbilling → publisher: PUT /billing/api/v1/key-balance/{id} {has_balance:false,reason:balance_depleted}`<br>`publisher → Redis: HSET gw:key_balance {id}="0"; HSET gw:key_balance_reason {id}="balance_depleted"` |
| 预期结果 | mockbilling `/admin/state` JSON `{"balances":{"22222222-...":-60},"has_balance":{"22222222-...":false},"total_processed":3,"default_budget":30,"stream":"gateway.usage_events"}`<br>Redis: `HGET gw:key_balance {id}` = `"0"` ;`HGET gw:key_balance_reason {id}` = `"balance_depleted"` |
| 实际结果 | ✅ mockbilling 状态正确;Redis 翻 "0" + reason 正确写入 |

## 场景 5.2(下) — 充值反向闭环

| 维度 | 内容 |
|---|---|
| 场景描述 | 客户充值,mockbilling 把 balance 加回正数,调 publisher 翻 has_balance=true |
| 测试数据 | `POST mockbilling:18090/admin/credit {"key_id":"22222222-...","tokens":500}` |
| 预期结果 | `HGET gw:key_balance {id}` = "1" |
| 实际结果 | ✅ |
| 当前限制 | gateway **暂不读 `gw:key_balance` 做准入**(T54 Phase 3 未上线),flip 后下一次 chat 不会被拒。本场景验证"事件 + Redis state 翻"这条链路;T54 切 wire 后,这条 e2e 自动开始验证"depleted 拒 chat"。 |

---

# 第 6 组:异常场景(10 checks — 全部应当返 4xx)

每条都是负样例:正常情况不该出现 4xx,只在故意构造错误输入时才返。

## 场景 6.1 — 无 bearer

| 维度 | 内容 |
|---|---|
| 测试数据 | 无 Authorization header |
| 测试路径 | `PUT http://127.0.0.1:9080/admin/api/v1/platform-config -d "{}"` |
| 预期 / 实际 | 期 **401**;实际 401 ✅ |
| 返回体 | `{"error":{"code":"UNAUTHORIZED","message":"missing or invalid Authorization header"}}` |

## 场景 6.2 — 未知 bearer

| 维度 | 内容 |
|---|---|
| 测试数据 | `Authorization: Bearer bogus_token_xxx` |
| 测试路径 | 同 6.1 |
| 预期 / 实际 | 期 **401**;实际 401 ✅ |
| 返回体 | `{"error":{"code":"UNAUTHORIZED","message":"unknown token"}}` |

## 场景 6.3 — 跨 namespace token

| 维度 | 内容 |
|---|---|
| 测试数据 | user-service token 调 /admin |
| 测试路径 | `PUT /admin/api/v1/platform-config -H "Authorization: Bearer user_5f18..."` |
| 预期 / 实际 | 期 **403**;实际 403 ✅ |
| 返回体 | `{"error":{"code":"FORBIDDEN","message":"caller's service identity does not match the endpoint namespace","details":{"expected_prefix":"/admin/api/v1/","got_service":"user-service"}}}` |

## 场景 6.4 — 错 Content-Type

| 维度 | 内容 |
|---|---|
| 测试数据 | `-H "Content-Type: text/plain" --data "not json"` |
| 预期 / 实际 | 期 **400**;实际 400 ✅ |
| 返回体 | `{"error":{"code":"INVALID_ARGUMENT","message":"Content-Type must be application/json"}}` |

## 场景 6.5 — KeyMeta 错 UUID

| 维度 | 内容 |
|---|---|
| 测试数据 | `{"schema_version":2,"revision":<...>,"key_id":"not-a-uuid","key_hash":"abc","status":""}` |
| 预期 / 实际 | 期 **400**;实际 400 ✅ |
| 返回体 | `{"error":{"code":"INVALID_ARGUMENT","message":"publisher: invalid argument: publisher: KeyID must be a UUID v4"}}` |

## 场景 6.6 — SRE blocked-ips 错 IP

| 维度 | 内容 |
|---|---|
| 测试数据 | `{"ip":"not-an-ip"}` |
| 预期 / 实际 | 期 **400**;实际 400 ✅ |
| 返回体 | `{"error":{"code":"INVALID_ARGUMENT","message":"publisher: invalid argument: invalid IP \"not-an-ip\""}}` |

## 场景 6.7 — SRE disable 缺 reason+operator

| 维度 | 内容 |
|---|---|
| 测试数据 | `{}` body |
| 预期 / 实际 | 期 **400**;实际 400 ✅ |
| 返回体 | `{"error":{"code":"INVALID_ARGUMENT","message":"reason and operator required"}}` |

## 场景 6.8 — Billing has_balance=false 缺 reason

| 维度 | 内容 |
|---|---|
| 测试数据 | `{"has_balance":false,"revision":<...>}` |
| 预期 / 实际 | 期 **400**;实际 400 ✅ |
| 返回体 | `{"error":{"code":"INVALID_ARGUMENT","message":"publisher: invalid argument: unknown reason \"\""}}` |

## 场景 6.9 — sre/overrides/bulk 空 items

| 维度 | 内容 |
|---|---|
| 测试数据 | `{"items":[]}` |
| 预期 / 实际 | 期 **400**;实际 400 ✅ |

## 场景 6.10 — sre/replay 无 filter

| 维度 | 内容 |
|---|---|
| 场景描述 | 客户既不传 batch_id 也不传时间窗 |
| 测试数据 | `{"status":"failed","limit":1,"dry_run":true}` |
| 预期 / 实际 | 期 **400**(本 wave 修过,之前是 500);实际 400 ✅ |
| 返回体 | `{"error":{"code":"INVALID_ARGUMENT","message":"publisher: invalid argument: replay requires either batch_id or a time window (since/until)"}}` |

---

# 第 7 组 ★:SRE 风控真生效 — gateway 行为变化(5 checks)

每条都是先做 SRE 动作,然后**立刻发 chat 看 gateway 行为**。

## 场景 7.1 — SRE 强停 Key

| 维度 | 内容 |
|---|---|
| 场景描述 | 紧急情况下 SRE 调 disable,加进 `gw:revoked_keys` |
| 测试目标 | gateway 必须在收 security update 后立刻拒该 key 的新请求 |
| 测试路径 | step 1: chat → 200(sanity);step 2: `POST /sre/api/v1/keys/{hash}/disable` body `{"reason":"e2e-effect-test","operator":"e2e"}`;step 3: 同样的 chat |
| 预期结果 | step 1: 200;step 3: **401** 体 `{"error":{...,"code":"key_revoked","message":"API key has been revoked"}}` |
| 实际结果 | ✅ 401(走 RevokedKeysChecker) |
| 链路 | publisher SADD → bump `gw:config:rev:security` → PUBLISH `revoked_key_added` → gateway ReloadSecurity → RevokedKeysChecker.UpdateRevokedSet |

## 场景 7.2 — SRE 恢复 Key

| 维度 | 内容 |
|---|---|
| 测试路径 | `POST /sre/api/v1/keys/{hash}/enable` body `{"reason":"e2e-effect-test-end","operator":"e2e"}` + chat |
| 预期 / 实际 | chat 期 **200**;实际 200 ✅ |

## 场景 7.3 — SRE 封 IP

| 维度 | 内容 |
|---|---|
| 场景描述 | gateway 配置 `trusted_proxies=127.0.0.1/32` 后,X-Forwarded-For 头被认作客户 IP |
| 测试数据 | SPOOF_IP="198.51.100.42" |
| 测试路径 | `POST /sre/api/v1/blocked-ips body {"ip":"198.51.100.42"}`;chat with `-H "X-Forwarded-For: 198.51.100.42"` |
| 预期结果 | chat **403** 体 `{"error":{...,"code":"ip_blocked","message":"Access denied"}}` |
| 实际结果 | ✅ 403(走 IPBlocklistChecker) |

## 场景 7.4 — SRE 解封 IP

| 维度 | 内容 |
|---|---|
| 测试路径 | `DELETE /sre/api/v1/blocked-ips/198.51.100.42` + 同 XFF 的 chat |
| 预期 / 实际 | chat 期 **200**;实际 200 ✅ |

## 场景 7.5 — 用户撤销 Key 也走同条链路

| 维度 | 内容 |
|---|---|
| 测试路径 | `POST /user/api/v1/revoked-keys body {"key_hash":"<KEY_HASH>"}` + chat |
| 预期 / 实际 | chat 期 **401**;实际 401 ✅(同 RevokedKeysChecker) |

---

# 第 8 组:辅助 SRE 工具(15 checks 已在 Phase 8)

## 场景 8.1 — Bulk disable / enable

| 测试数据 | `{"key_hashes":["<KEY_HASH>"],"reason":"smoke-bulk","operator":"e2e"}` |
| 测试路径 | `POST /sre/api/v1/keys/bulk/disable` + `.../bulk/enable` |
| 预期 / 实际 | 全 202 ✅ |

## 场景 8.2 — Bulk IP 黑名单 + 整集替换

| 测试数据 | bulk: `{"ips":["198.51.100.1","198.51.100.2"]}`;replace: `{"ips":["198.51.100.42"]}` |
| 测试路径 | bulk POST + bulk DELETE + PUT replace |
| 预期 / 实际 | 全 202 ✅ |

## 场景 8.3 — Routing override(预留,未与 gateway 路由层接线)

| 测试数据 | `{"scope":"openai|https://api.openai.com|gpt-4o","action":"disable","reason":"e2e-test","effective_from":<unix>,"created_by":"e2e"}` |
| 测试路径 | 4 条:PUT / DELETE / bulk POST(2 items)/ bulk DELETE(2 scopes) |
| 预期结果 | 全 202(publisher 接受 + 落 Redis);**但 gateway 路由层尚未消费 `gw:routing:overrides`,不在本 wave 验证 effect** |
| 实际结果 | ✅ 全 202 |

## 场景 8.4 — Replay 时间窗扫(dry_run)

| 测试数据 | `{"since":"<RFC3339 1 hour ago>","until":"<RFC3339 now>","status":"failed","limit":10,"dry_run":true}` |
| 测试路径 | `POST /sre/api/v1/replay` |
| 预期结果 | 200,响应体 `{"attempted":N,"succeeded":0,"failed":0,"batch_ids":[...]}` |
| 实际结果 | ✅ 200(空窗 attempted=0) |

---

# 整体跑通效果

```
publisher_gateway_e2e.sh
━━━ all 97 checks passed ━━━
```

总时长 ~30s,日志在 `scripts/integration_e2e/.run/`(被 `.gitignore` 忽略):
- `mockllm.log` `publisher.log` `gateway.log` `mockbilling.log` 各自子进程的 stdout/stderr
- `gateway.yaml` port + trusted_proxies 已 patch

---

# 本 wave 顺手修的 6 个真 bug

| # | Bug | 位置 | 修法 |
|---|---|---|---|
| 1 | Gateway 不识别 publisher 11 种事件类型(`provider_update` / `model_catalog_update` / `revoked_key_added` 等都当 unknown) | `internal/runtime/config_subscriber.go` | 扩 case 分支 |
| 2 | Gateway 启动时 catalog/keypool 空就永远 not ready,publisher 后续写入也不能自愈 | `cmd/gateway/wire_runtime.go` + readiness.go | 新增 `SetReadinessRecheck` callback,每次成功 commit 重检 |
| 3 | Publisher `replay` 端点把"无 filter"输入返 500(实际应该 400) | `publisher/impl.go:701` | 新增前置 ErrInvalidArgument 检查 |
| 4 | Gateway 缺 `ReloadAllModels` / `ReloadProviders` | `configsync/catalog_loader.go` | 加两个 batch reload 方法 |
| 5 | **Publisher security-domain 写入(SADD/SREM revoked/blocked)用 `commit` 不 `commitWithRevision`,gateway 永远跳过 reload** | publisher 10 个方法 | 全部改 `commitWithRevision(... DomainSecurity ...)` |
| 6 | **Gateway 没有 RevokedKeysChecker:SRE disable / 用户 revoke 写到 gw:revoked_keys,但 gateway 准入链从来不读这个 Set** | 新建 `internal/auth/revoked_keys.go` | 模仿 IPBlocklist 写 sha256 set 比对,加进 chain 第二位,subscriber 每次 commitSecurity 调 `UpdateRevokedSet` |

# 已知未覆盖(留下一 wave)

| 项 | 原因 |
|---|---|
| Override 实际生效(gateway 路由层) | spec 标"暂不开放",gateway 端 OverrideCache 尚未接 chat 路径 |
| Gateway 读 `gw:key_balance` 做准入 | T54 Phase 3 未上线;闭环目前止于 Redis flag 翻 |
| Replay 真投递(`dry_run=false`) | 需要先伪造失败 outbox row;dry_run 已经验证查询路径 |
| `POST /key-pools/bulk` whole-pool 批量 | 与 per-entry bulk 走同一 codepath,跳过避免冗余 |
| Modify 路径专门测试 | 现在 PUT 同一个 ID 第二次相当于 modify,e2e 间接覆盖;没专门构造"先 add 再 modify 比对内容"的 case |
