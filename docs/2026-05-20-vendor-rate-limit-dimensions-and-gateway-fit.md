# 主流厂商 RPM/TPM 维度与当前网关支撑评估

日期：2026-05-20  
作者：Codex

## 1. 结论先行

这次调研的核心结论有三条：

1. **主流模型厂商并没有统一的 RPM/TPM 作用域。**
   常见维度至少包括：`org/team/project/subscription/workspace/region/model/deployment/key`，还有一部分厂商不是单一 `TPM`，而是 `input TPM / output TPM / total TPM / concurrency / dynamic shared quota`。

2. **当前网关对“key / provider / provider_account / model”这几类传统维度有一定支撑，但抽象层级还不够。**
   目前更像是在支撑“经典 API key 采购路由”场景，而不是完整支撑 OpenAI / Anthropic / Vertex / Azure / Bedrock 这类多层主体、多区域、多部署的真实配额模型。

3. **如果当前目标是做生产级多厂商统一网关，现有实现只能算“部分支撑”，不能算“完整支撑”。**
   尤其不支撑以下高频真实场景：
   - `project + model`
   - `subscription + region + deployment`
   - `input_tpm / output_tpm`
   - `RPS` 而非 `RPM`
   - `dynamic shared quota`
   - `provider_account` 与 `provider` 的严格隔离

---

## 2. 主流厂商的真实维度

下面只整理与网关限流/熔断设计最相关的维度。

### 2.1 OpenAI

- 常见维度：`organization / project / model`
- 特征：
  - 官方文档明确存在 organization / project 维度的 rate limits
  - `ProjectRateLimit` 对象本身就带 `model`、`max_requests_per_1_minute`、`max_tokens_per_1_minute`
  - 同一组织内，不同 project 可单独配置，不同 model 额度也不同
- 对网关的含义：
  - 不能只做 `provider + key`
  - 至少要能表达 `project + model`

### 2.2 Anthropic

- 常见维度：`organization / workspace / model class`
- 特征：
  - Anthropic 不是单一 `TPM`，而是 `ITPM`（input tokens per minute）与 `OTPM`（output tokens per minute）
  - workspace 可以承接更细粒度的管理与预算边界
  - 某些限制更接近 model class，而不是单个 model id
- 对网关的含义：
  - 单一 `TPM` 抽象不够
  - 需要至少支持 `input_tpm` / `output_tpm`

### 2.3 Gemini API（Google AI Studio）

- 常见维度：`project / model`
- 特征：
  - 官方文档强调很多 limit 是 `per project`
  - 同时按 model variant 区分 RPM / TPM / RPD
- 对网关的含义：
  - key 往往只是鉴权材料，不是额度主体
  - 应优先表达 `project + model`

### 2.4 Vertex AI Gemini

- 常见维度：`project / region / base model`
- 特征：
  - Generative AI quotas 通常是 project + region 生效
  - 还会区分 base model
  - 新模型里存在 `DSQ`（Dynamic Shared Quota，动态共享配额），不是简单固定 TPM 桶
- 对网关的含义：
  - 需要 `region` 作为一等维度
  - 还要给“非固定桶”模型留扩展位

### 2.5 Azure OpenAI

- 常见维度：`subscription / region / model or deployment type`
- 特征：
  - Azure 的额度是典型 `subscription + region + deployment/model_type`
  - 同一个 subscription 不同 region 可以是不同额度池
  - deployment 是真实运维对象，不只是 model 名字别名
- 对网关的含义：
  - 不能只把 Azure 当成 `provider=openai_compatible`
  - 需要一等支持 `region` 与 `deployment`

### 2.6 AWS Bedrock

- 常见维度：`region / model / inference mode`
- 特征：
  - 按 model 计数，但还区分 `on-demand / cross-region / global cross-region`
  - 部分模型的 token burn-down 规则不是 1:1
- 对网关的含义：
  - 需要 `inference mode`
  - `TPM` 不能默认等于 “总 token 简单累加”

### 2.7 xAI

- 常见维度：`team / model`
- 特征：
  - 团队是主体，model 是限制维度
  - token 统计口径包含 prompt / completion / reasoning / cached prompt tokens
- 对网关的含义：
  - 需要把“额度主体”与“鉴权 key”解耦

### 2.8 Mistral

- 常见维度：`organization / workspace`
- 特征：
  - 常见指标不是 `RPM`，而是 `RPS + TPM + 月额度`
  - token 通常按 input + output 合并
- 对网关的含义：
  - 统一抽象不能写死为 `RPM`
  - 需要支持 window 可变，甚至直接支持 `RPS`

### 2.9 DeepSeek

- 常见维度：更偏 `concurrency / 动态负载`
- 特征：
  - 官方公开文档更偏“按 server load 动态限制 user concurrency”
  - 不是典型固定 RPM/TPM 模式
- 对网关的含义：
  - 并发控制必须是一等能力
  - 不应强行套成固定 RPM / TPM

### 2.10 Cohere

- 常见维度：`endpoint / key / input volume`
- 特征：
  - 不同 endpoint 的限制口径不同
  - 有的按 requests/min，有的按 inputs/min
- 对网关的含义：
  - endpoint-sensitive 限流要有表达能力

---

## 3. LiteLLM / OpenRouter 是怎么做的

这一节单独看生态产品，因为它们对“统一抽象层”的设计很有参考价值。

### 3.1 LiteLLM（开源）

LiteLLM 的特点不是“只做 provider key 限流”，而是把**业务主体层级**做得比较全。

从现有调研与其公开资料看，LiteLLM 的关键做法是：

- 主体层级较完整：`organization -> team -> project -> virtual key -> end user`
- 预算与限流是多层叠加，而不是只看单个 key
- `rpm_limit / tpm_limit / max_budget / soft_budget` 能挂在 team / user / key 等多个主体上
- 预算与花费分离：
  - pre-call 做 reservation / guard
  - post-call 做真实 spend update
- 既有“主体预算”，又有“速率限制”，两者不是一回事

它的启发非常明确：

1. **鉴权 key 不等于额度主体**
2. **project/team/workspace 一类主体要成为一等公民**
3. **预算、速率、并发应拆开建模**

### 3.2 OpenRouter（商业聚合平台，非开源）

OpenRouter 不是给你一套开源网关内核，而是直接给一个统一聚合服务。

它的做法更偏“把上游复杂性吞掉，再向下游暴露统一抽象”：

- 客户端只面对一个统一 API key 与一个统一入口
- provider routing、fallback、优先级、数据策略对调用方可见
- 上游多 provider 的真实额度复杂性主要由 OpenRouter 自己在内部吸收

它给当前网关的启发是：

1. **下游接口可以简单，但内部抽象必须更复杂**
2. **provider routing 应该显式产品化，而不只是内部实现**
3. **当平台替用户管理多上游时，内部的“额度主体”与“实际 provider key”必须分层**

---

## 4. 推荐的统一抽象

如果目标是支撑上述主流厂商，建议把限流/预算主体抽象成下面这组字段。

### 4.1 额度主体

- `owner_scope_type`
  - 可选：`org / team / workspace / project / subscription / provider_account / provider / key`
- `owner_scope_id`
  - 真实主体标识

### 4.2 区域 / 部署 / 模型

- `region`
- `deployment_id`
- `model_scope_type`
  - 可选：`logical_model / upstream_model / model_class / base_model / deployment`
- `model_scope_id`

### 4.3 指标

- `metric`
  - 可选：`rpm / rps / input_tpm / output_tpm / total_tpm / cc / amount_usd`
- `window`
  - 如 `1s / 60s / 1m / 1h`
- `control_semantic`
  - 如 `window_reject / lease / accumulate_record / hard_cutoff / dynamic_shared_quota`

### 4.4 计量口径

- `token_count_basis`
  - 可选：`input_only / output_only / input_plus_output / provider_defined`
- `mode`
  - 可选：`on_demand / cross_region / global_cross_region / batch / realtime`

这个抽象的关键点是：

- **主体** 与 **模型** 解耦
- **限速指标** 与 **预算指标** 解耦
- **固定窗口** 与 **动态共享额度** 解耦
- **key** 只是主体的一种，不再默认是唯一主体

---

## 5. 当前网关代码的实际设计

这一节只讲代码里现在已经存在的设计，不讲理想状态。

### 5.1 Admission 侧：支持较通用的业务主体

当前统一策略合同 `EffectivePolicy` 已经支持：

- scopes：`key / app / tenant / workspace / provider / provider_account / model`
- metrics：`token / tokens / tokens_total / request / amount_usd / rpm / tpm / cc`

代码见：

- `internal/model/policy.go:35`
- `internal/model/policy.go:37`
- `internal/model/policy.go:38`

并且 admission 侧对业务维度是相对泛化的：

- 业务侧 scope 通过 `rc.ScopeAttrs` 做匹配
- 非内建 scope 可以通过 `scope + "_id"` 的约定方式承接

代码见：

- `internal/auth/quota_policy_runtime.go:216`
- `internal/auth/quota_policy_runtime.go:224`

这意味着：

- 在“用户侧 / 业务侧”策略匹配逻辑上，当前网关具备一定泛化能力
- 但 **策略 schema 本身的 allowed scope 仍然是硬编码白名单**，也就是当前真正可用的 scope 还是 `key / app / tenant / workspace / provider / provider_account / model`
- 换句话说：`ScopeAttrs` 比较泛化，但 `EffectivePolicy.Scope` 还不够泛化；像 `project / region / subscription / team` 这类主体，当前不能直接作为正式 policy scope 落地

### 5.2 Procurement 侧：核心主体仍然偏窄

真正进入 provider 调用链路后，`AttemptPlan` 当前只是一组比较传统的字段：

- `ProviderID`
- `AccountID`
- `KeyID`
- `BaseURL`
- `LogicalModel`
- `UpstreamModel`
- `RPMLimit`
- `TPMLimit`

代码见：

- `internal/model/attempt.go:7`
- `internal/model/attempt.go:19`

这意味着 procurement 侧当前的第一性主体其实还是：

- `provider`
- `provider_account`
- `key`
- `model`

而不是：

- `project`
- `subscription`
- `team`
- `deployment`
- `region`
- `inference mode`

### 5.3 Provider gate：当前真正落地的作用域

provider 侧 gate 当前主要做这几类事：

1. `provider` 并发
2. `provider_account` 并发
3. `provider / provider_account / model` 的 RPM/TPM/budget
4. `upstream_key` 的 RPM/TPM

