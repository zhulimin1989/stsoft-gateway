# 网关 v0.1 TODO List

**基于设计文档差距分析生成，按依赖关系排序。**  
**原则：每完成一项，main.go 必须串联并能跑通对应的端到端验证。不产生孤岛代码。**  
**数据来源：PG 是真值，Redis 是网关热数据。网关从 Redis 加载，订阅 Pub/Sub 动态更新。**

---

## 第零阶段：鉴权真值与租户限流语义加固

这组问题优先级高于功能扩展；不先修正错误语义，线上会把平台故障误诊成用户问题，或让 tenant 限流在坏数据下静默失效。

### T00. 修正 KeyMeta 读取语义，分离 not found 与 unavailable
- [x] `internal/auth/keymeta_store_redis.go`：仅在 `ErrRedisNil` 时返回 `(nil, nil)`；Redis 超时/连接失败/ACL/解码失败/contract 校验失败必须返回 `error`
- [x] `internal/auth/key_validator.go`：`meta == nil` 继续返回 `ErrKeyNotFound`；`store error` 统一走 `ErrInternal`（后续可细化为 `keymeta_unavailable`）
- [x] `internal/auth/keymeta_store_redis_test.go`：补 `Redis nil -> not found`、`Redis down -> error`、`bad JSON -> error`、`bad schema -> error`
- [x] `internal/auth/key_validator_test.go`：补 `store unavailable -> 500`、`not found -> invalid_api_key`
- **验证**：LRU miss 且 Redis 不可用时，请求返回 500 而不是“API key not found”

### T00.1 Key 提取规范化，避免同一把 key 因 header 细节 hash 漂移
- [x] `internal/auth/key_validator.go`：`Authorization` 的 `Bearer` scheme 改为大小写不敏感
- [x] `internal/auth/key_validator.go`：对 `Authorization` / `x-api-key` / `x-goog-api-key` / `?key=` 统一 `TrimSpace`
- [x] `internal/auth/key_validator_test.go`：补 `bearer` 小写、token 首尾空格、空白 token 退化为 `ErrMissingAPIKey`
- **验证**：`Authorization: bearer tk-xxx ` 与 `x-api-key: tk-xxx` 命中同一条 KeyMeta

### T00.2 TenantBucketChecker 区分 tenant not found / unavailable / corrupt
- [x] `internal/runtime/tenant_store.go`：引入 tenant 读取错误分类，至少区分 `not found`、`transport unavailable`、`payload corrupt`
- [x] `internal/auth/tenant_bucket_checker.go`：`not found` 可放行；`transport unavailable` fail-open 但记指标；`payload corrupt` 改为 fail-close 或显式可配置
- [x] `internal/runtime/tenant_store_test.go` / `internal/auth/tenant_bucket_checker_test.go`：补坏 JSON、字段非法、Redis timeout 场景
- [x] 增加观测：`gw_tenant_store_lookup_total{result=hit|not_found|unavailable|corrupt}`
- **验证**：某租户投影 JSON 损坏时，不再静默绕过 tenant bucket

### T00.3 让 TenantBucketChecker 支持运行时热开关
- [x] `internal/auth/tenant_bucket_checker.go`：增加线程安全 `SetEnabled(bool)`
- [x] `cmd/gateway/wire_auth.go`：保留 checker 引用到 `authState`
- [x] `cmd/gateway/wire_runtime.go`：平台配置热更新时同步刷新 tenant bucket enabled 状态
- [x] 测试：无需重启即可从 `off -> on -> off` 生效
- **验证**：灰度/止血时可通过平台配置即时关闭 tenant bucket

### T00.4 trusted proxy 真实 IP 接线
- [x] `internal/ingress/decoder.go` / `cmd/gateway` wiring：把 trusted proxies 传入 `RealIP(...)`，不再固定传 `nil`
- [x] `internal/auth/ip_whitelist.go` / `internal/auth/ip_blocklist.go` 继续只消费 `rc.ClientIP`
- [x] 补 trusted proxy / spoofed XFF / IPv6 测试
- **验证**：海外/反代部署下，白名单、黑名单、abuse detector 命中真实客户端 IP

---

## 第一阶段：基础设施（Redis 客户端 + 错误格式）

没有 Redis 客户端，后面所有功能都跑不起来。

### T01. 实现 go-redis 客户端
- [ ] 引入 github.com/redis/go-redis/v9
- [ ] infra/redis_impl.go：实现 infra.RedisClient 接口（Eval/Get/Set/Incr/Decr/Ping）
- [ ] 支持单机和 Cluster 模式，通过配置切换
- [ ] config/gateway.yaml：增加 redis 配置段（addr / password / db / cluster）
- [ ] main.go：启动时创建 Redis 客户端，Ping 验证连通性
- [ ] 测试：用 Docker Redis 验证连通
- **验证**：`go run ./cmd/gateway` 启动日志显示 "redis connected"

### T02. 修复错误格式，对齐设计规范
- [ ] model/errors.go：APIError 增加 Param / RequestID 字段
- [ ] model/errors.go：WriteError 自动填入 request_id
- [ ] 补齐错误码：409 idempotency_conflict / 422 context_length_exceeded / 502 upstream_error / 504 区分 upstream_timeout / upstream_ttfb_timeout / upstream_stream_timeout
- [ ] 错误响应格式：`{"error":{"message":"...","type":"...","code":"...","param":null,"request_id":"..."}}`
- [ ] 测试：每种错误码格式验证
- **验证**：触发 401/403/429/502/504，响应格式完全匹配设计

---

## 第二阶段：从 Redis 加载配置 + 动态更新

### T03. 从 Redis 加载 ModelCatalog + KeyPool
- [x] 定义 Redis key 规范：`gw:model_catalog` / `gw:routes` / `gw:providers` / `gw:keypool`（Hash）+ `gw:platform:config` / `gw:security:policy`（String）
- [x] `internal/configsync/catalog_loader.go`：从 Redis HGETALL/GET 加载运行时配置，并构建 `ModelCatalog` / `KeyPool`
- [x] `cmd/gateway/wire_infra.go`：启动时从 Redis 加载运行时配置（不再硬编码）
- [x] `scripts/seed_redis.sh`：Redis 种子数据脚本（至少配置 openai + deepseek 两个 Provider）
- [ ] 测试：Redis 有数据 → 加载成功；Redis 空 → 启动行为与当前设计口径一致（当前实现允许 empty start，靠 Pub/Sub 热加载）
- **验证**：运行 seed 脚本后启动网关，`curl /v1/models` 返回真实模型列表

### T04. 从 Redis 加载 KeyMeta
- [x] `internal/auth/keymeta_store_redis.go`：实现 `KeyMetaStore`，从 Redis Hash `gw:keymeta` 回源
- [x] 本地 LRU 缓存：命中直接返回，miss 回查 Redis
- [x] `cmd/gateway/wire_auth.go`：创建 `KeyMetaStore` → 注入 `KeyValidator`
- [x] `scripts/seed_redis.sh`：增加测试 Key 种子数据
- [x] 测试：LRU hit / Redis hit / 都 miss → 401
- **验证**：用种子 Key 调用，鉴权通过

### T05. Redis Pub/Sub 订阅动态更新
- [x] `internal/runtime/config_subscriber.go`：订阅 Redis 频道 `gw:config:update` + `gw:security:update`
- [x] 收到消息后增量 reload `ModelCatalog` / `KeyPool` / `Platform` / `Security`；`KeyMeta` / `Tenant` 走 LRU invalidate + 下次回源
- [x] 消息格式：支持 `model_update` / `model_delete` / `keypool_update` / `key_update` / `key_revoke` / `tenant_update` / `tenant_revoke` / `platform_update` / `security_update` / `full_reload`
- [x] LRU 主动失效：收到 `key_revoke` / `key_update` / `tenant_update` / `tenant_revoke` 立即清缓存
- [x] `cmd/gateway/wire_runtime.go`：启动后台 goroutine 订阅，并接入 platform hook / tenant store / scoped CB / cooling state
- [x] 测试：`internal/runtime/config_subscriber_test.go` 覆盖 model/platform/security/key/tenant/full_reload 路径
- **验证**：运行中修改 Redis 中的 Key 状态 → 发布通知 → 下次请求鉴权失败

---

## 第三阶段：串联已有组件到 main.go

### T06. 串联 Auth Chain
- [x] `cmd/gateway/wire_auth.go`：串联 `PreAuthIPLimiter` / `PlatformLimiter` / `IPBlocklist` / `AbuseDetector` / `KeyValidator` / `StatusChecker` / `ExpiryChecker` / `IPWhitelistChecker` / `ModelPermissionChecker` / `GuardrailChecker` / `IdempotencyChecker` / `TenantBucketChecker` / `PolicyResolver` / `UnifiedPolicyGate`
- [x] 按顺序注册到 `Chain`
- [x] Redis 客户端注入到 `PlatformLimiter` / `AbuseDetector` / `KeyValidator` / `IdempotencyChecker` / `TenantBucketChecker` / `UnifiedPolicyGate` 依赖的 evaluator
- [x] 传给 `ingress.NewServer`（不再是 nil）
- [x] 测试：无 Key → 401，合法 Key → 200，过期 Key → 401，超速 → 429
- **验证**：完整鉴权链路跑通

### T07. 串联 observe + response 到请求链路
- [x] `main.go`：通过 `mustBuildEmitter` 创建 `BufferedEmitter`，默认 inner=`LogEmitter`，支持 `kafka` / `redis_streams` 后端
- [x] `response/responder.go`：成功响应路径在写回前调用 `ExtractUsage`，把 usage / finish_reason / response_size 回填到 `rc`
- [x] `dispatch.go`：统一在 `postProcess()` 中执行 finalize / concurrency release，并把结果写入 `rc.RequestQuotaSettlement`
- [x] `dispatch.go`：主链观测产物已统一为 `request_event`，通过 `observe.EmitRequestEvent(BuildRequestEvent(rc))` 发出
- [x] `dispatch.go`：异步后处理通过 `PostProcessPool` 承接 `TPMCorrector` / token metrics / idempotency cache
- [x] 测试：`TestDispatch_EmitsRequestEvent` / `TestDispatch_ModelNotFound_EmitsFailureRequestEvent` / `TestDispatch_RequestEventIncludesUsageAndSettlement`
- **验证**：发请求 → 查日志 / sink → 有 `request_event`，含 tokens / latency / quota_settlement

### T08. 串联 runtime.HealthState → routing.HealthFilter
- [x] 旧 `HealthState` 方案已收敛为 `runtime.ScopedCB + routing.ScopedHealthFilter`
- [x] `cmd/gateway/wire_dispatch.go`：创建 `ScopedCB`，注册 `ScopedHealthFilter`，并注入 `planner.SetScopedHealthChecker(scopedCB)`
- [x] `internal/dispatch/executor.go`：每次上游尝试结束后调用 `scopedCB.HandleResult(plan, result, probeLease)` 记录 success / failure
- [x] `routing.DefaultPlanner`：路由阶段过滤 provider-model / provider-endpoint 不健康候选；key 级健康检查在选 key 时执行
- [x] 测试：`TestDispatch_HealthFilterSkipsOpenProvider` + `internal/runtime/scoped_cb_test.go` 覆盖 unhealthy 过滤与失败晋升
- **验证**：将主 Provider 对应 `pm/pe` scope 打开后，请求自动切到健康备选

### T09. 串联 providerctl.BudgetGate
- [x] 旧 `BudgetGate` 方案已合并为 `providerctl.CombinedProviderGate`
- [x] `cmd/gateway/wire_dispatch.go`：从 `gwConfig.Platform.ProviderBudgetPolicies` 加载 provider-side budget/RPM/TPM policy，创建并注册 `CombinedProviderGate`
- [x] `internal/providerctl/combined_gate.go`：预算、RPM、TPM 在一次 Redis `EVAL` 中统一判定，并把 budget / rate-limit reservation 写回 `rc`
- [x] `internal/dispatch/finalizer.go`：请求完成后统一 settle / rollback provider budget reservation
- [x] 测试：`internal/providerctl/combined_gate_test.go` 覆盖 over-budget reject / fail-open/fail-close / reservation 写回；`TestDispatch_GateRejects` 覆盖 gate reject 后回退
- **验证**：为主 Provider 配极低 budget policy → gate reject → 自动回退到下一个可用 Provider

