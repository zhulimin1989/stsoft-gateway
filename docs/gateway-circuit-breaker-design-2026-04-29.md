# Gateway 熔断粒度问题与建议方案

日期：2026-04-29

## 1. 目标

本文档整理两部分内容：

1. 当前网关在熔断设计上的主要问题，以及代码证据。
2. 面向分布式企业级模型 API 转发网关，在 `provider`、`model`、`account`、`key` 这几个维度上，更合理的熔断粒度方案。

说明：

- 本文基于当前兼容性测试过程中观察到的真实现象整理。
- 本文不修改网关代码，只做现状分析与方案设计。
- 本文先不讨论 `RPM/TPM`，只讨论可用性熔断。

## 2. 当前测试中暴露出的典型现象

在 Anthropic 官方模型测试里，曾出现如下现象：

- 同一批模型中，部分模型请求成功，部分模型返回 `503 No available provider for model`
- 后续重复测试时，之前成功的模型也可能再次返回同样的 `503`
- Redis 中可见 `gw:health:states = {'anthropic': 'open'}`

这说明问题不只是“模型名写错”，更像是网关内部把某些失败放大成了上层整体不可用。

## 3. 当前实现的主要问题

### 3.1 主熔断粒度过粗：当前是 `provider` 级

当前健康过滤只看 `providerID`，不看 `model/account/key`。

代码证据：