代码见：

- `internal/providerctl/provider_cc_gate.go:15`
- `internal/providerctl/provider_cc_gate.go:61`
- `internal/providerctl/combined_gate.go:84`
- `internal/providerctl/platform_policy_runtime.go:57`
- `internal/providerctl/combined_gate.go:272`

也就是说，当前 procurement 控制面的“真实支持矩阵”大致是：

| 维度 | 当前状态 | 说明 |
| --- | --- | --- |
| key | 支撑 | `RPMLimit/TPMLimit` + cooling |
| provider | 支撑 | gate / concurrency / CB |
| provider_account | 部分支撑 | 有代码路径，但数据面有缺口 |
| model | 支撑 | 已有 model RPM/TPM |
| workspace/project/team/subscription | 不支撑为 procurement 一等主体 | 只能停留在 admission 或自定义 attrs |
| region | 仅路由合规层弱支撑 | 不是 provider 限流主体 |
| deployment | 不支撑为一等额度主体 | Azure 只是把 deployment 塞进 URL/path |
| input_tpm / output_tpm | 不支撑 | 只有单一 TPM |
| rps | 不支撑 | 当前主要是 RPM |
| DSQ / 动态共享额度 | 不支撑 | 当前模型是固定窗口 reject |

### 5.4 Region 只在“路由合规”里出现，不是限流主体

当前代码里 `region` 更多用于：

- 路由合规筛选
- 多 region latency shadow / shadow metrics

代码见：

- `internal/model/route_policy.go:40`
- `internal/routing/policy_filter.go:180`

但 provider gate / key gate / procurement policy 并没有把 `region` 作为 Redis key 的一等组成部分。  
所以对于 Azure / Vertex / Bedrock 这类真实 `region` 额度主体，当前设计是不够的。

### 5.5 Deployment 只体现在 URL/路径，不是额度实体

以 Azure 为例，当前代码会把 deployment 编进 URL path：

- `.../openai/deployments/{deployment}/chat/completions`

代码见：

- `internal/upstream/protocol/chat/azure.go:16`
- `internal/upstream/protocol/embed/azure.go:16`

但 deployment 并没有在 `AttemptPlan` 中成为单独的额度主体字段。  
这意味着：

- 可以“请求正确发出去”
- 但不能“按 deployment 正确限流/配额/熔断”

这两件事不是一回事。

---

## 6. 当前实现的关键缺口

### 6.1 `provider_account` 在数据面没有真正站稳

虽然代码层有 `AccountID`、`provider_account` scope、`account_cc_gate`，但 key pool 装载时没有把 account_id 真实灌进来：

- `PoolKey` 有 `AccountID`
- `KeyPoolEntry` 没有 `account_id`
- `catalog_loader` 组装 `PoolKey` 时也没有赋值

代码见：

- `internal/model/model_catalog.go:57`
- `internal/configsync/types.go:147`
- `internal/configsync/catalog_loader.go:331`

这直接导致两个问题：

1. `provider_account` 这层很多时候会退化为空字符串主体
2. 以 account 为边界的限流/熔断隔离失真

### 6.2 `provider_account` Redis key 没带 provider namespace

当前 provider account 并发 key 是：

- `gw2:cc:provider_account:{aid}:cc:count`

代码见：

- `internal/providerctl/provider_cc_gate.go:62`
- `internal/providerctl/provider_cc_gate.go:85`

这意味着如果两个 provider 使用了同名 account id，理论上会发生串扰。  
对于真实多厂商环境，这个设计不稳。

### 6.3 `model` 级限流当前是跨 provider 聚合的

当前 model RPM / TPM 的计数 key 只按 model 建，不带 provider：

- `gw2:rl:model:{model_id}:rpm:...`
- `gw2:rl:model:{model_id}:tpm:...`

代码见：

- `internal/providerctl/model_rpm_gate.go:17`
- `internal/providerctl/model_rpm_gate.go:45`
- `internal/providerctl/tpm_gate.go:22`
- `internal/providerctl/tpm_gate.go:54`

这意味着：

- 如果你的设计目标是“平台全局 model 额度”，这个行为是成立的
- 如果你的设计目标是“每个 provider 下该 model 的独立额度”，那当前实现就不对

这也是为什么当前网关**不适合直接映射** Azure / Vertex / Bedrock 一类“region/provider/deployment 分桶”的供应商额度。

### 6.4 指标体系还停留在 `rpm / tpm / cc`

当前允许的 metric 集只有：

- `rpm`
- `tpm`
- `cc`
- 再加若干 quota/budget 口径

代码见：

- `internal/model/policy.go:38`

这不够表达：

- `input_tpm`
- `output_tpm`
- `rps`
- `dynamic_shared_quota`
- `tokens_burndown_multiplier`

所以 Anthropic / Mistral / Bedrock / Vertex 的一些真实能力现在都只能“近似映射”，不能“正确表达”。

### 6.5 熔断 scope 也偏旧世界

当前 `ScopedCB` 的四层是：

- `keyRoute`
- `accountModel`
- `providerModel`
- `providerEndpt`

代码见：

- `internal/runtime/scoped_cb.go:54`

这套设计适合传统 `provider/account/key/model` 世界，但不适合：

- `project + model`
- `subscription + region + deployment`
- `team + model_class`

尤其 `providerEndpt` 只按 `provider + baseURL` 聚合，粒度偏粗：

- `internal/runtime/scoped_cb.go:520`

---

## 7. 按厂商看：当前网关是否支撑

### 7.1 OpenAI

- 结论：**部分支撑**
- 已支撑：
  - `key`
  - `model`
  - 一定程度的 `provider`
- 缺失：
  - `project` 不是 procurement 一等主体
  - `organization/project/model` 三层关系没有显式表达

### 7.2 Anthropic

- 结论：**弱部分支撑**
- 已支撑：
  - 可近似表达 `model`
  - 可近似表达单一 `TPM`
- 缺失：
  - `input_tpm / output_tpm`
  - `workspace/org` 作为 procurement 额度主体
  - `model_class` 的一等表达

### 7.3 Gemini API

- 结论：**部分支撑**
- 已支撑：
  - `model`
  - `key` 级限流
- 缺失：
  - `project` 作为真实主体

### 7.4 Vertex AI Gemini

- 结论：**不充分**
- 缺失关键项：
  - `project`
  - `region`
  - `base_model`
  - `DSQ`

### 7.5 Azure OpenAI

- 结论：**不充分**
- 已支撑：
  - 请求协议与 URL 组合层面能打到 deployment
- 缺失：
  - `subscription`
  - `region`
  - `deployment` 作为额度主体

### 7.6 AWS Bedrock

- 结论：**不充分**
- 缺失：
  - `inference mode`
  - 非 1:1 token burn-down
  - `region + model + mode` 的复合主体

### 7.7 xAI

- 结论：**部分支撑**
- 已支撑：
  - `model`
  - 单一 TPM 近似
- 缺失：
  - `team` 作为 procurement 一等主体
  - reasoning/cache token 的精确限流语义

### 7.8 Mistral

- 结论：**部分支撑但口径不准**
- 已支撑：
  - TPM 近似
- 缺失：
  - `RPS`
  - `organization/workspace`

### 7.9 DeepSeek

- 结论：**部分支撑**
- 已支撑：
  - 并发限制能力存在
- 缺失：
  - 与 provider 实际动态负载模型的直接映射

### 7.10 LiteLLM / OpenRouter 对标

- 对 LiteLLM：
  - 当前网关在“provider 采购侧控制”上已有雏形
  - 但在 `org/team/project/key/end_user` 这类多层主体建模上明显更弱
- 对 OpenRouter：
  - 当前网关协议路由能力逐渐接近“聚合层”
  - 但“供应商真实额度抽象 + 对下游统一产品化”还差一层完整的数据模型

---

## 8. 是否支撑：最终判断

如果问题是：  
**“当前网关能不能支撑主流模型厂商真实的 RPM/TPM/并发维度？”**

我的判断是：

- **能支撑一部分**
  - `provider / key / model / provider_account(理论上)` 这类传统维度
- **但不能完整支撑**
  - `project`
  - `subscription`
  - `region`
  - `deployment`
  - `model_class`
  - `input_tpm / output_tpm`
  - `rps`
  - `dynamic shared quota`

所以更准确的表述应当是：

> 当前网关适合“传统 provider/key 采购路由场景”，  
> 但还不够支撑“多厂商真实额度语义的统一抽象”。

---

## 9. 建议的改造优先级

### P0：先把现有抽象站稳

1. 补齐 `provider_account` 数据链路
   - `KeyPoolEntry` 增加 `account_id`
   - `catalog_loader` 正确填充 `PoolKey.AccountID`

2. 给 `provider_account` 的 Redis key 加上 `provider_id`
   - 避免跨 provider 串扰

3. 明确 `model` 级限流到底是：
   - 平台全局 model
   - 还是 provider 内 model

### P1：补齐一等主体

1. 在 procurement 侧引入明确字段：
   - `OwnerScopeType`
   - `OwnerScopeID`
   - `Region`
   - `DeploymentID`
   - `Mode`

2. 把 Azure / Vertex / Bedrock 的真实主体从“字符串暗含”改成“字段显式建模”

### P2：扩展指标体系

1. 增加：
   - `input_tpm`
   - `output_tpm`
   - `rps`
   - `dynamic_shared_quota`

2. 为 Bedrock / Anthropic 保留 token 计量口径字段

### P3：重做 CB / 限流 scope 模型

1. 熔断 scope 不再只围绕：
   - key/account/provider/model/base_url

2. 而应允许围绕：
   - `owner + region + deployment + model`

---

## 10. 参考资料

### 厂商官方资料

- OpenAI rate limits
  - https://platform.openai.com/docs/guides/rate-limits
  - https://developers.openai.com/api/reference/resources/admin/subresources/organization/subresources/projects/subresources/rate_limits
- Anthropic rate limits
  - https://platform.claude.com/docs/en/api/rate-limits
- Gemini API rate limits
  - https://ai.google.dev/gemini-api/docs/rate-limits
- Vertex AI quotas
  - https://cloud.google.com/vertex-ai/generative-ai/docs/quotas
  - https://cloud.google.com/vertex-ai/generative-ai/docs/quotas-by-region-model
- Azure OpenAI quotas
  - https://learn.microsoft.com/en-us/azure/foundry/openai/quotas-limits?view=doc-intel-4.0.0
