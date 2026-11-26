# Gateway Pipeline 决策点拆解与最大灵活度分析

- 日期:2026-05-28
- 最近更新:2026-05-29
- 状态:Draft v1(补充能力编排/策略覆盖/渠道边界/publisher bindings-only 影响/性能约束/场景推演/评审修正,未启动实施)
- 作者:gateway 团队
- 关联:
  - `docs/2026-05-27-binding-based-routing-redesign.md`(provider 内协议/binding 能力建设)
  - `docs/2026-05-28-gateway-request-main-flow.md`(主流程文档)

## 1. 摘要

诉求:**建设网关自身的可组合调度能力**:在请求热路径内,把 model、provider、key、协议、fallback、gate、响应适配这些决策点拆清楚,明确哪些应该由网关 runtime 数据驱动,哪些只应该注册表化,哪些必须保留代码实现。

本文定位是 **全链路 umbrella 文档**:

- 它回答“请求从 HTTP 进到 HTTP 出有哪些决策点”。
- 它划分“哪些决策点适合做网关 runtime policy / route policy / key policy / binding policy”。
- 它不替代具体子设计;具体落地仍要拆成 binding、routing policy、provider/key gate、event schema 等网关内设计。

一次请求从 HTTP 进到 HTTP 出,本文按当前代码切出 **31+ 个决策点**。这个数字用于建立分析框架,不是严格指标;评审后补充的 session affinity read、request shape policy 等属于新增目标态决策点。每点都可以问:

- 决策算法是 code 还是 lookup table?
- 决策"答案"在哪里?(代码常量 / 启动配置 / 运行时 Redis / 请求级 hint)
- 决策"函数"在哪里?(Go 函数 / Lua / SQL)

**结论先行**:

- binding-based-routing 是本文的一个子设计,主要覆盖协议/binding 相关决策点。
- model/provider/key/protocol 的“随意组合”不能只靠 binding,还需要网关内 routing-policy-overlay。
- 真正有价值的网关能力建设**不是 31 点全做**,而是优先把 provider 排序、route strategy、key strategy、binding 选择、gate 阈值、稀缺资源分配、fallback/degrade 这 7 类高价值点做成可合并的策略层。

---

## 2. 两份设计文档怎么分工

| 文档 | 定位 | 负责什么 | 不负责什么 |
| --- | --- | --- | --- |
| `2026-05-28-gateway-pipeline-decision-points-and-flexibility.md` | 网关能力 umbrella / 路线图 | 梳理请求链路所有网关决策点,定义哪些点值得做 runtime policy / route policy / key policy / binding policy,规划后续网关内子设计 | 不直接定义某个 registry 的最终 schema,不覆盖控制面、支付、账务等网关外系统 |
| `2026-05-27-binding-based-routing-redesign.md` | 协议/binding 子设计 | provider 内 binding 选择、outbound protocol/path/auth、translation matrix、vendor patch 时序 | 不负责 model->provider、model->key、provider/key 优先级和策略叠加 |

关系可以这样看:

```text
Gateway capability umbrella
  ├─ model/provider/key routing policy overlay     (待单独设计)
  ├─ binding-based routing                         (已由 2026-05-27 文档覆盖)
  ├─ provider/key gate 与稀缺资源分配               (待单独设计)
  ├─ fallback / degrade / retry 策略                (待单独设计)
  └─ event / observability                         (当前实现 + 后续决策事实 schema)
```

因此两份文档不是互相竞争关系:

- Pipeline 文档决定“哪些网关旋钮值得暴露给 runtime 数据层”。
- Binding 文档只实现其中协议相关的旋钮,尤其是 #16/#20/#21/#22。
- 如果后续要做“某个 model 在同 provider 下走不同协议”,应在 binding 文档里扩 `BindingResolver(provider, inbound, capability, model)`。
- 如果后续要做“不同 key / key group / runtime class 优先使用不同 provider 或 key pool”,应在新的 routing-policy-overlay 设计里解决,不是塞进 binding。

---

## 3. 核心架构:把一次请求拆成可组合决策

本文真正要解决的不是某一个字段或某一条路由规则,而是把一次 LLM 调用拆成多个正交决策点,每个点都有清晰的输入、输出、配置来源和观测字段。

目标形态:

```text
RequestContext
  -> IdentityContext
  -> ModelDecision
  -> AttemptCandidateDecision(provider + binding)
  -> KeyDecision
  -> ProtocolDecision
  -> TranslationDecision
  -> ExecutionDecision
  -> ResponseDecision
  -> Event/BillingDecision
```

每层只回答一个问题:

| 层 | 回答的问题 | 不负责什么 |
|---|---|---|
| Identity | 谁在请求,携带哪些 scope attrs | 不理解租户/套餐/组织业务对象 |
| Model | 请求模型归一化后是哪一个 logical model | 不选具体上游 key |
| Route | 这个 model 有哪些候选 provider/channel 编译结果 | 不判断入口协议是否可被 provider 接受 |
| Binding | 某 provider 是否接受当前 inbound protocol/capability/model,并映射到哪个 outbound protocol | 不决定 body 字段如何转换 |
| Attempt | provider + route_entry + resolved_binding 是否形成可执行候选 | 不选择具体 upstream key |
| Key | 在 selected provider/keypool 中选哪把上游 key | 不决定 provider 的 base_url/path |
| Protocol | outbound protocol 的 method/path/query/header/auth 怎么拼 | 不做 provider acceptance |
| Translation | inbound/outbound 协议之间 body/response 怎么转 | 不决定 provider 是否允许该入口协议 |
| Execution | timeout/retry/fallback/CB/gate 怎么执行 | 不改变 route/binding 语义 |
| Event | 如何归因、计费、排障 | 不参与热路径选择 |

这个拆分的价值是:后续可以通过配置组合出不同 model、provider、key、协议、租户/等级策略,而不是继续把逻辑写在 adapter/planner 的 if/else 里。

### 3.1 正确主链路:选的是 Attempt,不是裸 Provider

当前代码中 `planner.go` 是 route/key 选完之后才 `resolveBinding`;以下描述的是 Binding §16 Phase D 生产 bindings-only cutover 后的目标态主链路。

Provider selection 不能先选一个 provider,最后才发现它不支持当前 request 的协议适配。正确做法是:

```text
1. ModelRoute 展开 route providers
2. 对每个 provider candidate 预解析 binding + protocol_spec + translator_spec
3. binding/translation miss 的 provider 直接从候选集剔除,记录 reject reason
4. 剩下的是 AttemptCandidate = route_entry + provider + resolved_binding + protocol_spec + translator_spec
5. 对 AttemptCandidate 做 policy/health/cost/priority/weight 排序
6. 选中 attempt 后再进入 key selection
```

伪代码:

```text
attempt_candidates = []
for route_entry in model_route.providers:
  provider = provider_snapshot[route_entry.provider_id]
  attempt_binding = BindingResolver.Resolve(
    provider,
    inbound_protocol,
    capability,
    request_contract,
    logical_model,
    request_features,
    policy_overlay,
  )
  if attempt_binding miss:
    record_reject(provider, attempt_binding.reject_reason)
    continue
  attempt_candidates.append({route_entry, provider, attempt_binding})

selected_attempt = AttemptSelector.Select(attempt_candidates, policy_overlay, health_snapshot)
selected_key = KeySelector.Select(selected_attempt.provider, logical_model, policy_overlay)
```

因此 `BindingResolver` 是独立决策函数,但执行位置应在 provider candidate 过滤/attempt 构建阶段,不是在已经选定 provider 之后才第一次调用。

### 3.2 Provider 与 Key 的边界

Key 通常归属于 provider 的 keypool,但不能写死在 provider metadata 里。正确关系是:

```text
ProviderInfo 1 -> N KeyPoolEntry
```

| 对象 | 表达什么 | 示例字段 |
|---|---|---|
| ProviderInfo | 上游 endpoint + 状态 + bindings | `base_url/status/bindings/key_strategy` |
| KeyPoolEntry | 上游凭证资源 + 限额 + 模型白名单 + owner/scope + key_class + 权重 | `ciphertext/allowed_models/scope_attrs/owner_scope/key_class/tags/rpm_limit/tpm_limit/priority/weight/status` |

拆开的原因:

- 一个 provider 可以有多把 key,不同 key 额度、成本、稳定性不同。
- provider 健康不代表每把 key 都健康;某把 key 可能 429/cooling/quota exhausted。
- key 可以有独立 `allowed_models` / `enforce_model_whitelist`。
- 企业用户、试用用户、租户专属用户可能需要不同 key tag 或 key pool。
- 增删/禁用/冷却一把 key 不应改 provider 的 endpoint/binding 配置。

所以 key 是 provider 的子资源,但 key selection 是独立决策点。

### 3.3 业务身份:网关不理解业务对象,只匹配 scope_attrs

网关不应该内置 `Tenant` / `Org` / `User` / `Plan` / `Workspace` 等业务模型。网关只需要从 `KeyMeta.scope_attrs` 携带、匹配、透传这些属性:

```json
{
  "scope_attrs": {
    "tenant_id": "tenant_a",
    "org_id": "org_1",
    "user_id": "user_9",
    "tier": "trial",
    "plan": "free_trial",
    "workspace_id": "ws_1"
  }
}
```

原则:

- gateway 不查 tenant/org/plan 表,不判断 trial 是否过期,不计算套餐权益。
- control-plane / publisher 负责把业务含义编译成 `scope_attrs`、allowed models、policy bindings、quota bindings。
- `scope_attrs` 的可信来源只能是 authenticated KeyMeta / signed runtime snapshot;客户请求 header/body/query 不能创建或覆盖 `scope_attrs`。
- gateway 只按 schema-registered 字段做 policy match;策略引用未注册字段应在 policy 编译期失败,不能运行期静默错配。
- usage/event 输出按 event schema allowlist 写入并脱敏;不要把全量 `scope_attrs` 原样外发。
- 字段名建议标准化(`tenant_id/org_id/workspace_id/user_id/tier/plan/product/region`);未知字段可以内部携带,但默认不能参与 policy match 或外部事件输出。

### 3.4 业务 Channel 的价值与网关边界

业务侧“渠道”解决的是供应商粒度过粗的问题。供应商是品牌/厂商分组,渠道是实际可调用的上游接入实例:

```text
供应商 = OpenAI / Anthropic / Zhipu / Qwen 这类品牌或模型来源分类
渠道   = baseUrl + apiKey + models + per-model upstream id + priority/weight + status
```

渠道的价值:

- 同一供应商可有多个账号/key、多个 endpoint、多个 region、多个代理/中转。
- 同一模型可由多个渠道提供,每个渠道成本、延迟、稳定性、限额不同。
- per-channel-per-model 可表达 `enabled/upstreamModelId/routingPriority`。
- 运维可单独下线、降权、灰度某个实际接入点。

但 gateway 热路径不应新增 `Channel` 实体。推荐编译关系:

```text
Business Channel
  -> ProviderInfo(provider_id, base_url, bindings, status)
  -> KeyPoolEntry(key_id=channel_id, ciphertext, allowed_models, rpm/tpm, priority/weight)
  -> ModelRoute.providers[](provider_id, upstream_model, priority, weight)
```

Channel 编译硬规则:

- `channel.provider` 只是供应商品牌,不能直接等于 gateway `provider_id`。
- `compiled_provider_id` 至少由 `provider + baseUrl + sdkType + binding_template + auth_scheme + path_prefix` 稳定生成,建议可读前缀 + hash,例如 `openai__openai_completions__a1b2c3d4`。
- 只有 endpoint/protocol/binding/auth/path 相同,且同 logical model 的 `upstreamModelId/capability/route policy` 一致时,才可合并成一个 provider + 多个 keypool entries。
- 只要 `baseUrl/sdkType/binding/auth/path/upstreamModelId/capability` 任一影响执行语义的字段不同,就必须拆 provider,或让 route entry 携带 required key tag/key id,避免“route 选了 channel A 的 upstream_model,KeySelector 选到 channel B 的 key”。
- compiled provider / binding / route / key 应保留 `source_channel_id/source_channel_ids` opaque metadata,只用于 trace/event/排障,不作为 gateway 热路径 Channel 决策对象。
- admin sync / publisher sync 应是声明式全量 reconcile:每次计算 expected provider_ids/keypool_ids/routes,删除不在 expected set 的旧 compiled resources,避免 Redis 残留。
- Channel 静态 `successRate/avgLatency` 第一阶段只作为运营展示或冷启动权重参考;实时健康/CB 以 gateway runtime state 为准。
- **compiler owner**:Channel -> ProviderInfo/KeyPoolEntry/ModelRoute 的编译不放在 gateway 热路径,也不建议放在 publisher 写入主链路里临时推导。推荐由 `codesphere-admin` backend 的 channel API 对应服务或独立 `admin-sync` 组件负责声明式编译;publisher 只接收已编译的 runtime config 并做结构校验/发布。

### 3.5 `api_types[]` 一次性切干净时的 publisher 影响

本方案采用“兼容代码先上线 + bindings-only 数据一次性 cutover”的方式:避免长期双轨,但不做代码和数据裸硬切。最终 provider runtime wire contract 为:

```text
ProviderInfo.protocol_bindings[] 必填
ProviderInfo.api_types[] 不再作为 runtime routing 输入
Publisher / codesphere-admin / control-server 生成 protocol-bindings-only provider body
```

命名约束:publisher 现有 `ResourceBindings` / `AllowanceBindings` 属于配额/权益语义。协议路由新增字段不要再叫 Go 字段 `Bindings`,统一使用 `ProtocolBindings []ProtocolBinding` / JSON `protocol_bindings`,避免与资源配额 binding 混淆。本文中“bindings-only”作为迁移阶段简称,实际 wire 字段以 `protocol_bindings[]` 为准。

publisher 不是简单透传字段,它是 `gw:providers` 的写入源,所以需要同步改这些面:

| 范围 | 必改内容 |
|---|---|
| `internal/types/dataplane.go` | `ProviderInfo` 新增 `ProtocolBindings []ProtocolBinding` 与 `DefaultProtocolBinding`;cutover 后删除或忽略 `ApiTypes` |
| `internal/types/dataplane.go ProtocolBinding` | `compat_api_type` 必须能透传到 Redis;否则 cutover 前后 `ResolvedApiType` / compare / 回滚兜底会失效 |
| `internal/api/requests.go` | 接收并复制 `protocol_bindings[]`;cutover 后 `api_type/api_types` 出现时返回明确 400,不能静默忽略 |
| `internal/publisher/provider_validate.go` | 改成 `protocol_bindings[]` 必填与结构校验;publisher 不校验 gateway enum |
| `internal/publisher/impl.go` | 主流程不重做,仍 validate -> fill revision -> marshal -> HSET `gw:providers` -> publish update |
| docs/tests | provider API 文档、request tests、admin boundary tests、provider validate tests、cross-repo fixture 全部切到 bindings-only |
| 调用方 | codesphere-admin/control-server 或独立 admin-sync 必须从 channel/provider 配置编译出 `protocol_bindings[]`;不再发送 `auth_type/api_types` 作为 routing 字段 |

质量保证要求:

- 切换前离线生成 `snapshot_new_bindings_only.json` 与 `snapshot_old_legacy.json`。
- gateway validator 对全量 provider/route/key/translator/protocol 组合校验通过。
- staging 使用生产等价 bindings-only snapshot 跑 smoke/E2E/shadow compare。
- 生产 cutover 冻结 provider/channel 管理入口与 publisher sync job,写入 bindings-only snapshot 后开启 strict/readiness gate。
- 如选择更激进的代码+数据同窗口硬切,也必须先完成同样的离线 compiler、staging 和回滚演练。

## 4. 31+ 个决策点全清单

每点标 🟢🟡🔴 + 维度 + 现状代码 ref。

### 段 1 · 入口决策(请求 → 内部统一模型)

| # | 决策点 | 维度 | 现状 | 关键文件 |
|---|---|---|---|---|
| 1 | URL pattern → InboundDecoder | path + method | 🔴 Go 注册;binding 设计想拆成 YAML InboundRegistry | `internal/ingress/decoder_registry.go` |
| 2 | Decoder → InboundProtocol / Capability / RequestContract | endpoint 元数据 | 🔴 每 decoder 类型方法返回常量 | 同上 |
| 3 | body → StandardRequest 字段映射 | 各 vendor inbound 协议形态 | 🔴 Go 函数 | `internal/convert/`、decoder 内部 |

### 段 2 · 鉴权决策(谁来 / 能干嘛)

| # | 决策点 | 维度 | 现状 | 关键文件 |
|---|---|---|---|---|
| 4 | client key hash → KeyMeta | scope_attrs / allowed_models / policy_ids | 🟢 `gw:keymeta` runtime 数据 | `internal/auth/keymeta_store_redis.go` |
| 5 | key → runtime 准入标记 | allow/deny flag | 🟢 `gw:key_balance` Hash | `internal/auth/balance_gate.go` |
| 6 | key → revoked / IP → blocklist | Set 成员 | 🟢 `gw:revoked_keys` / `gw:ip_blocklist` | `internal/auth/revoked_keys_checker.go` |
| 7 | auth chain 内 Checker 顺序 + 启用 | chain order | 🔴 wire 期 Go,启停不能热改 | `cmd/gateway/wire_auth.go` |
| 8 | idempotency 触发 + TTL | key + body_hash | 🟡 触发逻辑 Go;TTL 数据 | `internal/auth/idempotency_*.go` |

### 段 3 · 路由决策(选 model / provider / key)

| # | 决策点 | 维度 | 现状 | 关键文件 |
|---|---|---|---|---|
| 9 | requested model → logical model | alias / degrade_target | 🟢 `gw:routes.alias_target` + `Hints.DegradeTarget` | `internal/routing/planner.go:907` |
| 10 | logical model → 候选 ModelRoute[] | provider list / priority / weight / capabilities / api_version / anthropic_beta | 🟢 `gw:routes` 数据驱动 | `internal/configsync/catalog_loader.go:178` |
| 11 | filter chain 顺序 + 启用 | TagFilter / RequestPolicyFilter / ScopedHealthFilter / 自定义 | 🟡 filter 实例数据驱动,实现是 Go | `internal/routing/planner.go:602-622` |
| 12 | filtered routes → 选 route | RoutingStrategy (priority / weight / latency / round-robin / sticky / ...) | 🟡 选哪个 strategy 数据驱动,**算法在代码** | `internal/routing/strategy_registry.go` |
| 13 | route → key pool 范围 | provider:model 复合 / provider-only | 🟢 复合 key 数据驱动 | `internal/model/model_catalog.go:611-640` |
| 14 | key 过滤链 | IsEnabled / IsModelAllowed / cooling / CB / auth_degraded | 🔴 planner 内 Go 顺序固定 | `internal/routing/planner.go:679-735` |
| 15 | filtered keys → 选 key | KeyStrategy (weight / priority / round-robin / random) | 🟡 选哪个 strategy 是数据,**算法 Go** | `internal/routing/key_strategy_registry.go` |
| 16 | **resolveBinding** · 选 api_type | rc.EndpointApiType ∈ provider.ApiTypes? | 🔴 Go fallback ApiTypes[0];binding 设计想拆成 BindingRegistry | `internal/routing/planner.go:111-144` |

