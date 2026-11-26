# 单 Provider 多协议路由设计 — PR-22AN(2026-05-19, 修订 v3.2)

> **状态**:待评审 / 待实施
> **关联**:PR-22AG(Coding 端点)、PR-22AL(Anthropic 兼容入口)、`docs/2026-05-17-adapter-architecture-refactor.md`
> **作者**:gateway team
> **目标读者**:实施工程师 + 后续接新厂商的开发者

## 修订历史

- **v1(2026-05-19 早)**:首版,估 4.5d。判断 scope key 已有 url 维度(错),account 未来退化(错)。
- **v2(2026-05-19 中)**:修正 scope key 用 BaseURL、account 已遗弃、漏掉 transport/responder 迁移面;估 ~7d。但 planner 数据源没说,ProviderID→bundle 派生点只列了一半。
- **v3(2026-05-19 晚)**:第二轮 code-review 之后修订
  - 新增 §4.2 **planner binding 数据源**:决策 ProviderInfoSnapshot 注入 planner
  - §4.5 **migration 清单一次性盘清**(11 个 ProviderID→bundle 派生点)
  - §4.7 **启动预检每个 binding 都过**
  - §4.8 **/v1/responses Native vs Compatible 立场**
  - §8 工作量重估到 ~10d
- **v3.1(2026-05-19 夜)**:第三轮自审补边界条件
  - §4.2 补 **ProviderSnapshot 原子一致性**(catalog + snapshot 同 reload tick atomic.Value swap)
  - §4.4 补 **重叠 prefix 决策规则 + 无匹配 fallback + duplicate-prefix precheck**
  - §4.6.1 新增 **decoder vs binding 两层路由的关系**(避免被读成同层冲突)
  - §4.8 补 **`X-Gateway-Responses-Mode` 退役过渡期** + **Session affinity 与 Native Responses 的耦合立场** + **跨 binding 共享物理 key 的 auth 派生**
  - 新增 §4.12 **UsageEvent 加 resolved_api_type 字段**(多协议同 provider 切片必备)
  - §9 追加对应决策点
- **v3.2(本稿)**:针对第三轮评审问题补闭环
  - §4.3 / §4.5 补 **遗漏的 ProviderID→bundle 派生点**: `executor.wrapStreamWriter`、`rc.UpstreamURL`、`RequestEventAttempt.UpstreamURL`
  - §4.3 / §4.5 新增 **兼容兜底规则**: legacy probe/prewarm/test plan 若未填 Resolved* 字段,运行时做单次 fallback resolve
  - §4.4 / §4.7 新增 **`providerprofile.ResolveAPITypeSpec()`** 统一 helper,避免 planner / precheck / validator 各自拼 bundle/auth/protocol
  - §4.8 重写 **`/v1/responses` 两种合法语义**: `openai_responses`=Native, `openai`=Compatible;禁止 silently drop stateful 字段
  - §8 工作量重估到 ~12d

---

## 1. 问题陈述

智谱(Zhipu)同一个上游账号对外暴露三套并存的协议端点:

| 协议入口 | SDK 期望 base_url | SDK 写死的 path 后缀 |
|---|---|---|
| GLM 标准 | `https://open.bigmodel.cn/api/paas/v4` | `/chat/completions`、`/embeddings` 等 |
| GLM Coding 套餐 | `https://open.bigmodel.cn/api/coding/paas/v4` | `/chat/completions` |
| Anthropic 兼容 | `https://open.bigmodel.cn/api/anthropic` | `/v1/messages` |

**三个端点共享同一个物理账号 / 同一把 API key / 同一个 quota**,只是协议形态(URL 路径 + body 风格 + 鉴权风格)不同。

业务需求:
1. **客户端代码零改动** — 用户拿 Anthropic SDK 或 OpenAI SDK 接入网关,只换 `base_url` 主机名,SDK 内部写死的 URI 后缀不动
2. **运维侧 1 provider + 1 key 配置完所有协议** — 不强迫为同一个上游账号配三份 provider
3. **account 维度已遗弃** — `account_id` 字段在 KeyPool 装配中早已不写,scope key 里的对应段是 vestigial,本设计不复活也不修缮
4. **不动现有 scoped CB 架构** — 但允许在 routing/scope 层做精细化决策(见 §6)

跨厂商泛化:这个模式对 OpenAI(`/v1/chat/completions` + `/v1/responses`)、Gemini 等同样适用,不只是给 Zhipu 一家定制。

## 2. 现状盘点(基于实际代码)

### 2.1 ProviderInfo 单协议绑定

```go
// internal/configsync/types.go:90
type ProviderInfo struct {
    ApiType string  // 单值: openai / anthropic / gemini / glm / doubao / azure ...
    BaseURL string  // 单值
    ...
}
```

`ApiType` 是 1:1 决定 adapter bundle 选择的关键字段(PR-22AE 后唯一来源)。**单值意味着一个 provider 只能服务一种协议形态**。

### 2.2 ProviderID 被运行时多个组件当成"协议身份"

不只是 planner 一处。下面是所有把 `provider_id`(或 `plan.ProviderID` / `rc.ProviderID`)反查协议/bundle/adapter 的代码点 — **全部要在本 PR 切换为读 plan/rc 上的 ResolvedBundleKey**:

| 文件:行 | 当前调用 | 用途 |
|---|---|---|
| `internal/upstream/adapter.go:210` | `ResolveBinding(providerID)` | bundle/auth/protocol 反查源头 |
| `internal/upstream/transport.go:325-327` | `providercaps.UpstreamProtocolFor(plan.ProviderID)`(`upstreamProtocolFromPlan`) | **fast-path 决策**(同协议零拷贝) |
| `internal/upstream/transport.go:396` | `t.adapters.ResolveAdapterKey(plan.ProviderID)` | **embed bundle 选择** |
| `internal/upstream/transport.go:434` | `t.adapters.ResolveRequestAdapter(plan.ProviderID)` | **chat adapter 选择**(非流式) |
| `internal/upstream/sse_transport.go:66` | `t.adapters.ResolveRequestAdapter(plan.ProviderID)` | **chat adapter 选择**(SSE) |
| `internal/upstream/sse_transport.go:70` | `providercaps.UpstreamProtocolFor(t.adapters.ResolveAdapterKey(plan.ProviderID))` | **SSE parser 选择** |
| `internal/dispatch/executor.go:382-386` | `e.adapters.ResolveBinding(plan.ProviderID)` → `rc.UpstreamProtocol` + log | binding 元数据回灌 rc |
| `internal/dispatch/executor.go:533` | `respkg.Normalize(binding.BundleKey, ...)` | **错误码归一化**(选哪个 normalizer) |
| `internal/response/responder.go:288-290` | `r.adapters.ResolveAdapterKey(rc.ProviderID)` | **fast-path / transform guard** |
| `internal/response/responder.go:337` | `r.adapters.ResolveResponseAdapter(rc.ProviderID)` | **响应解析 adapter 选择** |
| `internal/configsync/catalog_loader.go:215` | `AuthType: DefaultAuthTypeFor(provider.ApiType)` | ModelRoute 烧死 auth |
| `cmd/gateway/provider_validate.go:74` + `cmd/gateway/provider_precheck.go:36` | 启动期按单 `p.ApiType` 校验 + bundle 注册预检 | 启动期单协议盲检 |