- AWS Bedrock quotas
  - https://docs.aws.amazon.com/bedrock/latest/userguide/quotas-token-burndown.html
  - https://docs.aws.amazon.com/bedrock/latest/userguide/quotas-increase.html
- xAI rate limits
  - https://docs.x.ai/developers/rate-limits
- Mistral tiers / limits
  - https://docs.mistral.ai/admin/user-management-finops/tier
- DeepSeek rate limit
  - https://api-docs.deepseek.com/quick_start/rate_limit/
- Cohere rate limits
  - https://docs.cohere.com/v2/docs/rate-limits

### 生态产品

- LiteLLM
  - https://docs.litellm.ai/
  - https://github.com/BerriAI/litellm
- OpenRouter
  - https://openrouter.ai/docs/
  - https://openrouter.ai/docs/features/provider-routing

### 仓库内已有调研

- `docs/modelrouter-research/litellm.md`
- `docs/modelrouter-research/openrouter.md`
- `docs/竞品/litellm-quota-analysis.md`


---


## 1. 目标

本文解决的问题是：

> 网关如何在**不把业务语义硬编码进运行时**的前提下，动态支撑  
> `organization -> team -> project -> key -> end_user`  
> 以及未来任意类似组合与扩展。

这里的“不强关联业务语义”指的是：

- 网关运行时不写：
  - `if scope == "team" { ... }`
  - `if project 属于 org 则 ...`
  - `if end_user 走另一套限流 ...`
- 网关不现场爬业务树，不在热路径上做层级推导
- 网关只执行**编译后的通用主体合同**

---

## 2. 一句话方案

核心方案是：

> **控制面维护主体图（subject graph），编译成网关可执行投影（runtime projection）；  
> 网关只消费“主体集合 + 资源绑定 + 统一策略”，不理解 organization/team/project 的业务含义。**

换句话说：

- **业务语义在控制面**
- **执行语义在网关**

---

## 3. 设计原则

### 3.1 主体与业务名词解耦

`organization`、`team`、`project`、`key`、`end_user` 都只是不同的 `subject_type`，而不是代码分支。

网关统一只认：

- `subject_type`
- `subject_id`

例如：

```json
{"type":"organization","id":"org_a"}
{"type":"team","id":"team_b"}
{"type":"project","id":"proj_123"}
{"type":"key","id":"key_789"}
{"type":"end_user","id":"user_456"}
```

### 3.2 层级关系只在控制面求闭包

业务树：

```text
organization -> team -> project -> key
```

运行时不要在网关里现查：

- `project` 的父是谁
- `team` 的祖先是谁
- `org` 下有哪些 key

这些都应由控制面在发布 key / policy / topology 时编译展开。

### 3.3 metric / semantic 固定，scope 动态

网关代码真正应该固定的是：

- `rate_limit`
- `concurrency`
- `quota`
- `budget`

以及：

- `window_reject`
- `lease`
- `hard_cutoff`
- `accumulate_record`

而**不应固定**的是：

- `organization`
- `team`
- `project`
- `subscription`
- `department`
- `channel`
- `environment`

也就是：

- **metric / semantic 是代码驱动**
- **scope / subject 是数据驱动**

### 3.4 请求动态主体单独注入

`end_user` 这类主体通常不是 key 的静态归属，而是请求时带入的动态信息。

因此要明确区分：

- 静态主体：来自 key / control-plane binding
- 动态主体：来自 request headers/body/metadata

---

## 4. 推荐的统一抽象

建议把运行时抽象拆成 4 个对象。

## 4.1 SubjectRef

表示一个主体节点。

```json
{
  "type": "project",
  "id": "proj_123"
}
```

建议约束：

- `type`：短字符串，控制面定义
- `id`：稳定 ID，不使用展示名

### 4.1.1 设计要点

- 不要求网关知道 `project` 的特殊含义
- 只要求 `type + id` 可稳定拼接 runtime key

---

## 4.2 ResolvedSubjects

表示“一次请求最终命中的主体闭包”。

示例：

```json
[
  {"type":"organization","id":"org_a"},
  {"type":"team","id":"team_b"},
  {"type":"project","id":"proj_123"},
  {"type":"key","id":"key_789"},
  {"type":"end_user","id":"user_456"}
]
```

来源分两部分：

1. 静态部分
   - 由控制面在 key 投影中给出
2. 动态部分
   - 由请求进入时从 body/header/metadata 注入

### 4.2.1 静态与动态的边界

静态主体通常包括：

- organization
- team
- project
- key

动态主体通常包括：

- end_user
- region_override
- custom_user_group

---

## 4.3 ResourceBinding

这个结构你们已经有雏形，见 `internal/model/resource_binding.go`。

建议把它正式定义为：

> “一条可直接执行的主体资源合同”

示例：

```json
{
  "binding_id": "rl.project.proj_123.rpm.1m",
  "scope_type": "project",
  "scope_id": "proj_123",
  "metric": "rpm",
  "unit_kind": "request",
  "state_semantic": "window_reject",
  "reservation_mode": "count",
  "source_policy_id": "policy.project.proj_123.rpm",
  "lineage_role": "ancestor"
}
```

建议字段语义：

- `scope_type`
  - 主体类型，如 `organization/team/project/key/end_user`
- `scope_id`
  - 主体 ID
- `metric`
  - `rpm / tpm / input_tpm / output_tpm / cc / amount_usd`
- `state_semantic`
  - `window_reject / lease / hard_cutoff / accumulate_record`
- `reservation_mode`
  - 如 `count / hold / reserve / settle_only`
- `lineage_role`
  - 如 `self / ancestor / request_dynamic`

### 4.3.1 为什么 binding 必须是执行合同

如果 binding 只是“辅助信息”，那 runtime 还是会退回到：

- 根据 scope 再查 policy
- 再拼 key
- 再决定怎么执行

这会把运行时复杂度拉回来。

正确做法应该是：

- control-plane 先编译好 binding
- runtime 拿到 binding 就能执行

---

## 4.4 EffectivePolicy

`EffectivePolicy` 保留，但角色要收敛：

- 它是**策略定义合同**
- `ResourceBinding` 是**执行合同**

也就是：

- `EffectivePolicy` 负责“规则是什么”
- `ResourceBinding` 负责“这次请求到底执行到哪个主体上”

---

## 5. 三层架构

推荐整体架构分 3 层。

## 5.1 Subject Graph（控制面真相层）

控制面维护主体图：

```text
SubjectNode
  - subject_type
  - subject_id
  - parent_subject_id(optional)
  - attrs
```

示例：

```text
org_a
  -> team_b
     -> proj_123
        -> key_789
```

特点：

- 是“业务真相”
- 可表达任意深度
- 可支持未来新增层级：
  - department
  - environment
  - channel
  - subscription

---

## 5.2 Runtime Projection（编译执行层）

控制面把上面的主体图编译成网关可直接消费的投影：

- `resolved_subjects_static`
- `resource_bindings`
- `effective_policies`
- `scope_attrs`

### 5.2.1 编译结果示例

```json
{
  "key_id": "key_789",
  "resolved_subjects_static": [
    {"type":"organization","id":"org_a"},
    {"type":"team","id":"team_b"},
    {"type":"project","id":"proj_123"},
    {"type":"key","id":"key_789"}
  ],
  "resource_bindings": [
    {
      "binding_id":"rl.organization.org_a.rpm.1m",
      "scope_type":"organization",
      "scope_id":"org_a",
      "metric":"rpm",
      "state_semantic":"window_reject",
      "lineage_role":"ancestor"
    },
    {
      "binding_id":"rl.project.proj_123.rpm.1m",
      "scope_type":"project",
      "scope_id":"proj_123",
      "metric":"rpm",
      "state_semantic":"window_reject",
      "lineage_role":"self"
    },
    {
      "binding_id":"cc.key.key_789",
      "scope_type":"key",
      "scope_id":"key_789",
      "metric":"cc",
      "state_semantic":"lease",
      "lineage_role":"self"
    }
  ]
}
```

---

## 5.3 Generic Enforcement Engine（网关执行层）

网关运行时只做这几件事：

1. 收到请求
2. 认证得到 key projection
3. 合并动态主体
4. 遍历 binding
5. 按 `metric + semantic` 找 evaluator 执行

运行时不做：

- 业务树遍历
- 层级推导
- 类型特殊判断

---

## 6. 控制面如何编译

## 6.1 输入

控制面编译器输入至少包括：

- 主体树
- key 归属
- policy 定义
- policy 与主体的挂接关系

示例：

```text
policy A -> organization:org_a
policy B -> team:team_b
policy C -> project:proj_123
policy D -> key:key_789
```

## 6.2 编译步骤

### 步骤 1：解析 key 归属

找到：

- key 属于哪个 project
- project 属于哪个 team
- team 属于哪个 organization

### 步骤 2：求祖先闭包

得到：

```text
organization:org_a
team:team_b
project:proj_123
key:key_789
```

### 步骤 3：收集命中策略

把挂在祖先链上的 policy 全部收集。

### 步骤 4：编译成 resource bindings

每个命中的 policy，生成一条或多条 binding。

### 步骤 5：写入 key projection

投影进入 keymeta / Redis / config stream。

---

## 7. 网关运行时流程

## 7.1 Admission 阶段

当前网关可沿着已有链路演进：

1. `KeyValidator` 读取 `KeyMeta`
2. `KeyMeta` 携带：
   - `ScopeAttrs`
   - `Policies`
   - `ResourceBindings`
3. 请求进入后解析动态主体
4. 组成最终 `ResolvedSubjects`
5. UnifiedPolicyGate / Admission engine 依 binding 执行

### 7.1.1 推荐伪代码

```go
subjects := mergeStaticAndDynamicSubjects(meta, request)

for _, binding := range meta.ResourceBindings {
    if !subjects.Contains(binding.ScopeType, binding.ScopeID) {
        continue
    }
    evaluator := registry.Resolve(binding.Metric, binding.StateSemantic)
    decision := evaluator.Eval(binding, rc)
    if decision.Reject {
        return decision.Error
    }
}
```

这里最重要的是：

- evaluator 不认识 `team`
- evaluator 只认识：
  - `scope_type`
  - `scope_id`
  - `metric`
  - `semantic`

---

## 7.2 Procurement 阶段

供应侧主体要单独建模，不和业务主体混在一起。

业务侧常见主体：

- organization
- team
- project
- key
- end_user

供应侧常见主体：

- provider
- provider_account
- model
- deployment
- region

建议保留两套主体空间：