### T10. 修复响应头，对齐设计规范
- [x] 统一使用 `X-Model-ID`，旧 `X-Model-Used` 不再写出
- [x] 成功/错误响应均支持 `X-Provider`（受 disclosure policy 控制）
- [x] 输出 `X-RateLimit-Limit/Remaining-{RPM,TPM}` 头
- [x] 输出 `X-Quota-Status`
- [x] `usage._gateway` 已包含 `provider / model_id / latency_ms / ttfb_ms`
- [x] 非流式响应在 `response/responder.go` 中调用 `WriteResponseHeaders`
- [x] 测试：`headers_test.go` + `gateway_meta_test.go` + `TestResponderWriteResult_WritesPlatformHeaders`
- **验证**：`curl -i` 可见完整响应头；响应体 `usage._gateway` 含路由与时延元信息

---

## 第四阶段：Auth 头多格式 + 模型名规范

### T11. Auth 头 4 种格式提取
- [x] `auth/key_validator.go`：按优先级提取 `Authorization Bearer > x-api-key > x-goog-api-key > ?key=`
- [x] 提取后统一走同一条 `key_hash -> KeyMeta` 查找路径（当前实现是 `sha256`，与后续 HMAC 安全加固拆分）
- [x] 转发到上游时不透传客户端 Auth 头；由各 provider adapter 按 `plan.AuthType` 重建目标头（如 `Authorization` / `x-api-key` / `x-goog-api-key`）
- [x] 测试：`TestBuildAuthChain_AcceptsAllClientAuthFormats` 覆盖 4 种入口；`TestE2E_Stream_Anthropic` / `TestE2E_GeminiInboundToGemini` 覆盖上游头替换
- **验证**：Anthropic SDK 默认头 `x-api-key: tk-xxx` 可通过网关鉴权，且上游收到的是 provider secret 而不是客户端 key

### T12. provider/model 命名规范
- 待梳理问题：
  - [x] 同一逻辑模型允许 `gpt-4o` / `openai/gpt-4o` 两种入口；观测口径约定为：`requested_model` 保留原请求，`resolved_model` 记录归一化后的逻辑模型
  - [x] 字段边界：`requested_model`=客户端原值；`resolved_model`=alias/degrade/prefix 归一化后的主逻辑模型；`upstream_model`=供应商真实模型名；`actual_model`=最终成功服务的逻辑模型
  - [x] 无前缀模型继续按 `ModelCatalog` 默认路由顺序挑选候选 Provider
  - [x] provider 前缀语义定为“强约束路由”：`openai/gpt-4o` 只看 openai 路由；fallback 也继承这个约束
- [x] `routing/normalizer.go`：解析 model 字段的 provider 前缀
- [x] `"openai/gpt-4o"` → provider=`openai`, model=`gpt-4o`
- [x] `"gpt-4o"`（无前缀）→ 查 `ModelCatalog` 并保持默认候选顺序
- [x] 测试：`TestDefaultPlanner_ProviderPrefixedModelFiltersRoutes` / `TestDefaultPlanner_UnprefixedModelUsesCatalogDefaultOrdering` / `TestDefaultPlanner_ProviderPrefixedAliasResolvesCanonicalModel`
- **验证**：`model=openai/gpt-4o` 和 `model=gpt-4o` 都正确路由；旧的 prefixed catalog key 兼容路径保留

---

## 第五阶段：入站协议（3 种客户端格式 → StandardRequest）

### T13. Anthropic 入站协议 POST /v1/messages
- [x] `ingress/decoder_registry.go`：已通过 `anthropicDecoder` 注册 `POST /v1/messages`
- [x] `ingress/decoder_anthropic.go`：Anthropic Messages API → `StandardRequest`
  - 顶级 `system` 字段插到 `messages[0] role=system`
  - `max_tokens` 缺失时返回 `invalid_request_error`
  - `content` 支持 string / text blocks / image blocks；base64 image 统一归一化到 `image_url`
  - 当前入口不强制校验入站 `anthropic-version`；该头由 `upstream/adapter_anthropic.go` 在出站时统一注入，避免把供应商头要求暴露成网关入口硬门槛
- [x] 测试：`decoder_anthropic_test.go` + `decoder_reasoning_test.go` + `decoder_registry_test.go`
- **验证**：`TestE2E_AnthropicInboundToAnthropic` / `TestE2E_AnthropicInboundStreaming` / `TestE2E_AnthropicInboundToolUse` 已覆盖 Anthropic 入站到真实转发链路

### T14. Gemini 入站协议 POST /v1beta/models/{model}:generateContent
- [x] `ingress/decoder_registry.go`：已通过 `geminiDecoder` 注册 `POST /v1beta/models/` 前缀，并在同一 decoder 内区分 `:generateContent` / `:streamGenerateContent`
- [x] `ingress/decoder_gemini.go`：Gemini → `StandardRequest`
  - model 从 URL path 提取
  - `contents` → `messages`（`model` → `assistant`）
  - `systemInstruction.parts` → `system` message
  - `generationConfig` → 统一顶层字段；Gemini 原生 structured output / native tools 也保留到标准结构
  - `inlineData` 统一归一化到 `image_url`
- [x] 测试：`decoder_gemini_test.go` + `decoder_reasoning_test.go` + `decoder_registry_test.go`
- **验证**：`TestE2E_GeminiInboundToGemini` / `TestE2E_GeminiInboundStreaming` / `TestE2E_GeminiInboundFunctionCall` / `TestE2E_GeminiInboundVision` 已覆盖 Gemini 入站与流式链路

---

## 第六阶段：出站 Provider Adapter（10 个，不含百度）

### T15. OpenAI 兼容 Provider 批量处理（6 个）
- [x] 旧“一个 provider 一个 adapter”方案已收敛为 `providerprofile + protocol bundle`
  - `openai_request/openai_response` 作为通用 OpenAI 兼容 bundle
  - `doubao_request` / `azure_openai_request` 只覆盖 URL / Auth 差异，其余仍复用 OpenAI 响应解析
- [x] `providerprofile/builtin_openai.go`：已内建 DeepSeek / Kimi / Hunyuan / Qwen 等 OpenAI 兼容 provider；Doubao / Azure 使用独立 bundle
- [x] `upstream/bundle_templates.go` + `builtin_registry.go`：统一注册 openai / doubao / azure bundle，并按 provider profile 解析到正确 adapter
- [x] 测试：`adapter_openai_test.go` + `adapter_doubao_test.go` + `adapter_azure_test.go` + `builtin_registry_test.go`
- **验证**：registry 已覆盖 `deepseek / kimi / hunyuan / qwen / doubao / azure` 的 request/response adapter 绑定；OpenAI 兼容请求继续保持原 wire 格式

### T16. Anthropic 出站 Adapter
- [x] `upstream/adapter_anthropic.go`：`StandardRequest` → Anthropic Messages API
  - `system` message 提取到顶级
  - `max_tokens` 缺省时补默认值
  - function tools / thinking / beta headers 已接通
  - 统一注入 `x-api-key` + `anthropic-version`
- [x] 响应解析：`content[] / stop_reason / usage / cache token` 已映射到标准响应
- [x] SSE：支持 `message_start / content_block_start / content_block_delta / message_delta / message_stop`
- [x] 测试：`adapter_anthropic_test.go` + `sse_transport_test.go`
- **验证**：`TestE2E_OpenAIInboundToAnthropicUpstream`、`TestE2E_ResponsesInboundToAnthropicUpstream`、`TestE2E_GeminiInboundToAnthropicUpstream` 已覆盖跨协议到 Anthropic 的主链

### T17. Gemini 出站 Adapter
- [x] `upstream/adapter_gemini.go`：`StandardRequest` → Gemini `generateContent`
  - `messages` → `contents`（`assistant` → `model`）
  - `system` → `systemInstruction.parts`
  - tools / native Gemini tools / structured output / thinking 已接通
  - stream 自动切 `:streamGenerateContent`
- [x] 响应解析：`candidates[] / functionCall / usageMetadata / finishReason` 已映射到标准响应
- [x] SSE：Gemini chunk 与 usageMetadata 已接通标准流事件
- [x] 测试：`adapter_gemini_test.go` + `adapter_gemini_embed_test.go` + `sse_transport_test.go`
- **验证**：`TestE2E_OpenAIInboundToGeminiUpstream`、`TestE2E_AnthropicInboundToGeminiUpstream`、`TestE2E_GeminiInboundToGemini` 已覆盖 Gemini 出站主链

### T18. Zhipu（智谱）出站 Adapter
- [x] `upstream/adapter_zhipu.go`：已实现 `id.secret` → JWT HS256 鉴权
- [x] 请求/响应继续复用 OpenAI 兼容 body / response 语义，仅替换 URL 与 Auth
- [x] `providerprofile/builtin_glm.go` + `bundle_templates.go`：GLM bundle 已注册到默认 registry
- [x] 测试：`adapter_zhipu_test.go` + `adapter_zhipu_embed_test.go`
- **验证**：`TestE2E_OpenAIInboundToZhipuUpstream`、`TestE2E_ZhipuInboundEndpointAcceptsGLMSDKRequests`、`TestE2E_ZhipuNativeStream` 已覆盖 chat / native / stream

---

## 第七阶段：补齐端点

### T19. POST /v1/embeddings 端点
- [x] `model/standard.go`：已定义 `StandardEmbeddingRequest / StandardEmbeddingResponse`
- [x] `ingress/decoder_registry.go`：已注册 `/v1/embeddings` 与 `/api/paas/v4/embeddings`
- [x] `ingress/decoder_embedding.go`：已解析 `model + input + encoding_format + dimensions + user`
- [x] `upstream/transport.go`：embedding 请求已走独立分支
  - OpenAI-compatible：复用 `EmbeddingAdapter`
  - Azure：`AzureEmbeddingAdapter`
  - Gemini：`GeminiEmbeddingAdapter`
  - Zhipu：`ZhipuEmbeddingAdapter`
- [x] 测试：`decoder_embedding_test.go` + `adapter_embedding_test.go` + `adapter_azure_embed_test.go` + `adapter_gemini_embed_test.go` + `adapter_zhipu_embed_test.go` + `embeddings_e2e_test.go`
- **验证**：`TestE2E_Embeddings_OpenAICompat` / `TestE2E_Embeddings_Azure` / `TestE2E_Embeddings_Gemini` / `TestE2E_ZhipuEmbeddingsEndpoint` 已覆盖主链

### T20. GET /v1/models 端点完善
- [x] `ingress/server.go`：`handleModels` 已从 `ModelCatalog` 输出真实模型列表
- [x] 有 key 时按 `KeyMeta.allowed_models` 过滤；无 key / 鉴权失败时返回未过滤列表
- [x] 返回字段已包含：`id / object / created / owned_by / capabilities / context_window / max_output_tokens`
- [x] 额外暴露：`providers / routes / default_strategy / fallback_model / alias_target`
- [x] 测试：`server_test.go` + `models_e2e_test.go`
- **验证**：`TestE2E_Models_NoAuthReturnsAll` / `TestE2E_Models_FilteredByKey` / `TestE2E_Models_ProviderMetadataPresent`

---

## 第八阶段：端到端验收

### T21. 完整用户旅程验收脚本
- [ ] scripts/acceptance/e2e_full.sh：
  ```
  1. 启动网关（依赖 Redis + Docker Compose）
  2. seed Redis（Provider / Model / Key 数据）
  3. 无 Key → 401
  4. 错误 Key → 401
  5. 合法 Key + OpenAI 格式 /v1/chat/completions → 200
  6. 合法 Key + Anthropic 格式 /v1/messages → 200
  7. 合法 Key + Gemini 格式 /v1beta/models/gemini-2.0-flash:generateContent → 200
  8. 合法 Key + model=openai/gpt-4o → 路由到 OpenAI
  9. 合法 Key + model=deepseek/deepseek-chat → 路由到 DeepSeek
  10. 超速 → 429 + X-RateLimit 响应头
  11. /v1/embeddings → 200
  12. /v1/models → 返回模型列表
  13. 流式 SSE → chunk 正确到达
  14. Provider 不可用 → Fallback 到另一个
  15. 日志中有 UsageEvent
  ```
- [ ] CI 集成：Docker Compose 启动 Redis + mock upstreams + 网关 → 跑验收脚本
- **验证**：脚本全部通过

---

## 第九阶段：可测试性下沉（能单测的就不走接口测试 / 独立 mock 服务）