**v2 漏掉了第 2 / 5 / 6 / 7 / 8 / 9 行(transport fast-path、SSE 双线、executor 两处、responder fast-path)**。v3 一次性纳入(见 §4.5)。

### 2.3 PR-22AG 半成品状态

当前工作区内的 PR-22AG 改动:
- `internal/model/attempt.go:54` 加了 `InboundPath` 字段 ✅
- `internal/routing/planner.go` 把 `rc.APIPath` 写进 `plan.InboundPath` ✅
- `internal/upstream/protocol/chat/zhipu.go:103` 用 `strings.Contains(plan.InboundPath, "/api/coding/")` 改写 outbound 后缀 ✅
- **`internal/ingress/decoder_registry.go:230` 没有注册 `/api/coding/paas/v4/chat/completions` 的 decoder** ❌

Coding 入站请求今天根本进不了 zhipu.go 那段分支,mux 在 ingress 层就 404 了。

### 2.4 `/v1/responses` 当前是"半 Native"

- decoder 默认 `rc.ResponsesMode = ResponsesModeCompatible`(`decoder_responses.go:149`)
- header `X-Gateway-Responses-Mode: native` 才设为 Native passthrough(`:150-152`)
- bundle 选择由 provider.api_type 决定(`:147`);api_type=openai_responses → BundleOpenAIResponses
- **关键 trap**:`OpenAIResponses.BuildRequest()` 在非 raw passthrough 下走 `convert.StandardToOpenAI`(`openai_responses.go:64-69`),**会丢 previous_response_id / store / reasoning**

也就是说现在如果运维只配了 `api_type=openai_responses`,客户端不发 `X-Gateway-Responses-Mode: native` header,网关会 silently 把 Responses 请求降级成 Chat shape。本 PR 必须把这个"配 openai_responses binding = Native passthrough"的语义钉死(§4.8)。

### 2.5 account 维度已被遗弃(背景说明)

- `KeyPoolEntry` schema 没有 `account_id` 字段(`types.go:147`)
- `BuildKeyPool()` 装配 `PoolKey` 时不写 `AccountID`(`catalog_loader.go:331`)
- 现存的 `accountModel` CB 层 / `PoolKey.AccountID` 字段 / `AttemptPlan.AccountID` 字段 / `UsageEvent.AccountID` 字段都是历史遗留
- 本设计**既不复活也不修缮 account 概念**;scope key 拼出来形如 `am:zhipu::k1:...` 中间那段空字符是 vestigial,清理归未来独立 PR

## 3. 设计目标与非目标

### 目标

- 一个 `ProviderInfo` 可以声明它同时服务多种协议入口
- 入口路由决策只依赖 `(rc.InboundProtocol, rc.APIPath)`,不依赖文本匹配
- 多协议入口共享同一把 key、同一个 quota、同一组 CB scope key
- **AttemptPlan / RequestContext 承载完整"已解析执行视图"**,所有运行时组件(transport / SSE / executor / responder)按 ResolvedBundleKey / ResolvedApiType 工作,不再用 ProviderID 反查
- 启动预检覆盖**每个 binding** 的 profile / bundle / completeness
- 添加新协议入口 = ProviderInfo.`ApiTypes` 数组加一项 + decoder registry 加一行(若是新 path)
- 现有单协议 provider 0 改动平滑升级(`ApiType` 字段向下兼容)

### 非目标

- **不**复活 account 概念
- **不**改 scope key 格式 — accountModel 这层的清理是独立 PR
- **不**改 publisher/control-server schema 主结构(只在 ProviderInfo 上加一个可选 list 字段)
- **不**在 gateway 侧主动管 quota 拆分

## 4. 方案

### 4.1 Schema 变化

```go
// internal/configsync/types.go
type ProviderInfo struct {
    // ...existing fields...
    ApiType  string             `json:"api_type,omitempty"`  // 兜底 / 单协议向下兼容
    ApiTypes []ApiTypeBinding   `json:"api_types,omitempty"` // 新增:多协议绑定
    BaseURL  string             `json:"base_url"`
}

type ApiTypeBinding struct {
    ApiType             string   `json:"api_type"`
    InboundPathPrefixes []string `json:"inbound_path_prefixes"`
    OutboundPathPrefix  string   `json:"outbound_path_prefix"`
}
```

兼容性:`ApiTypes` 为空时,fallback 为 `[{ApiType: provider.ApiType, InboundPathPrefixes: ["/"], OutboundPathPrefix: ""}]`。

### 4.2 Planner 拿 binding 数据的通路(回答 review §1)

**问题**:`routing.Planner.Plan()` 当前签名只收 `ModelCatalog + KeyPool`;`ModelRoute` 只携带 `(ProviderID, BaseURL, AuthType, ...)`,没有 ApiTypes。binding 解析需要原始 `ProviderInfo.ApiTypes`,数据通路缺失。

三个候选 + 推荐:

| 方案 | 概要 | 评估 |
|---|---|---|
| A. **ProviderSnapshot 注入 planner** | 在 planner 构造时(或 `Plan()` 多加一个入参)注入 `ProviderSnapshot map[string]ProviderInfo`;planner 在选 ProviderID 后查 ApiTypes 做 binding | ✅ **推荐**。改动小,planner 拿 binding 即时算;catalog/ModelRoute 不需改维度 |
| B. **binding 烧进 ModelRoute** | catalog_loader 在装配 ModelRoute 时为每个 (model, provider, binding) 笛卡尔展开成多个 ModelRoute | ❌ ModelRoute 数量爆炸;binding 是 inbound-path 维度,model 是 upstream 维度,二者正交,展开后语义难对齐 |
| C. **catalog 加 ProviderInfo 旁路** | ModelCatalog 多挂一个 `Providers map[string]ProviderInfo` 字段 | ⚠️ 比 A 更耦合,语义不清(catalog 本意是"模型→provider→key 路由表",ProviderInfo 是 provider 元数据,概念上不该塞进同一结构) |