- `business_subjects`
- `procurement_subjects`

底层 evaluator 可以复用，但 scope 不混。

---

## 8. 关键落地点

## 8.1 放开 scope 白名单

当前 `EffectivePolicy.Scope` 仍然是硬编码白名单。  
这是当前设计想动态扩展时最大的结构性阻碍。

如果想无业务耦合支持：

- `organization`
- `team`
- `project`
- `end_user`
- `department`
- `subscription`

则必须把“新增 scope 类型”从“代码发布问题”变成“控制面数据问题”。

建议：

- 网关对 `scope` 只做基础校验：
  - 非空
  - 长度限制
  - 字符集限制
- 具体枚举由控制面 schema / catalog 保证

---

## 8.2 ScopeAttrs 从标签升级为主体输入

你们现在已有 `ScopeAttrs`，但定位偏弱。  
建议明确分成两种用途：

1. **主体输入**
   - `organization_id`
   - `team_id`
   - `project_id`
   - `end_user_id`

2. **观测标签**
   - `env`
   - `cost_center`
   - `sales_region`

如果暂时不拆字段，建议加前缀约定：

- `sub.organization_id`
- `sub.team_id`
- `sub.project_id`
- `sub.end_user_id`
- `lbl.env`
- `lbl.cost_center`

这样可以避免“可执行主体”和“纯标签”混淆。

---

## 8.3 Request 动态主体注入器

建议新增一个“动态主体注入器”，专门解析：

- request body 中的 `user`
- request metadata 中的 `project`
- headers 中的某些约定字段

输出为：

```json
[
  {"type":"end_user","id":"user_456"}
]
```

### 8.3.1 安全约束

动态主体必须做：

- 长度限制
- 字符集限制
- 必要时 canonicalize / hash

避免：

- 任意长原文直接写 Redis key
- 非法字符污染 keyspace

---

## 8.4 统一 runtime key 模板

所有 evaluator 不要各自拼接 Redis key，建议统一：

```text
gw3:{family}:{scope_type}:{scope_id}:{metric}:{window_or_period}
```

示例：

- `gw3:rl:project:proj_123:rpm:1m:29100512`
- `gw3:cc:end_user:user_456:cc:live`
- `gw3:quota:organization:org_a:amount_usd:202605`

这样新增：

- `scope_type=department`
- `scope_type=subscription`

都不需要改 key 生成器。

---

## 9. 为什么这个方案能动态扩展

## 9.1 新增主体类型时

如果明天要新增：

- `department`
- `environment`
- `channel`

只需要：

1. 控制面支持这些 subject type
2. 编译器把它们写进 projection

不需要：

- 改网关 evaluator
- 改网关热路径业务分支

## 9.2 新增层级深度时

如果从：

```text
organization -> team -> project -> key
```

扩成：

```text
organization -> department -> team -> project -> app -> key
```

也只影响控制面闭包求解，不影响网关执行模型。

## 9.3 只有新增 metric / semantic 才需要改代码

例如新增：

- `input_tpm`
- `output_tpm`
- `rps`
- `dynamic_shared_quota`

这属于 evaluator 语义扩展，需要改代码。  
这也是正确的边界。

---

## 10. 与当前网关代码的关系

你们当前代码里已经有几个非常好的基础：

### 10.1 `ResourceBinding`

已有结构，方向正确：

- `internal/model/resource_binding.go`

建议从“辅助信息”升级为“正式执行合同”。

### 10.2 `KeyMeta.ScopeAttrs`

已有数据驱动主体入口：

- `internal/model/keymeta.go`

建议从“偏观测 metadata”升级为“主体解析输入 + 观测标签”。

### 10.3 `KeyMeta.ResourceBindings`

已有 projection 承载位：

- `internal/model/keymeta.go`

建议控制面编译后把完整 binding 闭包放进来。

### 10.4 `ScopeAttrs` 匹配逻辑

你们已有数据驱动匹配思路：

- `internal/auth/quota_policy_runtime.go`
- `internal/auth/scope_match.go`

方向是对的，但还没彻底去掉 scope 白名单。

---

## 11. 推荐的最小改造路径

如果要渐进式落地，建议分 4 步。

## 11.1 第一步：放开策略 scope

目标：

- 支持 `organization / team / project / end_user`

改动：

- 去掉网关对 scope 的强白名单依赖
- 改为控制面负责枚举合法性

## 11.2 第二步：强化 ResourceBinding

目标：

- 让 binding 成为执行合同

改动：

- 为 binding 增加更明确的 runtime 字段
- evaluator 直接消费 binding

## 11.3 第三步：加入动态主体注入

目标：

- 正式支撑 `end_user`

改动：

- request decoder / admission 增加主体注入器
- 合并到 `ResolvedSubjects`

## 11.4 第四步：业务侧与采购侧主体分层

目标：

- 避免业务主体和 provider 主体混在一起

改动：

- `business_subjects`
- `procurement_subjects`

两侧共用 evaluator，不共用 subject space。

---

## 12. 最终判断

如果希望在不强关联业务内容的前提下，动态支撑：

```text
organization -> team -> project -> key -> end_user
```

以及未来更多组合，唯一长期可持续的方案就是：

> **控制面维护主体图，编译成网关投影；  
> 网关运行时只处理 subject_ref / resolved_subjects / resource_bindings / effective_policies。**

也就是：

- 网关不理解“team 是什么”
- 网关不理解“project 的父节点是谁”
- 网关只执行：
  - 哪些主体命中了
  - 对这些主体应用哪些 binding
  - 每条 binding 对应什么 metric / semantic

这样新增主体类型、层级深度、业务命名时，网关主链路都不需要跟着重写。

---

## 13. 本文范围

为避免同一主题拆散，本文已经合并两部分内容：

1. 前半部分回答：
   - 主流厂商 RPM/TPM/并发真实维度是什么
   - LiteLLM / OpenRouter 的抽象思路是什么
   - 当前网关是否支撑、差距在哪

2. 后半部分回答：
   - 如何把主体抽象成不耦合业务语义的运行时模型
   - 如何用 subject graph + runtime projection + resource bindings 动态支撑
     `organization -> team -> project -> key -> end_user`

这样后续讨论可以只围绕这一份文档继续演进。

---

## 14. 代码改造清单

这一节把上面的抽象直接落到当前代码结构，目标不是“大改重写”，而是给出一条**可渐进实施**的改造路径。

## 14.1 模型层：先把主体抽象放进运行时合同

### 14.1.1 `internal/model/policy.go`

当前问题：

- `allowedScopes` 是硬编码白名单，导致 `organization / team / project / end_user / subscription / department` 不能作为正式 scope 落地

建议改造：

1. 保留对 `policy_type / control_semantic / metric` 的强校验
2. 将 `scope` 从“网关硬编码枚举”改为：
   - 非空校验
   - 长度校验
   - 字符集校验
3. 合法 scope 的枚举迁移到控制面 schema / compiler

预期结果：

- 新增业务主体时，不需要发网关版本
- 新增 metric / semantic 时，才需要发网关版本

### 14.1.2 `internal/model/resource_binding.go`

当前问题：

- `ResourceBinding` 结构方向正确，但还偏轻，像“辅助信息”，还不是完整执行合同

建议新增/强化字段：

- `Metric`
- `StateSemantic`
- `ReservationMode`
- `Window`
- `RuntimeKeyTemplate`
- `LineageRole`
- `Namespace`

推荐语义：

```go
type ResourceBinding struct {
    BindingID          string
    Namespace          string // business / procurement
    ScopeType          string
    ScopeID            string
    Metric             string
    UnitKind           string
    StateSemantic      string
    ReservationMode    string
    Window             string
    RuntimeKeyTemplate string
    SourcePolicyID     string
    LineageRole        string // self / ancestor / request_dynamic
}
```

目标：

- evaluator 拿到 binding 即可执行
- 不必再回查 policy、再拼执行 key

### 14.1.3 `internal/model/keymeta.go`

当前问题：

- `ScopeAttrs` 承担了过多含糊职责，既像业务标签，又像主体输入
- 缺少“静态主体闭包”的一等承载位

建议改造：

1. 保留 `ScopeAttrs` 兼容现有逻辑
2. 新增：
   - `ResolvedSubjectsStatic []SubjectRef`
   - `SubjectAttrs map[string]string` 或在 `ScopeAttrs` 上增加命名约定
3. 强化 `ResourceBindings []ResourceBinding`

推荐最小增量结构：

```go
type SubjectRef struct {
    Type string `json:"type"`
    ID   string `json:"id"`
}
```

```go
type KeyMeta struct {
    ...
    ScopeAttrs             map[string]string `json:"scope_attrs,omitempty"` // 兼容保留
    ResolvedSubjectsStatic []SubjectRef      `json:"resolved_subjects_static,omitempty"`
    ResourceBindings       []ResourceBinding `json:"resource_bindings,omitempty"`
}
```

### 14.1.4 `internal/model/request_context.go`

当前问题：

- `RequestContext` 有 `ScopeAttrs` 和 `EndUser`，但没有明确的“本次请求最终主体集合”
- 业务主体与 procurement 主体没有分层

建议新增：

- `BusinessSubjects []SubjectRef`
- `ProcurementSubjects []SubjectRef`

推荐结构：

```go
type RequestContext struct {
    ...
    BusinessSubjects    []SubjectRef
    ProcurementSubjects []SubjectRef
}
```

目标：

- admission 侧只看 `BusinessSubjects`
- provider gate / CB / procurement limiter 只看 `ProcurementSubjects`

---

## 14.2 Admission/Auth：把主体解析从“标签拷贝”升级为“主体闭包构建”

### 14.2.1 `internal/auth/key_validator.go`

当前行为：

- 认证后仅把 `meta.ScopeAttrs` 防御性复制到 `rc.ScopeAttrs`

建议改造：

1. 保留现有 `mergeScopeAttrs(meta)` 逻辑
2. 在认证完成后额外做：
   - `rc.BusinessSubjects = meta.ResolvedSubjectsStatic`
3. 为兼容双写期，可暂时由 `ScopeAttrs` 补生成一部分 `SubjectRef`

### 14.2.2 新增主体解析器

建议新增文件：

- `internal/auth/subject_resolver.go`

职责：

1. 合并静态主体
2. 注入动态主体
3. 产出请求最终的 `BusinessSubjects`

伪代码：

```go
func ResolveBusinessSubjects(rc *model.RequestContext) []model.SubjectRef
```

动态主体来源建议：