目标：把“纯逻辑 / 时间状态机 / 进程内依赖协作”尽量下沉到单元测试与进程内集成测试；只把真实协议、Redis Lua、跨进程行为留给接口测试。

### T22. 为墙钟驱动状态机引入 fake clock seam
- [ ] `internal/runtime/cb_tracker.go`：把 `time.Now()` / `time.Since()` 抽成可注入 clock
- [ ] `internal/routing/latency_tracker.go`：把 `LastSeen` / `freshTTL` 判定改为 clock 驱动
- [ ] `internal/runtime/cb_tracker_test.go`：去掉 `time.Sleep`，改成推进 fake clock 覆盖 Open → HalfOpen → Closed / ReOpen
- [ ] `internal/routing/latency_tracker_test.go` / `internal/routing/latency_selector_test.go`：去掉 TTL / eviction 的真实等待
- [ ] 约束：业务状态机测试不得再依赖毫秒级 sleep
- **验证**：相关测试在无 `sleep` 情况下稳定通过，单测耗时显著下降

### T23. 为本地 TTL/LRU store 引入统一 clock，消灭缓存类 sleep 测试
- [ ] `internal/auth/keymeta_store_redis.go`：LRU 过期判定改为 clock 驱动
- [ ] `internal/runtime/tenant_store.go`：TTL / eviction 改为 clock 驱动
- [ ] `internal/runtime/key_spend_store.go`：TTL / inflight load 缓存改为 clock 驱动
- [ ] `internal/auth/keymeta_store_redis_test.go` / `internal/runtime/tenant_store_test.go` / `internal/runtime/key_spend_store_test.go`：用 fake clock 覆盖 TTL expiry / refetch / eviction
- [ ] 如有必要，新增 `internal/testclock` 或复用统一 clock 抽象，避免每个 store 自己造轮子
- **验证**：缓存类测试不再依赖 `time.Sleep`，TTL 边界用例可精确断言

### T24. 热更新状态收敛为 immutable snapshot + atomic swap
- [ ] `internal/dispatch/executor.go`：把 `providerCCLimits` / `accountCCLimits` / `attemptTimeoutMs` / `disclosure` 收敛为只读 snapshot
- [ ] `internal/response/responder.go`：把 `providerCodes` / `disclosure` / `responseFastPath` 收敛为只读 snapshot
- [ ] `internal/dispatch/dispatch.go` / `cmd/gateway/wire_runtime.go`：热更新改为构造新 snapshot 后一次 swap，不再逐字段裸写
- [ ] 为 reload 与请求并发场景补 `go test -race` 可覆盖的进程内测试
- [ ] 约束：请求热路径不得直接读取“reload goroutine 正在原地修改”的 map / struct
- **验证**：并发 reload + 压测单测在 `-race` 下无数据竞争

### T25. 抽出 PlatformApplier，降低 `wire_runtime.go` 闭包耦合
- [ ] 从 `cmd/gateway/wire_runtime.go` 抽出 `PlatformApplier`（或同等职责对象），输入 `PlatformConfig`，输出对子系统的确定性更新
- [ ] 把 planner / provider gate / dispatcher / transport / tenant bucket checker / ingress timeout 的刷新逻辑迁出匿名闭包
- [ ] 为 `PlatformApplier` 补 table test：给定 platform config，断言各依赖收到的更新值
- [ ] 保留 `config_subscriber` 只负责订阅与分发，不承担业务编排细节
- **验证**：无需启动 subscriber goroutine，即可单测 platform config 热更新行为

### T26. 收紧 setter-after-construction，明确“构造注入”与“热更新注入”边界
- [ ] 梳理 `internal/dispatch/dispatch.go` / `internal/dispatch/executor.go` 现有 setter，区分启动期一次性依赖 vs 运行期热更新字段
- [ ] 能在 `NewDispatcher` / `NewExecutor` 构造时注入的依赖，不再通过 `SetXxx()` 后补
- [ ] 运行期必须变化的字段，只允许走 T24 的 snapshot/applier 路径
- [ ] 为构造后的只读对象补轻量单测，避免“调用顺序就是正确性”的隐式约束
- **验证**：新对象在测试里可一次构造完成，最少依赖即可驱动核心逻辑

### T27. 清理 goroutine + sleep 型测试，降级为进程内可控测试
- [ ] `internal/runtime/config_subscriber_test.go`：能用 channel/ack 驱动的地方去掉 `sleep`
- [ ] `internal/runtime/lease_janitor_test.go`：改为可控 ticker / clock / hook 驱动
- [ ] `cmd/gateway/wire_server.go` 相关 SSE drain 行为：抽出可测循环条件，避免只能靠真实时间等待
- [ ] 规则：后台 worker 测试优先用 fake ticker、channel、done ack，不用“等 50ms 希望 goroutine 跑完”
- **验证**：后台循环类测试在本机与 CI 上无偶发抖动

### T28. 明确测试分层，能下沉到单测的就不再补接口测试
- [ ] 为 `internal/model/amount_policy.go`、`internal/response/disclosure_filter.go`、`internal/auth/quota_policy_evaluator.go` 等纯逻辑模块补齐 table-driven unit tests
- [ ] 约定测试分层：
  - L0 单测：纯函数 / 规则分类 / JSON 改写
  - L1 进程内测试：fake clock / fake redis / 并发 reload / race
  - L2 接口测试：真实 HTTP handler、真实 Redis Lua、真实协议适配
  - L3 端到端：少量关键旅程
- [ ] 新增或补充文档：什么时候允许引入独立 mock 服务；默认答案应为“不允许，除非验证跨进程协议兼容性”
- [ ] 回收可替代的重型接口测试，避免同一行为在 L0/L1/L2 重复覆盖
- **验证**：新增功能默认先写 L0/L1；只有协议边界与跨进程行为才新增接口测试

---

## 第十阶段：Provider 实时路由视图与控制面观测分层

设计文档：`docs/provider实时路由与控制面观测分层设计_2026-05-12.md`

目标：修正 `latency` 选路当前单 Pod 私有、跨实例不一致的问题，同时给 control-server / frontend 建立 provider 的 live view、analytics view 和 decision audit 能力；保持 `request_event` 作为唯一原始事实源，不让 control-plane 反过来主导网关实时选路。

### T29. [gateway] 抽象网关路由实时视图基础组件
- [ ] 第一个 PR 先落骨架：`internal/routing/latency_summary.go` + `internal/routing/cluster_shadow.go` + `GATEWAY_LATENCY_SHADOW_MODE`
- [ ] `internal/routing/latency_store.go`：定义 `LatencyLocalStore` / `ClusterShadow` / `LatencySummary` 等基础接口与结构
- [ ] 以可合并 bucket 摘要替换单 `EWMA` 存储；不要只存 `p50/p95/count`
- [ ] 明确共享 shadow 只覆盖 `provider_model` 粒度；v1 的 `account/key` 粒度健康继续只由 `ScopedCB` 负责，`KeyFailureTracker` 留到 v1.5 / task #44
- [ ] `internal/routing/latency_tracker.go`：保留旧实现作为 fallback 或兼容开关
- [ ] 引入 `GATEWAY_LATENCY_SHADOW_MODE=off|observe|enforce`，支持双跑观测后再切主链
- [ ] `internal/routing/*_test.go`：补 bucket 合并、p50/p95 重算、`bounds_version` 兼容、`shadow_freshness_ttl` 判定、timeout penalty、error classification 单测
- [ ] 所有时间相关逻辑必须支持 fake clock，不允许新增 sleep 驱动测试
- **验证**：单 Pod 内即可正确从最近样本窗口生成摘要，并在不依赖真实时间等待的情况下稳定通过测试

### T30. [gateway] 实现 Redis latency 热状态共享
- [ ] 约定 key：`gw:latency:<region>:<model_alias>`；其中 `model_alias = resolved_model`；field：`<pod_id>|<provider_id>|<base_url>|<upstream_model>`
- [ ] `region` 来源：`GATEWAY_REGION` 环境变量为主，yaml 为兜底；当 shadow mode != `off` 且未配置 region 时拒绝启动
- [ ] 先抽 `internal/routing/shadow_merge.go`，统一 `mergeSummaries` / `quantile` / `buildClusterShadow`
- [ ] 增加 `testdata/shadow_merge_golden.json`，让 GW 与后续 CP 对齐同一份 golden fixture
- [ ] Redis 只写 region 桶，不 dual-write `global` 桶；global 视图只在读路径合并
- [ ] `internal/routing/flusher.go`：每 5s 把 dirty summary `HSET` 到 Redis，并续 `EXPIRE`
- [ ] `internal/routing/puller.go`：每 5s 拉本 region 的 hash，过滤 stale field，合并到本地 `ClusterShadow`
- [ ] 启动 bootstrap pull、Redis unavailable 降级、`shadow_freshness_ttl=5m`、TTL=10m
- [ ] bucket schema 增加 `bounds_version`；不同 version 不合并
- [ ] Redis Cluster v1 不手工加 `{}` hash tag；让 key 按完整 key 自然分片，避免为暂不存在的多 key 原子操作牺牲均衡
- [ ] 摘要至少补 `ok_latency_sum_us`；stream 额外区分 `ttfb_summary` 与 `total_summary`
- [ ] 增加容量估算与 flush 策略：dirty-only flush、热点 scope 限流、必要时拉长到 10~15s
- [ ] 明确只有 gateway 写这类 latency shadow；control-plane 不写
- **验证**：两个 gateway 实例对同一模型的 latency 视角可收敛；Redis 短暂不可用时路由不失败，只退回旧 shadow 或静态顺序

### T31. [gateway] 接入 ShadowSelector、override 与静态 fallback
- [x] `internal/routing/latency_selector.go`：`ShadowSelector` 已在 `enforce` 模式接管 `latency` 策略（`wire_dispatch.go`），读 `ClusterShadow`
- [x] 引入 `buffer_ratio` 容差随机与 `latency_slo_ceiling_ms`，避免流量塌到单一 provider
- [x] `buffer_ratio` 默认 `0.15`（落在 `0.15~0.20` 区间），压测校准后续微调
- [ ] v1 默认 `latency_slo_ceiling_ms` 按请求类型差异化（chat=5000 / embed=2000 / 未知=5000）：当前用一刀切 5000ms；接 platform config 下发推后到独立 PR（见 spec `2026-05-12-cp-routing-feedback-loop-design.md` 的 out-of-scope）
- [x] v1 与 `ScopedCB` / health filter 串联，求值顺序：override → CB → ClusterShadow → buffer 随机；`KeyFailureTracker` 接入留 v1.5
- [x] `internal/routing/override_cache.go`：启动 HGETALL bootstrap + Pub/Sub `gw:config:update` 失效 + 30s refresh 兜底
- [x] 第一版 override 支持 `disable` / `pin`；语义通过 `MatchHardOverride`（pin = bypass CB/shadow）与 `MatchSoftOverrideFilter`（disable = 仍受 CB/shadow 约束）区分。`weight_boost` / `weight_reduce` 留 CP P3 时扩展（gateway 见到未知 action 跳过 + warn）
- [x] 给 bucket->quantile merge 与线性插值规则落统一伪码实现，并补跨实现 golden fixture
- [ ] `observe` 模式至少运行 `24h`，对比“旧 EWMA 选 X / 新 shadow 选 Y”差异分布；差异 `< 10%` 再切 `enforce`
- **验证**：warm 候选时走 latency + buffer；all cold 时回退 `fixed_order/priority`；人工 disable/pin 可热更新生效；live p95 与 gateway 内部计算使用同一 fixture 一致

### T32. [gateway] 补齐 `request_event` 的 provider 路由语义
- [x] 字段清单以设计文档 `§6.5` 为唯一 schema 约束；不再维护第二份独立字段表
- [x] 核查并补齐 `region`（`RequestEventDecision.Region`）、provider scope（已在 `attempts[]`）、decision detail（`decision.steps[]` 新增 `component=shadow_selector` step）。`failure_classification` 显式字段推后——`sample_recorder` 内部已按 §6.7 分类喂 shadow，CP 用现有 `Error.Type` 已能区分 client/provider/timeout
- [x] 继续复用 `request_event` 作为唯一原始事实源，不新增第二套 provider raw fact topic/table
- [x] 成本字段继续由 control-server 基于 tariff 计算；gateway 不新增 `float64` 成本真值
- [x] 为 `request_event` 增加“为何选中当前 provider”的必要审计字段：`decision.steps[]` 内的 `component=shadow_selector` step 携带 `attributes.candidates / buffer_candidates / override_match`，`step_code` 为 reason code
- [x] 明确 decision audit 最小字段集：见 spec `2026-05-12-cp-routing-feedback-loop-design.md` §1（candidates map / buffer / override_match / chosen scope / reason_code）
- [x] 流式断连样本补 `disconnect_stage=stream_start/stream_mid`，并区分 TTFB / total 语义
- **验证**：control-server 仅消费 `request_event` 就能还原 provider 维度的 live/analytics/audit 所需事实

