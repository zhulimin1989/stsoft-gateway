# tokenplatform-gateway

企业级 LLM Token 运营平台的**网关服务**（数据面）。负责统一模型调用的八层主链路：协议接入 → 鉴权准入 → 路由决策 → 供应商级流控 → 请求适配转发 → 响应处理 → 观测采集 → 后台运行时。

## 常用命令

```bash
make build    # go build -o bin/gateway ./cmd/gateway
make test     # go test -race -count=1 ./...
make lint     # golangci-lint run ./...
make run      # go run ./cmd/gateway
```

启动前依赖：
```bash
docker compose up -d redis postgres  # 只启动本地依赖
GATEWAY_CONFIG=config/gateway.yaml  # 默认配置路径
```

关键环境变量：
```bash
GATEWAY_HMAC_SECRET           # API Key 签名密钥（生产必须设置）
KMS_KEY_ID                    # AWS KMS key ID（生产启用，空则使用明文）
KMS_REGION                    # AWS 区域，默认 us-east-1
GATEWAY_ALLOW_UNVERIFIED_BUILD # 仅 local/dev/ci/test 源码运行入口显式设 true
```

若确需用 Compose 构建本地 Gateway 容器，必须显式传当前完整提交：
`GATEWAY_BUILD_SHA="$(git rev-parse HEAD)" docker compose up -d gateway`。正式发布仍要求
干净 checkout，不能把 dirty worktree 的 HEAD 当作制品来源证明。

> 注：`GATEWAY_DISPATCH_FAST_PATH` 已退役。同协议零拷贝透传现在恒定开启,是否走 fast path
> 完全由每请求的数据驱动判定(`bindingspec` 协议行为表 + `CanZeroCopyPassthrough`:同 wire 协议
> ∧ 无 body rewrite ∧ 模型名一致)决定,不再有全局开关。

## Capability Axis Freeze

Batch 0 of `../ARCH-PASSTHROUGH-REDESIGN.md` freezes the old
capability/feature/param axes. Do not add new fields or enum values for
`supported_features`, `supported_params`, `capability_profiles`,
`capability_features`, `capability_params`, `capabilityOverrides`, or
`request_param_policy`.

New protocol conversion support must be modeled as a whole protocol-to-protocol
bridge/profile, not by splitting another feature/param/capability admission
axis. Intentional changes to the frozen contracts-vendor snapshot require an
architecture review and an updated `ARCH-REVIEW-APPROVED ... sha256:<snapshot>`
marker.

2026-06-18 update (working tree based on commit `f4a5620`): the legacy
route-level capability admission axis is retired. Same-protocol forwarding no
longer uses `route.Capabilities` to pre-judge tools, vision, JSON, reasoning,
or related request features; cross-protocol behavior is governed by the binding
contract and protocol strategy; model-level support errors are left to the
upstream or explicit bridge fail-closed boundaries. `route.Capabilities` may
still be published and surfaced for catalog/observability compatibility, but it
is not a gateway admission gate.

## 目录结构

```
cmd/gateway/main.go       # 启动入口，串联所有组件
config/gateway.yaml       # 静态配置（端口、Redis、超时）
internal/
  auth/                   # 鉴权准入链（Chain 模式，顺序执行）
  configsync/             # 从 Redis 加载 ModelCatalog / KeyPool / KeyMeta
  convert/                # 协议体转换纯函数（StandardToOpenAI / Anthropic / Gemini）
  dispatch/               # 调度主入口，串联路由→流控→转发→响应
  engine/                 # 限流引擎（FixedWindow RPM/TPM、并发锁）
  infra/                  # 基础设施（Config、Redis 客户端、KMS）
  ingress/                # HTTP server、路由注册、请求解码（3 种协议）、RoutingHints 提取
  model/                  # 核心数据模型（KeyMeta、RequestContext、RoutingHints、标准错误、事件）
  observe/                # 事件采集（UsageEvent / ErrorEvent / UpstreamHealthEvent）
  providercaps/           # Provider 能力声明（支持参数 / 协议 / 重命名 / 必需字段）
  providerctl/            # 供应商级流控网关链（Gate 模式）
  response/               # 响应处理（格式化、Token 计量、Quota 结算、SSE 转换）
  routing/                # 路由规划（Planner + Filter + Selector + 模型名规范化）
  runtime/                # 后台运行时（配置订阅、健康状态机、TTL 拉取）
  upstream/               # 上游 Adapter（HTTP 装配 + RawRequestAdapter 同协议透传）
scripts/
  acceptance/             # 端到端验收脚本（按迭代编号）
  perf/                   # 性能压测脚本（k6）
docs/
  TODO.md                 # v0.1 任务清单（T01-T21）
```