- `request.user` -> `end_user`
- metadata 中的某些约定字段
- 未来可扩展 header 映射

### 14.2.3 `internal/auth/scope_match.go`

当前问题：

- 仍依赖 `rc.ScopeAttrs[scopeType]`
- 并且有“空值视为 match”的兼容逻辑

建议目标形态：

- 优先按 `rc.BusinessSubjects` 做精确匹配
- 双写过渡期才 fallback 到 `ScopeAttrs`

最终形态应是：

```go
func MatchSubject(rc *model.RequestContext, scopeType, scopeID string) bool
```

而不再是只对 `ScopeAttrs` 做 map lookup。

---

## 14.3 ConfigSync / KeyMeta Builder：控制面投影要能下发主体闭包

### 14.3.1 `internal/configsync/keymeta_builder.go`

当前问题：

- `BuildKeyMeta()` 只编译：
  - `tenant_id`
  - `workspace_id`
  - `app_id`
- 没有编译：
  - organization
  - team
  - project
  - 静态主体闭包
  - 完整 resource bindings

建议改造方向：

1. `KeyMetaInput` 增加：
   - `ResolvedSubjectsStatic`
   - `ResourceBindings`
   - `SubjectAttrs`
2. `BuildKeyMeta()` 直接透传这些编译结果

推荐新增字段：

```go
type KeyMetaInput struct {
    ...
    SubjectAttrs           map[string]string
    ResolvedSubjectsStatic []model.SubjectRef
    ResourceBindings       []model.ResourceBinding
}
```

### 14.3.2 `internal/model/keymeta.go` / `internal/configsync/*`

需要补齐：

- JSON wire contract
- builder tests
- backward compatibility

建议兼容策略：

1. 先双写：
   - 继续写 `ScopeAttrs`
   - 新增写 `ResolvedSubjectsStatic` / `ResourceBindings`
2. 网关先双读
3. 稳定后再逐步弱化 `ScopeAttrs` 的执行语义，只保留观测用途

---

## 14.4 Provider / Procurement：主体空间单独治理

### 14.4.1 `internal/model/attempt.go`

当前 procurement 侧主体过窄，只是：

- `ProviderID`
- `AccountID`
- `KeyID`
- `LogicalModel`
- `UpstreamModel`

建议逐步新增：

- `ProcurementOwnerType`
- `ProcurementOwnerID`
- `Region`
- `DeploymentID`
- `Mode`

不是要求一次性全接上，而是先把字段位预留出来。

### 14.4.2 `internal/providerctl/*`

建议原则：

- provider gate 不再直接把业务主体拿来做 scope
- procurement evaluator 统一吃 procurement bindings / procurement subjects

换句话说：

- `business_subjects` 只在 admission / tenant-side control 生效
- `procurement_subjects` 只在 provider-side gate / budget / CB 生效

这样可以避免：

- project/team/end_user 与 provider/provider_account/model 混成一套 keyspace

---

## 14.5 Redis key 统一规范

建议所有新 runtime key 统一切到同一模板：

```text
gw3:{namespace}:{family}:{scope_type}:{scope_id}:{metric}:{window_or_period}
```

说明：

- `namespace`
  - `biz`：业务主体
  - `proc`：采购主体
- `family`
  - `rl / cc / quota / budget`

示例：

- `gw3:biz:rl:project:proj_123:rpm:1m:29100512`
- `gw3:biz:cc:end_user:user_456:cc:live`
- `gw3:proc:rl:provider_account:acct_1:tpm:1m:29100512`
- `gw3:proc:budget:provider:openai:amount_usd:202605`

这样做的好处：

1. 业务与采购天然隔离
2. 新增 scope type 不用改 key 拼装器
3. 便于后续做全局排障、指标聚合、drift repair

---

## 14.6 迁移顺序建议

建议按这个顺序落地：

1. 放开 `EffectivePolicy.Scope` 白名单
2. 强化 `ResourceBinding`
3. KeyMeta 增加 `ResolvedSubjectsStatic`
4. admission 新增 `subject_resolver`
5. `MatchScope` 切换为 `MatchSubject`
6. 新 Redis key 规范只用于新 binding
7. provider/procurement 侧逐步切 namespace 化

这样改动面最可控，也最容易双写双读。

---

## 15. 控制面编译投影协议

这一节定义：控制面应把什么东西编译出来，发给网关什么格式，网关怎样消费。

## 15.1 控制面输入模型

控制面至少需要三类输入。

### 15.1.1 主体图 `Subject Graph`

```json
{
  "subject_type": "project",
  "subject_id": "proj_123",
  "parent": {
    "subject_type": "team",
    "subject_id": "team_b"
  }
}
```

### 15.1.2 策略定义 `Policy`

```json
{
  "policy_id": "rl.project.proj_123.rpm",
  "policy_type": "rate_limit",
  "control_semantic": "window_reject",
  "scope": "project",
  "scope_id": "proj_123",
  "metric": "rpm",
  "window": "1m",
  "limit_value": 600
}
```

### 15.1.3 key 归属

```json
{
  "key_id": "key_789",
  "bound_subject": {
    "subject_type": "project",
    "subject_id": "proj_123"
  }
}
```

---

## 15.2 编译输出：KeyMeta Projection

控制面最终应向网关下发“已展开”的 key projection，而不是让网关自己推导。

推荐输出结构：

```json
{
  "key_id": "key_789",
  "schema_version": 3,
  "scope_attrs": {
    "tenant_id": "tenant_1",
    "workspace_id": "ws_1",
    "organization_id": "org_a",
    "team_id": "team_b",
    "project_id": "proj_123"
  },
  "resolved_subjects_static": [
    {"type":"organization","id":"org_a"},
    {"type":"team","id":"team_b"},
    {"type":"project","id":"proj_123"},
    {"type":"key","id":"key_789"}
  ],
  "resource_bindings": [
    {
      "binding_id":"rl.organization.org_a.rpm.1m",
      "namespace":"biz",
      "scope_type":"organization",
      "scope_id":"org_a",
      "metric":"rpm",
      "state_semantic":"window_reject",
      "window":"1m",
      "source_policy_id":"rl.organization.org_a.rpm",
      "lineage_role":"ancestor"
    },
    {
      "binding_id":"rl.team.team_b.rpm.1m",
      "namespace":"biz",
      "scope_type":"team",
      "scope_id":"team_b",
      "metric":"rpm",
      "state_semantic":"window_reject",
      "window":"1m",
      "source_policy_id":"rl.team.team_b.rpm",
      "lineage_role":"ancestor"
    },
    {
      "binding_id":"rl.project.proj_123.rpm.1m",
      "namespace":"biz",
      "scope_type":"project",
      "scope_id":"proj_123",
      "metric":"rpm",
      "state_semantic":"window_reject",
      "window":"1m",
      "source_policy_id":"rl.project.proj_123.rpm",
      "lineage_role":"self"
    },
    {
      "binding_id":"cc.key.key_789",
      "namespace":"biz",
      "scope_type":"key",
      "scope_id":"key_789",
      "metric":"cc",
      "state_semantic":"lease",
      "source_policy_id":"cc.key.key_789",
      "lineage_role":"self"
    }
  ]
}
```

---

## 15.3 编译规则

### 15.3.1 主体闭包展开

对 key 的归属节点做祖先展开，得到：

- self
- parent
- grandparent
- ...

结果写入：

- `resolved_subjects_static`

### 15.3.2 策略命中展开

对祖先链上的 policy 做命中展开，生成 binding。

规则：

- policy 挂在哪个 subject 上，就生成哪个 scope 的 binding
- 不在网关热路径上做“父继承解释”

### 15.3.3 binding 编译

编译器必须补齐：

- `namespace`
- `metric`
- `semantic`
- `window / period`
- `runtime key template`
- `lineage_role`

这样 runtime 不再自己推导。

---

## 15.4 发布与版本

建议 keymeta projection 带 `schema_version` 与 `revision`。

最小要求：

- `schema_version`
  - 区分结构演进
- `revision`
  - 区分同一 key 的投影版本

建议行为：

1. 发布时整体替换 key 的 projection
2. 网关按 revision 热更新
3. 旧 revision 可平滑覆盖，不做增量 patch 合并

原因：

- 增量 patch 容易让主体闭包与 binding 闭包失配
- 全量 projection 更稳定

---

## 15.5 失真恢复与重建

控制面必须承担 projection 的真相恢复责任。

建议保留三种能力：

### 15.5.1 project-on-write

当以下对象变更时，立即重编译相关 key：

- subject graph
- key ownership
- policy

### 15.5.2 replay / resync

通过事件重放或全量扫描，重建受影响 key 的 projection。

### 15.5.3 drift scan

定期比较：

- DB / control-plane 真相
- Redis / gateway projection

发现漂移后自动修复。

这个能力对你们现有体系尤其重要，因为你们已经有 projection / runtime state 的设计基础。

---

## 15.6 网关消费约定

网关消费 projection 时，建议遵守以下规则：

1. `resolved_subjects_static` 视为静态闭包真相
2. `resource_bindings` 视为执行合同真相
3. `scope_attrs` 保留兼容和观测用途
4. 请求进入时只允许追加动态主体，不允许重写静态闭包

例如：

- 可以追加 `end_user:user_456`
- 不可以把静态 `project:proj_123` 改成 `project:proj_999`

---

## 15.7 动态主体协议

对 `end_user` 一类动态主体，建议不要混进 key projection 静态主体闭包，而是走运行时注入协议。

推荐协议：

```json
{
  "dynamic_subjects": [
    {"type":"end_user","id":"user_456"}
  ]
}
```

来源可以是：

- request.user
- metadata.customer_id
- header 映射

规范要求：

- 必须 canonicalize
- 必须限制长度
- 必须允许为空

---

## 15.8 事件与审计

建议事件里明确记录：

- `matched_subjects`
- `matched_binding_ids`
- `binding_namespace`
- `binding_scope_type`
- `binding_scope_id`

示例：

```json
{
  "matched_subjects": [
    "organization:org_a",
    "team:team_b",
    "project:proj_123",
    "key:key_789",
    "end_user:user_456"
  ],
  "failed_binding_id": "rl.project.proj_123.rpm.1m"
}
```

这样线上排障时，才能快速回答：

- 是哪个主体层超限
- 是静态闭包打到的，还是动态主体打到的
- 是业务侧控制，还是 procurement 侧控制

---

## 16. 实施建议：先做什么

如果你们下一步要真正开始做，我建议顺序是：

