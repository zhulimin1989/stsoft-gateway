# Kimi K2.6 Client Param Compatibility Policy

日期:2026-06-02

## 1. 背景

生产日志和外部验证显示,当前网关的 OpenAI-compatible chat 入口不是整体不可用:

- `kimi-k2.6` minimal chat 可成功。
- `kimi-k2.6` 携带 `tools` 可成功。
- `kimi-k2.6` 携带 `response_format` 可成功。
- `kimi-k2.6` 携带 `stream_options` 可成功。

但当客户端显式携带部分 OpenAI 常见默认采样参数时,上游会拒绝:

```text
kimi-k2.6 + temperature != 1  -> 400 invalid temperature: only 1 is allowed for this model
kimi-k2.6 + top_p != 0.95     -> 400 invalid top_p: only 0.95 is allowed for this model
kimi-k2.6 + empty user        -> 400 invalid request / empty user content
```

这三个问题的性质不同:

| 问题 | 归因 | 是否当前网关 bug |
|---|---|---|
| `temperature != 1` | 上游模型固定参数约束 | 否 |
| `top_p != 0.95` | 上游模型固定参数约束 | 否 |
| 空 `user` message | 客户端请求内容非法 / 上游校验拒绝 | 否 |

但如果网关完全透明透传,ChatWise 等 OpenAI-compatible 客户端默认携带 `temperature/top_p` 时,用户体感会变成“别的转发站能用,我们不能用”。因此这不是必须修复的协议 bug,但需要进入网关兼容治理。

## 2. LiteLLM 参考结论

查 LiteLLM Moonshot/Kimi 适配代码后,结论是:LiteLLM 并没有完整硬编码解决 `kimi-k2.6` 的固定采样参数问题,它主要做 provider 级 OpenAI-compatible 转发和少量 normalize。

LiteLLM 当前行为要点:

- `moonshot/kimi-k2.6` 在模型表中声明为 `litellm_provider=moonshot`。
- 模型表声明 `supports_function_calling=true`、`supports_reasoning=true`、`supports_tool_choice=true`、`supports_vision=true`。
- Moonshot adapter 继承 OpenAI adapter,主体仍是 OpenAI-compatible 转发。
- 对 `temperature` 只做通用 Moonshot normalize:
  - `temperature > 1` 时改为 `1`。
  - `temperature < 0.3 && n > 1` 时改为 `0.3`。
- 未看到针对 `kimi-k2.6` 把任意 `temperature` 强制改成 `1` 的逻辑。
- 未看到针对 `kimi-k2.6` 把 `top_p` 强制改成 `0.95` 的逻辑。
- 未看到自动修复空 `user` message 的逻辑。

因此“其他转发站好使”通常来自以下原因之一:

1. 客户端没有发送这些参数。
2. 转发站丢弃 OpenAI 客户端默认噪音参数。
3. 转发站把固定采样参数 normalize/omit 后再发。
4. 转发站在上游报错后移除报错参数重试。
5. SDK/客户端配置本身没有携带这些默认参数。

## 3. 问题本质

OpenAI-compatible 入口面对的不只是“字段能否转发”,还包括三个层面的兼容问题:

```text
参数是否存在 -> presence support
参数值是否合法 -> value constraint
参数被处理后语义是否仍保真 -> semantic preservation
```

`kimi-k2.6 temperature/top_p` 属于 value constraint。

它和 MiniMax `tools unsupported_param` 不是同类问题:

| 场景 | 问题类型 | 正确处理 |
|---|---|---|
| Kimi `temperature/top_p` 固定值 | 模型参数值约束 | 可配置 omit/normalize/reject |
| MiniMax `tools` 被网关拦截 | 网关 capability/admission 配置与实现问题 | binding-aware capability 修复 |
| 空 user message | 请求内容非法 | reject |
| 非法 role=tool 顺序 | 对话历史非法 | reject |

## 4. 处理原则

### 4.1 不应简单透明透传

透明透传虽然技术上“不是网关 bug”,但会让普通 OpenAI-compatible 客户端的默认参数导致请求失败。

面向产品体验,网关应该具备客户端默认参数兼容能力。