## 支持的 Provider

| Provider ID  | 默认 api_type | 协议类型 |
|-------------|--------------|---------|
| openai      | `openai`             | OpenAI Chat Completions |
| deepseek    | `openai`             | OpenAI 兼容 |
| kimi        | `openai`             | OpenAI 兼容 |
| doubao      | `doubao`             | OpenAI 兼容 + `/api/v3/*` 路径(火山方舟) |
| hunyuan     | `openai`             | OpenAI 兼容 |
| qwen        | `openai`             | OpenAI 兼容 |
| azure       | `azure`              | Azure OpenAI 特殊 URL + api-key header |
| zhipu       | `glm` / `glm_coding` | OpenAI 兼容 Body + JWT/Bearer 自适应 Auth(单 provider 可同时声明多个 api_types) |
| anthropic   | `anthropic`          | Anthropic Messages API |
| gemini      | `gemini`             | Gemini generateContent API |
| —           | `openai_responses`   | OpenAI Responses Native passthrough (any provider can declare) |

**多 binding 用例**:同一 provider 通过 `ApiTypes` 数组同时声明多个 api_type,典型场景:
- Zhipu 一个上游账户同时服务 GLM 标准 + GLM Coding + Anthropic 兼容:`api_types=["glm","glm_coding","anthropic"]`
- OpenAI 同时启用 Chat Completions + Responses Native:`api_types=["openai","openai_responses"]`

## 对外 API

| 路径 | 协议 | 状态 |
|------|------|------|
| `POST /v1/chat/completions` | OpenAI | P0 |
| `POST /v1/messages` | Anthropic | P0 |
| `POST /v1beta/models/{model}:generateContent` | Gemini | P0 |
| `POST /v1/embeddings` | OpenAI | P0 |
| `GET /v1/models` | OpenAI | P0 |
| `GET /health` | 内部 | — |

## 核心设计约定

**配置热路径**：配置真值在 PostgreSQL（控制面管理），热数据同步到 Redis，网关从 Redis 加载并通过 Pub/Sub 订阅动态更新。网关不直连 PG。

**产品 route_graph 消费**(2026-06-12 shadow 首版)：网关从 Redis Hash `gw:product_policies` 加载
`ProductRuntimePolicy.route_graph`，在 configsync 层预编译 `ProductRouteIndex`，并校验每个
`product_channel.provider_id` 同时存在于 `RouteConfig.providers`、`ProviderInfo.id`、`KeyPool.meta.provider_id`。
planner 在 `catalog.Resolve(logicalModel)` 之后计算 `ProductRouteDecision` 并写入 decision audit。
本版默认 shadow-only：`Mode=none/shadow` 绝不改变 routes / AttemptPlan；`enforce` overlay 代码只在
测试显式打开 planner gate 时执行，生产 wire 不打开该 gate。请求维度只信任 auth 后的
`KeyMeta.ScopeAttrs["product_id"|"user_id"|"segment_ids"|"client_compat"]`；请求体 `user` 不可作为
route_graph user_id。

**Key 体系**：用户调用 Key（`tk-` 前缀）只存 HMAC-SHA256 Hash，不可逆；厂商 API Key 经 KMS 加密存储，运行时解密到进程内存。