1. **先改 schema，不先改 evaluator**
   - 放开 `scope`
   - 强化 `ResourceBinding`
   - 增加 `ResolvedSubjectsStatic`

2. **再改 admission**
   - 新增 subject resolver
   - 正式引入 `BusinessSubjects`

3. **然后再改 provider/procurement 分层**
   - 避免两套主体空间混在一起

4. **最后才补高级 metric**
   - `input_tpm`
   - `output_tpm`
   - `rps`
   - `dynamic_shared_quota`

原因是：

- 前两步解决“能不能动态扩主体”
- 后两步才解决“表达力够不够”

---

## 17. 第一阶段代码设计细化

这一节只覆盖**第一阶段**，也就是：

- 不改核心 evaluator 语义
- 不重做 provider gate
- 先把“动态主体运行时合同”放进代码

目标是：

> 让网关先具备“承载 organization / team / project / key / end_user 主体闭包”的能力，  
> 但不要求第一阶段就全部切换到新执行链路。

## 17.1 `internal/model/policy.go`：scope 从硬编码白名单改为基础校验

### 当前问题

当前 `EffectivePolicy.Validate()` 里对 `Scope` 做了硬编码白名单校验。  
这会直接阻断：

- `organization`
- `team`
- `project`
- `end_user`
- `department`
- `subscription`

这些新主体类型的落地。

### 第一阶段目标

- 保留强校验：
  - `PolicyType`
  - `ControlSemantic`
  - `Metric`
- 弱化 `Scope` 校验：
  - 非空
  - 长度
  - 字符集

### 推荐改法

保留现有 `allowedMetrics` / `allowedPolicySemanticMatrix`。  
将 `allowedScopes` 从“执行期强依赖”改成“过渡期兼容参考”，或直接移除。

建议新增一个统一校验函数：

```go
func validateScopeName(scope string) error
```

规则建议：

- trim 后不能为空
- 长度 `1..64`
- 字符集限制在：
  - 小写字母
  - 数字
  - `_`
  - `-`

### 为什么第一阶段就先改这个

因为这是整个动态主体化的入口闸门。  
如果 scope 还被写死，后面的 `organization/team/project/end_user` 全都进不来。

---

## 17.2 `internal/model/resource_binding.go`：把 binding 提升为执行合同

### 当前状态

现有 `ResourceBinding` 结构已经很接近正确方向，但字段不足以单独驱动执行。

### 第一阶段目标

- 增加必要字段，但不要求第一阶段所有字段都立即被 runtime 使用
- 先让控制面和网关能稳定传输完整 binding

### 推荐结构

```go
type ResourceBinding struct {
    BindingID          string `json:"binding_id,omitempty"`
    Namespace          string `json:"namespace,omitempty"` // biz / proc
    ScopeType          string `json:"scope_type"`
    ScopeID            string `json:"scope_id"`
    Metric             string `json:"metric"`
    UnitKind           string `json:"unit_kind,omitempty"`
    StateSemantic      string `json:"state_semantic,omitempty"`
    ReservationMode    string `json:"reservation_mode,omitempty"`
    PeriodKind         string `json:"period_kind,omitempty"`
    Window             string `json:"window,omitempty"`
    RuntimeKeyTemplate string `json:"runtime_key_template,omitempty"`
    SourcePolicyID     string `json:"source_policy_id,omitempty"`
    LineageRole        string `json:"lineage_role,omitempty"` // self / ancestor / request_dynamic
}
```

### 第一阶段必须用到的字段

- `BindingID`
- `Namespace`
- `ScopeType`
- `ScopeID`
- `Metric`
- `StateSemantic`
- `SourcePolicyID`
- `LineageRole`

### 第一阶段可以先传、后用的字段

- `Window`
- `PeriodKind`
- `RuntimeKeyTemplate`
- `ReservationMode`

### 为什么不建议第一阶段直接让 evaluator 全部改读 binding

因为这会一下子把：

- policy matching
- runtime key generation
- evaluator dispatch

三件事同时改掉，风险太大。

第一阶段建议做法是：

- 先让 binding 成为正式 wire contract
- evaluator 先继续读旧字段
- 新链路以 shadow / 双写方式演进

---

## 17.3 `internal/model/keymeta.go`：新增静态主体闭包

### 当前状态

`KeyMeta` 里已经有：

- `ScopeAttrs`
- `Policies`
- `ResourceBindings`

但没有一个明确字段表达：

> “这个 key 对应的静态主体闭包是什么”

### 第一阶段目标

在不打断老逻辑的情况下，新增静态主体闭包字段。

### 推荐新增结构

```go
type SubjectRef struct {
    Type string `json:"type"`
    ID   string `json:"id"`
}
```

并在 `KeyMeta` 中新增：

```go
ResolvedSubjectsStatic []SubjectRef `json:"resolved_subjects_static,omitempty"`
```

### 为什么要单独有这个字段

因为：

- `ScopeAttrs` 是 map，语义模糊
- `ScopeAttrs` 适合标签与少量快捷查询
- 不适合表达“有序、显式、可审计”的主体闭包

而 `ResolvedSubjectsStatic` 明确表达：

- 哪些主体属于静态闭包
- 每个主体的 `type/id`

### 第一阶段兼容策略

第一阶段允许：

- `ResolvedSubjectsStatic` 为空
- runtime fallback 到 `ScopeAttrs`

但控制面应尽快开始双写。

---

## 17.4 `internal/model/request_context.go`：新增主体集合

### 当前状态

`RequestContext` 里有：

- `ScopeAttrs`
- `EndUser`

但没有：

- 静态主体集合
- 动态主体集合
- 业务主体 vs procurement 主体分层

### 第一阶段目标

先补业务主体集合，不急着第一阶段就完全切 procurement。

### 推荐结构

```go
type RequestContext struct {
    ...
    BusinessSubjects    []SubjectRef
    ProcurementSubjects []SubjectRef
}
```

### 第一阶段最小使用方式

- `BusinessSubjects`
  - admission/auth 阶段构建
- `ProcurementSubjects`
  - 先留空或仅构造基础 provider/account/model 占位

### 为什么要两个字段

因为这两类主体不是一个空间：

- `project/team/end_user` 属于业务治理
- `provider/provider_account/model/deployment` 属于供应治理

强行混一起，后面 Redis key 和事件都会越来越乱。

---

## 17.5 `internal/configsync/keymeta_builder.go`：控制面 builder 先支持双写

### 当前状态

`KeyMetaInput` 只覆盖：

- `WorkspaceID`
- `TenantID`
- `AppID`
- `Policies`

### 第一阶段目标

让 builder 能接受控制面编译好的主体闭包和 resource bindings。

### 推荐新增字段

```go
type KeyMetaInput struct {
    ...
    SubjectAttrs           map[string]string
    ResolvedSubjectsStatic []model.SubjectRef
    ResourceBindings       []model.ResourceBinding
}
```

### BuildKeyMeta 推荐逻辑

1. 继续写 `ScopeAttrs`
2. 新增写 `ResolvedSubjectsStatic`
3. 新增写 `ResourceBindings`

也就是双写：

- 老字段继续保留
- 新字段同时落进去

### 第一阶段控制面要求

即使暂时只有：

- `organization`
- `team`
- `project`
- `key`

也应开始输出 `ResolvedSubjectsStatic`。

这样 admission 侧才能开始 shadow 消费。

---

## 17.6 `internal/auth/key_validator.go`：从“复制 map”升级为“建立主体上下文”

### 当前状态

认证后只做：

- `rc.Meta = meta`
- `rc.ScopeAttrs = mergeScopeAttrs(meta)`

### 第一阶段目标

在不影响旧逻辑的情况下，把静态主体挂到 `RequestContext` 上。

### 推荐改法

在 `Check()` 成功后增加：

```go
rc.BusinessSubjects = cloneSubjects(meta.ResolvedSubjectsStatic)
```

### 注意点

- 要做 defensive copy
- 不要直接共享底层 slice

### 为什么先放在 KeyValidator

因为这是最早拿到 `KeyMeta` 的地方。  
主体闭包天然应该在认证完成后立刻进入 `RequestContext`。

---

## 17.7 新增 `internal/auth/subject_resolver.go`

第一阶段建议新建一个专门模块，不要把逻辑散落在 decoder / key validator / quota runtime 里。

### 推荐职责

```go
func ResolveBusinessSubjects(rc *model.RequestContext) []model.SubjectRef
```

输入：

- `meta.ResolvedSubjectsStatic`
- 请求中的动态主体

输出：

- 最终 `BusinessSubjects`

### 第一阶段动态主体先支持什么

建议只先支持一个：

- `end_user`

来源：

- `RequestContext.EndUser`

为什么：

- 这是当前最明确、最常见、最稳定的动态主体
- 先把链路跑通，复杂 metadata 映射放第二阶段

### 处理规则

1. 静态主体先放入集合
2. 若 `EndUser != ""`，追加：

```go
SubjectRef{Type: "end_user", ID: canonicalize(EndUser)}
```

3. 去重
4. 保持稳定顺序

---

## 17.8 `internal/auth/scope_match.go`：先双轨，再切换

### 当前状态

`MatchScope()` 本质还是：

- `key` 走 `rc.KeyID`
- 其他走 `rc.ScopeAttrs`

### 第一阶段目标

改成双轨：

1. 优先看 `rc.BusinessSubjects`
2. fallback 到 `rc.ScopeAttrs`

### 推荐新函数

```go
func MatchSubject(rc *model.RequestContext, scopeType, scopeID string) bool
```

建议逻辑：

1. 如果 `scopeType == "key"`，优先匹配 `rc.KeyID`
2. 扫描 `rc.BusinessSubjects`
3. 若无命中，fallback 到 `ScopeAttrs`
4. 双写期保留“空值 tolerant”逻辑，但要打指标

### 第一阶段附带要求

增加指标：

- `subject_match_fallback_scope_attrs_total`
- `subject_match_missing_subject_total`

这样可以观察什么时候可以彻底去掉 fallback。

---

## 18. JSON Contract 与 Redis 迁移方案

这一节只谈**兼容迁移**，不谈终态理想形态。

## 18.1 KeyMeta JSON contract：先双写双读

### 当前 contract

当前核心字段：

- `scope_attrs`
- `policies`
- `resource_bindings`

### 第一阶段新增字段

建议新增：