### 4.2 不应代码硬编码模型

禁止在 hot path 中写:

```go
if model == "kimi-k2.6" {
    delete(body, "temperature")
    delete(body, "top_p")
}
```

原因:

- 模型事实会变化。
- 新模型/新厂商会重复出现类似问题。
- 代码会退化成 vendor/model if-else。
- 无法解释每次请求为什么被改写。

### 4.3 规则必须配置化

第一性原理判据:

```text
模型是否固定 temperature/top_p 是事实 -> 配置。
网关如何执行 omit/normalize/reject 是算法 -> 代码。
某次请求被怎样处置是事实 -> event/evidence。
```

### 4.4 不能静默丢弃高语义参数

不是所有参数都能自动 drop。

| 参数类别 | 示例 | 默认策略 | 原因 |
|---|---|---|---|
| 固定采样参数 | `temperature/top_p/presence_penalty/frequency_penalty` | `omit_with_warning` 或 `normalize_with_warning` | 上游固定值,客户端默认值通常只是 UI/SDK 噪音 |
| 成本/数量参数 | `n/max_tokens` | `reject` 或显式配置 | 影响成本、输出数量和 SLA |
| 语义能力参数 | `tools/tool_choice/response_format/reasoning_effort` | `reject` 或 route 到支持路径 | 静默丢弃会改变用户期望 |
| 对话内容 | 空 `user` message、非法 `role=tool` 顺序 | `reject` | 网关不能替客户端发明内容 |
| 观测/非语义默认项 | 空 `metadata/user`、不支持的 usage 统计开关 | `omit_with_warning` | 不影响模型生成语义,但必须记录证据 |

## 5. 目标方案:RequestParamPolicy

新增模型/绑定/路由级 `request_param_policy`,用于描述参数值约束与兼容动作。

示例:

```yaml
models:
  kimi-k2.6:
    request_param_policy:
      temperature:
        category: sampling
        upstream_behavior: fixed
        fixed_value: 1
        on_equal: omit
        on_mismatch: omit_with_warning
      top_p:
        category: sampling
        upstream_behavior: fixed
        fixed_value: 0.95
        on_equal: omit
        on_mismatch: omit_with_warning
      presence_penalty:
        category: sampling
        upstream_behavior: fixed
        fixed_value: 0
        on_equal: omit
        on_mismatch: omit_with_warning
      frequency_penalty:
        category: sampling
        upstream_behavior: fixed
        fixed_value: 0
        on_equal: omit
        on_mismatch: omit_with_warning
      n:
        category: generation_count
        upstream_behavior: fixed
        fixed_value: 1
        on_equal: omit
        on_mismatch: reject
```

动作语义:

| 动作 | 含义 |
|---|---|
| `preserve` | 原样转发 |
| `omit` | 不发给上游,记录 evidence |
| `omit_with_warning` | 不发给上游,记录 evidence,debug/event 可见 |
| `normalize` | 改成配置值,记录原值和目标值 |
| `normalize_with_warning` | 改成配置值,并显式记录兼容动作 |
| `reject` | 返回 4xx,错误中标明 param/model/constraint/建议动作 |

## 6. Compatibility Mode

为 OpenAI-compatible 客户端增加兼容模式。

示例配置:

```yaml
compatibility_mode:
  openai_client_defaults: true
  drop_unsupported_default_params: true
  reject_semantic_params: true
```

行为示例:

客户端请求:

```json
{
  "model": "kimi-k2.6",
  "messages": [{"role": "user", "content": "hi"}],
  "temperature": 0.7,
  "top_p": 1
}
```

兼容模式下发往上游:

```json
{
  "model": "kimi-k2.6",
  "messages": [{"role": "user", "content": "hi"}]
}
```

这不是假装上游支持 `temperature=0.7`,而是识别出该模型使用固定采样参数,客户端默认值不应导致请求失败。

关闭兼容模式时,网关可以提前返回更清楚的 400:

```json
{
  "error": {
    "type": "invalid_request_error",
    "code": "model_param_constraint_violation",
    "param": "temperature",
    "message": "kimi-k2.6 only allows temperature=1. Omit this parameter or set it to 1."
  }
}
```