**选 A 的具体形态**:

```go
// internal/routing/planner.go
type Planner interface {
    Plan(ctx context.Context, rc *model.RequestContext,
         catalog *model.ModelCatalog, keyPool *model.KeyPool,
         providers ProviderSnapshot) ([]model.AttemptPlan, error)
}

type ProviderSnapshot interface {
    Get(providerID string) (configsync.ProviderInfo, bool)
}
```

ProviderSnapshot 由 configsync 维护,与 ModelCatalog 同一组 Pub/Sub 订阅刷新。dispatch 入口已经持有 configsync 的 RuntimeStore;把 snapshot 接出来是单点改造。

#### 4.2.1 一致性保证(原子切换)

**问题**:catalog reload 和 ProviderSnapshot reload 如果不同步,planner 可能拿到"新 ModelCatalog 引用了 provider P,但 P 的 ApiTypes 还是旧的"这种不一致快照。

**约束**:同一次 reload tick 内,**catalog + provider snapshot 必须一起 atomic.Value swap**:

```go
// internal/configsync/runtime_store.go (伪码)
type ConfigSnapshot struct {
    Catalog   *model.ModelCatalog
    Providers ProviderSnapshot
    KeyPool   *model.KeyPool
}

func (s *RuntimeStore) Reload(...) {
    next := buildSnapshot(...)  // 三者一起 build
    s.snapshot.Store(next)      // 单次 atomic 切换
}

func (s *RuntimeStore) Current() *ConfigSnapshot {
    return s.snapshot.Load().(*ConfigSnapshot)
}
```

dispatch 入口在 request 开始时 `Current()` 一次,把三者一起传到 planner;**planner 内部不再二次 Load**。这保证整个 request 生命周期看到的是同一个一致快照,跨 reload 不会半新半旧。

现状(2026-05-19)`RuntimeStore` 已经按这个语义工作(catalog + keypool 同 atomic.Value),本 PR 把 providers 加进同一个 ConfigSnapshot 即可,无新机制。

### 4.3 AttemptPlan / RequestContext 作为"已解析执行视图"

```go
// internal/model/attempt.go
type AttemptPlan struct {
    // ...existing fields...

    // ----- 已解析执行视图(由 routing.Planner 在 binding 解析后填写) -----
    BundleKey         string  // adapter bundle 稳定 key(providerprofile.Bundle*)
    ResolvedApiType   string  // openai / glm / anthropic / openai_responses ...
    ResolvedAuthType  string  // bearer / x-api-key / ...
    ResolvedBaseURL   string  // BaseURL + binding.OutboundPathPrefix
    UpstreamProtocol  string  // 替代 providercaps.UpstreamProtocolFor(ProviderID)
}

// internal/model/request_context.go
type RequestContext struct {
    // ...existing fields...
    ExecutedBundleKey       string  // 由 transport 在 build outbound 后写回
    ExecutedApiType         string  // 同上,给 responder/observer 用
    ExecutedUpstreamProtocol string // 同上,给 responder fast-path / SSE parser 兜底
    ExecutedBaseURL         string  // 真实 outbound URL 根(用于事件/日志,区别于 scope 用 BaseURL)
}
```

**关键属性**:

- 所有运行时组件改读 plan/rc 上的 Resolved*/Executed*,不再调 `t.adapters.Resolve*(plan.ProviderID)`
- `ExecutedBaseURL` 专门解决“std/coding/anthropic 同 provider 时日志/事件里 `UpstreamURL` 看起来都一样”的诊断盲区
- Resolve* 的旧 API 保留给 catalog_loader / probe / admin debug 兜底,主路径不再走它

#### 4.3.1 统一 helper: `providerprofile.ResolveAPITypeSpec()`

v3.1 文档里 planner、validator、precheck 分别写成:

- `BundleKeyFor(binding.ApiType)`
- `DefaultAuthTypeFor(binding.ApiType)`
- `providercaps.UpstreamProtocolForBundle(...)`

这样实现时容易分散、漂移。v3.2 定一个统一 helper:

```go
type ResolvedAPITypeSpec struct {
    APIType          string
    BundleKey        string
    DefaultAuthType  string
    UpstreamProtocol string
}

func providerprofile.ResolveAPITypeSpec(apiType string) (ResolvedAPITypeSpec, error)
```

统一语义:

- planner 用它把 binding.ApiType 一次性解到 `BundleKey/AuthType/Protocol`
- provider_validate / provider_precheck 用它校验每个 binding 是否可解析
- 后续新增协议族时,只需要在 providerprofile 注册 builder + 让此 helper 可见

这样可以避免“运行时能解析,启动预检却忘了更新”或反过来的漂移。

### 4.4 路由层解析

```go
// internal/routing/planner.go(伪码)
provider, ok := providers.Get(rc.ProviderID)  // ProviderSnapshot 入参,§4.2
binding := provider.ResolveBinding(rc.InboundProtocol, rc.APIPath)
spec, err := providerprofile.ResolveAPITypeSpec(binding.ApiType)

plan.BundleKey         = spec.BundleKey
plan.ResolvedApiType   = spec.APIType
plan.ResolvedAuthType  = spec.DefaultAuthType
plan.ResolvedBaseURL   = provider.BaseURL + binding.OutboundPathPrefix
plan.UpstreamProtocol  = spec.UpstreamProtocol
plan.InboundPath       = rc.APIPath  // 保留,zhipu.go 文本判断要拆掉
```

#### 4.4.1 binding 匹配规则(完整版)

```
ResolveBinding(inboundProtocol, apiPath) -> ApiTypeBinding
```

匹配算法严格按以下顺序:

1. **遍历 ApiTypes,收集所有 `apiPath` 命中任一 `InboundPathPrefixes` 元素的 binding**(用 `strings.HasPrefix` 判断)
2. 命中集合非空 → **挑 InboundPathPrefixes 中匹配前缀字符串长度最长那条 binding**(deterministic,前缀长度相同时,按 ApiTypes 数组**先出现的优先**)
3. 命中集合为空 → fallback 到 `provider.ApiType` 单值 binding(等价 `{ApiType: provider.ApiType, OutboundPathPrefix: ""}`)
4. `provider.ApiType` 也为空 → planner 返回 `ErrUnresolvableBinding`,attempt 标 NoRetry 终止(provider 配置错应该在 §4.7 启动预检拦下,运行时到这里属于异常路径)