**API Key 层级**：`Tenant → Entitlement → Quota/Limit → Key`

**限流实体**：`Limit`（RPM/TPM/并发）作为统一约束载体，分两阶段执行——鉴权准入阶段做用户级流控，路由后做供应商级流控。

**配额双态**：`pending_reserved`（预扣）+ `settled_used`（精确结算），硬配额走 Lua 原子 check+reserve。

**Chain / Gate 模式**：`auth.Chain` 和 `providerctl.GateChain` 均为责任链，顺序执行各 Checker/Gate，任一拒绝则终止。

**事件驱动观测**：所有调用事实异步输出为 `UsageEvent / ErrorEvent / UpstreamHealthEvent`，不在同步热路径上做分析计算。

**模型名规范**(PR-22Z 起严格化)：入站 model 参数**只接受 bare 名**(如 `gpt-4o`)，含 `/` 的 provider-prefixed 写法(`openai/gpt-4o`)一律 400 拒绝。Provider 选择由路由 / RoutePolicy / X-Provider header 表达,model 字段只是身份。ModelCatalog 加载时也拒收带 `/` 的 model key / alias target,在 configsync 层 warn + skip。

**协议转换分层**：`internal/convert` 包提供纯函数 `StandardToX`，将 `StandardRequest` 序列化为 provider-specific JSON body；`internal/upstream` 的 `RequestAdapter` 仅负责 HTTP 装配（URL / 鉴权 / Header）。同协议无修改场景可走 `RawRequestAdapter` 零拷贝转发——见 `internal/upstream/fast_path.go`。

**Provider 能力声明**：每个 provider 在 `internal/providercaps` 显式声明支持/不支持参数、参数重命名、必需字段。声明与 convert 实现的一致性由 `providercaps/consistency_test.go` 自动校验。

**多 binding 路由**(PR-22AN 2026-05-20, endpoint-mapping 重构 2026-05-26)：`ProviderInfo.ApiTypes []string` 让一个 provider 同时承载多个 inbound 协议(典型:Zhipu 上游账户共享 key,同时服务 `glm` 标准/`glm_coding`/`anthropic` 兼容三入口)。`ApiTypes` 是 **set 语义,顺序不参与决策**。运行时通路:
- `internal/ingress/decoder_registry.go`:每个 `InboundDecoder` 显式声明 `EndpointApiType()` —— path→api_type 的精确表查(Go 1.22 ServeMux 已经按 pattern 选 decoder,这里只是把决策做显式)。`handleViaDecoder` 把值写到 `rc.EndpointApiType`
- `internal/providerprofile`:每个 api_type 注册 `Profile{UpstreamProtocol, AdapterBundle, DefaultAuthType}`,决定 adapter bundle 选择 + auth header pattern。**不再有 `InboundPathPrefixes`** —— 旧版用 prefix matching 反查 api_type 的稀疏注册体系已删
- `routing/planner.go:resolveBinding`:planner 直接做 `rc.EndpointApiType ∈ provider.ApiTypes` 集合查找,不在则 fallback 到 `ApiTypes[0]`(test fixture 兼容);写 `plan.ResolvedApiType/ResolvedAuthType` 到每个 AttemptPlan
- 下游(transport/sse_transport/executor/responder)调 `adapters.Resolve*ForPlan(plan)` 拿 binding-aware adapter,失败时 fallback 到 providerID-keyed 老路径
- `cmd/gateway/provider_validate.go`:启动期校验 ApiTypes 非空 + 每个 api_type 有 builder;`DuplicatePrefixes` 这种基于 InboundPathPrefixes 的校验已删,因为不再做 prefix matching。failed-validation provider 一律 warn-and-skip(BUG-15)
- `internal/dispatch/dispatch.go:enforceResponsesContract`:`/v1/responses` post-planner gate;`plan.ResolvedApiType=="openai_responses"` → Native passthrough,其他 binding → Compatible。**Compatible 路径下真 stateful 字段(`previous_response_id`/`store`/`truncation`)直接 400 `responses_native_required`**,不再 silent strip(2026-05-26 删 `GATEWAY_RESPONSES_COMPATIBLE_STRICT` env)。`reasoning_effort` 不算 stateful — chat completions 也接受,继续透传