### 段 4 · 执行决策(发什么 HTTP 出去)

| # | 决策点 | 维度 | 现状 | 关键文件 |
|---|---|---|---|---|
| 17 | api_type → adapter bundle / auth scheme / path prefix | APITypeSpec | 🟡 Go 注册;参数表是数据 | `internal/providerprofile/builders.go` |
| 18 | gate chain · provider 维度准入 | upstream RPM/TPM/budget/concurrency | 🟡 顺序 Go,参数数据 | `internal/providerctl/combined_gate.go` |
| 19 | CB / cooling probe / lease acquire | scope (kr / pm / pe) + threshold | 🟡 阈值数据;scope 计算 Go | `internal/runtime/scoped_cb.go` 等 |
| 20 | adapter.BuildRequest · URL/Method/Auth/Header/Query | 每 vendor 一个 .go | 🔴 binding 设计想拆成 ProtocolRegistry + AuthSchemes | `internal/upstream/protocol/chat/*.go` |
| 21 | StandardRequest → vendor body (translator) | StandardToOpenAI / Anthropic / Gemini / ... | 🔴 Go 函数;binding 设计想拆 TranslationMatrix | `internal/convert/*.go` |
| 22 | vendor body post-patch | Zhipu reasoning→thinking / Azure max_tokens / Anthropic beta | 🔴 散在 adapter;binding v1 提出 VendorPatchRegistry | adapter 内 |
| 23 | fast-path 同协议透传 | inbound==outbound + 字段策略不改 + model 不改写 | 🟡 FastPathPolicy 数据;判定 Go | `internal/upstream/fast_path.go` |

### 段 5 · 响应决策(怎么翻回客户端)

| # | 决策点 | 维度 | 现状 | 关键文件 |
|---|---|---|---|---|
| 24 | vendor response → StandardResponse | 每 vendor 一个 ParseResponse | 🔴 Go | adapter 内 |
| 25 | StandardResponse → 客户端协议 | FormatterRegistry by ResponseContract | 🟡 注册表;实现 Go | `internal/response/formatter_*.go` |
| 26 | usage extract + token source 分类 | provider / estimated_tokenizer / estimated | 🔴 Go | `internal/response/usage_extractor.go` |
| 27 | disclosure filter | runtime policy / platform 默认 | 🟡 policy 数据,逻辑 Go | `internal/response/disclosure_*.go` |
| 28 | error normalize + classify | per-vendor + class → http status | 🟡 | `internal/response/normalize_*.go` |

### 段 6 · 收尾决策

| # | 决策点 | 维度 | 现状 | 关键文件 |
|---|---|---|---|---|
| 29 | fallback/degrade 收尾策略 | success / partial / disconnect / exhausted | 🟡 规则 Go;策略数据化空间待评估 | `internal/dispatch/` |
| 30 | event emit + sink 选择 | usage / request / ops / rawbody → log / kafka / outbox | 🟡 wire 期定;采样率数据 | `internal/observe/emitter.go` |
| 31 | session affinity 写入(Responses) | response_id → (provider, key, binding) + TTL | 🟢 | `internal/dispatch/dispatch.go:903` |
| 32 | session affinity 读取/约束(Responses) | previous_response_id → provider/key/binding constraint | 🟡 目标态需前置到 attempt filter | `internal/dispatch/` |
| 33 | RequestShapePolicy / FeatureAdmission | max_tokens / stream / tools / reasoning / body size | 🟡 目标态策略化 | decoder / translator / gate |

---

## 5. 数据-代码 二分总览

| 状态 | 计数 | 含义 |
|---|---|---|
| 🟢 已数据驱动 | ~8 个 | runtime 数据更新后生效,与发版解耦 |
| 🟡 半驱动 | ~13 个 | 算法 / 顺序是代码,**注册表 key + 参数**是数据 |
| 🔴 代码硬编码 | ~10 个 | 改要发版 |