### T33. [control-server] 建 provider read model 与 live view
- [ ] control-server 继续基于 `request_event` 落 provider 聚合表，不新增第二套 raw fact 真相源
- [ ] 提供 `routing_live` API：通过 `GW` 内部 admin port 的 `/admin/routing/shadow` 拉同源热状态，展示网关当前实时路由视图
- [ ] admin 接口鉴权采用 shared secret header；只暴露 `ClusterShadow` 快照，不暴露未 flush 的 dirty summary
- [ ] 提供 analytics API：5min/1h/1d 趋势、成本、影响分析、按 request_id 查询决策审计
- [ ] live view 与 analytics view 在接口命名和返回字段上显式区分
- [ ] 若 live view 需要跨 region 展示，先支持 `region` 过滤，再补 global 汇总
- [ ] 与 gateway 共用同一 bucket merge / quantile 算法 fixture
- **验证**：运营端可同时看到“网关现在怎么选”与“过去一段时间整体表现如何”，且两者语义不混淆

### T34. [control-server] 建 provider override 闭环
- [ ] control-server 建 `provider_override` / `provider_override_audit`
- [ ] Redis 建 `gw:routing:overrides`，只存人工控制结果，不存 control-plane 聚合出的实时 latency 结果
- [ ] override API：create / approve(optional) / revoke / expire
- [ ] override 语义补 `soft_override` / `hard_override`
- [ ] gateway 订阅 `gw:config:update`，本地 `OverrideCache` 失效重载
- [ ] 失效调度与审计回放补齐
- **验证**：SRE 可在不改配置、不重启 gateway 的情况下禁用或 pin 某 provider，并在控制面审计中看到全链路痕迹

### T35. [control-frontend] 前端三视图与排障说明
- [ ] `Routing Live`：显示秒级热视图，明确“仅解释当前路由倾向”
- [ ] `Analytics Trend`：显示分钟级/小时级聚合，明确“不等于当前路由值”
- [ ] `Decision Audit`：按 request_id 查看候选集、fallback、override、最终命中原因
- [ ] 补充排障说明，明确何时看 live、何时看 trend、何时看 audit
- **验证**：同一 provider 在前端可同时看到 live 与 trend，两者数值允许不同但语义清晰可解释

---

## 第十一阶段：Provider 账户预算预防式管理

设计文档：`docs/superpowers/specs/2026-05-12-provider-budget-prevention-design.md`

目标：把"识别余额不足错误再处理"的反应式思路（旧 §13.3-§13.5）替换为"CP 主动监测 spend、余额耗尽前主动 disable"的预防式管理。Gateway 仅通过 `OverrideCache`（T31 已实现）消费 CP 决策；分析、监控、决策全部在 control-plane。

### T36. [control-server] Provider 账户预算数据模型与聚合
- [ ] DB schema 扩展：`provider_account` 增加 `budget_total / budget_currency / budget_period / budget_period_reset / budget_source / last_balance_sync_at` 字段
- [ ] 新表 `provider_account_spend_state`：`spend_cumulative_usd / spend_window_start / last_event_offset`，记录每个 provider_account 当前累计消耗
- [ ] `ProviderSpendAggregator`：消费 `request_event` Kafka topic，5min 窗口聚合 cost 到 spend_state；保证 idempotent（基于 `last_event_offset`）
- [ ] migration + 回滚脚本
- **验证**：发出 N 次 request_event，CP spend_state 累计值 = sum(cost) ± 1% 漂移

### T37. [control-server] BudgetMonitor + OverrideAutoController
- [ ] `ProviderBudgetMonitor`：扫描 `provider_account` × `spend_state`，算 `remaining = budget_total - spend_cumulative`；阈值告警（10% / 5% / 1%）
- [ ] `OverrideAutoController`：`remaining < 1%` 触发自动 disable —— 写 `provider_override`（status=active，created_by=`system:budget_monitor`，reason=`budget_exhausted_auto`）+ Redis `gw:routing:overrides` + Pub/Sub `gw:config:update` `kind=override`
- [ ] 复用 T34 的 override 写入路径，仅 actor 是系统
- [ ] 自动 disable 与人工 override 在审计表里可区分（通过 `created_by` 前缀）
- **验证**：设置 budget_total=$10、注入 $9.99 spend → 监控触发 disable；gateway 端到端延迟 ≤ 2s（Pub/Sub）

### T38. [control-server] Provider 账户余额对账 + 健康打分
- [ ] `ProviderBalanceSyncer`（可选）：周期（每小时）调 provider billing API 拉真实 remaining；与本地 spend_cumulative 对账；偏差 > 5% 告警 + 修正
- [ ] OpenAI / Anthropic 优先支持；其他 provider 留扩展点
- [ ] `ProviderHealthMonitor`：聚合 5xx 率 / 429 模式 / 延迟分位，综合健康打分；不健康自动降权或 disable（复用 OverrideAutoController）
- **验证**：人为让 provider_account 在 provider 侧充值，syncer 在 1h 内把本地 spend_cumulative 校准回真实值

### T39. [control-frontend] 预算录入 + 看板 + 自动 disable 审计
- [ ] Operator 录入 / 编辑 `provider_account.budget_total`
- [ ] 看板展示：每个 account 的 `remaining` / 近期 spend 速率 / 预计耗尽时间
- [ ] 告警列表（10% / 5% / 1% 三档；分自动 disable / 待人工介入）
- [ ] 审计页：自动 disable 决策的完整轨迹（触发条件、effective_from、最近 spend）
- **验证**：操作员可在 UI 完成"录入预算 → 看到 remaining → 接收告警 → 看到自动 disable 决策"端到端流程

### T40. [gateway] 三层 retry budget（§13.11.5 保留项）
- [x] `internal/dispatch/executor.go`：用 `max_keys_per_provider / max_providers / total_wall_time` 三层 budget 替换一维 `max_attempts`
- [x] `PlatformConfig.RetryBudget` 三字段，PlatformApplier 热下发
- [x] 任一 budget 耗尽即 emit `flow_control.retry_budget` decision step（带 `budget_type` 属性）
- [x] All-zero 时退回 legacy maxAttempts（backward compat）
- [x] fake clock `Executor.nowFn` 让 wall_time 测试无 sleep
- **验证**：✅ 4 个单测覆盖 max_keys_per_provider / max_providers / total_wall_time / zero-backward-compat

---

## 第十二阶段：Publisher ↔ Gateway Schema 对齐

**来源**：2026-05-15 跨仓审计（gateway 读 + publisher 写）发现两边 Redis 数据约定有多处不一致。Publisher 已经按 V2 spec 写 `gw:*`，但 gateway 还在按旧/不同 schema 读，导致部分关键策略（provider 限流、热更新 auth、AllowanceBindings、SecurityPolicy）**实际不通**。

参考：`D:/github/tokenplatform-publisher/internal/types/dataplane.go`、`D:/github/tokenplatform-gateway/internal/configsync/types.go`、`D:/github/tokenplatform-gateway/internal/model/keymeta.go`。

### P0：不修就跑不通

#### T41. [publisher+gateway] strategy 字段名统一 ✅ 2026-05-15
- [x] 确认走 publisher 命名（更精确）：RouteConfig 用 `provider_strategy`，PlatformConfig 用 `default_provider_strategy`
- [x] gateway 改：
  - [x] `internal/configsync/types.go` `RouteConfig.DefaultStrategy` 字段名→`ProviderStrategy` + tag `provider_strategy`
  - [x] `internal/configsync/types.go` `PlatformConfig.DefaultStrategy` 字段名→`DefaultProviderStrategy` + tag `default_provider_strategy`
  - [x] 所有引用方跟随（catalog_loader / platform_applier / wire_dispatch / wire_infra / scripts/integration + 测试 fixture）
- [x] 加 wire schema 回归测试 `publisher_schema_test.go`：用 publisher 真实 JSON sample 反序列化 + 断言旧 `default_strategy` 不会被静默接受（防回归）
- **验证**：✅ schema 测试 3 个用例全过；全仓 24 包测试零回归

#### T42. [gateway+publisher] PlatformConfig 补 publisher 没写的字段 ✅ 2026-05-15
- [x] **`provider_budget_policies`** publisher 新增 `[]EffectivePolicy` 字段 + PublishPlatformConfig API 自动接收
- [x] **`auth`** publisher 新增 `AuthRuntimeConfig` 子结构（6 字段：pre_auth_ip_rpm/window_ms、abuse_fail_threshold/window_sec/ban_ttl_sec、idempotency_ttl_sec）
- [x] **`retry_budget`** publisher 新增 `RetryBudgetConfig` 子结构（max_keys_per_provider / max_providers / total_wall_time_ms）
- [x] Gateway 加 schema 回归测试覆盖以上 3 个字段（publisher_schema_test.go +3 cases）
- [ ] `default_markup` / `default_route_policy` 是否要 publisher 写——T48 一起处理
- [ ] legacy 字段（`expose_actual_model_header` / `model_limits` / `tenant_bucket_enabled`）gateway 侧清理——T48
- **验证**：✅ publisher build + 5 包测试通过；gateway 24 包全过 + 3 个新 schema test 通过

#### T43. [publisher+gateway] KeyMeta 字段对齐 ✅ 2026-05-15（部分）
- [x] **`allowance_bindings`**（V1 AllowanceChecker 入口）：
  - [x] publisher types/dataplane.go `KeyMeta` 加 `AllowanceBindings []AllowanceBinding`
  - [x] publisher 新建 `AllowanceBinding{Scope,ScopeID,Period}` struct，JSON tag 严格镜像 gateway model.AllowanceBinding
  - [x] gateway publisher_schema_test.go 加回归测试（含 AllowKey 派生验证）
  - [ ] 控制面（control-server）KeyMetaCompiler 填充该字段 — 留给 control-server commit
- [ ] **`key_type / parent_key_id / resource_bindings / policy_ids`**：没有明确场景驱动，T49 一起评估是否要 publisher 写 / gateway 删
- [ ] publisher 多写但 gateway 不读的 `sse_concurrency`：T49 评估
- **验证**：✅ publisher 5 包测试通过；gateway 24 包测试通过；schema 测试覆盖 allowance_bindings 字段名 + AllowKey 派生

#### T44. [publisher+gateway] SecurityPolicy schema 形态统一 ✅ 2026-05-15
- [x] 决策走 publisher 的 Set 方案（增量 SADD/SREM 优于 String 整片替换）
- [x] gateway 改造：
  - [x] `internal/infra/redis.go` `RedisClient.SMembers` 加到接口；`redis_impl.go` 实现；25 个测试 mock 加 stub
  - [x] `internal/configsync/redis_keys.go` 加 `KeyRevokedKeys = "gw:revoked_keys"` + `KeyIPBlocklist = "gw:ip_blocklist"`；`KeySecurityPolicy` 标 deprecated（T50 双写期保留）
  - [x] `internal/configsync/catalog_loader.go::ReloadSecurity` 改为两次 SMEMBERS；单 Set 失败不影响另一个；UpdatedAt 由 reload 时间填充
  - [x] `LoadAll` 步骤 6 改调 `ReloadSecurity` 走新路径
  - [x] 测试更新：`TestReloadSecurity` 用 SADD seed；`mockHashRedis` / `mockSubRedis` 加 sets 字段 + sadd helper
- [x] config_subscriber 仍订阅 `gw:security:update` 频道，触发 ReloadSecurity（已走新路径）
- **验证**：✅ 全仓 24 包测试通过；SMembers 路径覆盖 TestReloadSecurity + config_subscriber 两个集成 test

#### T45. `gw:allow:*` 写入方 ✅ 2026-05-15（早已实现，对齐报告误判）
**调研结论**：`tokenplatform-control-server/internal/billing/allowance/redis_writer.go` 的
`RedisWriter` 已经是 `gw:allow:*` 和 `gw:allow_reason:*` 的**唯一 writer**，覆盖：
- `Bootstrap(binding)` — KeyMetaCompiler 创建 binding 时 SETNX "1"
- `FlipDeny(binding, reason)` — billing consumer 余额耗尽时 SET "0" + reason
- `FlipAllow(binding)` — 充值 / 周期翻转 / 手动重置时 SET "1" + DEL reason