**为什么从 prefix matching 切到 set membership**:decoder 那一侧已经是 ServeMux 精确路由(`POST /v1/messages` → anthropicDecoder),planner 再用 `rc.APIPath` 跑 prefix matching 等于把已经确定的答案再算一遍,而且 prefix 注册稀疏(只有 anthropic / glm_coding / openai_responses 注册了 prefix,其他 fall back to ApiTypes[0])让 `ApiTypes` 顺序变成隐性合约 —— Gemini 等没注册 prefix 的 endpoint 在多 binding provider 上会 silent 错配。新设计 endpoint→api_type 由 decoder 一处声明,planner 只做集合查找。

**X-Gateway-Responses-Mode header 退役**(PR-22AN.13):legacy header 不再 switch ResponsesMode,默认 warn-log 后忽略;`GATEWAY_RESPONSES_MODE_HEADER_STRICT=true` 立即 400 拒。Native vs Compatible 由 binding 决定,不由 header 决定。

**ProviderInfo 字段历史**(PR-22AN):
- 旧 `api_type string` → 新 `api_types []string`(支持多 binding)
- 旧 `auth_type string` 移除 — 由 `providerprofile.Profile.DefaultAuthType` 按 binding 派生
- **升级兼容**:`configsync.ProviderInfo.UnmarshalJSON` 自动把存量旧 `api_type` 单值字段 promote 成 `ApiTypes=[api_type]`,所以升级网关不会因为存量 Redis 数据触发 strict 拒启动。一次性 ratchet — gateway 永远不回写 `api_type`,等 publisher 把所有 record 推一次新 schema 后旧字段自然死掉

**PoolKey 运行时健康降级**(PR-22BA 2026-05-22)`internal/runtime/auth_health`:上游(典型如 sub2api 中转)可以把对应 PoolKey 吊销,gateway 之前不知道继续往那里打,每个请求都拿 401 包成 502。新机制:
- 上游 401/403 触发 `ShouldFallback()=true`(配合上游 401 不再 hard-stop attempt 链)
- 同时 `Executor` 调用 `AuthHealth.RecordFailure` 累加 per-key 计数器,连续到阈值(默认 3)→ 在 Redis Hash `gw2:key_health:auth_degraded` 写降级标记(TTL=cooling_sec 默认 900)
- 各 gateway 实例每 `cache_refresh_sec`(默认 30)拉取这个 Hash 进内存,`Planner` 在 key 选择阶段跳过被标记的 key (`FilterReason=key_auth_degraded`)
- 状态转变(active↔degraded)发 `ErrorEvent`(`FailStage=runtime`、`ErrorType=key_health`、`ErrorCode=upstream_key_auth_degraded` / `upstream_key_recovered`)给下游做告警 / admin UI 标红
- admin 通过 publisher 重发 keypool entry → `ConfigLoader.ReloadKeyPool` 检测到 `Ciphertext` 变化 → 自动调 `AuthHealth.Clear(keyID)` 立刻清掉降级,不用等 TTL
- 与 `ScopedCB` 正交:CB 跟 5xx/429 transient 失败,AuthHealth 专门跟 4xx auth 类失败,两套机制不串扰
- 配置 hot-reloadable,见 `configsync.AuthHealthConfig` / `PlatformConfig.AuthHealth`