**重叠 prefix 决策示例**:
- `binding A: InboundPathPrefixes=[/api/paas/v4]`(标准 GLM,长度 13)
- `binding B: InboundPathPrefixes=[/api/paas/v4/chat/completions]`(假想更细切的 binding,长度 28)
- 入站 path `/api/paas/v4/chat/completions` → **选 B**(更长前缀更具体)
- 入站 path `/api/paas/v4/embeddings` → **选 A**(只有 A 命中)

**duplicate prefix 配置错(§4.7 precheck 阶段拒)**:
- 同一 provider 的两个 binding 出现 `InboundPathPrefixes` 完全相同的 entry — 启动校验失败,strict mode 拒注册;non-strict warn 但行为不可预测
- 同 prefix 跨 provider 不算冲突(不同 provider 的 ApiTypes 互不干扰)

### 4.5 完整迁移清单(回答 review §2)

下表是必须配套改的 14 个代码点。**v3.1 仍漏掉 #10 / #11 / #12 三处**:

| # | 代码点 | 当前形态 | 改造后 |
|---|---|---|---|
| 1 | `transport.go:325-327` `upstreamProtocolFromPlan` | `providercaps.UpstreamProtocolFor(plan.ProviderID)` | `plan.UpstreamProtocol`(planner 已填) |
| 2 | `transport.go:396` embed 分支 | `t.adapters.ResolveAdapterKey(plan.ProviderID)` | `plan.BundleKey` |
| 3 | `transport.go:434` chat 分支 | `t.adapters.ResolveRequestAdapter(plan.ProviderID)` | 新 API `ResolveRequestAdapterByBundle(plan.BundleKey)` |
| 4 | `sse_transport.go:66` SSE adapter | `t.adapters.ResolveRequestAdapter(plan.ProviderID)` | 同 #3 |
| 5 | `sse_transport.go:70` SSE parser | `providercaps.UpstreamProtocolFor(t.adapters.ResolveAdapterKey(plan.ProviderID))` | `plan.UpstreamProtocol` |
| 6 | `executor.go:382-386` binding 回灌 rc | `e.adapters.ResolveBinding(plan.ProviderID)` | 直接 stash `rc.UpstreamProtocol = plan.UpstreamProtocol` 等;`ResolveBinding` 旧 API 留兜底 |
| 7 | `executor.go:533` 错误归一化 | `respkg.Normalize(binding.BundleKey, ...)` | `respkg.Normalize(plan.BundleKey, ...)`(binding 局部变量直接消去) |
| 8 | `responder.go:288-290` fast-path/transform guard | `r.adapters.ResolveAdapterKey(rc.ProviderID)` | `rc.ExecutedBundleKey` |
| 9 | `responder.go:337` ResponseAdapter 选择 | `r.adapters.ResolveResponseAdapter(rc.ProviderID)` | 新 API `ResolveResponseAdapterByBundle(rc.ExecutedBundleKey)` |
| 10 | `executor.go:874` `wrapStreamWriter(...)` | `ResolveResponseAdapter(providerID)` 选 SSE transform parser | 新 API `ResolveResponseAdapterByBundle(plan/rc bundle)` |
| 11 | `executor.go:372` / `executor.go:401` / transport/SSE error log | `rc.UpstreamURL = plan.BaseURL` + log里打印 `plan.BaseURL` | 一律切到 `plan.ResolvedBaseURL` / `rc.ExecutedBaseURL` |
| 12 | `model/request_context.go:414` `RequestEventAttempt.UpstreamURL` | 失败 attempt 记 `plan.BaseURL` | 改为记 `plan.ResolvedBaseURL` |
| 13 | `catalog_loader.go:215` | `AuthType: DefaultAuthTypeFor(provider.ApiType)` 烧进 ModelRoute | **删字段**(或保留兼容写入但运行时不读);auth 由 plan.ResolvedAuthType 承载 |
| 14 | `adapter.go:210` `ResolveBinding(providerID)` | 单值入参 | 保留给 catalog/probe;新增 `Resolve*ByBundle(bundleKey)` 给运行时主路径 |

**关键迁移点的两个设计选择**:

- **`rc.ExecutedBundleKey` 由 transport 在 build 完 outbound request 后回写**,responder 在 postProcess 里读。这是已有模式(`rc.UpstreamRequestID` / `rc.UpstreamProtocol` 也是这样)。
- **`ResolveRequestAdapterByBundle` / `ResolveResponseAdapterByBundle`**:新 API,内部用 BundleKey 查 adapter map;旧 `ResolveRequestAdapter(providerID)` 保留作过渡期。

#### 4.5.1 legacy probe / prewarm / 测试夹具兼容兜底

一个现实问题是:当前还有若干非主链路 callsite 会直接构造 `AttemptPlan{ProviderID, BaseURL, ...}` 再调 transport,例如:

- `internal/runtime/model_prober.go`
- `internal/upstream/prewarmer.go`
- 大量 transport / dispatch 单测夹具

这些 callsite 在第一阶段不会同时改完。为避免“主路径刚切 Resolved* 就把 probe/test 全打断”,v3.2 补一条兼容规则:

```go
func ensureResolvedExecutionView(plan *model.AttemptPlan, reg *upstream.AdapterRegistry) {
    if plan.BundleKey != "" && plan.ResolvedAuthType != "" &&
       plan.ResolvedBaseURL != "" && plan.UpstreamProtocol != "" {
        return
    }
    // fallback: 用 providerID 的 legacy profile 单次补齐
}
```

适用范围:

- **只作为 legacy fallback**
- 主请求路径(planner 产出的 plan)必须保证字段已填好
- prober / prewarmer / dev test 可临时依赖 fallback,后续独立清理

这样可以把“多协议同 provider 的执行视图闭环”与“把所有历史夹具一次性改完”解耦。

### 4.6 ingress decoder 扩展策略

短期 per-path 显式 decoder,中期声明式 path→body-shape 表(不在本 PR)。

```go
// internal/ingress/decoder_registry.go
type zhipuCodingChatDecoder struct{}
func (zhipuCodingChatDecoder) Pattern() string         { return "POST /api/coding/paas/v4/chat/completions" }
func (zhipuCodingChatDecoder) InboundProtocol() string { return "glm" }
func (zhipuCodingChatDecoder) Decode(r *http.Request, t int) (*model.RequestContext, error) {
    rc, err := DecodeCompletionRequest(r, t)
    if err != nil { return nil, err }
    rc.InboundProtocol = "glm"
    rc.CallType = "zhipu_coding_chat"
    return rc, nil
}
```

