# 首发排障日志 Checklist

这份清单按一次请求的生命周期来排查，目标是快速判断问题落在：

- 接入层
- 认证层
- 路由层
- 转发层
- 响应层

默认前提：

- 已开启当前网关的核心步骤日志
- 日志中已经带 `step` / `step_code` / `result`
- 日志中不会打印 `api_key`、token、secret 等敏感信息

---

## 1. 先用 `request_id` 串起整条链路

优先找：

- `request_in`
- `request_out`
- `X-Request-ID`
- `request_id=...`

如果用户有 `X-Client-Request-ID`，也一起带上，方便和客户端侧日志对齐。

如果日志平台支持字段检索，优先同时查：

- `request_id=...`
- `step_code=...`
- `result=reject|error|retry`

---

## 2. 接入层排查

### 2.1 `请求进入网关`

看这些字段：

- `path`
- `method`
- `protocol`
- `decoder`

判断：

- path 是否打到了预期入口
- 是否命中了正确 decoder
- 客户端到底是按 openai / responses / anthropic / gemini / glm 进来的

典型问题：

- 路由没进来：通常是路径或方法不对
- 命中错误 decoder：通常是 endpoint 设计或客户端 SDK 选择不对

### 2.2 `请求解码`

看这些字段：

- `requested_model`
- `body_size`
- `message_count`
- `stream`
- `decoder`

判断：

- model 是否被正确读出来
- stream/non-stream 是否符合预期
- message 数量是否异常
- body 是否过大或为空

如果这里直接 `reject`：

- 优先看协议字段缺失
- 看 body JSON 是否不合法
- 看必填字段是否缺失

---

## 3. 认证层排查

### 3.1 `开始执行认证与转发主链路`

这一步确认请求已经从 ingress 进入主链路。

### 3.2 `执行认证链`

如果被拒绝，重点看：

- `checker`
- `status`
- `error_code`

同时再找更细的 checker 步骤日志，例如：

- `执行 ip 白名单检查`
- `执行 key 校验`
- `执行模型权限检查`
- 其他 admission checker

判断：

- 是 IP/风控问题
- 是 key 本身问题
- 是模型权限问题
- 是幂等/配额/并发类问题

如果认证阶段就结束，请不要继续怀疑 upstream/provider。

---

## 4. 路由层排查

### 4.1 `开始路由规划`

先确认请求已经进入路由阶段。

### 4.2 `模型主路由解析`

看这些字段：

- `requested_model`
- `resolved_model`
- `model_resolution`

判断：

- 是否 direct
- 是否 alias
- 是否 quota_degrade

如果 `requested_model != resolved_model`，先区分：

- 等价 alias 映射
- quota degrade

不要把它们混为一谈。

### 4.3 `配额降级目标判定`

看这些字段：

- `degrade_target`
- `decision`
- `fallback_policy_source`

判断：

- quota degrade 是否被忽略
- 是否因为默认禁止 cross-model 而被拒绝
- 是否因为模型权限不允许而被拒绝

### 4.4 `跨模型 fallback 规划`

看这些字段：

- `allow_fallback`
- `fallback_policy_source`

判断：

- 当前请求是否真的允许跨模型 fallback
- 来源是：
  - `request_header`
  - `model_default`
  - `platform_default`
  - `default_deny`

### 4.5 `追加 fallback 模型计划` / `fallback 模型权限检查`

判断：

- fallback 链有没有被展开
- fallback 模型是否被 key 权限拦住

### 4.6 `路由规划`

看这些字段：

- `plan_count`
- `resolved_model`
- `model_resolution`
- `allow_fallback`
- `fallback_policy_source`

如果 `plan_count=0` 或直接 `reject`，再结合 planner error 看是：

- model 不存在
- route 都被 filter 掉
- circuit breaker / cooling / provider constraints 导致无可用路径

---

## 5. 转发层排查

### 5.1 `解析 provider profile 与 adapter bundle`

这是首发最关键的新步骤之一。

看这些字段：

- `provider`
- `provider_profile`
- `adapter_override`
- `adapter_bundle`
- `profile_protocol`
- `upstream_protocol`
- `default_auth_type`
- `default_api_version`