**上游缓存亲和字段透传**:客户端自带的 `X-Session-ID` 头(`prepareOutboundAttempt` 出站设置,流式/非流式共用)和 `prompt_cache_key` 体字段(`StandardRequest.PromptCacheKey`;Anthropic 面由 `anthropicchat` raw bridge 从顶层字段带出)原样送到上游。纯透传:网关不生成值,没带的请求出站字节不变;Anthropic/Gemini 转换器用各自 wire 结构体,该字段不会漏进去。腾讯 TokenHub/ADP 的会话级精确前缀缓存要求两者**同时**带(单带任一无效)。

**429 冷却与放行**:上游 429 冷却 key 的时长优先取上游 `Retry-After`,没有时用 `gateway.yaml` 的 `rate_limit_cooling.default_cooldown_ms`(默认 60000,静态配置,改了要重启)。冷却只用来把流量**挪到同线没冷却的 key**;候选 key 全在冷却时 planner **放行**(忽略冷却重规划一次,熔断/鉴权降级/白名单等其它过滤照常),由上游判:放行就 200,真超限就把上游自己的 429 原样返回——单 key 通道因此不再出现「一个 429 换 60 秒本地 503」。executor 只跳过**本请求内**刚 429 过的 key。key 级 429 不计入熔断(熔断只管 5xx/超时等可用性故障)。`all_keys_cooling` 若仍被返回(放行那遍也规划不出)则是 429 `rate_limit_error` + 真实剩余冷却 `Retry-After`;熔断耗尽(`provider_circuit_open`)仍是 503。

**PoolKey 的 EffectiveStatus**:`model.EffectiveStatusOf(adminStatus, runtimeStatus)` — admin intent(`disabled`/`decrypt_failed`)永远优先,只有 `enabled` 的 key 才能被 runtime 进一步降级(`auth_degraded`)。这条规则防止把 admin 显式禁的 key 错误"提升"成 runtime 降级。

## 事件模型（UsageEvent）

每次请求完成后，`postProcess` 异步发出一条 `UsageEvent`。字段由各处理层依次写入 `RequestContext`，最终由 `BuildUsageEvent()` 组装。

### 字段来源分层

| 层 | 文件 | 写入的 rc 字段 |
|---|---|---|
| **Ingress Decoder** | `internal/ingress/decoder*.go` | `ClientIP`、`UserAgent`、`APIPath`、`AppName`、`SessionID`、`CallType`、`EndUser`、`MessageCount`、`HasToolCalls`、`HasVision`、`ModelParameters`、`Metadata`、`Tags` |
| **Auth Chain** | `internal/auth/` | `AuthCacheHit`、`IsIdempotentReplay`（在 server.go 设置）|
| **Executor** | `internal/dispatch/executor.go` | `UpstreamKeyID`（PoolKey.ID，安全的内部 UUID）、`AccountID`、`IsFallback`、`FallbackCount` |
| **Transport (SSE)** | `internal/upstream/sse_transport.go` | `TTFBMs`（首字节时间）、`UpstreamRequestID`、`TokenSource`、`DisconnectStage`、`FinishReason` |
| **Transport (Do)** | `internal/upstream/transport.go` | `UpstreamRequestID` |
| **Response** | `internal/response/usage_extractor.go` | `FinishReason`（非流式）、`TokenSource`（= "provider"）|
| **Response** | `internal/response/responder.go` | `ResponseSizeBytes` |

### 关键字段语义

| 字段 | 值域 | 用途 |
|------|------|------|
| `token_source` | `provider` / `estimated` | 对账两态:`provider`=上游 usage 块,精确;`estimated`=bytes/4 估算(SSE 中断 / 上游不返 usage 时)。OpenAI tiktoken BPE 已移除(不覆盖中国/非 OpenAI 模型族),不再发 `estimated_tokenizer`;历史事件里该值仍可读。`estimated` **不可对客户结算**(粗估客户不认):网关 `stream_mid`+estimated 配额 rollback;Billing 走 `CUSTOMER_PROTECTIVE_ZERO` |
| `usage_semantic` | `openai_chat` / `openai_responses` / `anthropic` / `gemini` / `cohere_v2` / `ark` | 出站协议族(豆包/智谱/DeepSeek/Kimi 都是 `openai_chat`),与 `token_source` 正交。只写 UsageEvent,不落 PG |
| `settlement_reason` | `final_usage_present` / `client_gone_after_chunks` / `server_shutdown_after_chunks` / `upstream_eof_missing_usage` / `stream_ended_estimated` / `no_chunks_no_usage` | 解释为何(不)向客户结算。只写 UsageEvent,不落 PG |