并在 `gw:allow:changes` Pub/Sub 频道发 envelope `{scope, scope_id, period, state, reason}`。

设计上**绕过 publisher** 直接写 Redis（control-plane 内部约定该模块是 sole writer），
参考 `docs/2026-05-12-gateway-control-plane-contract.md §一 原则 4`。

Gateway 不订阅 `gw:allow:changes`——AllowanceChecker 每请求 Lua MGET，无 LRU，
无需主动失效。

**唯一不合规**：频道名 `gw:allow:changes` 违反 R5（应为 `gw:allow_update`），
**T50 一并 rename**，T45 不动代码。

之前对齐报告把这条列 P0 缺口是误判（agent 在 publisher 仓 grep `gw:allow:*` 没匹配，
忽略了 control-server `internal/billing/allowance` 模块）。

### P1：数据流冗余/废弃路径

#### T46. [gateway] `gw:key_spend_state` dead branch 清理 ✅ 2026-05-15
**调研结论**：`RedisKeySpendStore` 在 gateway 是 **defined-but-unwired** 死代码——只有自身 + test 文件引用，cmd/gateway 全无装配。同理 `KeySpendState` struct 只服务这条死链。
**决策**：保留 **boolean flag**（T54 `gw:allow:{key_id}`），删 **detailed spend JSON**（`gw:key_spend_state` 不再由 gateway 读）。
**架构理由**：用户原则"网关只做 boolean 准入,billing 服务订阅事件扣费"——详细账本是 billing/control-plane 的内部存储，对 gateway 透明。billing 自己 HSET 自己 HGET，gateway 既不读也不写。
- [x] 删 `internal/runtime/key_spend_store.go`（174 行）
- [x] 删 `internal/runtime/key_spend_store_test.go`（200 行）
- [x] 删 `internal/model/key_spend_state.go`（41 行）
- [x] 更新 `docs/2026-05-15-gateway-redis-keys-reference.md` B3 标记为 control-plane only
- [x] go build ./... clean；go test 不再加载 KeySpendState 路径
- **关于 `gw:key_balance` 命名**：publisher spec (2026-05-13) 写 `gw:key_balance` Hash field=keyID，与 T54 gateway 端读的 `gw:allow:{key_id}` String 是同一概念两套命名。命名对齐归属 T54 Phase 2（control-server 重写 RedisWriter 时统一）。本任务只清 gateway 侧死代码，不动 publisher 端写入名。

#### T47. [gateway+publisher] revision 字段启用
publisher 每个 entry 都带 `revision`（unix 微秒），gateway 完全不读，仅依赖 `gw:config:rev:topology/credential/platform/security` 这 4 个域级 String。
- [ ] 决策：保留两套（推荐，gateway 用域级 rev 做水位、entry 内部 rev 做幂等去重）还是只用一套
- [ ] 如保留两套：gateway 在 LRU 缓存中也存 entry.revision，pub/sub 增量 reload 时跳过老 revision

### P2：legacy 清理

#### T48. [gateway] 删除已废 PlatformConfig 字段 ✅ 2026-05-16
- [x] `ExposeActualModelHeader bool` 删除（types.go）：已被 `DisclosurePolicy.Mode` 取代；legacy true→Mode=debug lift 早就在 control-plane 端做掉；两个 setter (`Dispatcher.SetExposeActualModelHeader` / `Responder.SetExposeActualModelHeader`) 没有任何 caller 也一并删
- [x] `ModelLimits json.RawMessage` 删除：legacy 全文 ignore，wire_dispatch + platform_applier 中"legacy model_limits is ignored"的 slog.Warn + config_subscriber 的 `ModelLimits` clone 一并清；types.go 的 `encoding/json` import 顺手删（不再使用）
- [x] `TenantBucketEnabled` — 字段早就没有，只是 types.go 一段误导注释；清掉
- [x] `KeyMeta.policy_ids`：T52 已经从 struct 删干净，无 wire 兼容残留
- **验证**：✅ go build ./... clean；全仓 go test -count=1 零 fail（28 包通过）

#### T49. [gateway] 决定是否消费 `api_type / default_keypool_strategy / sse_concurrency`
publisher 写但 gateway 不读：
- [ ] `ProviderInfo.api_type`：当前 gateway 通过 ProviderProfile 注册表 + Code 解析 adapter；决定是否切换到 api_type 驱动
- [ ] `PlatformConfig.default_keypool_strategy`：gateway 是否要支持 keypool 级独立 strategy
- [ ] `KeyMeta.sse_concurrency`：是否落地"按 Key 限 SSE 并发"语义

---

## 第十三阶段：Redis Key 命名规范统一

**规范**：`docs/2026-05-15-redis-key-naming-spec.md`（6 条铁律：前缀 `gw:`、entity 用 `_` 多 token、参数用 `:` 分层、不暗示类型、每个 hot config 必有事件通道、必有 revision 水位）

### T50. [publisher+control-server+gateway] Redis Key rename 三仓迁移
按规范文档 §四 的 5 阶段剧本执行：
- [ ] **Phase 1（控制面双写期）**：publisher / control-server 同时写新旧名（涉及 9 个 key + 4 个频道）
- [ ] **Phase 2（gateway 切读）**：gateway 同时订阅新旧频道，灰度验证
- [ ] **Phase 3（删旧名）**：publisher / control-server 停写旧名,gateway 删旧 reader，DEL 旧 key
- [ ] **Phase 4（gateway 内部 rename）**：5 个 gateway 自管 key 直接 cutover (`gw2:*` 等)
- [ ] **Phase 5（补 4 个缺失频道）**：`gw:allow_update` / `gw:kill_switches_update` / `gw:cfg_limit_update` / `gw:key_spend_state_update`
- **验证**：跨三仓 grep 没有 `gw2:` 也没有违反 R2 的 key；schema 回归测试覆盖所有新频道 envelope

### T51. [optional] Lint 规则防 Redis key 漂移
- [ ] 加 grep-based pre-commit hook 或 golangci-lint custom rule，拦截代码里直接拼接 `"gw:..."` 字符串字面量
- [ ] 强制走 `redis_keys.go` 集中常量

---

## 第十四阶段：网关数据模型对齐（基于 2026-05-15 字段级审计）

**来源**：基于 `docs/2026-05-15-gateway-redis-keys-reference.md` 字段级审计 + 第二/三轮深答出来的 33 项决策（D1-D33）。**核心架构原则**：网关只做 boolean 准入 → 调用 → 发事件；billing 服务订阅事件扣费并翻 `gw:allow:*` flag。

### P0（设计缺陷修复，必做）

#### T52. [gateway+publisher] KeyMeta 字段清理 + scope_attrs 量级约束 ✅ 2026-05-15（部分）
- [x] **gateway 侧**：KeyMeta 删除 4 个字段：
  - [x] `KeyHash`（Redis Hash field 已经是 hash，value 内重复无意义；subtle.ConstantTimeCompare 一并删，HGET 不泄露 timing）
  - [x] `KeyType` / `ParentKeyID`（publisher 不写、admission 不用，事件 RC 字段保留兼容旧 consumer）
  - [x] `PolicyIDs`（publisher 不写；rc.PolicyIDs 保留供 UnifiedPolicyGate 运行时填充）
  - [x] revision 字段已经不存在，无需处理
- [x] `KeyMeta.AllowanceBindings` **保留**，T54 配套删除
- [ ] **publisher 侧**：types/dataplane.go 同步删字段
- [ ] **publisher / control-server 写入校验**：scope_attrs 量级约束
  - max attrs count = 20 / max key 64B / max value 256B
- **验证**：✅ gateway 24 包测试零回归；publisher 端字段对齐留下游 cleanup

#### T53. [gateway] platform_rpm/cc 重构为节点级 + 分长短连接 ✅ 2026-05-15（Phase 1）
- [x] **Phase 1 实现换节点本地**：新增 `engine.LocalConcurrencyLimiter`（sync.Mutex+map+6 单测）；wire_auth 装配换 `engine.LocalTokenBucketLimiter`+`LocalConcurrencyLimiter`
- [ ] Phase 2 字段命名 `platform_rpm/cc` → `node_rpm/cc`（影响 infra.Config + PlatformConfig + yaml + publisher schema + 测试 fixture，留 follow-up）
- [ ] Phase 3 长短连接分离 `node_cc_sse` + `node_cc_blocking`
- **验证**：✅ 24 包测试零回归；现在 platform_rpm/cc 真的保护单 pod

#### T54. [gateway+control-server] `gw:allow:*` 极简化为 per-key 单 flag
**架构**：billing 服务订阅 UsageEvent 累计 cost → ≥ limit 翻 `gw:allow:{key_id} = "0:reason"`；充值翻 `"1"`。
**协作纪律**：单边改 gateway 会破坏现有 allowance（control-server 还在写多 binding 路径），所以 Phase 1 只做"并存就位"——新类型上线但 wire 仍走老的；Phase 2 等 control-server 切换写法后再 swap wire。
- [x] **Phase 1 ✅ 2026-05-15**：gateway 侧 `SimpleAllowanceChecker` 新增 + 7 个 unit test（admit / deny with reason / bare-zero / missing-key admit / Redis 错误 fail-closed / 无 KeyID fail-closed / malformed 当 deny）。wire 仍为 `AllowanceChecker`（多 binding Lua MGET）。
- [ ] **Phase 2（control-server）**：`internal/billing/allowance/redis_writer.go` 接口简化（删 `Bootstrap(binding)` 多 binding 路径，改为 `EnableKey(keyID)` / `DisableKey(keyID, reason)`）；billing consumer 改用 KeyID 为单一维度做累计；删 `gw:allow_reason:*` 写入路径。
- [ ] **Phase 3（gateway 收尾）**：control-server 切完后，gateway wire swap `AllowanceChecker → SimpleAllowanceChecker`，删旧 `auth/allowance_check.go` + `model.AllowanceBinding.AllowKey/ReasonKey` 派生方法 + `KeyMeta.AllowanceBindings`。
- [ ] **频道命名**：`gw:allow:changes` → `gw:allow_update`（T50 一并 rename）
- **验证**：单 key 余额耗尽后 ≤1s gateway 拒绝；充值后 ≤1s 恢复

#### T55. [gateway+publisher+control-server] 全链路清理 `provider_account` 概念
- [ ] gateway `internal/model/policy.go::allowedScopes` 删 `provider_account`
- [ ] gateway `internal/runtime/scoped_cb.go` 删 `accountModel` 层（4 层 → 3 层 kr/pm/pe）
- [ ] gateway `internal/configsync/types.go` PlatformConfig.ProviderBudgetPolicies scope 枚举去 `provider_account`
- [ ] gateway `internal/dispatch/executor.go` 删 `AccountID` 字段及相关逻辑
- [ ] gateway `internal/model/attempt.go::AttemptPlan.AccountID` 删字段
- [ ] gateway `cmd/gateway/parse.go::parseProviderAccountCCPolicyLimits` 删函数
- [ ] gateway `cmd/gateway/wire_dispatch.go` 删 AccountModel 配置 + accountCCLimits
- [ ] gateway `internal/auth/keymeta_store_redis.go` 所有 `AccountID` 引用清理
- [ ] publisher / control-server 同步清理
- [ ] **配置 yaml**：删 `circuit_breaker.account_model` 段
- **验证**：grep `account_id|AccountID|account_model|provider_account` 跨三仓零命中（除业务无关的）

### P1（命名 + 字段对齐）

#### T56. [跨三仓] strategy 命名统一
**Phase split**：旧名拒绝是 breaking change，必须跨仓 lockstep。Phase 1 让 gateway 提前接受新名（additive，零风险），其它仓库可按各自节奏开始写新名；Phase 2 等所有写方都切完后，gateway 才把旧名 unmarshal 标记为 hard error。
- [x] **Phase 1 ✅ 2026-05-15（gateway 端）**：新短名作 alias 注册，canonical 不变。
  - route：`priority` → `fixed_order`，`weight` → `weighted`，`latency_first` → `latency`（已就位）
  - keypool：`priority` → `fixed_priority`，`weighted_capacity` / `weighted` → `weighted_key`（已就位）
  - `canonicalRoutingStrategy` / `canonicalKeyStrategy` + 各 Selector `Aliases()` 同步
  - 测试 `TestRouteStrategyRegistry_T56ForwardAliases` + `TestKeyStrategyRegistry_ResolveCanonical` 新 case 覆盖