#### 4.6.1 decoder vs binding 是两层独立路由

容易被读成同一层路由(都吃 inbound path)— **二者各管各的**:

| 层 | 输入 | 决策内容 | 注册形式 |
|---|---|---|---|
| **ingress decoder**(`internal/ingress/`) | HTTP request | 把 raw HTTP 翻译成 `RequestContext`(body 解析、协议字段提取) | mux pattern 一对一,显式 per-path(§4.6) |
| **binding 解析**(`internal/routing/planner.go`) | rc.InboundProtocol + rc.APIPath | 在已选 provider 上挑哪个 ApiTypeBinding(决定 bundle / outbound URL / auth) | provider 的 `ApiTypes[]` 配置,前缀匹配 |

**典型流水**:

```
POST /api/coding/paas/v4/chat/completions
  → ingress mux 命中 zhipuCodingChatDecoder.Pattern
  → decoder 产出 rc{InboundProtocol="glm", APIPath="/api/coding/paas/v4/chat/completions"}
  → routing.Planner 按 model+key 选 provider="zhipu"
  → provider.ResolveBinding("glm", "/api/coding/paas/v4/chat/completions")
  → 命中 binding {ApiType:"glm", OutboundPathPrefix:"/api/coding/paas/v4"}
  → outbound URL = base_url + /api/coding/paas/v4 + /chat/completions
```

**前缀重叠不冲突**:同一 inbound path 可以被 decoder 唯一匹配,同时被 N 个 provider 的多个 binding 候选匹配 — 前者决定"怎么解码 body",后者决定"打哪个上游 + 用哪个协议"。两个决策互不依赖。

**新增协议入口需要改的两层**:
1. 加 `internal/ingress/decoder_registry.go` 里一个 decoder struct + Register 调用
2. 在使用该入口的 provider 的 `ApiTypes` 里加 binding 项

只改一层无效:只加 decoder 不配 binding → planner 走默认 ApiType,outbound 路径错;只配 binding 不加 decoder → mux 404 进不来。

### 4.7 启动预检每个 binding 都过(回答 review §3)

当前盲区:`validateAndRegisterProviderProfiles()`(`provider_validate.go:74`)只读 `p.ApiType` 一个值;`precheckProviderBundles()`(`provider_precheck.go:36`)按"一个 provider 一个 profile"走。配在 `ApiTypes[]` 里的额外 binding 写坏,启动**不报错**,等首个对应入口流量打来才 503。

改造:

**`EffectiveBindings()` 显式规则**:
- `len(ApiTypes) > 0` → 直接返回 `ApiTypes`(忽略 `ApiType` 单值字段;若两者都配,以 `ApiTypes` 为准,`ApiType` 用作 fallback 见下)
- `len(ApiTypes) == 0 && ApiType != ""` → 返回 `[{ApiType: ApiType, InboundPathPrefixes: ["/"], OutboundPathPrefix: ""}]`(单 binding 兼容老配置)
- `len(ApiTypes) == 0 && ApiType == ""` → 返回 nil,启动校验阶段标记 `missing_api_type` 拒注册(沿用 PR-22R.1 现有语义)

```go
// cmd/gateway/provider_validate.go (伪码)
bindings := p.EffectiveBindings()
for _, b := range bindings {
    if _, err := providerprofile.ResolveAPITypeSpec(b.ApiType); err != nil {
        // 单个 binding ApiType 不合法 / 无 bundle spec → 整 provider 标 unknown_api_type
    }
}

// duplicate prefix 配置错检测
seen := map[string]int{}  // prefix → first binding index
for i, b := range bindings {
    for _, prefix := range b.InboundPathPrefixes {
        if j, dup := seen[prefix]; dup {
            // binding i 和 binding j 的 prefix "%s" 重复 → 标 duplicate_inbound_prefix
        }
        seen[prefix] = i
    }
}

// cmd/gateway/provider_precheck.go (伪码)
for _, b := range bindings {
    spec, _ := providerprofile.ResolveAPITypeSpec(b.ApiType)
    // 对每个 binding 的 bundle 注册完整性都过一遍
    // 任一 binding 缺 bundle / chat adapter missing / response adapter missing
    // → 整 provider 标 bundle_not_registered / bundle_incomplete
}
```

**hard-fail 边界**:任一 binding 不合法或 bundle 不全 → strict mode 拒启动,non-strict warn 但仍注册其他 binding。这与 PR-22R.1/R.2 现有语义一致。

#### 4.7.1 provider 级 profile 仍保留,但只做 legacy/default 语义

多 binding 之后,`providerprofile.Registry` 里“一个 provider_id 对一个 profile”的模型不再足够表达运行时真实语义。因此 v3.2 明确:

- **binding 级校验**不再依赖 provider registry 里的单 profile,而是直接基于 `ResolveAPITypeSpec(binding.ApiType)`
- **provider 级 profile**仍保留,但只用于:
  - legacy 单协议 provider
  - admin debug / probe fallback
  - 老 API 过渡兼容

换句话说,启动预检要回答的是“这个 provider 的每个 binding 都能否落到可用 bundle”,而不是“这个 provider 默认 profile 是否可用”。

### 4.8 /v1/responses Native vs Compatible 立场(回答 review §4)

**当前行为(2.4)** 的问题不是“有 Compatible 模式”,而是**silently 丢字段**。v3.2 的立场是:

- `/v1/responses` 有且只有两种**显式**合法语义
  1. `api_type: openai_responses` → **Native passthrough**
  2. `api_type: openai`(或其他 OpenAI-chat 兼容 bundle) → **Compatible transform**
- **不允许 silent drop stateful-only 字段**

规则如下:

1. **binding 决定模式**
   - `plan.ResolvedApiType == "openai_responses"` → Native
   - 其他合法 binding → Compatible
2. **Native 模式**
   - transport 必须走 `BuildRequestRaw(plan, rc.RawBody)` 透传
   - 若 raw body 不可用 / 需要 rewrite → hard-fail `500 native_responses_raw_body_missing`,不允许回退成 Chat shape
3. **Compatible 模式**
   - 只支持 stateless subset
   - 若请求中出现 `previous_response_id` / `store` / `reasoning` 等需要 Native 语义的字段 → **直接返回 400**,错误码例如 `responses_native_required`
   - 只有当请求不含这些字段时,才允许走 `StandardToOpenAI`