**流式超时三层 + 短尾 usage drain**(防 `unsafe_estimated_usage` 漏计费;对齐 Bifrost `transports/v2.2.6` idle / wait_for_usage):
- TTFB:`first_token_timeout_ms`(默认 60s)+`provider_first_token_timeout_ms`
- Idle:`stream_idle_timeout_ms`(默认 300s,Bifrost 默认 120s)+`provider_stream_idle_timeout_ms`;首 token 后任意上游帧(含 comment keepalive)重置;finish 之后 comment 不再重置 idle;负值禁用。idle/hard 触发后**先停客户转发、继续解析上游**(metering-only),并在 `stream_usage_drain_ms` 后再 `cancel`——多副本 K8s 靠 drain 墙钟预算+semaphore 封顶,避免挂死 pod
- Hard fuse:`stream_timeout_ms`(默认 1800s);stream HTTP client 无 `Client.Timeout`(同 Bifrost `BuildStreamingClient`)
- 非流式上限:`max_client_timeout_ms`(默认 240s,只允许向下收紧)。与流式总寿命分离:避免 nginx 300s 先断导致终态计费事件发不出;SSE 不受此上限截断
- finish_reason 后 wait_for_usage:继续读 trailing usage;若上游只打 comment heartbeat,满 2 次即 `parked_after_finish` 结束(Bifrost `SSEEndOnCommentAfterFinish`);idle 发生在 finish 之后也归类为 parked;随后有界 network/bufio drain,再 `cancel` 释放连接
- 短尾 drain:`stream_usage_drain_ms`(默认 5s)+ semaphore `stream_usage_drain_max_concurrent`(默认 64);idle/hard/客户断开可在预算内读上游抢 provider usage。客户掐线后上游 ctx **不跟 inbound cancel**(WithoutCancel):首 token 前立刻 abort Do();首 token 后停转发、保留 body 至 drain 预算,捞已发出的尾部 usage 则 `token_source=provider` + `settlement_reason=final_usage_present`(正常计费),捞不到才 estimated + rollback。`parked_after_finish` 只扫 bufio 剩余帧、空缓冲则跳过(不上网);body 已 EOF 耗尽则跳过 drain;负值禁用 idle/drain/max_concurrent(Redis merge 保留负值)。drain 读是同步 + `cancel`/关 body 解阻塞,**不为每条 SSE 开 goroutine**;`AfterFunc` 带 recover。drain 抢回 usage 后继续扫 `[DONE]` 密封计量但不置客户端 `sawDone`(仍可注入尾部)。OpenAI 完整 usage 后干净 EOF(无 `[DONE]`)也密封计量权威;Gemini/Responses 解析 usage 时写 `ProviderUsage` 快照,否则 accept 永拒
- `include_usage` 注入:OpenAI wire(`openai`/`doubao_ark`/`glm`/`azure_openai`)且 binding `StreamingUsageSupport=supported` 即注入,不看 PathTemplate。MiniMax 等标 `unsupported` 的不注
- catalog / `gw:platform:config` Redis 回源:进程内 `singleflight`(KeyMeta/Limit 已有;catalog miss 与 platform reload 现已对齐)。不建 PG 表
- 截断后无 provider usage 时一律 bytes/4 `estimated`(优先 SSEOutputText 长度,否则 SSEOutputChars/BodySize)
| `disconnect_stage` | `stream_start` / `stream_mid` | 对账：SSE 断连时指示中断位置，辅助计量歧义分析 |
| `finish_reason` | `stop` / `length` / `tool_calls` / `malformed_function_call` / `content_filter` / `error` | 质量分析：识别被截断的响应（length）vs 自然结束（stop）；`malformed_function_call` 透出 Gemini `MALFORMED_FUNCTION_CALL` 等上游明确报告的 malformed tool/function call 终止，不伪装成正常 `tool_calls` |
| `upstream_key_id` | PoolKey 的内部 UUID | 上游 Key 粒度的健康/成本分析，不是 APIKey 明文 |
| `ttfb_ms` | 毫秒 | 用户体验：首字节延迟，SSE 流式响应质量指标 |
| `is_fallback` | bool | 供应商稳定性：fallback 率高说明上游 Key 或 Provider 有问题 |
| `metadata` / `tags` | 用户自定义 | 业务维度分析（成本中心、环境、功能等），通过请求体透传 |