```json
{
  "resolved_subjects_static": [
    {"type":"organization","id":"org_a"},
    {"type":"team","id":"team_b"},
    {"type":"project","id":"proj_123"},
    {"type":"key","id":"key_789"}
  ]
}
```

以及对 `resource_bindings` 的增强字段。

### 双写策略

控制面发布：

1. 继续写 `scope_attrs`
2. 新增写 `resolved_subjects_static`
3. 新增写增强版 `resource_bindings`

网关读取：

1. 优先读新字段
2. 若新字段为空，fallback 到旧字段

### 版本建议

建议 `schema_version` 从现值升级到新版本号时遵循：

- v2：旧字段为主
- v3：双写双读
- v4：新字段为主，旧字段仅兼容

---

## 18.2 `resource_bindings` JSON 示例

第一阶段建议控制面输出下面这种形态：

```json
[
  {
    "binding_id":"rl.organization.org_a.rpm.1m",
    "namespace":"biz",
    "scope_type":"organization",
    "scope_id":"org_a",
    "metric":"rpm",
    "state_semantic":"window_reject",
    "window":"1m",
    "source_policy_id":"rl.organization.org_a.rpm",
    "lineage_role":"ancestor"
  },
  {
    "binding_id":"rl.project.proj_123.rpm.1m",
    "namespace":"biz",
    "scope_type":"project",
    "scope_id":"proj_123",
    "metric":"rpm",
    "state_semantic":"window_reject",
    "window":"1m",
    "source_policy_id":"rl.project.proj_123.rpm",
    "lineage_role":"self"
  }
]
```

### 第一阶段要求

即使 runtime 暂时还没全部使用：

- `namespace`
- `lineage_role`
- `window`

也建议控制面先写出来。  
原因是这样后面就不用再改 wire contract。

---

## 18.3 Redis key 迁移：旧 key 不动，新 binding 走新前缀

### 原则

第一阶段不建议直接迁移所有老 key。

原因：

- 风险太高
- 难以一次性回滚
- 现网观测会断层

### 推荐策略

1. 旧逻辑继续使用现有 key
2. 新 binding shadow/新能力走 `gw3:*`
3. 指标与事件里同时打出 old/new key 信息

### 第一阶段重点

只要求：

- 新增 subject-driven 逻辑有自己的命名空间
- 不要与旧 `gw:` / `gw2:` key 混用

建议：

- `gw3:biz:*`
- `gw3:proc:*`

### 示例

旧：

- `gw2:cc:provider_account:acct-1:cc:count`

新：

- `gw3:biz:rl:project:proj_123:rpm:1m:29100512`
- `gw3:biz:cc:end_user:user_456:cc:live`

---

## 18.4 动态主体 Redis key 规范

对 `end_user` 这类动态主体，建议必须做 canonicalize：

```text
raw end_user -> trim -> lower(optional, if business allows) -> validate -> hash-or-plain-id
```

如果 end_user 可控且短，可直接用：

- `end_user:user_456`

如果 end_user 来源不稳定或可能过长，建议：

- `end_user:sha256_16(...)`

规则要统一由 resolver 控制，不能每个 evaluator 各自处理。

---

## 18.5 事件兼容迁移

第一阶段事件建议新增几个字段，但不移除老字段：

- `matched_subjects`
- `matched_binding_ids`
- `binding_namespace`
- `binding_scope_type`
- `binding_scope_id`
- `binding_lineage_role`

这样可以在 shadow 期验证：

- binding 命中是否正确
- 主体闭包是否完整
- fallback 到 `ScopeAttrs` 的比例是多少

---

## 19. 开发实施 Checklist

下面按实施顺序给出可执行 checklist。

## 19.1 Phase 1A：模型与 contract

- [ ] 放开 `EffectivePolicy.Scope` 的强白名单依赖
- [ ] 新增 `SubjectRef`
- [ ] `KeyMeta` 增加 `ResolvedSubjectsStatic`
- [ ] `RequestContext` 增加 `BusinessSubjects`
- [ ] 强化 `ResourceBinding` 结构
- [ ] 为新增字段补 JSON roundtrip test

验收标准：

- 新 scope 如 `organization/team/project/end_user` 可通过 model 校验
- 旧 keymeta JSON 不报错
- 新 keymeta JSON 能正常反序列化

## 19.2 Phase 1B：控制面 builder / configsync

- [ ] `KeyMetaInput` 增加 `ResolvedSubjectsStatic`
- [ ] `KeyMetaInput` 增加增强版 `ResourceBindings`
- [ ] `BuildKeyMeta()` 双写 `ScopeAttrs + ResolvedSubjectsStatic`
- [ ] builder tests 增加 subject closure 用例

验收标准：

- 能为一个 key 正确编译出：
  - organization
  - team
  - project
  - key
- `resource_bindings` 带上 `namespace/lineage_role`

## 19.3 Phase 1C：Admission runtime

- [ ] `KeyValidator` 把 `ResolvedSubjectsStatic` 放入 `RequestContext`
- [ ] 新增 `subject_resolver.go`
- [ ] 先支持 `end_user` 动态主体注入
- [ ] `MatchScope` 新增 subject 优先匹配路径
- [ ] 增加 fallback 指标

验收标准：

- 带 `request.user` 的请求，最终 `BusinessSubjects` 含 `end_user`
- 不带 `request.user` 的请求，不影响旧逻辑
- 业务主体匹配命中率可观测

## 19.4 Phase 1D：事件与调试

- [ ] RequestEvent / UsageEvent 增加 subject/binding 字段
- [ ] admindebug 增加 key projection 视图
- [ ] 增加 shadow 对比日志

验收标准：

- 能从事件直接看到：
  - 本次请求命中了哪些主体
  - 命中了哪些 binding
  - 是否 fallback 到 `ScopeAttrs`

## 19.5 Phase 1E：Redis 新前缀 shadow

- [ ] 新 subject-driven 逻辑使用 `gw3:biz:*`
- [ ] 不替换老 key，只新增新 key
- [ ] 增加新旧链路对比指标

验收标准：

- 新 key 有写入
- 旧链路不受影响
- 可对比 subject-driven 与 legacy decision 的一致性

---

## 19.6 实施顺序建议

实际执行时建议严格按下面顺序：

1. `model/*`
2. `configsync/*`
3. `auth/*`
4. `observe/*`
5. shadow metrics
6. 再考虑切流

不要反过来先改 evaluator。  
否则你会在主体 contract 还不稳定时，就把执行链路搞复杂。

---

## 20. Phase 1A 伪 Diff 草案

这一节不是最终代码，而是“落代码前的结构草案”。  
目的只有一个：让开发前先把新增字段、兼容策略、调用边界讲清楚。

## 20.1 `internal/model/subject.go`（建议新增）

建议新增独立文件，不要把 `SubjectRef` 塞进已有大文件里。

伪结构：

```go
package model

// SubjectRef is one resolved subject in the request/business/procurement graph.
// Runtime treats Type/ID as opaque identifiers; business meaning stays in control-plane.
type SubjectRef struct {
    Type string `json:"type"`
    ID   string `json:"id"`
}
```

第一阶段要求：

- 只做最小字段
- 不引入 methods 泛滥
- 由 resolver 负责 canonicalize，不在 `SubjectRef` 上承载业务逻辑

## 20.2 `internal/model/policy.go` 伪 diff

### 当前

```go
allowedScopes = map[string]struct{}{
    "key": {}, "app": {}, "tenant": {}, "workspace": {},
    "provider": {}, "provider_account": {}, "model": {},
}
```

### 第一阶段建议

```go
// allowedScopes removed from runtime validation path.
// Control-plane owns business scope catalog; gateway only validates syntax.

func validateScopeName(scope string) error {
    scope = strings.TrimSpace(scope)
    if scope == "" {
        return fmt.Errorf("scope is required")
    }
    if len(scope) > 64 {
        return fmt.Errorf("scope too long")
    }
    for _, ch := range scope {
        if !(ch >= 'a' && ch <= 'z' ||
             ch >= '0' && ch <= '9' ||
             ch == '_' || ch == '-') {
            return fmt.Errorf("scope contains invalid char")
        }
    }
    return nil
}
```

`Validate()` 中：

```go
if err := validateScopeName(p.Scope); err != nil {
    return fmt.Errorf("policy %s scope=%s is invalid: %w", p.PolicyID, p.Scope, err)
}
```

### 兼容注意

- `provider/provider_account/model/key/workspace/...` 继续合法
- `organization/team/project/end_user` 开始合法
- 如果控制面暂时没有对应 scope catalog，错误应在控制面报，而不是在网关报

## 20.3 `internal/model/resource_binding.go` 伪 diff

### 当前

```go
type ResourceBinding struct {
    BindingID       string `json:"binding_id,omitempty"`
    ScopeType       string `json:"scope_type"`
    ScopeID         string `json:"scope_id"`
    Metric          string `json:"metric"`
    UnitKind        string `json:"unit_kind,omitempty"`
    StateSemantic   string `json:"state_semantic,omitempty"`
    ReservationMode string `json:"reservation_mode,omitempty"`
    PeriodKind      string `json:"period_kind,omitempty"`
    SourcePolicyID  string `json:"source_policy_id,omitempty"`
    LineageRole     string `json:"lineage_role,omitempty"`
}
```

### 第一阶段建议

```go
type ResourceBinding struct {
    BindingID          string `json:"binding_id,omitempty"`
    Namespace          string `json:"namespace,omitempty"` // biz / proc
    ScopeType          string `json:"scope_type"`
    ScopeID            string `json:"scope_id"`
    Metric             string `json:"metric"`
    UnitKind           string `json:"unit_kind,omitempty"`
    StateSemantic      string `json:"state_semantic,omitempty"`
    ReservationMode    string `json:"reservation_mode,omitempty"`
    PeriodKind         string `json:"period_kind,omitempty"`
    Window             string `json:"window,omitempty"`
    RuntimeKeyTemplate string `json:"runtime_key_template,omitempty"`
    SourcePolicyID     string `json:"source_policy_id,omitempty"`
    LineageRole        string `json:"lineage_role,omitempty"`
}
```

### Validate 建议

第一阶段只做最小校验：

- `ScopeType != ""`
- `ScopeID != ""`
- `Metric != ""`
- `Namespace` 为空时允许，视为 legacy

### 为什么 `Namespace` 第一阶段可以为空

因为：

- 老 projection 里没有这个字段
- 网关要能继续吃旧数据
- 新 projection 再开始双写 `biz/proc`

## 20.4 `internal/model/keymeta.go` 伪 diff