也就是说:

- **允许**运维把 `/v1/responses` 显式绑定到 `openai`(兼容模式)
- **允许**运维把 `/v1/responses` 显式绑定到 `openai_responses`(原生模式)
- **不允许**客户端以为自己拿到了 Native,实际上网关偷偷降成 Compatible

这样文档就把 `/v1/responses` 的可用性说实了:同 provider 多协议解耦是一回事,Native Responses 保真是另一回事。

#### 4.8.1 `X-Gateway-Responses-Mode` 退役过渡

- **不立即 hard-fail**(存量客户端可能还在发)
- 过渡期(默认 30 天,可由 `GATEWAY_RESPONSES_MODE_HEADER_GRACE_DAYS` 环境变量调整):header 出现 → 忽略其值 + emit 一次性 `DeprecationWarning` event(每 provider+key 维度去重,避免事件风暴),响应正常返回
- 过渡期结束:header 出现 → 返回 `400 Bad Request`,error 提示"Responses Native passthrough 由 provider.api_types 配置决定,请联系运维"
- 配置侧:`GATEWAY_RESPONSES_MODE_HEADER_STRICT=true` 可立刻进入 strict 拒绝模式(用于在过渡期内提前演练)

#### 4.8.2 Session affinity 与 Native Responses 的耦合

task #103 / PR-22S.4 已实现 Responses session affinity:`response_id → (provider_id, account_id, key_id)`。multi-protocol single-provider 后:

- **Native 模式**:affinity store key 不变,仍按 `(provider_id, key_id)` 索引,不引入 binding 维度
- **理由**:同 provider 同 key 下,从同一个 response_id 续接的请求,binding 解析结果一定相同(`/v1/responses` 入站固定命中同一条 Responses binding),没有跨 binding 续接的可能性
- **Compatible 模式**:不承诺 stateful session 语义。若客户端请求里带 `previous_response_id` 等字段,在 §4.8 规则下已先被 400 拒绝,不会走到 affinity
- **若未来出现 affinity 需要跨 binding**(目前不存在的场景):再加 binding 维度,本 PR 不预先做

#### 4.8.3 跨 binding 共享物理 key 的 auth 派生

智谱单 provider 三 binding(GLM 标准 / GLM Coding / Anthropic 兼容)共用同一把物理 key。三个 binding 的 auth header 模式不同(GLM 用 JWT/Bearer 自适应,Anthropic 兼容也是 Bearer)。语义钉清:

- **`plan.ResolvedAuthType` 由 binding.ApiType 决定**(planner 调 `DefaultAuthTypeFor(binding.ApiType)`),不由 key 形态决定
- **key 形态自适应是 adapter 内部的事**(如 `chat/zhipu.go:127` 按 key 是否含一个点判断 JWT/Bearer 路径),adapter 拿到 `plan.APIKey + plan.ResolvedAuthType` 后自己决定 header 生成
- 这意味着同一把物理 key 在不同 binding 下可能生成不同的 Authorization header — **这是 feature**,符合各 binding 对应上游协议的实际期望
- 配置侧不需要为每个 binding 单独存 auth_type;`auth_type` 字段(已 deprecated 多个 PR)继续不读

### 4.9 Adapter 侧改动

所有 adapter 改读 `plan.ResolvedBaseURL` 替代 `plan.BaseURL`,删除 PR-22AG 在 zhipu.go 的 path 文本判断。

### 4.10 UsageEvent 加 resolved_api_type 字段

**问题**:多协议同 provider 的事件落到日志后,没字段告诉运维"这条请求是从哪个 binding 进来的"。同一个 zhipu provider 的 GLM 标准 / Coding / Anthropic 兼容三入口,事后无法切片分析(Coding 端点 latency vs 标准 latency / 各 binding 错误率分布等)。

**改造**(`internal/model/events.go`):

```go
type UsageEvent struct {
    // ...existing fields...
    Provider         string `json:"provider"`           // provider_id (已有)
    ResolvedApiType  string `json:"resolved_api_type,omitempty"`  // 新增:binding.ApiType
}
```

数据来源:`BuildUsageEvent(rc)` 读 `rc.ExecutedApiType`(由 transport 写入,§4.3);兼容老 provider(`ApiTypes` 为空时)`ResolvedApiType` == `provider.ApiType`,语义平滑。

`api_path` 字段已有(`events.go:96`),与 `resolved_api_type` 配合可以完整切片:`api_path` 是 inbound 视角,`resolved_api_type` 是 outbound 协议视角。

## 5. 配置示例

智谱单 provider 三入口:

```yaml
providers:
  - id: zhipu
    name: 智谱
    base_url: https://open.bigmodel.cn
    api_type: glm
    api_types:
      - api_type: glm
        inbound_path_prefixes: [/api/paas/v4, /v1/chat, /v1/embeddings]
        outbound_path_prefix: /api/paas/v4
      - api_type: glm
        inbound_path_prefixes: [/api/coding/paas/v4]
        outbound_path_prefix: /api/coding/paas/v4
      - api_type: anthropic
        inbound_path_prefixes: [/api/anthropic]
        outbound_path_prefix: /api/anthropic
    keys:
      - id: k1
```

OpenAI native + Responses 同 provider(Responses 走 Native passthrough,见 §4.8):

```yaml
  - id: openai-prod
    base_url: https://api.openai.com
    api_type: openai
    api_types:
      - api_type: openai
        inbound_path_prefixes: [/v1/chat, /v1/embeddings]
        outbound_path_prefix: ""
      - api_type: openai_responses
        inbound_path_prefixes: [/v1/responses]
        outbound_path_prefix: ""
```

## 6. Scope 维度聚合决策

`(provider_id, base_url, upstream_model)` 这组维度有三个独立消费者,**协议路径全部不进 scope**:

| Scope 消费者 | 代码 | 当前 scope key | 多协议同 provider 时 | 推荐 |
|---|---|---|---|---|
| **scoped_cb**(`kr` / `pm` / `pe`,`am` 已遗弃) | `internal/runtime/scoped_cb.go:435-454` | `(provider, [key], BaseURL, UpstreamModel)` | **聚合**(同 quota 池) | 保持现状 |
| **latency shadow** | `internal/routing/latency_scope.go:3` | `(provider, BaseURL, UpstreamModel)` | **聚合** | 保持现状 |
| **override cache** | `internal/routing/override_cache.go:190` | 同 latency | **聚合** | 保持现状 |

### 6.1 为什么聚合是对的