### BufferedEmitter 保障

事件投递链路：`BuildUsageEvent(rc)` → `BufferedEmitter.EmitUsage()` → ring buffer channel → 异步 goroutine → LogEmitter（v0.1，后续替换为 Kafka）。

Buffer 满时自动 fallback 到 `inner.EmitUsage()` 同步写，数据不丢失。`DroppedCount()` 方法暴露溢出计数供监控。

## 完成的定义(交付前自检)

任何任务声明"完成"之前必须**全部满足**,缺一项=半成品,半成品不允许 commit:

- [ ] `make test` 通过(`go test -race -count=1 ./...`),禁止 `t.Skip` 绕过失败用例
- [ ] `make lint` 0 警告(golangci-lint),新增警告必须修而不是 `//nolint`
- [ ] 改动包级测试单独跑过:`go test -race -count=1 ./internal/<改动包>/...`
- [ ] 触及 inbound 协议 / 路由 / dispatch / response 主链路时跑端到端:`bash scripts/integration_e2e/publisher_gateway_e2e.sh`
- [ ] 触及配置 schema / Redis key 形态时启动一次本地网关:`bash scripts/local/run-gateway.sh -b` 不 panic
- [ ] 行为 / 接口变更同步更新 `CLAUDE.md` 和 `docs/`,不允许文档与代码不一致
- [ ] 清掉所有遗留的 `TODO` / `FIXME` / `println` / 注释掉的旧代码,要留就开 issue
- [ ] commit message 解释**为什么**这样改,而不是只复述 diff

## 禁止事项(防肤浅 / 防半成品)

**不允许的工作模式:**
- "试试这样改" — 改动前必须读完调用链上下游各两层
- `if err != nil { return nil }` 或空 catch 吞错误
- 跨进程 / Redis / PG 用 mock 跳过 — 本项目集成测试用真 Redis,不 mock
- 修 bug 不先写复现测试就提交
- `git commit --no-verify` / `golangci-lint --no-config` 绕过检查
- `rm -rf` 或 `git reset --hard` 删除非本会话创建的文件,即使看起来"过时"

**自主作业(acceptEdits / bypassPermissions 模式下长跑时):**
- 每完成一个原子可回滚单元立即 `git commit`,不要堆几十个改动一锅交
- 同一类错连续失败 3 次 = 停下来重新规划,不要继续猜
- 每改完一段跑对应 package 的 `go test`,不要全做完才统一跑

## 当前阶段

**v0.1 MVP（Phase 0）**：最小调用闭环验证。任务清单见 `docs/TODO.md`（T01-T21，预估 35 天）。

Phase 0 不含：多区域、Fallback、配额管理、SaaS 管理 API、Prometheus/OTEL、审计日志。

## 技术栈

- Go 1.25，标准库 `net/http`（Go 1.22+ 路由增强）
- Redis 7（go-redis/v9），无 ORM，无 PG 直连
- `log/slog` 结构化日志
- `golangci-lint`（errcheck / govet / staticcheck / unused）