- [ ] **Phase 2（跨仓 lockstep）**：publisher / control-server / portal 把所有写入面切到新短名 → 灰度验证旧名零调用 → gateway 把 canonical 翻成新名 + 旧名 unmarshal 拒绝
- **验证**（Phase 1）：✅ 全包测试零回归；新名 + 旧名都能 resolve 到正确 Selector

#### T57. [gateway+publisher] PlatformConfig 字段重构 ✅ 2026-05-15（部分）
- [x] **删 `default_markup`**（gateway 不计费；wire/yaml/wire_infra 全部移除）
- [ ] `retry_budget` 子结构展平 + 命名 `max_provider_per_model` / `max_model_fallback_depth` / `procurement_policies`——19 个文件 churn 大，留 follow-up commit（与 T56 strategy 命名统一一起做）

#### T58. [gateway+publisher] `gw:keypool_meta` 合并到 `gw:providers` ✅ 2026-05-15（gateway 端）
- [x] `ProviderInfo` 加 `key_strategy string` 字段
- [x] catalog_loader 优先用 `ProviderInfo.KeyStrategy`，fallback 到 `KeyPoolMeta.Strategy`（双源期）
- [x] schema 测试 `TestPublisherSchema_ProviderInfo_KeyStrategyField`
- [ ] 等 publisher / control-server 切到写 `ProviderInfo.key_strategy` 后，gateway 删 KeyPoolMeta fallback + `gw:keypool_meta` 加载路径
- [ ] 删 `KeyPoolMeta` struct（最终清理）
- **验证**：✅ 全仓 24 包通过；KeyStrategy 双源 fallback 已就位

#### T59. [gateway] Responses affinity 调整 ✅ 2026-05-15（开关部分）
- [x] **PlatformConfig 加 `responses_affinity_enabled *bool`**（指针类型，nil/missing ⇒ true 默认开）
- [x] `PlatformConfig.ResponsesAffinityOn()` helper 解析默认值
- [x] DefaultPlanner 加 `SetSessionAffinityEnabled(bool)` 和 `sessionAffinityDisabled atomic.Bool`
- [x] PlatformApplier `Apply` 调 `SetSessionAffinityEnabled(platform.ResponsesAffinityOn())`
- [x] plannerPlatformApplier interface 加新方法；fake test 实现跟进
- [ ] `gw:responses:owner.account_id` 删除——T55 配套（provider_account 全链路清理）
- **验证**：✅ 24 包测试零回归

### P2（清理 + 文档）

#### T60. [跨仓] 杂项命名 + 字段清理 ✅ 部分完成 2026-05-15
- [x] ~~`ModelCatalogEntry.owned_by` → `original_vendor`~~ 撤回；`owned_by` 是 OpenAI API contract 标准名。但 `ingress/server.go:324` 错填 `routes[0].ProviderID`（路由 target）的 bug ✅ 2026-05-16 修复：`ModelRoute` 加 `OwnedBy string` 字段，`catalog_loader.BuildModelCatalog` 从 `ModelCatalogEntry.OwnedBy` 透传；ingress server 用 `routes[0].OwnedBy`，空值时 fallback 到 `ProviderID` 保兼容；测试 `TestBuildModelCatalog` + `TestModels_WithCatalog` + 新增 `TestModels_OwnedByFallsBackToProviderID` 覆盖。
- [x] **删 `RouteEntry.tags`**：configsync wire 字段移除；catalog_loader 不再复制；`ModelRoute.Tags` 内部字段保留兼容 TagFilter（无下发即空操作）
- [ ] 视 Q1 决策处理 `KeyMeta.guardrails`

#### T61. [gateway] Kill switches 精简 ✅ 2026-05-15
**调研结论**：12 个 switch 中只有 `outbox/pause` 实际被代码使用（cmd/gateway/main.go:83），其余 11 个都是 placeholder。
- [x] **保留 3 个基础设施切换类**：
  - `kafka/bypass`（Kafka 集群挂时切 L2 outbox）
  - `outbox/pause`（MySQL 压力时暂停 outbox worker）✅ 已 wired
  - `redis/fail_open`（Redis 严重退化时所有 check fail-open）
- [x] **删 6 个**：
  - `outbox/replay`（应该是 admin API 不是 switch）
  - `limits/disable`（违反"预防 > 兜底"）
  - `idempotency/disable`（同上）
  - `abuse/disable`（同上，WAF 更合适）
  - `operation_mode/force_disaster`（仪表板信号应该独立）
  - `redis/endpoint_override`（reserved 未实现）
- [x] 测试 fixture 更新 + 加入"retired switch 自动忽略"测试
- **验证**：✅ 24 包测试通过；Redis 中残留的旧 switch field 自然失效（SyncFromRedis 只写当前 registered 的）

#### T62. [文档] 字段演进规范
- [ ] 在 `docs/2026-05-15-redis-key-naming-spec.md` 加"字段演进流程"章节：
  - 加字段：publisher 先加 → gateway omitempty 容忍
  - 删字段：gateway 先停读 → publisher 停写 → 删 struct
  - 改字段名：双名 alias 阶段 → 切名 → 删 alias
  - 改字段语义：升 schema_version
- [ ] 加 "Deprecated 字段表"：列当前网关兼容了哪些旧字段名（如 `effective_policies` → `policies`）

#### T63. [文档] Reference doc 补 sequence + 调用方视角
- [ ] 在 `docs/2026-05-15-gateway-redis-keys-reference.md` 加 4 个 sequence 图：
  - control-server 写 KeyMeta 全链路（PG → publisher → Redis → gateway 读）
  - 客户端传 idempotency-key 的完整流程
  - billing 翻 `gw:allow:*` flag 的事件流
  - Responses API stateful session 粘性流程

### 🟡 Q1 待业务决策（不进 T 直到拍板）

#### T64-Q1. guardrails 模式选择
- 选项 A（分级体系）：保留 guardrails，但改 `AllowedCapabilities []string` zero-code 扩展模式
- 选项 B（同档体系）：删 guardrails，能力差异通过 `allowed_models` 隔离
- **待业务确认 key 分级架构**

### 已并入 / 已完成
- T7：并入 T62（文档）
- T48：并入 T57（PlatformConfig 清理）
- T49：并入 T60（杂项）+ T58（keypool_strategy）+ T55（account 清理）

---

## 不做（v0.1 不含）

| 项目 | 原因 |
|---|---|
| Wenxin（百度）adapter | 用户明确排除 |
| POST /v1/images/generations | Phase 1 |
| POST /v1/audio/speech | Phase 2 |
| POST /v1/audio/transcriptions | Phase 2 |
| POST /v1/rerank | Phase 1 |
| BYOK | Phase 1 |
| Idempotency-Key | Phase 1 |
| Metric 上报（Prometheus） | Phase 1 |
| Trace Span（OpenTelemetry） | Phase 2 |
| 审计日志 | Phase 1 |

---

## 十四阶段：测试缺口 backfill (2026-05-19 audit 再分类)

**来源**：`docs/2026-05-19-test-audit-findings.md` 108 项,2026-05-20 重新对照当前代码状态分类。
**结果**：11 RESOLVED + 11 MOOT + 5 PARTIAL + 81 STILL_EXISTS。

### T60. 清理 audit 文档（先做,1d）

- [ ] 把 11 个 RESOLVED 项标 `(resolved <date>, <commit>)`：#17 #19 #21 #25 #28 #35 #41 #44 #48 #84/85/88 #106 #107
- [ ] 把 11 个 MOOT 项标 `(obsolete, <reason>)`：
  - PR-22AN 退役相关：#2 #38 #65（X-Gateway-Responses-Mode 退役 + RequireFulfilledOverride 删除）
  - quota 体系删除（commit 39b5455）：#22 #23
  - gateway_error 类型删除（a2d6079/dbf6a09）：#70 #86 #87
  - 已 ship：#21 #25 #28 #35 #41（这部分与 RESOLVED 重叠 — 实际是 "audit 写后 task 落地")
- **验证**：doc 头部加 status legend；剩余 STILL_EXISTS 才是真实 punch list

### T61. High 风险测试缺口（按 risk-weighted 顺序）

#### T61.1 兼容矩阵幻影测试纠正（#96，S/~1d）
- [ ] 找出兼容矩阵里宣称的 3 个不存在的 Anthropic 测试用例（StreamingTools/JSONMode/Vision）
- [ ] 二选一：要么补这 3 个用例，要么改矩阵在测试不存在时直接 fail
- **验证**：矩阵不再撒谎 — 任何宣称的能力都必须有真实可执行的测试

#### T61.2 跨 provider CB 隔离闭环（#102 + #103 + #108，M/~3d）
- [ ] 集成测试：provider A 的 key-route 触发 5xx 后 Open → 下一次请求路由到 provider B 不返回 503
- [ ] 扩展 `mockScopedChecker` 携带 BaseURL,使多 endpoint / mirror 串扰可见
- [ ] 端到端验证 "5xx → key-route Open → 切换 provider" 整条闭环
- **验证**：单 provider 异常不致全平台 503

#### T61.3 错误 envelope 跨 inbound 协议表格化（#66 + #77 + #92，M/~3d）
- [ ] table-driven 测试：`{inbound ∈ chat, messages, responses, generateContent} × {status ∈ 401, 403, 429, 500, 502}` → 断言 envelope shape + `error.type/code`
- [ ] 当前只 chat×429 + messages×429 被钉,其他 18 个组合都裸奔
- **验证**：非 chat 入口的失败契约稳定

#### T61.4 RevokedKeysChecker chain-level 行为覆盖（#46，S/~1d）
- [ ] 4 source 取 key × HMAC hash 命中 → 401 + `key_revoked` 完整测试
- [ ] 注：#48 已修了 Bearer 大小写 bug,但 4-source + HMAC 行为面在 chain level 仍缺保护
- **验证**：高敏安全面 — revoked key 任何 header/query 取法都拒

#### T61.5 error_normalize alias bundle 覆盖（#82，S/~1d）
- [ ] 参数化现有 Normalize 测试,覆盖 `openai_responses` / `zhipu` / `glm` / `azure` / `doubao` / `cohere_v2`
- [ ] 当前任一 alias 静默漂移都不会被发现
- **验证**：实际入口的错误码归一化都钉住

#### T61.6 cross-protocol E2E 基座加 auth chain（#93 + #97，L/~5d，依赖项）
- [ ] 改造 `newCrossProtocolGateway` 允许挂 auth chain（当前硬编码 nil）
- [ ] 解锁后能补 #43 / #52 / #58 / #62 / #78 等 7+ 个 Medium 缺口（都是 "E2E 基座绕 auth" 的副产物）
- **验证**：Gemini / Anthropic / Responses 原生入口 happy path + auth reject 都过真实 chain

### T62. PARTIAL 项收尾（每项 S，可并行）

- [ ] **#1**：legacy E2E 仍跳过真实 provider 接线 — `multi_binding_e2e_test.go` 已部分覆盖,补齐其他 E2E 的 wiring 路径
- [ ] **#10**：disconnect-aware CB 分类的端到端行为测试（生产 executor 已切到 `HandleResultWithContext`，但行为面无测）
- [ ] **#28**：Responses formatter multi-chunk 状态复用/fallback 条件测试
- [ ] **#69**：`responses_affinity_enabled` 运行时开关的行为测试（当前只 schema/setter 级覆盖）
- [ ] **#98**：disclosure-mode 错误体匿名化 Anthropic / Gemini shape 端到端覆盖（已有 OpenAI 5 场景）

### T63. 剩余 75 项 Medium/Low STILL_EXISTS

不在本阶段强制 backfill。按需取用,清单见 `docs/2026-05-19-test-audit-findings.md`。

---

## 进度统计