- **CB**:同物理 quota 池,任何协议入口打挂上游账号,所有入口都该一起熔断。按 path 切桶反而让 RPM/TPM 阈值虚高。
- **Latency shadow**:routing.Selector 用延迟挑 upstream 候选,不挑 inbound 路径。三协议入口到同一上游模型的 RTT 应近似;聚合让样本更稠密。
- **Override cache**:运维"禁用 zhipu/glm-4.7"通常是模型级 / 上游级,不是 path 级。

### 6.2 已知局限

- Anthropic 兼容入口的 client 模型名映射后会合并计数(同物理上游 = 同容量);事件层 `rc.Model` / `rc.UpstreamModel` 已分别存,**不需要新加字段**
- 真出现"Coding 端点单独故障"无法定位 — 通过 `UsageEvent.api_path` 切片观测,不依赖 CB 桶
- 未来若需要 path 级隔离,把 `OutboundPathPrefix` 加进 scope key 即可(单字段改动),本 PR 不预先做

### 6.3 accountModel 层不在视野内

account 已遗弃(§2.5),`accountModel` CB 层是 vestigial,本设计不依赖、不修缮、不清理 — 真正的 CB 隔离落在 keyRoute / providerModel / providerEndpt 三层。

## 7. 数据流示意

```
client SDK → ingress decoder → rc{InboundProtocol, APIPath, ...}
                                 ↓
routing.Planner(catalog, keyPool, providerSnapshot)
   pick provider → binding = provider.ResolveBinding(InboundProtocol, APIPath)
   plan = AttemptPlan{
     ProviderID, KeyID, BaseURL, UpstreamModel,    # scope 维度
     BundleKey, ResolvedApiType, ResolvedAuthType, # 执行视图
     ResolvedBaseURL, UpstreamProtocol,
   }
                                 ↓
scoped_cb / latency_shadow / override(scope 维度,路径不进)
                                 ↓
transport / sse_transport(全部按 plan.BundleKey + plan.UpstreamProtocol 工作)
   - fast-path:plan.UpstreamProtocol 决定
   - chat/embed adapter:ResolveByBundle(plan.BundleKey)
   - SSE parser:selectStreamParser(plan.UpstreamProtocol)
   build outbound → write rc.ExecutedBundleKey / ExecutedApiType
                                 ↓
executor 错误归一化:respkg.Normalize(plan.BundleKey, ...)
                                 ↓
responder fast-path / transform / response adapter
   - 全部读 rc.ExecutedBundleKey,不再调 ResolveAdapterKey(rc.ProviderID)
```

## 8. 实施分解(v3.2 重估,~12d)

| 子任务 | 工作量 | 依赖 |
|---|---|---|
| **AN.1** ProviderInfo.ApiTypes schema + EffectiveBindings + ResolveBinding 方法 + 单测(含重叠 prefix / 无匹配 fallback 用例,§4.4.1) | 0.5d | publisher 同步加字段 |
| **AN.2** ProviderSnapshot 接口 + configsync 暴露(§4.2 方案 A);ConfigSnapshot 把 catalog/keypool/providers 三合一 atomic.Value(§4.2.1) | 0.5d | AN.1 |
| **AN.3** AttemptPlan / RequestContext 加 Resolved*/Executed* 字段(含 `ExecutedBaseURL`) + 单测 | 0.5d | AN.2 |
| **AN.4** routing.Planner 签名增 providers 参数,填 plan Resolved* | 1d | AN.3 |
| **AN.5** providerprofile 新 helper `ResolveAPITypeSpec()` + planner / validate / precheck 共用 | 0.5d | AN.1 |
| **AN.6** transport.go 三处迁移(fast-path / embed / chat) + legacy `ensureResolvedExecutionView()` fallback + 新 API `ResolveRequestAdapterByBundle` | 1d | AN.4、AN.5 |
| **AN.7** sse_transport.go 两处迁移(adapter + parser) | 0.5d | AN.6 |
| **AN.8** executor.go 三处迁移(rc.UpstreamProtocol 回灌 / 错误归一化 / wrapStreamWriter) | 0.5d | AN.6 |
| **AN.9** responder.go 两处迁移(fast-path / response adapter)+ rc.ExecutedBundleKey 由 transport 写入 | 1d | AN.6 |
| **AN.10** `rc.UpstreamURL` / `RequestEventAttempt.UpstreamURL` / error log 改记 `ResolvedBaseURL` | 0.5d | AN.6 |
| **AN.11** catalog_loader 停止把 AuthType 烧进 ModelRoute(兼容写入保留) | 0.5d | AN.4 |
| **AN.12** provider_validate + provider_precheck 改 per-binding + duplicate-prefix 检测 + `ResolveAPITypeSpec` 共用(§4.7) + 单测 | 1d | AN.1、AN.5 |
| **AN.13** decoder_responses 明确 Native/Compatible 双语义(§4.8);stateful-only 字段在 Compatible 下 400;`X-Gateway-Responses-Mode` 过渡期 DeprecationWarning(§4.8.1) | 1d | AN.4、AN.6 |
| **AN.14** decoder registry 加 zhipuCodingChatDecoder;adapter zhipu.go 删 InboundPath 文本判断,改读 ResolvedBaseURL | 0.5d | AN.6 |
| **AN.15** UsageEvent 加 `resolved_api_type` 字段(§4.10) + BufferedEmitter 经过 | 0.5d | AN.3 |
| **AN.16** e2e 三场景同 provider 同 key:std/coding/anthropic 三入口 + Responses Native/Compatible 分支 + 重叠 prefix / duplicate prefix 拒启动 + legacy probe fallback 不回归 | 1.5d | 全部 |
| **AN.17** 文档定稿 + 兼容性说明 | 0.5d | 全部 |
| **合计** | **~12d** | |

## 9. 评审决策点