- 健康过滤通过 `providerID` 判断是否可用：
  - [interfaces.go](/mnt/d/github/tokenplatform-gateway/internal/routing/interfaces.go#L66)
  - [interfaces.go](/mnt/d/github/tokenplatform-gateway/internal/routing/interfaces.go#L93)
- `HealthFilter.Filter()` 过滤路由时，直接拿 `r.ProviderID` 做健康判断：
  - [interfaces.go](/mnt/d/github/tokenplatform-gateway/internal/routing/interfaces.go#L93)

影响：

- 某个模型局部故障，可能误伤整个 provider
- 某个账号或某把 key 出问题，可能误伤同 provider 下其他正常流量
- 对企业级多账号、多 key、多模型场景不够精细

### 3.2 失败统计也是 `provider` 级，容易把局部问题升级成全局问题

executor 在记录成功/失败时，调用的是：

- `RecordSuccess(plan.ProviderID)`
- `RecordFailure(plan.ProviderID)`

代码证据：

- [executor.go](/mnt/d/github/tokenplatform-gateway/internal/dispatch/executor.go#L231)

影响：

- 某个 `model`
- 或某个 `account`
- 或某个 `key`

只要产生连续 5xx / timeout，就会累计到整个 `provider` 的熔断窗口里。

### 3.3 planner 的错误出口过于粗糙，很多原因都会变成同一个 `503`

当前 planner 过滤后，如果候选路由为空，就直接返回 `ErrNoAvailableProvider`。

代码证据：

- 过滤后为空直接返回：
  - [planner.go](/mnt/d/github/tokenplatform-gateway/internal/routing/planner.go#L92)
- 上层统一映射为 `503 no_available_provider`：
  - [dispatch.go](/mnt/d/github/tokenplatform-gateway/internal/dispatch/dispatch.go#L194)

影响：

- 看见 `503 No available provider for model` 时，无法直接区分到底是：
  - 模型未配置
  - provider 熔断
  - account 不可用
  - key 全部失效
  - key 正在 cooling
  - 路由策略导致无候选

这会显著增加排障成本。

### 3.4 分布式状态同步存在设计风险

`HealthState.SetState()` 明确不会触发 `onStateChange`，目的是避免循环发布。

代码证据：

- `SetState()` 注释明确写了 “Does NOT trigger onStateChange”：
  - [health_prober.go](/mnt/d/github/tokenplatform-gateway/internal/runtime/health_prober.go#L96)
- Redis 和 PubSub 同步挂在 `SetStateChangeCallback()` 上：
  - [wire_dispatch.go](/mnt/d/github/tokenplatform-gateway/cmd/gateway/wire_dispatch.go#L101)
- `health_checker` 在 open probe 成功后，直接 `SetState(..., StateHalfOpen)`：
  - [health_checker.go](/mnt/d/github/tokenplatform-gateway/internal/runtime/health_checker.go#L124)
- 跨节点订阅收到状态更新后，也是直接 `SetState()`：
  - [config_subscriber.go](/mnt/d/github/tokenplatform-gateway/internal/runtime/config_subscriber.go#L431)

影响：

- 某些状态变化可能只更新本节点内存，不同步到 Redis / PubSub
- 新节点或其他节点看到的状态，可能和本节点不一致
- 单节点问题会放大成分布式一致性问题

### 3.5 探活语义偏弱，无法代表真实可转发能力

当前主动探活只是对 provider `base_url` 发一个 `GET`，只要不是网络错误或 `5xx`，就认为可达。

代码证据：

- 探活逻辑：
  - [health_checker.go](/mnt/d/github/tokenplatform-gateway/internal/runtime/health_checker.go#L139)

影响：

- `base_url` 可达，不等于该模型可用
- `base_url` 可达，不等于该协议路径可用
- `base_url` 可达，不等于账号 / key / 模型路由真的可用

对于模型网关来说，这种探活更像“网络连通性检查”，不是“请求链路健康检查”。

## 4. 现状评价

如果这是一个单节点、低并发、少量 provider 的轻量网关，当前 `provider` 级熔断可以工作，优点是实现简单。

但如果目标是“分布式企业级模型 API 转发网关”，当前设计不够合理，主要原因是：

1. 粒度过粗，局部异常会误伤大范围流量。
2. 错误归因过粗，`503` 不能直接定位根因。
3. 状态同步链路不统一，分布式一致性有风险。
4. 探活只验证网络层，不验证模型服务层。

结论：

- `provider` 级熔断可以保留
- 但只能作为最后一道兜底
- 不能作为主熔断粒度

## 5. 更合理的熔断设计

## 5.1 先纠正建模方式

`provider > model > account > key` 这个表达有助于讨论层级，但在系统实现里不能把它理解成单链父子树。

更准确的理解是：

- `provider` 是供应商维度
- `model` 是模型维度
- `account` 是账号维度
- `key` 是密钥维度

其中 `model` 和 `account` 是正交维度，不是简单父子关系。

因此熔断不应只挂在单一层级上，而应挂在“组合 scope”上。

## 5.2 推荐的主熔断粒度

推荐把主熔断粒度放在：

- `key-route = provider + endpoint/base_url + model + account + key`

这是最小、最真实的执行单元，原因是：

1. 实际发请求时，真正被调用的是某个具体 endpoint 上的某个模型，使用某个具体账号和 key。
2. 可用性问题往往先发生在这里，而不是先发生在整个 provider。
3. 只有先在这个最小粒度上隔离故障，才能避免误伤其他正常流量。

## 5.3 推荐的四层熔断结构

建议同时维护四类熔断 scope：

### A. `key-route`

组成：

- `provider + base_url + adapter/api_version + upstream_model + account_id + key_id`

作用：

- 主熔断粒度
- 一把 key 连续 timeout / 5xx，只熔断这条最小执行链路

适合处理：

- 单 key 失效
- 单 key 网络抖动
- 单 key 账户异常的局部表现
- 某个 key 对某个模型不稳定

### B. `account-model`

组成：

- `provider + base_url + upstream_model + account_id`

作用：

- 某个账号下的某个模型整体异常时，拦截这一组流量

适合处理：

- 账号对该模型无权限
- 该账号下该模型持续 5xx
- 该账号下该模型配置异常

### C. `provider-model`

组成：

- `provider + base_url + upstream_model`

作用：

- 某个 provider 的某个模型全局异常时，拦截这个模型，但不误伤同 provider 其他模型

适合处理：

- 某模型版本发布后异常
- 某模型局部服务退化
- 模型级兼容性变化

### D. `provider-endpoint`

组成：

- `provider + base_url + adapter + api_version`

作用：

- endpoint 级的兜底熔断
- 同一 provider 的不同 endpoint / region / protocol 面应分开看

适合处理：

- 某区域入口故障
- 某协议面不可用
- 整个 endpoint 出现连接或 5xx 故障

## 5.4 `provider` 全局熔断应该如何看待

`provider` 全局熔断不是不能要，而是不该当主粒度。

建议它只用于：

- 同一 provider 下多个 endpoint 同时失败
- 同一 provider 下多个模型同时失败
- 有充分证据表明是整家 provider 整体故障

也就是说：

- `provider` 级熔断应作为最后一道升级后的兜底状态
- 不应因为一个模型、一个账号、一个 key 的失败就直接打到 `provider`

## 6. 错误分类与归属建议

这里先不包含 `RPM/TPM`，只讨论可用性相关错误。

### 6.1 应进入可用性熔断统计的错误

- connect error
- DNS / TLS error
- timeout
- upstream `5xx`

建议：

- 先记入 `key-route`
- 再根据聚合规则决定是否升级到 `account-model`、`provider-model`、`provider-endpoint`

### 6.2 不应直接打 provider 熔断的错误

#### `401 invalid_api_key`

建议：

- 不进入普通熔断窗口
- 直接把该 `key` 标为 `disabled` 或 `quarantined`

#### `403 permission denied / model not allowed`

建议：

- 主要归因到 `account-model`
- 不该打整个 provider 熔断

#### `404 model_not_found / deprecated`

建议：

- 主要归因到 route 配置或模型名配置错误
- 应禁用或标记对应 route
- 不应打 provider 熔断

#### `400 bad_request`

建议：

- 通常归因到客户端参数或网关适配层
- 不应打上游 provider 熔断

### 6.3 `429` 的处理

本文先不展开 `RPM/TPM`，但原则上：

- `429`
- quota
- balance
- throttle

应走独立的 cooling / budget / rate limit 控制链路，不应进入 availability 熔断。

这一点当前实现方向是对的。

## 7. 分布式企业级场景下的设计建议

## 7.1 状态同步必须有统一状态机出口

建议：

- 所有状态迁移都走统一 transition API
- transition API 决定：
  - 内存状态更新
  - 事件发射
  - Redis 持久化
  - PubSub 广播
  - 指标上报

不要再让一部分代码走 `RecordSuccess/RecordFailure`，另一部分直接 `SetState()`。

否则在多节点场景里，状态源会失真。

## 7.2 半开探测必须按最小粒度回流

建议：

- 半开时先只放少量 `key-route` probe
- probe 成功后再逐层恢复到 `account-model`
- 再恢复到 `provider-model`
- 最后才恢复 `provider-endpoint` 或 `provider`

不要一旦 `provider` 半开，就让整家 provider 的所有模型和 key 一起回流。

## 7.3 路由过滤顺序要明确

建议的过滤顺序：

1. route 是否存在
2. model 是否支持
3. endpoint 是否健康
4. provider-model 是否健康
5. account-model 是否健康
6. key-route 是否健康
7. key 是否 cooling / disabled
8. 之后再进入预算、并发、限流等控制

这样更容易解释每一次“为什么没有可用候选”。

## 8. 推荐的总体方案

一句话版本：

- 主熔断放在 `key-route`
- 上层做聚合升级
- `provider` 级只做最后兜底

可执行版本：

1. 主熔断 scope：`key-route`
2. 聚合 scope：`account-model`
3. 再聚合 scope：`provider-model`
4. 兜底 scope：`provider-endpoint`
5. 仅在证据充分时，再升级到 `provider`

## 9. 为什么这个方案更适合企业级网关

相比当前 `provider` 级主熔断，这套方案的优势是：

1. 隔离更精细，局部故障不会轻易放大成全局故障。
2. 多账号、多 key、多模型并存时，可更准确定位问题所在。
3. 对外部客户更友好，成功率更高，误伤更少。
4. 更符合真实上游故障形态：多数问题是局部问题，不是整家 provider 一起挂。
5. 更适合分布式部署，因为不同节点可以围绕统一 scope 做一致的状态同步。

## 10. 本文结论

当前网关的熔断设计，核心问题不是“有没有熔断”，而是：

- 熔断主粒度过粗
- 状态同步链路不统一
- 错误归因不够细

对于分布式企业级模型 API 转发网关，更合理的设计是：

- 不把 `provider` 当成主熔断粒度
- 以 `key-route` 为主熔断单元
- 以 `account-model`、`provider-model`、`provider-endpoint` 做逐层聚合升级
- 把 `provider` 全局熔断保留为最后兜底

这套设计能显著减少误熔断、误伤和排障歧义，更适合真实生产环境。