判断：

- provider profile 是否命中
- 是否走了预期 bundle
- 是否被 `adapter_override` 改写
- provider 自己声明协议是什么
- 实际用于上游转发的协议是什么

典型问题：

- profile 配了但 bundle 没注册
- route 上有 override，导致走了非预期 adapter
- 以为是 openai-compatible，实际用了独立 bundle

### 5.2 `准备上游尝试`

看这些字段：

- `attempt`
- `provider`
- `upstream_model`
- `upstream_key_id`
- `base_url`
- `is_fallback`
- `adapter_bundle`
- `upstream_protocol`

判断：

- 实际打到哪个 provider/base_url
- 是主路径还是 fallback
- 用的是哪个 upstream model

### 5.3 `上游尝试完成`

看这些字段：

- `status`
- `latency_ms`
- `attempt`
- `provider`
- `upstream_model`
- `is_fallback`

判断：

- provider 是否成功返回
- 是不是 429 / 5xx / 连接错误
- 是否已经切到 fallback

如果同一个请求反复 retry，要结合前面 `attempt` 看是否卡在某个 provider 或某个 key。

---

## 6. 响应层排查

### 6.1 `处理上游响应`

看这些字段：

- `status`
- `streamed`

判断：

- 进入的是 stream 还是 non-stream 路径
- 是 provider error body 处理，还是正常格式化路径

### 6.2 `响应已写回客户端`

看这些字段：

- `write_mode`
- `status`
- `response_bytes`
- `content_type`

常见 `write_mode`：

- `formatted`
- `passthrough`
- `stream`
- `protocol_error`
- `upstream_error`

判断：

- 是成功格式化回客户端
- 还是因为 transform 失败走了 raw passthrough
- 还是返回了协议化错误

如果是跨协议请求，尤其要关注是否发生了 transform failure。

---

## 7. 结束态排查

### 7.1 `调度与转发完成`

看这些字段：

- `status`
- `fallback`
- `fallback_count`
- `provider`
- `upstream_model`
- `total_ms`

### 7.2 `请求结束`

看这些字段：

- `status`
- `response_bytes`
- `fallback`
- `fallback_count`
- `replayed`
- `total_ms`

最后确认：

- 请求是否成功
- 是否命中过 fallback
- 是否是幂等重放
- 总耗时是否异常

---

## 8. 快速定位法

### 情况 A：没有 `请求解码`

优先怀疑：

- 路由没命中
- 方法不对
- 中间件提前拦截

### 情况 B：有 `请求解码`，没有 `执行认证链 pass`

优先怀疑：

- IP 白名单
- key 校验
- 模型权限
- 配额/并发 admission

### 情况 C：有 `路由规划`，没有 `准备上游尝试`

优先怀疑：

- plan 为空
- cooling / circuit breaker / gate 直接拦掉

### 情况 D：有 `准备上游尝试`，没有成功的 `上游尝试完成`

优先怀疑：

- base_url 不对
- provider 不可用
- 上游超时 / 429 / 5xx
- bundle / adapter 选错

### 情况 E：上游成功了，但客户端仍报错

优先怀疑：

- response transform / formatter
- protocol contract 不匹配
- stream 写回问题

---

## 9. 首发重点关注的 5 类问题

1. 错误 decoder / 错误 ingress protocol
2. alias、degrade、fallback 混淆
3. provider profile / bundle 选错
4. route allow_fallback 配置与实际生效值不一致
5. 上游成功但响应格式化失败

---

## 10. 一条推荐排查顺序

1. 先按 `request_id` 串日志
2. 看 `请求进入网关` / `请求解码`
3. 看 `执行认证链`
4. 看 `模型主路由解析` / `路由规划`
5. 看 `解析 provider profile 与 adapter bundle`
6. 看 `准备上游尝试` / `上游尝试完成`
7. 看 `处理上游响应` / `响应已写回客户端`
8. 最后看 `请求结束`

如果你们要把这份清单交给运维或值班同学，建议配合：

- `request_id`
- `client_request_id`
- 请求时间窗口
- 客户端协议类型
- 目标模型名

一起作为问题单的最小信息集。