binding-based-routing 设计动了其中约 6 个(#1、#2、#16、#20、#21、#22),**覆盖度 26%**。还有大量 🟡 / 🔴 决策点未被设计触及。

---

## 6. "model / provider / key / protocol 任意组合"对决策点意味着什么

要做到 "**model、provider、key、protocol 可组合**",不需要把每个决策点都接业务维度,而是要先在网关内形成一层 route intent / runtime class / request hint 的合并结果,再把结果喂给各执行点:

```text
合并顺序(从不可放宽到偏好):
  baseline_security_policy     → revoked / ip_blocked / tenant_disabled / capability impossible
  privileged_debug_override    → 内部 admindebug,必须审计,不能绕过 security/isolation/capability deny
  key policy                   → 当前 key 的 allowed_models / resource class / policy
  tenant/workspace policy      → 租户/空间专属策略
  tier/plan/runtime_class      → premium / standard / economy / compliance
  model route                  → logical model 的候选 provider、权重、fallback
  platform default             → 平台兜底策略
  customer request hint        → 本次请求显式偏好,如 provider_hint / quality_mode;只能 prefer,不能扩大 allow
```

这不是简单“最细覆盖最宽”的 override pyramid,而是 **安全基线 + 权限收窄 + 偏好排序** 三段式合并:

```text
        baseline security / isolation deny (不可覆盖)
             ↓
        key / tenant / tier / runtime_class entitlement (逐层收窄)
             ↓
        route/platform defaults (候选来源)
             ↓
        customer request hint (只做 preference)
```

现状里 `RoutePolicyResolver` 已经有类似合并(`request header / model / platform / default_deny`),其它决策点大多还没有统一的 overlay 结果可用。

注意:本节定义的是 **policy overlay 合并优先级**;Binding 文档 §7.2 定义的是 **同一个 provider 内 binding 候选排序**。二者不是同一层级:overlay 先产出 allow/deny/prefer,BindingResolver 再消费这些信号并按 binding priority/model/protocol/capability specificity 排序。

例如:
- 决策点 #12 RoutingStrategy 现在主要是 model-level / platform-level,没有统一 request/key/runtime-class overlay
- 决策点 #15 KeyStrategy 现在主要是 pool-level,没有统一 request/key/runtime-class overlay
- 决策点 #18 GateChain 阈值现在主要由 provider/key/platform policy 驱动,没有统一 runtime-class overlay

---

## 7. RoutingPolicyOverlay:不同用户类型的组合控制

要支持“试用账号、不同等级用户、某把 client key、某个租户能用哪些模型/provider/key/协议”,不要把这些规则塞进 ModelRoute、ProviderInfo 或 Binding。应增加一层统一的 `RoutingPolicyOverlay` / `ExecutionPolicy`,在请求期根据 `scope_attrs` 与请求事实生成一个合并后的 `RouteIntent`。

### 7.1 Policy 输入

Policy match 的输入来自稳定 runtime snapshot,不查业务库:

| 输入 | 来源 | 示例 |
|---|---|---|
| 请求事实 | Ingress/decoder | `inbound_protocol=openai`, `capability=chat`, `logical_model=gpt-4o-mini` |
| 身份属性 | `KeyMeta.scope_attrs` | `tenant_id`, `tier`, `plan`, `workspace_id` |
| client key 权限 | `KeyMeta` | `allowed_models`, `enforce_model_whitelist`, policy refs |
| 模型路由 | `ModelRoute` | provider candidates、priority、weight、fallback |
| provider/key 状态 | Runtime snapshot | health、cooling、quota、CB、gate |
| 平台默认 | Platform config | 默认 fallback、默认 routing/key strategy |

### 7.2 Policy 输出

Policy 不直接发请求,只输出各决策点可消费的 intent:

```json
{
  "allowed_models": ["gpt-4o-mini", "deepseek-chat"],
  "denied_models": ["gpt-5.5", "claude-opus-4-7"],
  "allowed_providers": ["openrouter-lowcost", "deepseek-official"],
  "denied_providers": ["openai-official", "anthropic-official"],
  "preferred_providers": ["deepseek-official"],
  "allowed_outbound_protocols": ["openai", "glm"],
  "denied_outbound_protocols": ["anthropic"],
  "preferred_bindings": ["openai-compatible"],
  "preferred_outbound_protocols": ["glm"],
  "allowed_key_tags": ["trial", "shared"],
  "denied_key_tags": ["enterprise", "dedicated"],
  "allowed_binding_tags": ["cheap-compatible"],
  "denied_binding_tags": ["native-premium"],
  "allowed_resource_classes": ["economy", "shared"],
  "key_filter": {
    "required_scope_attrs": {},
    "allowed_key_classes": ["shared", "trial"],
    "fallback_to_platform_keys": false
  },
  "provider_strategy": "weight",
  "key_strategy": "weight",
  "max_fallback_depth": 1
}
```

这些输出分别喂给:

| 输出 | 消费点 |
|---|---|
| `allowed_models/denied_models` | model admission |
| `allowed_providers/denied_providers/preferred_providers` | route expansion / attempt ranking |
| `allowed_outbound_protocols/denied_outbound_protocols/allowed_binding_tags/denied_binding_tags` | binding pre-resolve / attempt filtering |
| `allowed_key_tags/denied_key_tags/key_filter` | key candidate filtering, owner/scope isolation, BYOK fallback policy |
| `provider_strategy/key_strategy` | attempt selector / key selector |
| `max_fallback_depth` | fallback/degrade executor |

### 7.2.1 Overlay 对 BindingResolver 的消费语义

`RoutingPolicyOverlay` 影响 binding 选择时必须遵循同一接缝,避免 Pipeline 与 Binding 文档各说各话:

| Overlay 输出 | BindingResolver 生效位置 | 规则 |
|---|---|---|
| `denied_outbound_protocols` | candidates append 前 | deny 优先,命中即剔除 binding |
| `allowed_outbound_protocols` | candidates append 前 | 非空时只保留 allowlist 内 outbound protocol |
| `preferred_bindings` | candidates sort 阶段 | 只加排序偏好,不能绕过 capability/deny 校验 |
| `preferred_outbound_protocols` | candidates sort 阶段 | 只影响排序,不能制造 binding |
| `allowed_binding_tags/denied_binding_tags` | candidates append 前 | 用于表达 native/premium/cheap-compatible 等资源类别,比单纯 outbound_protocol 更精确 |
| request-level binding override | BindingResolver 入口 hint | 必须先通过 accepts/capability/policy/translation 校验;无效则 `binding_override_invalid` |
| `default_binding` | candidates 为空后的显式默认 | 必须完整通过同一套 overlay allow/deny/capability/translation 校验,不能作为 policy bypass |

因此目标态 provider selection 实际选择的是 `AttemptCandidate(provider + resolved_binding)`,而不是裸 provider。Binding 文档 §7.2 是协议子设计的权威算法;本文只定义 policy overlay 如何把 allow/deny/prefer 信号传进去。

### 7.3 Policy 示例

试用账号:

```json
{
  "id": "trial-lowcost",
  "priority": 100,
  "match": {
    "scope_attrs.tier": "trial"
  },
  "actions": {
    "allowed_models": ["gpt-4o-mini", "deepseek-chat", "glm-4.7"],
    "denied_models": ["gpt-5.5", "claude-opus-4-7"],
    "denied_providers": ["openai-official", "anthropic-official"],
    "preferred_providers": ["deepseek-official", "openrouter-lowcost"],
    "allowed_key_tags": ["trial", "shared"],
    "denied_key_tags": ["enterprise", "dedicated"],
    "allowed_outbound_protocols": ["openai", "glm"],
    "max_fallback_depth": 1
  }
}
```

企业账号:

```json
{
  "id": "enterprise-premium",
  "priority": 100,
  "match": {
    "scope_attrs.tier": "enterprise"
  },
  "actions": {
    "preferred_providers": ["openai-official", "azure-eastus", "anthropic-official"],
    "allowed_key_tags": ["enterprise", "dedicated"],
    "provider_strategy": "latency",
    "key_strategy": "priority",
    "max_fallback_depth": 3
  }
}
```

### 7.4 合并规则与安全边界

必须先定义清楚合并规则,否则配置能力会变成排障灾难。建议唯一层级模型如下:

```text
baseline_security_policy
> privileged_debug_override
> key-specific policy
> tenant/workspace policy
> tier/plan/runtime_class policy
> model route policy
> platform default
> customer_request_hint as preference only
```

`runtime_class` 可以是 control-plane 根据 tier/plan/合同/SLA 编译出的网关内部分类,不要在多个章节里使用不同排序。

集合字段合并 operator:

| action 类型 | merge 规则 |
|---|---|
| `deny_*` | union;默认不可被放宽 |
| `allow_*` | intersection;越具体 scope 只能收窄,不能扩大 |
| `prefer_*` | stable ordered merge + dedupe;高优先级 scope 前置 |
| `strategy` | nearest/highest-priority wins;未知 strategy 编译期失败 |
| `limits` | safest wins,例如 `max_fallback_depth` 取更小值,除非显式 admin override |
| `constraints[]` | 条件动作,用于表达 provider-key-binding 的组合约束 |

普通 `customer_request_hint` 只能参与 prefer,不能扩大 allow scope,不能覆盖 deny,不能指定 key_id。内部 `privileged_debug_override` 必须满足 admindebug/internal auth,必须审计,仍不能绕过 security/isolation/capability deny。

Deny reason 分级:

| deny class | 示例 | 是否可 override |
|---|---|---|
| `security_deny` | key revoked、ip blocked、tenant disabled、model not licensed | never override |
| `isolation_deny` | tenant/workspace/user mismatch、BYOK owner mismatch | never override |
| `capability_deny` | binding/protocol/translation 不支持 | never override |
| `health_deny` | provider down、key cooling、CB open | debug_override_only,禁止普通客户流量 |
| `entitlement_deny` | trial 不允许 premium provider/model | admin_override_only |
| `cost_policy_deny` | budget/cost class 限制 | policy_override_allowed |

Provider/Binding/Key 候选不允许被 overlay “凭空制造”:

```text
final_provider_candidates = ModelRoute.providers
  ∩ allowed_providers(if non-empty)
  - denied_providers
  - unhealthy/unavailable providers
```

`preferred_providers/preferred_bindings/preferred_key_tags` 只能重排已存在候选,不能新增 ModelRoute 中没有的 provider、ProviderInfo 中没有的 binding、KeyPool 中没有的 key。

为避免平铺 allowlist 产生假组合,policy 需要支持 constraint scope:

```json
{
  "constraints": [
    {
      "when": {"provider": "openai-official"},
      "allow_key_classes": ["dedicated", "premium"],
      "prefer_binding_tags": ["native"]
    },
    {
      "when": {"provider": "openai-prod", "scope_attrs.tenant_id": "tenant_a"},
      "key_filter": {"required_scope_attrs": {"tenant_id": "tenant_a"}}
    }
  ]
}
```

所有最终决策必须可解释:输出命中的 policy ids、merge operator、过滤掉的 provider/key/binding 及原因。

### 7.5 必须配套 dry-run 与解释能力

上线可组合路由前,必须提供 dry-run/debug 输出。给定一次请求上下文,应能回答:

```text
为什么这个 model 被允许/拒绝?
哪些 provider 进入候选,哪些被 policy/health/binding 过滤?
哪个 binding 被命中,为什么其它 binding 没命中?
哪些 upstream key 进入候选,哪些被 whitelist/tag/quota/cooling 过滤?
最终 attempt/provider/key/protocol 是什么?
```

建议每次请求内部保留 `DecisionTrace`,至少在 debug/admindebug/日志采样中可见。
最低 DecisionTrace schema:

```json
{
  "request": {
    "inbound_protocol": "openai",
    "capability": "chat",
    "request_contract": "chat_completions",
    "requested_model": "gpt-4.1",
    "logical_model": "gpt-4.1"
  },
  "policy": {
    "matched_policy_ids": [],
    "merge_order": [],
    "final_overlay_hash": "...",
    "override_source": "none|customer_hint|debug",
    "override_result": "none|applied|denied"
  },
  "selected": {
    "provider": "openai-prod",
    "binding": "native-openai",
    "outbound_protocol": "openai",
    "key_id_hash": "...",
    "upstream_model": "gpt-4.1"
  },
  "reject_summary": {
    "provider": {"policy_denied": 1, "binding_not_available": 1},
    "binding": {"capability_not_supported": 1},
    "key": {"scope_mismatch": 2, "quota_exhausted": 1}
  },
  "revisions": {
    "config_snapshot_id": "...",
    "provider_revision": "...",
    "route_revision": "...",
    "keypool_revision": "...",
    "policy_revision": "..."
  }
}
```

Full trace 只能 admindebug/internal/低比例采样启用;`key_id` 必须 hash/tokenize;raw upstream key、Authorization、X-API-Key、transformed_key 永不进入 trace/log/error。customer-visible error 只暴露粗粒度原因,不暴露内部 provider/key/policy 细节。


## 8. 灵活度评估 · "最大组合场景"

如果 31 个决策点都做到 4 层 override,且每个点平均 3-5 个可选值:**纯理论 N 个点 × M 平均可选值 → M^N 组合**。

这种数字**没意义**,会失控。**实际有意义的灵活度**应当看:

1. **正交决策点数量**(用户能调的钮多少个)
2. **每个钮的可见维度**(能否按 request / key / model / runtime class override)
3. **维度之间是否真正独立**(否则组合空间是假的)

**判断**:**当前最有价值的扩展不是 31 个全做,而是把 7 个高价值点先升级到 4 层 override**。

---

## 9. 7 个高价值升级点

| 决策点 | 升 4 层 override 之后能做的事 |
|---|---|
| **#10 候选 provider 排序** | premium runtime class 优先原厂 provider,economy class 优先低成本 provider |
| **#12 RoutingStrategy 选择** | premium class 走 latency-aware,economy class 走 cheapest-cost |
| **#15 KeyStrategy 选择** | premium class 用高优先级 key pool,economy class 用 round-robin 低成本 key pool |
| **#16 binding 选择** | premium class 走原生协议(全功能),economy class 走兼容降级 |
| **#18 GateChain 阈值** | runtime class / key policy 决定 RPM/TPM/concurrency 上限 |
| **#19 CB / probe 资源分配** | premium class 优先抢 half-open probe(稀缺资源) |
| **#29 settlement / degrade 触发** | runtime class 决定何时降级到低成本 model |

升级这 7 个后,大部分“model / provider / key / protocol 可组合”的网关能力诉求可以被覆盖。

---

## 10. 与 binding-based-routing 设计的关系

binding 设计的 5 张表(InboundRegistry / BindingRegistry / ProtocolRegistry / TranslationMatrix / AuthSchemes)解决的是 #1、#2、#16、#20、#21、#22 这 6 个点 —— 主要是"**入口协议 / 上游协议 / 翻译矩阵**"这一类**结构性数据化**。

但 binding 设计**没有触及**这些网关调度维度问题:

- "key X 只能用 model A+B" → #10 / #14 维度,binding 设计不动
- "runtime class 优先级抢 provider" → #10 / #12 / #18 / #19 维度,binding 设计不动
- "runtime class 决定不同 RoutingStrategy" → #12 维度,binding 设计不动
- "请求需要降级到低成本 model" → #29 维度,binding 设计不动

**binding 设计是基础,但不够**。本文档的 7 个高价值升级点应当形成一份独立的网关内设计:**routing-policy-overlay**。该 overlay 先解析 request/key/model/runtime-class/platform 约束,再把结果喂给 routing、key selection、BindingResolver、provider gate 等具体执行点。

---

## 11. 共同盲点与后续接缝

以下能力不应塞进当前 binding v1,但需要在后续子设计里明确接缝:

| 能力 | 建议归属 | 接缝要求 |
|---|---|---|
| 请求级 binding override | Pipeline overlay + Binding §7.2 | 非首期必做;如支持只能作为 hint,必须经过 policy/capability 校验 |
| cost/latency 感知选择 | AttemptSelector 优先;Binding sort 仅处理同 provider 多 binding 同时命中 | 成本/延迟默认影响 attempt/provider 排序,不要过早塞进 binding |
| graceful drainage | hot-path snapshot + dispatch | provider/binding 更新后在飞请求继续使用旧 snapshot,新请求用新 snapshot |
| 多 region | provider/channel 编译优先 | region 默认是 provider/channel 维度,不默认扩 binding 字段;只有同 provider 同 endpoint 必须带 region 参数时再评估 binding attrs |
| BYOK / tenant 自带 key | KeyPool/KeyPolicyOverlay | 本质是 tenant scope 下的 upstream key,不是 per-tenant binding;前提是 KeyPoolEntry 增加 `scope_attrs` / tenant scope / tags 等等价机制,当前 PoolKey 结构无此字段;只有 BYOK 自带 endpoint/protocol 时才编译出专属 provider/binding |


## 12. 性能与热路径约束

能力拆分和策略组合会增加请求期决策步骤,但不能把复杂度转嫁到热路径。核心原则:

```text
配置可以复杂,请求期必须简单。
```

所有复杂配置都应在 config load / RuntimeSnapshot 构建阶段预编译;请求期只做当前 snapshot 上的 map lookup、小集合 filter/rank 和 selector 状态读取。本文中的 `RuntimeSnapshot` / `CompiledPolicy*` 是目标设计结构,与 `docs/2026-05-27-hot-path-data-lifecycle-and-snapshot-design.md` 的快照方向对齐;当前代码未必已有同名类型。

### 12.1 禁止的热路径行为

以下行为不得出现在请求热路径:

- 查业务 DB:tenant/org/user/plan/channel 等业务表。
- 拉 Redis 慢变配置:provider/routes/keypool/policy/protocol/binding 必须来自内存 snapshot。auth/balance/quota/idempotency/CB 等快变 runtime state 如需 Redis,必须另按 `RuntimeStateView` 定义 timeout、fail-open/fail-closed 与 local cache 策略。
- JSON parse policy 或动态解析配置。
- 遍历全量 policy/provider/key。
- 执行任意 DSL 表达式或脚本。
- 默认生成 full decision trace。
- 把 `tenant_id/user_id/key_id` 等高基数字段打进 Prometheus labels。

### 12.2 RuntimeSnapshot 预编译索引

建议 snapshot 至少包含这些已编译索引:

```go
type RuntimeSnapshot struct {
    ModelCatalog      *CompiledModelCatalog
    Routes            *CompiledRouteIndex
    Providers         *CompiledProviderIndex
    KeyPools          *CompiledKeyPoolIndex
    Policies          *CompiledPolicyIndex
    ProtocolRegistry  *CompiledProtocolRegistry
    TranslationMatrix *CompiledTranslationMatrix
}
```

请求开始时只取一次 snapshot:

```text
snap := RuntimeSnapshot.Load()
```

单个请求内 provider、binding、keypool、policy、protocol metadata 必须来自同一个 snapshot,避免出现 “new binding + old keypool / new policy + old route” 的组合。

快变状态不要塞进慢变 RuntimeSnapshot。AttemptSelector 可以读取一个只读 `RuntimeStateView`(health/quota/CB/gate/idempotency 等),允许 eventual consistency,但不得阻塞拉配置;必须有 timeout 和默认行为。

### 12.3 Policy 预编译

原始 policy JSON 不应在请求期解释。加载期应转成:

```go
type CompiledPolicy struct {
    ID       string
    Priority int

    Matchers []AttrMatcher

    AllowedModels      StringSet
    DeniedModels       StringSet
    AllowedProviders   StringSet
    DeniedProviders    StringSet
    PreferredProviders []WeightedProvider
    AllowedKeyTags     StringSet
    DeniedKeyTags      StringSet
    AllowedProtocols   StringSet
    DeniedProtocols    StringSet

    MaxFallbackDepth *int
}
```

同时按常用 scope 建索引:

```go
type CompiledPolicyIndex struct {
    Global  []*CompiledPolicy
    ByKeyID map[string][]*CompiledPolicy
    ByAttr  map[string][]*CompiledPolicy // e.g. "tier=trial", "tenant_id=tenant_a"
}
```

请求期根据 `KeyMeta.scope_attrs` 只取命中的 policy:

```text
candidate_policies = Global
  + ByKeyID[key_id]
  + ByAttr["tier=trial"]
  + ByAttr["tenant_id=tenant_a"]
```

复杂度应从 `O(total_policies)` 降到 `O(matched_policies)`。

预编译要求:

- snapshot 构建期给 policy 分配 compact int ID。
- 请求期用 bitset / generation marker 去重,避免同一 policy 被 Global、ByKeyID、ByAttr 重复命中。
- `matched_policies` 必须有上限,超限视为配置编译错误或降级为 readiness failure。
- policy merge 使用 §7.4 的 deterministic operator,不得请求期解释任意 DSL。

### 12.4 Binding / KeyPool 预编译

BindingResolver 不应每次遍历 provider 的全部 bindings。加载期构建:

```text
binding_index[provider_id][inbound_protocol][capability] -> []ResolvedBinding
binding_index[provider_id][inbound_protocol][capability][model] -> []ResolvedBinding
```

KeyPool 也应按常用过滤维度建索引:

```go
type CompiledKeyPool struct {
    ProviderID  string
    ActiveKeys  []*CompiledKey
    ByModel     map[string][]*CompiledKey
    ByTag       map[string][]*CompiledKey
    ByScopeAttr map[string][]*CompiledKey // e.g. "tenant_id=tenant_a"
    ByKeyClass  map[string][]*CompiledKey // shared/byok/dedicated/premium
    ByStatus    map[string][]*CompiledKey
}
```

Key 过滤顺序建议:

```text
owner/scope isolation -> entitlement/key_class/tag -> model whitelist -> runtime state(quota/cooling/CB) -> strategy ranking
```

当 keypool 较小时可以先线性过滤;但必须有候选数量指标。一旦发现单 provider key 数量上升,应从最小候选集合开始做 `ByModel/ByTag/ByScopeAttr/ByKeyClass/ActiveKeys` 交集或 selector cache。

### 12.5 复杂度目标

在典型规模下:

```text
matched policies:       3-10
route provider count:   3-20
bindings per provider:  1-5
selected provider keys: 1-50
```

请求期复杂度应接近:

```text
policy merge:     O(matched_policies)
provider filter:  O(route_providers)
binding resolve:  O(route_providers) with O(1) lookup each
attempt ranking:  O(route_providers log route_providers) or pre-sorted small set
key filter:       O(selected_provider_keys)
key select:       O(K) or selector-cache O(1)/O(logK)
```

建议验收目标:

```text
route decision P50 < 0.5ms
route decision P95 < 2ms
route decision P99 < 5ms
hot path DB/Redis config fetch = 0
hot path JSON policy parse = 0
```

### 12.6 DecisionTrace 与观测开销

可解释性必须有,但不能默认全量展开。建议三档:

| 档位 | 内容 | 触发方式 |
|---|---|---|
| summary | selected provider/key/binding/protocol、policy ids、fallback reason | 默认 |
| compact reject | 主要 reject reason 计数与 top-N | 错误请求 / 采样 |
| full trace | 每个 provider/key/binding 被过滤原因 | debug header / admindebug / 低比例采样 |

默认 UsageEvent / RequestEvent 只带 summary。Full trace 不应进入 Prometheus,只进 debug log / raw diagnostic / sampled event。

Prometheus labels 只允许低基数字段,例如:

```text
reason, capability, inbound_protocol, outbound_protocol, provider(optional), strategy
```

高基数字段放事件流或日志,不要做 metrics label:

```text
tenant_id, user_id, key_id, request_id, policy_id(数量多时), raw model id(数量多时)
```

### 12.7 分阶段性能策略

Phase A:小集合线性过滤,先拿真实规模数据。

- route providers 线性 filter/rank。
- selected provider keypool 线性 filter/select。
- policy 按 attr/key 粗索引。
- 增加候选数量与耗时指标。

Phase B:索引优化。

- policy attr index 完整化。
- key by model/tag/status index。
- binding protocol/capability/model index。
- provider/key selector cache。

Phase C:高 QPS selector 状态化。

- weighted selector alias table / cumulative weights。
- latency score cache。
- least-busy counter。
- 避免全局锁,selector state 必须并发安全。

### 12.8 必备性能指标

上线 routing-policy-overlay / attempt selection 前,至少补这些指标:

```text
gateway_decision_duration_ms{stage}
gateway_route_candidate_count
gateway_attempt_candidate_count
gateway_policy_matched_count
gateway_provider_reject_total{reason}
gateway_binding_reject_total{reason}
gateway_key_candidate_count
gateway_key_reject_total{reason}
gateway_decision_trace_full_total{trigger}
gateway_decision_alloc_bytes
gateway_decision_alloc_objects
gateway_snapshot_build_duration_ms
gateway_snapshot_size_bytes
gateway_snapshot_swap_total{result}
gateway_policy_dedup_count
gateway_candidate_truncated_total{stage}
gateway_policy_decision_total{result,reason}
gateway_model_admission_total{result,reason}
gateway_override_total{source,result,reason}
gateway_fallback_total{from_stage,to_stage,reason}
gateway_byok_selection_total{result,reason}
gateway_responses_mode_total{mode,result,reason}
```

这些指标用于确认“可组合能力”没有把请求期变成全量扫描。

## 13. 场景推演:用真实组合验证设计是否成立

本节用场景推演反向验证前文拆分是否足够。每个场景都按同一口径检查:

- **触发条件**:什么请求、什么身份、什么模型、什么运行时状态会触发。
- **配置/数据驱动选择**:哪些数据源参与决策,每一层输出什么。
- **预期行为**:请求应被路由、降级、拒绝还是回滚。
- **成功标准**:如何证明行为正确,包括事件、指标、错误码和 E2E。

推演结论:

- 当前文档的正交拆分能覆盖 model -> provider、model -> key、model -> protocol、tier/key -> allow/deny/prefer 这几类核心诉求。
- 仍需补一个独立的 **routing-policy-overlay 子设计**。本文已定义输入/输出和消费点,但还没定义 policy 存储 schema、编译索引、冲突检测和 API。
- 仍需补 **KeyPoolEntry scope_attrs/tags** 或等价字段。否则 BYOK、tenant 专属 key、试用/企业分池只能通过拆 provider 绕开,不够干净。
- 业务 `Channel` 不应进入 gateway 热路径,但 publisher/admin sync 必须有明确 compiler 规则,把 channel 编译成 provider/key/route/binding。
- 每个场景必须产出 `DecisionTrace`。没有 trace,组合能力无法验收,也无法解释“为什么 trial 用户没走稀缺 provider”。

### 13.1 场景 A:model 精确选择 provider

| 项 | 内容 |
|---|---|
| 触发条件 | 请求 `model=glm-4.7`,普通付费用户,OpenAI Chat Completions 入口 |
| 数据输入 | Model alias、ModelRoute.providers、ProviderInfo.status、Provider health |
| 决策路径 | Inbound -> Model normalize -> Route 展开 provider candidates -> BindingResolver 过滤协议不匹配 provider -> AttemptSelector 按 priority/weight/health 选 attempt |
| 预期行为 | 只在 `glm-4.7` 的候选 provider 中选择;不会因为同供应商有别的模型可用而串模型 |
| 成功标准 | DecisionTrace 展示 requested_model/logical_model/upstream_model/provider_candidates/rejected_providers/selected_provider;E2E 断言最终 upstream model 正确 |

最小配置:

```json
{
  "routes": {
    "glm-4.7": {
      "providers": [
        {"provider_id": "zhipu-prod", "upstream_model": "glm-4.7", "priority": 100, "weight": 80},
        {"provider_id": "zhipu-backup", "upstream_model": "glm-4.7", "priority": 80, "weight": 20}
      ]
    }
  }
}
```

设计判断:成立。该场景主要由 ModelRoute/AttemptSelector 支撑,binding 只做 provider acceptance 过滤。

### 13.2 场景 B:同 model 在同 provider 下按 model 选择不同协议

| 项 | 内容 |
|---|---|
| 触发条件 | 同一个 `zhipu-prod` provider 下,`glm-4.7` 走 GLM 协议,`claude-haiku-clone` 接受 Anthropic 入口并 bridge 到 GLM/OpenAI-wire 上游 |
| 数据输入 | ProviderInfo.protocol_bindings[].accepts[].models、outbound_protocol、bridge、priority |
| 决策路径 | Route 展开到同一 provider -> BindingResolver(provider,inbound,capability,request_contract,logical_model,request_features,policy_overlay) -> model-specific binding 优先于 wildcard binding |
| 预期行为 | `glm-4.7` 命中 `openai-to-glm`;`claude-haiku-clone` 命中带 `anthropic_to_openai_chat` bridge 的 `anthropic-clone-models`;不会只按 provider 固定一个 outbound protocol |
| 成功标准 | BindingResolver 单测覆盖 model-specific > wildcard;DecisionTrace 展示 selected_binding 与 reject reason;缺少 model binding 时本地 `binding_not_available` |

最小配置:

```json
{
  "provider_id": "zhipu-prod",
  "bindings": [
    {
      "name": "openai-to-glm",
      "accepts": [{"protocol": "openai", "capabilities": ["chat"], "models": ["glm-4.7"]}],
      "outbound_protocol": "glm",
      "path_prefix": "/api/paas/v4",
      "auth_scheme": "jwt-or-bearer",
      "priority": 100
    },
    {
      "name": "anthropic-clone-models",
      "accepts": [{"protocol": "anthropic", "capabilities": ["chat"], "models": ["claude-haiku-clone"]}],
      "outbound_protocol": "glm",
      "bridge": "anthropic_to_openai_chat",
      "path_prefix": "/api/paas/v4",
      "auth_scheme": "jwt-or-bearer",
      "priority": 100
    }
  ]
}
```

设计判断:成立,前提是 binding 文档的 `logical_model` 参数落地。若不落地,只能拆 provider_id 绕开。

### 13.3 场景 C:model 精确选择 key

| 项 | 内容 |
|---|---|
| 触发条件 | `model=gpt-4.1`,provider 已选 `openai-prod`,但只有部分 key 可服务该模型 |
| 数据输入 | KeyPoolEntry.allowed_models、enforce_model_whitelist、key status、key strategy |
| 决策路径 | Attempt selected -> KeyPool.GetKeys(provider,model) -> whitelist 过滤 -> KeySelector 按 priority/weight/round-robin 选 key |
| 预期行为 | 不在 ProviderInfo 里写死 key;同 provider 多 key 可按模型白名单、健康、额度独立选择 |
| 成功标准 | key whitelist 单测;无可用 key 时返回 `key_unavailable` 而不是换错模型;DecisionTrace 展示 key_candidates/rejected_keys/reason |

设计判断:当前能力基本成立。但如果要按 tenant/tier 精确隔离 key,需要给 KeyPoolEntry 增加 `scope_attrs/tags/key_class` 或等价字段。

### 13.4 场景 D:trial 用户只能用便宜模型/便宜 provider/兼容协议

| 项 | 内容 |
|---|---|
| 触发条件 | `scope_attrs.tier=trial`,请求高成本模型或稀缺 provider |
| 数据输入 | KeyMeta.scope_attrs、RoutingPolicyOverlay.allowed_models/denied_providers/preferred_providers/allowed_outbound_protocols/max_fallback_depth |
| 决策路径 | Auth 读 KeyMeta -> PolicyResolver 合并 key/tenant/tier/platform policy -> RouteFilter 过滤模型/provider -> BindingResolver 过滤协议 -> AttemptSelector 排序 |
| 预期行为 | trial 账号请求不在 allowlist 的模型直接拒绝或降级;允许模型优先走 economy provider;不允许 Anthropic native 稀缺协议时会过滤相关 binding |
| 成功标准 | policy dry-run 能解释命中的 tier policy;403/429/route_not_available 错误能区分模型禁用、provider 禁用、protocol 禁用;trace 带 policy_ids |

示例 overlay:

```json
{
  "match": {"tier": "trial"},
  "output": {
    "allowed_models": ["gpt-4.1-mini", "glm-4.7-air"],
    "denied_providers": ["anthropic-direct"],
    "preferred_providers": ["zhipu-economy", "openrouter-economy"],
    "allowed_outbound_protocols": ["openai", "glm"],
    "max_fallback_depth": 1
  }
}
```

设计判断:概念成立,但还缺 routing-policy-overlay 的实际 schema/编译器/冲突检测。不能把这些规则塞到 binding 或 provider 里。

### 13.5 场景 E:enterprise 用户优先使用稀缺 provider 和高优 key

| 项 | 内容 |
|---|---|
| 触发条件 | `scope_attrs.tier=enterprise`,请求 Claude / GPT 高等级模型 |
| 数据输入 | RoutingPolicyOverlay.preferred_providers/preferred_bindings、KeyPoolEntry.key_class/tags、Gate limits、Health/CB |
| 决策路径 | PolicyOverlay 提升稀缺 provider/原生 binding 排序 -> GateChain 按 enterprise 阈值放行 -> KeySelector 只选 `key_class=premium` 或高 priority key |
| 预期行为 | enterprise 在 provider/key 都健康时优先使用原厂或低延迟 provider;稀缺资源不足时按明确 fallback 策略降级,不影响 trial/free 池 |
| 成功标准 | load test 中 enterprise 与 trial 的 key/provider 分布符合策略;CB half-open probe 优先级可观测;没有跨 tier 抢占 key |

设计判断:provider/binding preference 成立;key_class 与稀缺资源 probe 优先级还需要子设计补字段和算法。

### 13.6 场景 F:tenant 专属 BYOK

| 项 | 内容 |
|---|---|
| 触发条件 | `tenant_id=tenant_a` 配了自带 OpenAI key,请求 `gpt-4.1` |
| 数据输入 | KeyPoolEntry.scope_attrs/tags、allowed_models、provider binding、tenant policy |
| 决策路径 | PolicyOverlay 识别 tenant_a -> provider candidates 保持或限定 -> KeySelector 优先/只允许匹配 `scope_attrs.tenant_id=tenant_a` 的 key |
| 预期行为 | BYOK 只是 tenant scope 下的 upstream key;只有 BYOK 自带 endpoint/protocol 时才编译成专属 provider/binding |
| 成功标准 | tenant_a 请求永远不会拿到平台共享 key;非 tenant_a 请求不会拿到 BYOK key;usage/event 能归因 byok=true/key_owner=tenant |

最小 key 数据:

```json
{
  "provider_id": "openai-prod",
  "key_id": "tenant_a_openai_key_1",
  "key_owner": "tenant",
  "owner_scope": {"tenant_id": "tenant_a"},
  "scope_attrs": {"tenant_id": "tenant_a"},
  "key_class": "byok",
  "tags": ["byok"],
  "fallback_to_platform_keys": false,
  "allowed_models": ["gpt-4.1", "gpt-4.1-mini"],
  "priority": 1000
}
```

设计判断:边界成立,但当前 PoolKey 结构缺 `scope_attrs/tags/key_class/owner_scope/fallback_to_platform_keys`。这是实现前必须补的能力点。BYOK key 不可用时默认 fail closed,不自动 fallback 到平台共享 key;若允许 fallback,必须显式 policy + usage/disclosure/audit。

### 13.7 场景 G:业务 Channel 多 endpoint / 多账号编译

| 项 | 内容 |
|---|---|
| 触发条件 | codesphere-admin 创建两个 OpenAI 渠道:同供应商,但 baseUrl/sdkType/apiKey/modelConfigs 不同 |
| 数据输入 | Channel.provider/baseUrl/sdkType/apiKey/models/modelConfigs/priority/weight/status |
| 决策路径 | admin sync/compiler 判断 channel 是否能合并 -> 编译 ProviderInfo/KeyPoolEntry/ModelRoute -> publisher 写 gw:providers/gw:keypool/gw:routes |
| 预期行为 | baseUrl/sdkType/bindings 不同的 channel 编译成不同 provider_id;仅 key 不同的 channel 编译成同 provider 多 key |
| 成功标准 | 编译 golden test 覆盖“合并”和“拆 provider”两类;gateway trace 不出现 channel,但 event 可带 source_channel_id 便于排障 |

设计判断:gateway 不需要认 Channel。需要在 publisher/admin sync 侧补 compiler 规则,否则业务侧 channel 的差异会在 provider 聚合时丢失。

### 13.8 场景 H:请求级强制 provider/binding/key 的 debug override

| 项 | 内容 |
|---|---|
| 触发条件 | 内部调试请求带 `X-Provider` / provider_hint / binding_hint |
| 数据输入 | request hint、caller policy、debug permission、provider/binding/key availability |
| 决策路径 | hint 先转成 policy overlay 输入 -> 仍经过 allow/deny、binding capability、key whitelist、health/gate 校验 |
| 预期行为 | 授权用户可强制候选排序或指定 provider;未授权或不兼容时明确拒绝,不能绕过安全和 capability 校验 |
| 成功标准 | override_invalid/override_denied 错误可区分;trace 标记 override_source;所有 override 都有审计事件 |

设计判断:可支持,但不应第一阶段开放给普通调用方。它属于 debug/admin policy overlay,不是 BindingResolver 的直通后门。

### 13.9 场景 I:Responses native / compatible 分流

| 项 | 内容 |
|---|---|
| 触发条件 | OpenAI Responses 入口请求,可能携带 `previous_response_id/store/truncation` |
| 数据输入 | Inbound request_contract、request fields、Provider bindings、TranslationMatrix |
| 决策路径 | InboundRegistry 标记 `openai_responses + chat + responses` -> BindingResolver 找 native 或显式 `responses-compatible-*` binding -> TranslationMatrix.CanTranslate 根据 stateful request_features 过滤 incompatible attempt |
| 预期行为 | 有 stateful fields 必须走 native binding;无 stateful fields 可通过显式 compatible binding 合成 chat-completions 请求;普通 `openai` chat binding 不得被隐式当作 Responses compatible |
| 成功标准 | E2E 覆盖 native success、compatible success、stateful compatible reject;错误为 `responses_native_required` |

设计判断:成立。注意这不是 legacy fallback,必须由显式 binding + contract synthesis 表达。

### 13.10 场景 J:Anthropic count_tokens 不得打到非 Anthropic 上游

| 项 | 内容 |
|---|---|
| 触发条件 | `/v1/messages/count_tokens`,provider 候选包含 GLM/OpenAI-compatible provider |
| 数据输入 | Inbound capability=count_tokens、Provider bindings、ProtocolRegistry support |
| 决策路径 | BindingResolver 先过滤不接受 count_tokens 的 binding;若 binding 误配接受,ProtocolRegistry 再检查 outbound_protocol 是否支持 count_tokens |
| 预期行为 | 网关内拒绝 `binding_not_available` 或 `capability_not_supported`;不得出网关后等上游 404 |
| 成功标准 | 单测覆盖 binding miss 与 protocol miss 两类;E2E 断言没有 outbound request 发出;trace 包含 rejected_providers |

设计判断:成立,是 binding/capability 正交化的核心价值。

### 13.11 场景 K:key quota exhausted 后是否 fallback 到别的 key/provider

| 项 | 内容 |
|---|---|
| 触发条件 | selected provider 的某把 key 429/quota exhausted/cooling |
| 数据输入 | key health/quota、key strategy、provider health、fallback/degrade policy |
| 决策路径 | KeySelector 过滤不可用 key -> 同 provider 还有 key 则换 key -> 无 key 时按 policy 决定换 provider、降级 model 或拒绝 |
| 预期行为 | key 级故障不等于 provider 故障;但若 provider 全部 key 不可用,attempt 失败后可进入 next attempt/fallback |
| 成功标准 | trace 区分 `key_unavailable` 与 `provider_unavailable`;重试不重复使用 cooling key;fallback depth 不超过 policy |

设计判断:当前拆分正确,但 fallback/degrade executor 还需要单独设计“同 provider 换 key”和“换 provider/换 model”的顺序。

### 13.12 场景 L:bindings-only 一次性 cutover 质量验证

| 项 | 内容 |
|---|---|
| 触发条件 | 准备从 `api_types[]` runtime 输入切到 `protocol_bindings[]` 必填 |
| 数据输入 | old provider snapshot、offline compiler、new bindings-only snapshot、gateway validator、staging traffic |
| 决策路径 | Phase A shadow compare -> Phase B offline compile -> Phase C staging shadow -> Phase D freeze + write snapshot + strict gate |
| 预期行为 | 生产 cutover 后 planner 完全忽略 `api_types[]`;所有 provider binding miss 都是明确配置错误,不是 silent fallback |
| 成功标准 | old/new decision diff 归零或签字;全量 active route provider 可 resolve binding;E2E 全过;回滚 snapshot 在 staging 验证过 |

设计判断:有条件成立。质量保证不靠“灰度慢慢看”,而靠 Binding §16 的硬门禁:ProviderInfo v2 strict schema、原子 snapshot/epoch 切换、全量 replay + coverage audit、验证过的数据/镜像回滚矩阵。缺任一项都不能进入生产 cutover。

### 13.13 推演后的必补设计项

| 必补项 | 来源场景 | 目标 phase | 不补的后果 |
|---|---|---|---|
| RoutingPolicyOverlay schema/编译器/冲突检测 | D/E/H/K | Overlay v0 | tier/key/tenant 只能写死在代码或散落在 provider/key 字段 |
| KeyPoolEntry `scope_attrs/tags/key_class` | C/E/F | Compat Code / Overlay v0 | BYOK、tenant 专属 key、premium key pool 无法干净表达 |
| Channel -> provider/key/route/binding compiler 规则 | G/L | Offline Compile | 业务 channel 差异在 publisher 聚合时丢失 |
| DecisionTrace 统一字段 | 全部场景 | Compat Code | 无法证明“为什么这么选”,也无法做 shadow compare |
| Fallback/degrade executor 顺序 | K | Fallback/degrade | key fallback、provider fallback、model degrade 会互相覆盖 |
| cutover validator CLI / job | L | Offline Compile / Staging Shadow | protocol-bindings-only 一次性切换缺少可重复门禁 |

### 13.14 全局错误分类

Binding 错误只是全链路错误的一类。目标态应定义统一错误表:

| code | layer | retryable | 说明 |
|---|---|---|---|
| `model_not_allowed` | policy | false | key/tenant/tier 无权使用 requested/logical model |
| `provider_denied` | policy | false | provider 被 policy deny |
| `protocol_denied` | policy/binding | false | outbound protocol 或 binding resource class 被 deny |
| `route_not_available` | route | false/true | 无 route candidate 或均被过滤 |
| `binding_not_available` | binding | false | provider 无可用 binding |
| `capability_not_supported` | binding/protocol | false | outbound protocol 不支持 capability |
| `translation_unsupported` | translation | false | request_contract/features 无法转换 |
| `responses_native_required` | translation/session | false | stateful Responses 不能走 compatible binding |
| `affinity_target_unavailable` | session | true/false | previous_response_id 绑定目标不可用 |
| `key_unavailable` | key | true | 无可用 key 或 quota/cooling |
| `key_scope_mismatch` | key/isolation | false | key owner/scope 与请求身份不匹配 |
| `override_denied` | override/security | false | 普通 hint 或无权限 debug override |
| `override_invalid` | override | false | override 指向不存在或不兼容候选 |
| `fallback_depth_exceeded` | fallback | true/false | fallback/degrade 超过 policy 上限 |
| `snapshot_validation_failed` | cutover | false | 新 snapshot 未通过 strict validation |

每个错误码还应定义 `http_status/external_message/internal_metadata/disclosure_level/metric_reason`。customer-visible message 不泄露 provider/key/policy 内部细节;debug/full trace 另受权限控制。

### 13.15 场景到测试/观测/错误码的验收矩阵

| 场景 | 单测 | E2E / replay | 必备观测 | 主要错误码 |
|---|---|---|---|---|
| A model->provider | route expansion + attempt candidate | fake upstream 断言 selected provider/upstream_model | trace requested/logical/selected_provider | `route_not_available`, `provider_not_available` |
| B model->protocol | BindingResolver model-specific/wildcard 排序 | 同 provider 不同 model 命中不同 binding | selected_binding/outbound_protocol | `binding_not_available`, `ambiguous_binding` |
| C model->key | key whitelist / model filter | 不可用 key 不被选中 | key reject summary | `key_unavailable` |
| D trial policy | policy merge allow/deny/prefer | trial 不走 premium provider/binding/key | policy_ids/final_overlay_hash | `model_not_allowed`, `provider_denied`, `protocol_denied` |
| E enterprise | preferred provider/key_class | enterprise 命中 premium key/native provider | key_class/provider_group 分布 | `resource_unavailable` |
| F BYOK | owner_scope/key_class/fallback policy | tenant_a 永不拿 tenant_b/platform key(除非显式允许) | byok/key_owner/scope_match | `key_scope_mismatch`, `byok_unavailable` |
| G Channel compile | cross-repo golden fixture | Channel -> Provider/Key/Route 三份输出校验 | source_channel_id/source_channel_ids | `compiled_topology_invalid` |
| H override | customer hint vs debug override | 普通 hint 不扩大权限;debug 有审计 | override_source/result/audit_id | `override_denied`, `override_invalid` |
| I Responses | native/compatible/stateful precondition | stateful compatible 不出网关;affinity hit 强约束 | responses_mode/affinity_hit | `responses_native_required`, `affinity_target_unavailable` |
| J count_tokens | capability/protocol miss | fake upstream outbound count = 0 | binding/protocol reject reason | `capability_not_supported` |
| K fallback | failure classification/order | cooling key 不重复选择;fallback depth 受限 | fallback stage/reason | `fallback_depth_exceeded`, `key_unavailable` |
| L cutover | compiler/validator/manifest | replay corpus + rollback snapshot smoke | cutover_validation stage/result | `snapshot_validation_failed` |

全局错误分类表应覆盖 `auth|policy|route|binding|translation|key|gate|fallback|override` 各层,并定义 `http_status/retryable/external_message/internal_metadata/disclosure_level/metric_reason`。Binding 文档的错误码只是其中一类。

## 14. 网关能力边界:哪些不追求配置化

本文只关注网关能力建设,但“能力建设”不等于把所有 Go 逻辑都改成 YAML。以下部分建议保留代码实现,只把选择结果和参数数据化:

| 决策点 | 建议 | 原因 |
| --- | --- | --- |
| decoder body parse | 保留代码 | 入口解析是安全边界,协议差异复杂 |
| StandardRequest <-> vendor body translator | 保留代码 + 注册表选择 | 字段转换需要测试和类型约束 |
| response parser / formatter | 保留代码 + 注册表选择 | 流式、错误、usage 提取复杂 |
| auth chain 核心顺序 | 保留代码 | 安全链路不宜热配置随意重排 |
| event schema | 保留代码 schema + 数据字段扩展 | 下游消费依赖稳定结构 |

应优先数据化的是“选择哪个实现 / 使用哪些参数 / 哪些候选可用”,而不是把协议解析、鉴权、响应格式化本身配置化。

## 15. 下一步建议

### 立即低风险

1. **把本文档作为网关能力 umbrella**:只收敛网关内 decision point,不展开控制面/账务/支付话题。
2. **先补 routing-policy-overlay v0**:聚焦 provider 排序、route strategy、key strategy、binding 选择、gate 阈值、稀缺资源分配、fallback/degrade 这 7 点。

### 设计阶段(无代码改动)

3. **定义 RouteIntent / RuntimeClass**:作为网关内部合并后的策略输入,避免把业务概念散落到 planner/executor/adapter。
4. **定义 overlay 输入来源**:baseline security、privileged debug override、key policy、tenant/workspace policy、tier/plan/runtime class、model route、platform default、customer request hint。
5. **定义 overlay 输出结构**:allowed_providers、preferred_providers、structured key_filter、binding/resource_class preference、gate_limits、fallback_policy、deny class、merge operators。
6. **定义热路径性能约束**:RuntimeSnapshot 预编译索引、候选数量上限、decision duration 指标、DecisionTrace 采样策略。

### 实施(每点独立可上线)

7. 按 7 个点的优先级排序,每个独立 phase 上线。
8. 与 binding-based-routing 实施联动:#16 binding 选择 ∈ 7 个点之一,binding 设计 v1 的 BindingResolver 是基础。

### 联合实施路线

| 阶段 | 可做事项 | 前置必补项 | 依赖关系 |
|---|---|---|---|
| Compat Code | gateway/publisher/admin sync 具备 `protocol_bindings[]` 读写、validator、shadow compare,线上行为不变 | DecisionTrace 基础设施;BindingResolver shadow;ProviderInfo v2 DTO | 先于数据 cutover |
| Overlay v0 | per-key / per-tier 的 model/provider allow/deny,只作用于现有 route candidates | RoutingPolicyOverlay schema;KeyPoolEntry scope_attrs/tags/key_class | 可与 Compat Code 并行,需要 DecisionTrace/metrics |
| Offline Compile | 从现有 provider/channel/api_types 生成 protocol-bindings-only snapshot,输出人工 gap 清单 | Channel compiler owner 明确;cross-repo golden fixtures;cutover validator CLI/job | 依赖 compiler/golden tests |
| Staging Shadow | 使用生产等价 snapshot 跑 protocol-bindings-only validation、smoke、E2E、old/new diff | replay corpus;error classification;shadow diff budget | cutover 前置门禁 |
| Hot-path Snapshot | snapshot_epoch / active_epoch dual-read / last-good snapshot 落地 | hot-path snapshot doc Phase 2/5;publisher revision 乱序兜底 | Production Cutover 前置 |
| Production Cutover | freeze 配置入口 -> 备份旧 snapshot -> 写 protocol-bindings-only snapshot -> gateway strict -> smoke -> 解冻 | epoch manifest;strict readiness gate;rollback snapshot | 一次性数据切换 |
| Cleanup | 删除 `api_types` input compat、runtime promote、legacy tests、旧 sync 字段 | 稳定窗口指标达标;legacy fallback 指标归零 | 稳定窗口后执行 |
| Provider/key gate | #18/#19 稀缺资源、CB probe、gate 阈值策略化 | overlay consumption;DecisionTrace | 可与 protocol-bindings-only cutover 并行推进 |
| Fallback/degrade | #29 runtime class 决定 fallback/degrade | attempt trace;failure classification;fallback executor 顺序 | 可后置 |


---

## 附录 · 决策点状态原始统计

```
段 1 入口:   3 决策点 · 0 🟢 / 0 🟡 / 3 🔴
段 2 鉴权:   5 决策点 · 3 🟢 / 1 🟡 / 1 🔴
段 3 路由:   8 决策点 · 3 🟢 / 4 🟡 / 1 🔴
段 4 执行:   7 决策点 · 0 🟢 / 4 🟡 / 3 🔴
段 5 响应:   5 决策点 · 0 🟢 / 3 🟡 / 2 🔴
段 6 收尾:   3 决策点 · 1 🟢 / 2 🟡 / 0 🔴
---
合计:       31 决策点 · 7 🟢 / 14 🟡 / 10 🔴
```

(段内细数小有偏差由分类边界引起,以决策点逐一标注为准。)