| 阶段 | 项数 | 预估天数 | 内容 |
|---|---|---|---|
| 一、基础设施 | T01-T02 | 2 天 | go-redis + 错误格式 |
| 二、Redis 配置加载 | T03-T05 | 4 天 | Catalog/KeyPool/KeyMeta 从 Redis 加载 + Pub/Sub |
| 三、串联已有组件 | T06-T10 | 5 天 | auth + observe + health + budget + 响应头 |
| 四、Auth 头 + 模型名 | T11-T12 | 2 天 | 4 种 Auth 格式 + provider/model 解析 |
| 五、入站协议 | T13-T14 | 4 天 | Anthropic + Gemini 入站解析 |
| 六、出站 Adapter | T15-T18 | 12 天 | 10 个 Provider（6 兼容 + Anthropic + Gemini + Zhipu + Azure） |
| 七、补齐端点 | T19-T20 | 4 天 | embeddings + models |
| 八、端到端验收 | T21 | 2 天 | 完整用户旅程脚本 |
| 九、可测试性下沉 | T22-T28 | 5 天 | fake clock + snapshot + applier + 测试分层 |
| 十、Provider 路由与观测分层 | T29-T35 | 6 天 | gateway 热视图 + Redis shadow + control-server live/trend/override |
| 十一、Provider 账户预算预防式管理 | T36-T40 | 5 天 | CP 主动监测 spend/budget + OverrideAutoController + gateway 三层 retry budget |
| 十二、Publisher Schema 对齐 | T41-T49 | 5 天 | strategy 字段名 + PlatformConfig 缺字段 + KeyMeta.allowance_bindings + SecurityPolicy 形态 + gw:allow:* 写入方 |
| 十三、Redis Key 命名规范统一 | T50-T51 | 4 天 | 按 docs/2026-05-15-redis-key-naming-spec.md 跨三仓 rename + 4 个事件通道补齐 + lint enforcement |
| 十四、测试缺口 backfill | T60-T63 | ~14 天 | 2026-05-19 audit 108 项再分类 → 标 obsolete + top-5 high risk + PARTIAL 收尾 |
| 十五、热路径性能优化 | T70-T87 | ~10 天 | 2026-05-20 perf audit 18 项 P0/P1/P2 — settle 异步化 / SSE 去重 Unmarshal / GC 大头 / TLS cache 等 |
| 十六、百倍扩展瓶颈 | T90-T111 | ~25 天 | 2026-05-20 架构 review — 100→10w 用户 6 层瓶颈;Redis/本地限流/SSE fd/惊群/GC/状态漂移 |
| **合计** | **95 项** | **~109 天** | |

---

## 十五阶段:热路径性能优化(2026-05-20 perf audit)

来源:2026-05-20 perf 审计 18 项,按"改一次省最多 CPU / GC / 锁"排序。**落地建议:不要一次推 18 条**,P0-1/P0-2 先动(改动小、影响大、不动配置),P1 做 benchmark 对照,P2 独立可回退。

### P0 — 同步阻塞 / 重复 IO,直接影响 TTFB 和 RPS

- [ ] **T70 #1**(优先级最高):finalize settle 同步阻塞
  - 位置:`internal/dispatch/finalizer.go:106-150` + `dispatch.go:634`
  - 现象:settle 的 Redis Eval(10-50ms)同步跑在写完 client 之后但还在 handler goroutine 里,卡 RPS
  - 改法:用现有 `postProcessPool` 异步跑 finalize,handler 写完 client 立刻 return

- [~] **T71 #2** ~~(audit 高估收益)~~:SSE 协议 sniff 重复 Unmarshal
  - 位置:`internal/upstream/sse_transport.go:338-526` (extractStreamUsage / deltaTextLen / extractFinishReason)
  - **2026-05-20 grep 验证后状态**:生产 218 行已切到 `selectStreamParser` → `parseChunk` 单 Unmarshal,3 个老 helper 只在 `sse_transport_test.go` 被引用 → **生产 perf 收益 0**
  - 剩余工作:删除 dead helpers + 重写 ~30 个测试到新 `parseXxxStreamChunk` API。**非紧急**,因为 (a) 不在热路径 (b) 删除前要保留行为覆盖。降级为 cleanup 任务,不算 perf P0

- [~] **T72 #3** ~~(audit 失效)~~:非流响应 passthrough 路径重复 Unmarshal
  - 位置:`internal/response/usage_extractor.go:39-103` + `internal/response/responder.go:310-358`
  - **2026-05-20 实际验证后状态**:当前 responder 3 个分支(fast_path / adapter_transform / passthrough)各自只 Unmarshal 1 次。adapter_transform 分支(line 370)已经用 `applyUsageToRequestContext(rc, stdResp.Usage)` 从 stdResp 取 usage,**不再调 `ExtractUsage(body)`**,跟 audit 描述对不上。可能是 audit 写时 responder 还在双调,后来被某次重构(疑似 PR-22AN.9 之前)修了。
  - 实际 perf 收益:**0**。降级,不进 P0 perf 收益统计。

- [ ] **T73 #4**:BufferedEmitter ring buffer 满 fallback 同步回压
  - 位置:`internal/observe/emitter.go:137-159`
  - 现象:ring buffer 满了 fallback 同步调 `inner.EmitUsage`,持 inner 锁会回压 handler goroutine
  - 改法:drain goroutine 数量调大 / 加 lockfree 兜底 / 满了直接 drop+counter,不要同步写

- [ ] **T74 #5**:幂等检查每次打 Redis Eval
  - 位置:`internal/auth/idempotency_checker.go:119-133`
  - 现象:每个幂等请求都打 Redis Eval,没有本地 L0 LRU
  - 改法:加 1-2s TTL 的 1k 容量 LRU,先过本地;命中省一整个 Redis RTT

### P1 — GC 压力大头,流量越大越疼

- [ ] **T75 #6**:`IsModelAllowed` 线扫切片
  - 位置:`internal/model/model_catalog.go:110-118`
  - 现象:`slices.Contains(AllowedModels)` planner 里每个 candidate 过一遍
  - 改法:configsync 加载时给 PoolKey 预构 `map[string]struct{}`,查找 O(1)

- [ ] **T76 #7**:`RequestContext.Reset()` 全量清零
  - 位置:`internal/model/request_context.go:352-358`
  - 现象:Reset 把整个 struct 清零,Event 相关 slice/map(EventAttempts/DecisionSteps/Alerts/Trace/ModelParameters)都重置,大多数 fast path 用不上
  - 改法:把事件字段拆到 `*RequestEventState` 指针,懒分配,fast path 不碰

- [ ] **T77 #8**:UsageEvent build 双 clone
  - 位置:`internal/observe/event_builders.go:24-42, 89, 115, 247`
  - 现象:ScopeAttrs / FallbackChain / EventAttempts 在 buildGatewayFragment 和 BuildUsageEvent 里 clone 两次
  - 改法:RC 直接持 UsageEvent 字段;clone 改 CoW 或 string-intern;空 map 共享单例

- [ ] **T78 #9**:`extractModelParams` 永久 alloc map
  - 位置:`internal/ingress/decoder.go:231-265`
  - 现象:无脑 `make(map[string]any)`,即使用户没传任何参数
  - 改法:先扫一下 raw body 看有没有相关 key,有才 alloc;或改 SmallMap on-stack

- [ ] **T79 #10**:selector/planner 切片每请求重建
  - 位置:`internal/routing/weighted_selector.go:20-44` + `planner.go:517-522, 649-655, 751-762`
  - 现象:weights / filters / removeRoute / remaining 切片每请求 make 一次
  - 改法:in-place 过滤 + `s = s[:0]; append(...)` 复用;weighted_selector 把 weights 缓到 selector 实例

- [ ] **T80 #11**:限流 key 每次 3 次 string concat
  - 位置:`internal/providerctl/combined_gate.go:266-305` + buildEntries 185-314
  - 现象:`"gw2:rl:upstream_key:"+id+":rpm:..."` 每次 3 次拼接;buildEntries 切片每次 make
  - 改法:key prefix 缓在 plan/keymeta 上;buildEntries 上 `sync.Pool`

- [ ] **T81 #12**:SSE 每帧 `bytes.Split`
  - 位置:`internal/upstream/sse_event.go:44-69`
  - 现象:`bytes.Split(event, "\n")` 每帧分一次切片
  - 改法:`bytes.IndexByte` 手写循环,zero-copy 拿 line

### P2 — 配置/边界类,改一次永久收益

- [ ] **T82 #13**:TLS ClientSessionCache 没设
  - 位置:`internal/upstream/transport.go:204`
  - 现象:每次冷连接都全量 TLS 握手
  - 改法:`tls.Config.ClientSessionCache = tls.NewLRUClientSessionCache(128)` — 单行改动,省 ~100ms 冷启动

- [ ] **T83 #14**:bufio reader 64KB 固定上限
  - 位置:`internal/upstream/sse_transport.go:158`
  - 现象:reasoning 模式 / 大 tool 输出单帧可能 > 64KB → 阻塞
  - 改法:调到 256KB 或按 provider 可配

- [ ] **T84 #15**:`http.Server.WriteTimeout` 全局值斩流式
  - 位置:`cmd/gateway/wire_server.go:162-170`
  - 现象:流式被全局 timeout 斩
  - 改法:流式请求用 `http.TimeoutHandler` 包装或在 ServeHTTP 内根据 `rc.Stream` 动态调,非流走严格超时

- [ ] **T85 #16**:access log 每请求双 slog
  - 位置:`internal/ingress/middleware.go:82-107`
  - 现象:每请求 2 条 `slog.Info`(in + out),slog 写入有锁,10k QPS = 20k logs/s 锁竞争
  - 改法:error / 长延迟才打;正常路径用 atomic counter

- [ ] **T86 #17**:auth chain 顺序非代价序
  - 位置:`internal/auth/chain.go` Chain.Check 顺序
  - 现象:checker 按注册顺序跑,贵的 Redis 在中后,廉价的本地集合 check 没排前
  - 改法:按代价排:本地 set/bloom → LRU 命中的 keyMeta → 真 Redis;早 reject 早省钱

- [ ] **T87 #18**:disclosure_filter Unmarshal/Marshal 全 chunk 走
  - 位置:`internal/response/disclosure_filter.go:80-114, 144-159`
  - 现象:非流 PassThrough 也走完整 Unmarshal/Marshal;SSE 每 chunk 都 Unmarshal 验证
  - 改法:PassThrough fast path 直接 `bytes.Contains` 探针;chunk 没敏感字段就直通

### 已经是好实现,不用动

- `transport.go:215, 229`:`ForceAttemptHTTP2=true + DisableCompression=true` 是对的
- `fast_path.go` 同协议透传走 `bytes.NewReader(rc.RawBody)` 确实 zero-copy
- `sse_parsers.go` 协议选定后单次 Unmarshal,设计是对的(配合 T71 把旧路径砍掉)

---

## 十六阶段:百倍扩展瓶颈(100 → 10 万用户)

2026-05-20 架构 review 输出。按瓶颈触发顺序列出,**每条都不是"加机器"能解决** — 要么是单点共享资源(Redis),要么是状态漂移(本地计数),要么是物理硬墙(fd / 上游连接池)。

**一句话结论**:Redis 是硬上限(单实例 ~5000 EVAL/s),且加机器无解;本地限流的多实例漂移让"加机器扩"实际效果远低于线性。不改 Redis、不改本地限流为 Redis-backed、不上 RC 对象池,**2-3 千用户开始痛,1 万用户明显抖,10 万必崩**。

> **2026-05-24 状态审计**:T70 / T90 / T91 / T101 / T108 / T109 在原列出之后已经 ship,代码与本文表述不一致。下方分条标 `[x]` + ✓ 日期。其余条目状态待新一轮 load test baseline 重新评估。

### 第一个崩:Redis 连接池 + 每请求 EVAL 次数

- [x] **T90** ✓ 2026-05-21:go-redis 连接池显式配置
  - `internal/infra/redis_impl.go:27-32` 已设 `defaultRedisPoolSize=200 / MinIdleConns=40 / PoolTimeout=4s / ConnMaxLifetime=30min`。覆盖 16 核 + 5000 ops/s 工况

- [x] **T91** ✓ 2026-05-21:Lua 脚本切 EVALSHA + cached *redis.Script.Run
  - `internal/infra/redis_impl.go:50-57 + 205-213` 已实现 `scriptFor()` sync.Map cache + `Script.Run(EvalSha + NOSCRIPT fallback)`,免去 per-call EVAL 解析

- [ ] **T92**:每请求多次 EVAL 合并 / pipeline
  - 现单请求 4-5 次独立 EVAL:KeyMeta HGET miss(`auth/keymeta_store_redis.go:121`)+ AbuseDetector(`auth/abuse_detector.go:197`)+ Idempotency(`auth/idempotency_checker.go:119`)+ PolicyEvaluator budget/cc/rl(`auth/policy_evaluator.go:168`)+ finalize settle(`dispatch/finalizer.go:128`)
  - 改法:auth.Chain 把同期 Redis 操作合到一个 pipeline / MULTI-EXEC,或一段大 Lua