### 当前

```go
type KeyMeta struct {
    ...
    ScopeAttrs       map[string]string   `json:"scope_attrs,omitempty"`
    Policies         []EffectivePolicy   `json:"policies,omitempty"`
    ResourceBindings []ResourceBinding   `json:"resource_bindings,omitempty"`
    ...
}
```

### 第一阶段建议

```go
type KeyMeta struct {
    ...
    ScopeAttrs             map[string]string `json:"scope_attrs,omitempty"` // legacy + observability
    ResolvedSubjectsStatic []SubjectRef      `json:"resolved_subjects_static,omitempty"`
    Policies               []EffectivePolicy `json:"policies,omitempty"`
    ResourceBindings       []ResourceBinding `json:"resource_bindings,omitempty"`
    ...
}
```

### 兼容策略

- `ResolvedSubjectsStatic` 缺失时，json 反序列化自然得到 nil
- runtime 看到 nil 不报错
- 后续由 resolver 做 fallback

## 20.5 `internal/model/request_context.go` 伪 diff

### 第一阶段建议新增字段

放在 identity/context 区附近即可，不要放进 provider-only 区。

```go
type RequestContext struct {
    ...
    ScopeAttrs          map[string]string
    BusinessSubjects    []SubjectRef
    ProcurementSubjects []SubjectRef
    ...
}
```

### 第一阶段运行策略

- `BusinessSubjects` 真正开始使用
- `ProcurementSubjects` 先预留

### 为什么先预留 `ProcurementSubjects`

因为第二阶段 provider/procurement 分层会用到，  
现在先把合同打好，后面不必再改 `RequestContext` shape。

## 20.6 `internal/configsync/keymeta_builder.go` 伪 diff

### 当前

```go
type KeyMetaInput struct {
    KeyID       string
    WorkspaceID string
    TenantID    string
    AppID       string
    ...
    Policies    []model.EffectivePolicy
}
```

### 第一阶段建议

```go
type KeyMetaInput struct {
    KeyID                  string
    WorkspaceID            string
    TenantID               string
    AppID                  string
    SubjectAttrs           map[string]string
    ResolvedSubjectsStatic []model.SubjectRef
    ResourceBindings       []model.ResourceBinding
    ...
    Policies               []model.EffectivePolicy
}
```

`BuildKeyMeta()`：

```go
return &model.KeyMeta{
    KeyID:                  input.KeyID,
    ScopeAttrs:             mergedScopeAttrs(input), // legacy retained
    ResolvedSubjectsStatic: cloneSubjects(input.ResolvedSubjectsStatic),
    Policies:               input.Policies,
    ResourceBindings:       cloneBindings(input.ResourceBindings),
    ...
}
```

### Builder 注意事项

- `SubjectAttrs` 如果和 `WorkspaceID/TenantID/AppID` 并存，先以显式 `SubjectAttrs` 为准
- `WorkspaceID/TenantID/AppID` 仍保留，便于老控制面/测试继续工作

## 20.7 `internal/auth/key_validator.go` 伪 diff

### 当前

```go
rc.KeyID = meta.KeyID
rc.Meta = meta
rc.ScopeAttrs = mergeScopeAttrs(meta)
```

### 第一阶段建议

```go
rc.KeyID = meta.KeyID
rc.Meta = meta
rc.ScopeAttrs = mergeScopeAttrs(meta)
rc.BusinessSubjects = cloneSubjects(meta.ResolvedSubjectsStatic)
```

辅助函数建议新增：

```go
func cloneSubjects(in []model.SubjectRef) []model.SubjectRef
```

### 为什么这里先只挂静态主体

因为动态主体属于 request-time 解析，不属于 key validation 范畴。  
职责不要混。

## 20.8 `internal/auth/subject_resolver.go` 伪 diff

建议新增文件，最小版本只做一件事：把静态主体与 `end_user` 合并。

```go
package auth

func ResolveBusinessSubjects(rc *model.RequestContext) []model.SubjectRef {
    subjects := cloneSubjects(rc.BusinessSubjects)
    if rc != nil && rc.EndUser != "" {
        subjects = appendSubject(subjects, model.SubjectRef{
            Type: "end_user",
            ID:   canonicalizeSubjectID(rc.EndUser),
        })
    }
    return dedupeSubjects(subjects)
}
```

### 第一阶段只做 `end_user`

不要一开始就支持：

- metadata 映射
- header 动态主体
- multi-subject injection rules

先把最清晰、最通用的一条打通。

## 20.9 `internal/auth/scope_match.go` 伪 diff

### 第一阶段建议保留旧函数，同时新增新函数

```go
func MatchSubject(rc *model.RequestContext, scopeType, scopeID string) bool {
    if rc == nil {
        return false
    }
    if scopeType == "key" && rc.KeyID == scopeID {
        return true
    }
    for _, s := range rc.BusinessSubjects {
        if s.Type == scopeType && s.ID == scopeID {
            return true
        }
    }
    // legacy fallback during dual-read period
    v := rc.ScopeAttrs[scopeType]
    if v == "" {
        return true
    }
    return v == scopeID
}
```

### 第一阶段不建议直接删 `MatchScope`

原因：

- 现有调用点很多
- 直接替换会增加 diff 面
- 更适合先引入新函数，再逐步切调用点

---

## 21. Phase 1B / 1C 任务拆分

这一节按“谁做、做什么、依赖什么”拆。

## 21.1 Phase 1B：控制面 builder / configsync

### B1. 扩展 KeyMetaInput

负责人建议：

- configsync / control-plane contract 方向

任务：

- 在 `internal/configsync/keymeta_builder.go` 中为 `KeyMetaInput` 增加：
  - `SubjectAttrs`
  - `ResolvedSubjectsStatic`
  - `ResourceBindings`

产出：

- 新结构定义
- 编译兼容逻辑

依赖：

- `model.SubjectRef`
- 强化版 `model.ResourceBinding`

### B2. BuildKeyMeta 双写

任务：

- `BuildKeyMeta()` 同时写：
  - `ScopeAttrs`
  - `ResolvedSubjectsStatic`
  - `ResourceBindings`

产出：

- 新 KeyMeta JSON contract

依赖：

- B1

### B3. ScopeAttrs 合并规则明确化

任务：

- 明确 `WorkspaceID/TenantID/AppID` 与 `SubjectAttrs` 的优先级

推荐规则：

1. 显式 `SubjectAttrs` 优先
2. 兼容字段仅用于补缺

产出：

- 文档注释
- 单测

### B4. Builder 单测补齐

必须覆盖：

- 仅 legacy 字段
- legacy + new 双写
- 仅 new 字段
- `ResolvedSubjectsStatic` 顺序与内容
- `ResourceBindings` roundtrip

建议测试文件：

- `internal/configsync/keymeta_builder_test.go`

### B5. 样例 projection 固化

任务：

- 在测试中固定一份典型 projection：
  - organization
  - team
  - project
  - key

原因：

- 后续 admission 和 observe 都可以复用这份样例

---

## 21.2 Phase 1C：Admission runtime

### C1. KeyValidator 挂载静态主体

任务：

- 在 `internal/auth/key_validator.go` 中把 `meta.ResolvedSubjectsStatic` 拷到 `rc.BusinessSubjects`

产出：

- 不影响旧逻辑的主体挂载

依赖：

- Phase 1A 完成

### C2. 新增 `subject_resolver.go`

任务：

- 新建 `internal/auth/subject_resolver.go`
- 最小版本只支持：
  - 静态主体
  - `end_user`

产出：

- `ResolveBusinessSubjects(rc)`
- `canonicalizeSubjectID()`
- `dedupeSubjects()`

### C3. 动态主体注入点梳理

任务：

- 确认 `EndUser` 在各协议 decoder 都已进入 `RequestContext`
- 若不全，先补齐

重点检查：

- OpenAI 兼容入口
- Anthropic 入口
- Gemini/OpenAI Responses 入口

原因：

- 如果 `EndUser` 只在部分协议上有值，subject resolver 会出现假阴性

### C4. `MatchSubject` 新路径

任务：

- 在 `internal/auth/scope_match.go` 新增 `MatchSubject`
- 先不大面积替换调用点
- 先在新链路或 shadow 路径使用

产出：

- 新 subject-first 匹配函数

### C5. fallback metrics

任务：

- 新增指标：
  - `subject_match_fallback_scope_attrs_total`
  - `subject_match_missing_subject_total`

原因：

- 为后续去掉 `ScopeAttrs` fallback 提供量化依据

### C6. admission unit tests

建议新增测试点：

1. `KeyValidator` 会写入 `BusinessSubjects`
2. `ResolveBusinessSubjects()` 在 `EndUser=""` 时只返回静态主体
3. `ResolveBusinessSubjects()` 在 `EndUser!= ""` 时追加 `end_user`
4. `MatchSubject()` 优先匹配 `BusinessSubjects`
5. 新旧双轨并存时 fallback 生效

建议测试文件：

- `internal/auth/key_validator_test.go`
- `internal/auth/scope_match_test.go`
- 新增 `internal/auth/subject_resolver_test.go`

---

## 21.3 Phase 1B / 1C 依赖图

建议执行依赖如下：

```text
Phase 1A
  ├─ SubjectRef
  ├─ KeyMeta / RequestContext 字段
  └─ ResourceBinding 扩展
       ↓
Phase 1B
  ├─ KeyMetaInput 扩展
  ├─ BuildKeyMeta 双写
  └─ builder tests
       ↓
Phase 1C
  ├─ KeyValidator 挂静态主体
  ├─ subject_resolver
  ├─ MatchSubject
  └─ auth/admission tests
```

不要倒着做。  
否则 admission 先改了，但 builder 还发不出新 projection，最终只能手搓测试数据，容易偏离真实链路。

---

## 21.4 建议的人天拆分

如果你们要排任务，我建议可以这么拆：

- 任务 A：模型合同改造
  - `model/policy.go`
  - `model/resource_binding.go`
  - `model/keymeta.go`
  - `model/request_context.go`

- 任务 B：projection builder
  - `configsync/keymeta_builder.go`
  - 对应 tests

- 任务 C：admission 主体解析
  - `auth/key_validator.go`
  - `auth/subject_resolver.go`
  - `auth/scope_match.go`
  - 对应 tests

- 任务 D：observability/shadow
  - metrics
  - debug/event fields

这样拆的好处是：

- write set 比较清晰
- 便于并行推进
- 不容易在 provider 链路上互相踩