## 7. FieldDisposition 证据要求

任何非 `preserve` 行为都必须记录 `FieldDisposition` 原子事实。

示例:

```json
{
  "field_path": "$.temperature",
  "source": "client_request",
  "action": "omitted",
  "reason": "model_fixed_sampling_param",
  "client_value": 0.7,
  "upstream_fixed_value": 1,
  "policy_ref": "models.kimi-k2.6.request_param_policy.temperature",
  "safe_to_omit": true
}
```

记录要求:

- RequestEvent 只保存原子事实或 external refs,不做聚合。
- 大 evidence 进入 S3/外部存储,RequestEvent 留 `field_disposition_refs`。
- RawBodyEvent 证明 client request / upstream request 实际 wire bytes。
- FieldDisposition 解释为什么某字段被 `omit/normalize/reject/adapt`。
- 所有改变必须能通过 admindebug 查询。

## 8. 对不同问题的最终处理策略

| 问题 | 默认策略 | 说明 |
|---|---|---|
| `kimi-k2.6 temperature=0.7` | compatibility mode 下 `omit_with_warning` | 不打挂 ChatWise 默认参数 |
| `kimi-k2.6 top_p=1` | compatibility mode 下 `omit_with_warning` | 不打挂 ChatWise 默认参数 |
| `kimi-k2.6 n != 1` | `reject` | 影响输出数量与成本,不自动改 |
| 空 `user` message | `reject` | 请求内容非法 |
| 非法 `role=tool` 顺序 | `reject` | 对话历史非法 |
| unsupported `tools` | `reject` 或 route 到支持路径 | 不能静默丢弃语义能力 |
| unsupported `response_format` | `reject` 或 route 到支持路径 | 不能静默丢弃结构化输出要求 |
| unsupported `reasoning_effort` | `reject` 或 route 到支持路径 | 不能静默丢弃推理行为要求 |
| unsupported `stream_options.include_usage` | 可配置 `omit_with_warning` | 只影响流式 usage 统计,需记录证据 |

## 9. 落地任务

| ID | 任务 | 验收 |
|---|---|---|
| PR12-A | RequestParamPolicy schema | 支持 model/binding scoped 固定值、值域、组合约束与 on_violation 策略 |
| PR12-B | Compatibility mode admission/transform | 对低风险客户端默认参数执行 omit/normalize/reject,不硬编码 vendor/model |
| PR12-C | Kimi K2.6 fixed sampling fixture | `temperature/top_p/presence/frequency` 的 omit_with_warning 有 FieldDisposition 证据 |
| PR12-D | Semantic param fail-closed guard | `tools/response_format/reasoning_effort` 等语义参数不允许静默 drop |
| PR11-C | 请求侧 disposition 接入 | `omit/normalize/reject` 写入 FieldDisposition |
| PR10-A | Raw-body diff oracle | client request 与 upstream request 差异均由 policy 声明解释 |

## 10. 验收标准

1. ChatWise 类客户端发送 `kimi-k2.6 + temperature=0.7 + top_p=1` 时,compatibility mode 可转成不携带这些固定采样参数的上游请求。
2. 同一次请求的 RequestEvent / external evidence 中能看到 `temperature/top_p` 的 FieldDisposition。
3. 关闭 compatibility mode 时,网关按配置提前返回可读 400,而不是让上游错误透出为不可解释失败。
4. `tools/response_format/reasoning_effort` 等语义能力在不支持路径上仍然 fail-closed。
5. 空 `user` message 和非法 `role=tool` 顺序继续 reject。
6. 代码中没有新增 vendor/model name hot-path if-else。
7. conformance fixture 能证明 client request、upstream request、upstream response、client response 的字段差异都可解释。

## 11. 最终结论

`kimi-k2.6 temperature/top_p` 不应归类为当前网关协议适配 bug,但应该归类为 OpenAI-compatible 客户端兼容增强。

目标不是把网关变成一堆厂商 if-else,而是建立通用机制:

```text
用户默认参数不应打挂可执行请求;
网关不伪造上游能力;
所有改变都可追溯;
规则来自配置,不是 vendor if-else。
```