- [ ] **T93**:KeyMeta LRU 容量分层扩展
  - `auth/keymeta_store_redis.go:35-40` 容量 10000,10 万 user key 时 99% miss → 放大 HGET → Redis 雪崩
  - 改法:动态根据 active key 数调容量,或加二级布隆 + L2 redis cache(本地 hash → 集群 redis → KMS)

- [ ] **T94**:KMS 解密结果缓存
  - `configsync/kms_retry.go:281-305` — KMS decrypt 没缓存,启动全量同步阻塞;冷启动慢
  - 改法:解密成功后缓存 plaintext-by-ciphertextHash,LRU 1000 条 / TTL 5min,后续 reload 只对新 ciphertext 走 KMS

**算账**:10 万用户 × 1% 在线 × 1 RPS = 1000 QPS × 5 EVAL = 5000 ops/s 单 Redis,Lua RTT 0.5ms,Redis 单核 ~2000 ops/s。**这就是临界**。

### 第二个崩:本地限流穿透(扩机器越多越糟)

- [ ] **T95**:LocalConcurrencyLimiter → Redis-backed
  - `engine/local_concurrency_limiter.go:29-36` 用 `sync.Mutex + map` 本地计数;`engine/rate_limiter.go:48-57` token bucket 本地维护
  - 50 个网关 × node_cc=1000 = 实际并发 5 万,配置的"1 万集群级"被**穿透 5 倍**
  - 改法:platform / per-key cc/rpm/tpm 全切 Redis Lua 原子计数(budget 已经是 Redis Lua = 准的)
  - **注**:跟 T93 配合;本地不再"准",但要保留"快"(L0 本地 token bucket,L1 Redis 兜底)

### 第三个崩:SSE 长连接 fd + goroutine + 上游连接池硬墙

- [ ] **T96**:全局 in-flight semaphore + SSE 并发上限
  - 每路 SSE:1 client fd + 1 upstream fd + 2-3 goroutine + 64KB bufio(`upstream/sse_transport.go:158`)
  - 上游流式池 `MaxConnsPerHost=512`(`upstream/transport.go:155-156, 222-224`),OpenAI 单 provider 同时最多 512 路
  - 没有 `MaxConcurrentStreams` 限制
  - 10 万用户 × 5% 同时 stream = 5000 并发流 = 1 万 fd(超 Linux 默认 1024)+ 320MB 纯 SSE buffer
  - 改法:全局 semaphore + per-provider stream concurrency cap;`ulimit -n` 检查启动;buf 改 sync.Pool

- [ ] **T97**:bufio reader 大小可调
  - 见 T83(perf P2 #14)

### 第四个崩:配置 swap 惊群 + 后台任务集群放大

- [ ] **T98**:Pub/Sub 配置变更 jittered apply
  - 50 实例同时收到 `gw:config:update` → 同时 `atomic.Value.Store(newMap)` 全量替换 → 集群级 GC 尖刺
  - 改法:每实例加 0-500ms jitter,或 incremental swap(只换变更的 provider/model 子树)

- [ ] **T99**:lease_janitor / model_prober leader election
  - `runtime/lease_janitor.go:30-46` 每 30s SCAN `gw2:cc:*:count`,50 实例并发 SCAN 同前缀
  - `runtime/model_prober.go:64-80` 每 Pod 独立探测,Open 状态 key 被 50 倍探测放大,反而把上游打死
  - 改法:Redis-based leader election(SET NX EX),只 leader 跑 janitor / prober;follower 接结果

- [ ] **T100**:周期 reconcile 改增量
  - `runtime/config_subscriber.go:233` 每 30s 全量 reconcile,50 实例同时拉全量
  - 改法:revision-aware,只拉 revision > local 的变更

### 第五个崩:GC + 对象不复用(隐性瓶颈,平时看不出来)

- [x] **T101** ✓ 已 ship:RequestContext sync.Pool 化
  - `internal/model/request_context.go:347-360` `rcPool = sync.Pool` + `NewRequestContext` 走 `rcPool.Get` + `ReleaseRequestContext` 走 `Put`;ingress/server.go 5 处调用点 defer Release(LIFO 在 dispatch finalize 之后)
  - 残留:Trace/ModelParameters 等仍 eager 分配;真要再榨可以做 lazy-alloc(T76 范围)

- [ ] **T102**:body Unmarshal 去重
  - decoder + StreamOptions raw + convert 层 = 同 body 解 2-3 次
  - 改法:decoder parse 完成后把 result 挂 rc,convert 层直接读

- [ ] **T103**:UsageEvent 链路 clone 去重
  - `observe/event_builders.go:24-115, 247` ScopeAttrs / FallbackChain / EventAttempts 在 buildGatewayFragment 和 BuildUsageEvent 里 clone 两次(同 perf T77)
  - 改法:RC 直接持 UsageEvent 字段;clone 改 CoW 或 string-intern;空 map 共享单例

- [ ] **T104**:planner / weighted_selector / providerctl 切片复用
  - 每请求 make 一次切片(同 perf T79)
  - 改法:in-place 过滤 + `s = s[:0]; append(...)` 复用

- [ ] **T105**:BufferedEmitter ring 满 fallback 优化
  - 同步写持 inner 锁阻塞 handler goroutine TTFB(同 perf T73)
  - 改法:lockfree 兜底 / 多 drain goroutine

- [x] **T106 / T70** ✓ 2026-05-21:Settle 异步化(finalize 走 bounded goroutine pool)
  - `internal/dispatch/finalizer.go:33-36` 定义 `defaultFinalizeAsyncCap=256` + `defaultFinalizeAsyncTimeout=5s`
  - `internal/dispatch/finalize_async_test.go` 证 `Finalize` 在 Eval 完成前返回,worker pool 释放后写完;包饱和 fallback 同步(不会 goroutine 爆炸)
  - 副带:janitor 兜底已存在(T70 设计 brief),进程崩溃也能 reconcile

- [ ] **T107**:GOMEMLIMIT 设置
  - 没设 GOMEMLIMIT,GC 反应慢,大流量 OOM 而不是早做 GC
  - 改法:容器 limit 的 80%,例如 `GOMEMLIMIT=1600MiB` 配 2GiB limit

### 第六个崩:多实例状态漂移导致正确性问题

- [x] **T108** ✓ PR-22AS:CB 状态 Redis-mirror per-key TTL
  - `internal/runtime/cb_tracker.go:51-68` MirrorTTLBase + MirrorTTLMaxMultiplier 指数退避;`internal/runtime/scoped_cb.go:24-39` 每层 default 设;`wire_dispatch.go` 注册 onTransition 写 `gw2:health:state:{scope}:{key}` per-key 单独 TTL key。Pub/Sub 不再是 CB 唯一通道
  - 已附 AuthHealth(PR-22BA + AUDIT-7)解决 401 burst 维度;`internal/runtime/auth_health.go` + 跨实例 sync 测试齐备

- [x] **T109** ✓ 已实现:KeyPool cooling Redis-backed + Pub/Sub
  - `internal/runtime/keypool_state.go:91-99` cooling 进入时同时 `redis.Set(gw:key_cooling:{keyID}, ttlMs)` 并 `Publish(gw:key_cooling:update)`
  - 实际跨实例延迟 = Pub/Sub propagation(~ms 级),原 TODO 写的"5000+ req 打到坏 key"估算偏高,1k QPS / 50 实例典型只丢失 <10 req
  - 仍未解的剩余精度问题:peer 本地 LRU 在 publish 到达前还能命中老状态(典型 < 1s),改进意义有限

- [ ] **T110** ⚠️ 部分准确:AbuseDetector 30s 缓存
  - 现状:ban 决策本身已 Redis-backed(`gw:block:ip:{ip}` key with TTL,见 `auth/abuse_detector.go:139-160`);只有"未 ban 的 allow"verdict 本地缓存 30s,新 ban 最长 30s 后被全集群感知
  - 改进 ROI 不高:LRU TTL 拉到 1s + Pub/Sub on-ban 后 P99 detection latency 从 30s 降到 ~ms,但 ban 主要靠 WAF/CDN 这层,gateway 是兜底
  - 留作 P2 优化项

- [ ] **T111** ✅ 真缺(local-only):latency EWMA cluster aggregation
  - `internal/routing/latency_tracker.go` 纯本地,无 Redis 写 / 读
  - 影响:1k 用户 / 50 实例下每实例 EWMA 收敛快(单实例 ~20 RPS,几秒内稳定),routing 偏差 5-10%。10w 用户场景会放大,但前置瓶颈(Redis EVAL / fd / 上游池)更先打爆
  - 改进:本地 EWMA + 30s 推 Redis SortedSet;读路径周期拉 cluster-aggregated。1-2 d 工作量,**等 load test baseline 出来再做**

---

**落地策略**:T90-T94(Redis layer)+ T101 RC pool + T106 settle async 是 ROI 最大的 6 条。其他可以按"先 P0 → P1 → P2"顺序但**不要一次推 30 条**,每 1-2 条独立 PR + benchmark 数据对照。先做 load test 模拟 1k / 5k / 1w / 5w 用户基线,有数字再判断哪条最痛。

**2026-05-24 落地审计**:6 条 ROI 最大的里 T70 / T90 / T91 / T101 / T106 / T108 / T109 已 ship。剩下真等 load test 的是 T92(pipeline 合并)/ T93(KeyMeta LRU)/ T94(KMS cache)/ T95(local→Redis 限流)+ T111(EWMA cluster)。不再适合"按列表往下推",必须先有 baseline 数字再选刀子。

---

## 十七阶段:Bug 修复待办(2026-05-20)

- [x] **BUG-1**(P0):Fast path 绕过 `max_tokens → max_completion_tokens` 改写 ✓ 2026-05-20
  - 现象:`test_max_tokens` 请求 `max_tokens=20`,响应 `completion_tokens=128` — 截断失效
  - 根因:`internal/upstream/fast_path.go` 的 `CanZeroCopyPassthrough` 没把"body 含 max_tokens"算成强制 rewrite 触发点;现代 OpenAI 上游静默忽略 `max_tokens`,只认 `max_completion_tokens`(`internal/convert/openai.go:51` 已知此规则)
  - 仅影响"OpenAI inbound + OpenAI outbound fast path"组合;Anthropic 路径无此问题(capability 表 + StandardToAnthropic 都用 max_tokens)
  - 修复方案 + 完整根因分析见:[`2026-05-20-fast-path-max-tokens-bug.md`](./2026-05-20-fast-path-max-tokens-bug.md)
  - 已 ship:`CanZeroCopyPassthrough` 加 `bytes.Contains` byte-scan + slog.Debug;OpenAI→OpenAI 同协议且 body 含 `max_tokens` 时禁 zero-copy 强制走 convert。Responses Native(inbound=responses / upstream=openai_responses)不会触发
  - 回归:`TestFastPath_OpenAIToOpenAI_MaxTokensForcesConvert` + 两个守卫(`NoMaxTokens_StillEligible` / `AnthropicToAnthropic_MaxTokens_StillEligible`)防误杀;RED-check 通过
  - 后续(P1 follow-up,blast radius 大,留 TODO):fast path 按目标 provider capability 表算 rewrite 必要性

- [ ] **BUG-2**(P2):`test/test_gateway_api.py` logprobs 类断言改 capability-aware
  - 现象:`test_gateway_api.py:327` / `:338` 硬断言 `choices[].logprobs` 存在,但路由到 Anthropic 时不返回
  - Anthropic capability(`internal/providercaps/anthropic.go:26`)把 logprobs / top_logprobs 列为 unsupported,网关行为正确
  - 修:按 provider capability 决定是否断言,或换 explicitly 走 OpenAI 路径的 fixture
  - 不是网关 bug,工作量在 `test/` 仓库内

---

## 企业级评估快照(2026-05-20)

- 9 维度成熟度 + Tier A/B/C 分级 + 10 万用户路线图:[`2026-05-20-enterprise-readiness-assessment.md`](./2026-05-20-enterprise-readiness-assessment.md)
- 关键判断:功能层 ~90%,扩展 / 治理层 ~30%,整体 65-70%;1000 用户稳跑,1 万抖,10 万必崩
- 跨阶段补齐:K8s/Helm、load test 基线、SLO、OpenTelemetry、独立审计日志

---