1. **§4.2 方案 A(ProviderSnapshot 注入 planner)** — 推荐;反对意见落到方案 C(catalog 多挂 Providers),+0.5d
2. **§4.5 是否补 legacy fallback `ensureResolvedExecutionView()`** — 推荐补;反对意见是“一次性改完所有 probe/prewarm/test callsite”,工作量和回归风险都更高
3. **§4.7 hard-fail 边界** — 推荐 strict mode 任一 binding 不合法或 duplicate-prefix 即拒启动;反对意见可降级 warn
4. **§4.8 Native vs Compatible 立场** — 推荐“`openai_responses`=Native、`openai`=Compatible,Compatible 遇 stateful 字段直接 400”;反对意见保留 silent downgrade 会继续埋数据丢失雷
5. **§4.4.1 binding 匹配规则** — 推荐"只看 apiPath 最长前缀,前缀长度相同按数组序";若要 inboundProtocol 联合匹配,binding 表达力更强但更难配,+0.5d
6. **§4.8.1 `X-Gateway-Responses-Mode` 过渡期长度** — 推荐 30 天 grace + DeprecationWarning event;反对意见可立即 hard-fail 或永不 hard-fail
7. **§4.8.2 Session affinity 是否引入 binding 维度** — 推荐 Native 不引入、Compatible 不承诺 stateful;反对意见加 binding 后 affinity 更"严格",但目前无场景需要
8. **§4.10 UsageEvent 加 `resolved_api_type` 字段** — 推荐加(切片必备);反对意见会让多协议同 provider 事后分析失明
9. **`providerprofile.ResolveAPITypeSpec()` 是否抽公共 helper** — 推荐抽;反对意见继续散落 `BundleKey/AuthType/Protocol` 三段推导,后续极易漂移

## 10. 与现有架构的关系

| 现有机制 | 本设计影响 |
|---|---|
| `api_type` driven bundle 选择(PR-22AE) | **保留** — binding.ApiType 仍是 bundle 选择唯一来源 |
| scoped CB(`scoped_cb.go`) | scope key 格式**零改动**;accountModel vestigial,本 PR 不处理 |
| KeyPool / KeyStrategy / 限流 engine | **零改动** |
| ingress decoder registry | **+N 行** + decoder_responses 默认行为变更(§4.8) |
| `internal/upstream/adapter.go` Resolve* 系列 | **保留 + 加 ByBundle 变体** — 老 API 给 catalog/probe;主路径走 ByBundle |
| `internal/upstream/transport.go` + `sse_transport.go` | **fast-path / chat / embed / SSE adapter / SSE parser 五处全迁** |
| `internal/dispatch/executor.go` | binding 回灌 + 错误归一化 + SSE transform adapter 选择 + 实际 URL 回灌 |
| `internal/response/responder.go` | fast-path guard + ResponseAdapter 选择两处改 |
| `cmd/gateway/provider_validate.go` + `provider_precheck.go` | per-binding 校验 |
| PR-22AG(`plan.InboundPath` + zhipu.go 分支) | **替换** — 字段保留,分支逻辑迁移到 binding |
| PR-22AL(Anthropic 兼容入口 decoder) | **保留** |
| `account_id` / accountModel | **不动也不复活**(§2.5) |
| `X-Gateway-Responses-Mode: native` header | **退役**(§4.8) |
| catalog_loader 的 `AuthType` 字段 | **从 ModelRoute 移除**(运行时不读,wire 兼容期保留) |

---

## 11. 修订关键差异

### v2 → v3

| v2 | v3 修正 |
|---|---|
| "planner 调 provider.ResolveBinding 即可" — 没说 provider 数据从哪来 | §4.2 给出 ProviderSnapshot 注入方案 + 拒绝其他两个 |
| 迁移面只列了 transport :396/:434、responder :337 三处 | §4.5 完整 11 处清单:transport fast-path / SSE 双线 / executor 两处 / responder fast-path 全纳入 |
| provider 启动检查只说"校验 enum" | §4.7 strict mode + per-binding profile/bundle 完整性预检 |
| `/v1/responses` 配置只画到 binding 绑 openai_responses | §4.8 binding=openai_responses 强制 Native passthrough;`X-Gateway-Responses-Mode` header 退役;若 binding 解析 fallback 到 openai chat 需明示降级 |
| 工作量 ~7d | ~10d(增 AN.5/6/7/8/11 迁移面 + AN.10 per-binding 预检) |

### v3 → v3.1

| v3 漏 | v3.1 补 |
|---|---|
| 没说 ProviderSnapshot 与 catalog/keypool 怎么同步 | §4.2.1 三者塞进同一个 ConfigSnapshot 单次 atomic.Value swap;request 入口 Current() 一次,planner 内部不再二次 Load |
| 没说 binding 命中规则细节(重叠 / 无匹配 / duplicate) | §4.4.1 严格四步:命中集合 → 最长前缀 → 数组序 → fallback ApiType 单值 → 异常 NoRetry;§4.7 precheck 拒 duplicate-prefix |
| 没说 decoder 和 binding 的关系,容易被读成同层冲突 | §4.6.1 两层独立路由对照表 + 典型流水 + "前缀重叠不冲突"明示 |
| `X-Gateway-Responses-Mode` 直接说"退役",没说存量怎么过渡 | §4.8.1 30 天 grace + DeprecationWarning event 去重 + 环境变量调长度 / 立即 strict |
| 没回答 Responses session affinity 怎么和 binding 配合 | §4.8.2 affinity key 不变(同 provider 同 key 单 binding 命中) |
| 跨 binding 共享物理 key 的 auth 派生没说 | §4.8.3 ResolvedAuthType 由 binding.ApiType 决定,key 形态自适应是 adapter 内部事,二者不冲突 |
| UsageEvent 缺 binding 切片维度 | §4.10 加 `resolved_api_type` 字段;`api_path`(inbound)+ `resolved_api_type`(outbound)双视角 |
| 工作量 ~10d | ~11d(+AN.13 UsageEvent 字段) |

### v3.1 → v3.2

| v3.1 漏 | v3.2 修正 |
|---|---|
| `executor.wrapStreamWriter` 仍按 provider 选 SSE transform adapter | §4.5 第 10 行纳入迁移,避免 stream path 继续按旧 bundle 走 |
| 事件/日志里的 `UpstreamURL` 仍会丢协议级 path 根 | §4.3 增 `ExecutedBaseURL`,§4.5 第 11/12 行统一改为记真实 resolved base |
| legacy probe/prewarm/test callsite 会因 plan 缺 Resolved* 直接断掉 | §4.5.1 增 `ensureResolvedExecutionView()` 兼容兜底,把主链路闭环与历史夹具清理解耦 |
| planner / precheck / validator 各自拼 `BundleKey/AuthType/Protocol` 容易漂移 | §4.3.1 / §4.7 统一收敛到 `providerprofile.ResolveAPITypeSpec()` |
| `/v1/responses` 之前只强调 Native,没把 Compatible 的合法边界说清 | §4.8 改成显式双语义: `openai_responses`=Native,`openai`=Compatible,Compatible 遇 stateful 字段直接 400 |
| 工作量 ~11d | ~12d(+legacy fallback、实际 URL 回灌、Responses 双语义收敛) |
