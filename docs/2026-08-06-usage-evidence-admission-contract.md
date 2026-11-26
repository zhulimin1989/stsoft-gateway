# Gateway 计量证据与准入失效合约（2026-08-06）

> 状态：normative
> 范围：Gateway 计量事实、上游身份、Publisher → Gateway 准入缓存失效
> 不在范围：价格、扣费、补扣、余额计算、账务 correction 和历史数据回填

`usage_evidence` 描述供应商证据质量，`prompt_tokens` / `completion_tokens` /
`token_extras` 描述 Gateway 已投影出的计量数值。两者必须正交：证据不完整可以产生内部
provider evidence case、告警和线路熔断，但不能单独成为客户结算挂起、资金占用或账户限制
的条件。客户金额是否可结算只能由 Billing 根据计量数值和适用 tariff 判断。

## 1. UsageEvent v2 的兼容规则

本次保持 `UsageEventVersion = "v2"`。新增字段均为 `omitempty`，因此属于 MINOR 扩展：

- `usage_evidence`
- `usage_evidence.dimensions_present`
- `provider_reconciliation_required`
- `upstream_response_id`
- `provider_credential_ref`
- `provider_account_ref`
- `producer_build_sha`
- `provider_usage_hash`
- `stream_end_reason`

新版本 `BuildUsageEvent` 必须总是写出 `usage_evidence` 和
`provider_reconciliation_required`，包括显式的 `false`。字段使用指针仅为兼容
历史 v2 事件；消费方遇到字段缺失时，不得推断为 `complete`，必须按
`unverified` 进入内部证据核验。该状态不得改变事件已有计量数值，也不得单独阻塞客户
结算。

`provider_credential_ref` 只能写内部不透明的 credential/key identifier，禁止写 API key
或其他密钥原文；Gateway 当前不承诺该 identifier 一定是 UUID。

`provider_account_ref` 只能来自控制面稳定账户标识，是 opaque stable ID，不假定 UUID 或
厂商格式。字段为空在 SHADOW 阶段允许；非空值必须原样（禁止 trim）满足 1..128 位
ASCII：`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`。禁止使用 credential ref、API Key、
Ciphertext、BaseURL 或 request ID 回退伪造。Gateway 对非空非法值 fail closed，错误与日志
不得回显原始 ref；字段为空时应告警并进入内部证据核验，不得因此隔离客户账务。

账户标识必须按 credential lane 取唯一权威来源，禁止跨 lane 回退：普通 `keypool`
从所选 KeyPoolEntry 读取；`dedicated_upstream` 从该用户的
DedicatedUpstreamCredential 读取；`provider_entitlement` 从 ProviderInfo 读取。当前
`provider_entitlement` 仅补齐了字段合同，尚未在本 PR 交付真实 entitlement credential
transport，不能把它当成已可 ENFORCE 的生产执行链路。任一 lane 缺值就保持空并告警/
隔离，不能借用另一个 lane 的值。

各 lane 还必须拒绝与敏感/非账户字段相等的 ref：普通 `keypool` 拒绝
`ref == KeyID/Ciphertext/Plaintext`（包括 KMS 解密成功后的再次检查）；
`dedicated_upstream` 拒绝 `ref == UpstreamKeyID/Ciphertext/Plaintext`（包含解密首次返回和
credential cache 命中两条路径）；`provider_entitlement` 拒绝
`ref == ProviderInfo.ID/BaseURL`。

`producer_build_sha` 是镜像构建时通过 ldflags 注入的完整 40 位小写 Git SHA。两个正式
Dockerfile 都必须由调用方显式提供该值，并在构建产物中执行 `/gateway --build-sha` 验证；
缺失、缩写或非规范值必须让镜像构建失败。源码构建的未验证二进制只有在
`GATEWAY_ALLOW_UNVERIFIED_BUILD=true` 且环境精确为 `dev`、`development`、`local`、`ci`
或 `test` 时才能启动；`test-*`、`uat-*`、`prod-*` 与未知环境仍 fail-closed。禁止依赖
`prod` 前缀或使用运行时任意字符串。
部署清单还必须固定 ECR/OCI manifest digest；
可变 tag 不能替代镜像身份，`producer_build_sha` 也不能替代 digest。`provider_usage_hash` 必须从独立保存的 provider
usage 快照计算，不能从最终 UsageEvent 反向计算；当前它只用于关联与定位，不是可独立
验证的收费凭据。`stream_end_reason` 直接记录实际流结束分类，不得据此伪造
`terminal_frame_seen`。

`resolved_api_type` 是兼容期观测字段，不是路由输入。若历史
`ExecutedApiType` 为空（protocol-binding 主路径允许如此），UsageEvent 必须回退写实际
`ExecutedOutboundProtocol`；adapter/routing 仍只消费 planner 固化的 OutboundSpec。

**客户结算硬闸 NO-GO：** 当前 UsageEvent 没有携带可供 Billing 独立重算的 canonical
provider usage snapshot，因此 `provider_usage_hash`、`producer_build_sha`、provider account/
request ID 或四维 presence 都不能作为允许或拒绝客户结算的证明。若后续需要精确供应商
对账，可另行落地 `provider_usage_snapshot.v1`（包含 schema 版本、每个维度的 value +
presence、非法/钳制状态、计价 extras 和跨语言 golden vectors），但它仍属于供应商审计
合同，不能把 provider evidence case 的生命周期转化成客户资金 hold。

**NO_CHARGE 消费规则：** Gateway 的 `token_extras` 合同只携带已观察到的非零
vendor-raw 字段，Anthropic 使用 `cache_read_input_tokens`，不会为了消费方制造
`cached_tokens: 0` 或 `cache_creation_input_tokens: 0`。权威全零应由核心 token 全零、
`token_source=provider` 与 presence 信息共同表达。Billing 不得要求 extra 显式为 0，也不得
通过 Gateway 伪造未出现的维度来绕过判断；金额可确定时应直接关闭客户结算，证据差异留在
内部 provider evidence case。

## 2. usage_evidence 语义

### source

- `provider_terminal`：流式终点附近的 provider usage。
- `provider_response`：非流式 provider response usage。
- `gateway_estimate`：Gateway tokenizer 或兜底估算。
- `gateway_observed`：图片数、视频任务等 Gateway 可直接观察的非 token 单位。
- `unknown`：无法证明来源。

### status

- `complete`：协议、来源和所需 provider usage 事实完整，且未发生钳制或非法值。
- `partial`：仅部分 usage 维度可信，或流未正常完成。
- `missing`：没有可用 provider usage。
- `invalid`：出现负数、溢出、非单调回退后保守钳制等异常。
- `unverified`：历史或自定义链路声称来自 provider，但缺少足够协议证据。

Anthropic（以及空/未知协议）没有独立 `ProviderUsageSnapshot` 时，即使
`token_source=provider` 且协议/正常结束已知，也必须标记 `unverified` 并要求对账。普通
int 无法区分 provider 省略字段与显式 0，不能仅凭数值和协议名称声明 presence-backed
authority。

**临时跨服务兼容债务：** 尚未改成 presence-aware snapshot 的已注册非 Anthropic legacy
路径（包括 OpenAI/Gemini）暂时保留历史 `complete/false`，但
`dimensions_present` 仍为空，供 evidence evaluator 告警和内部核验。兼容分支必须保留
既有异常流保护：当 `stream_end_reason` 非空且不是
`normal_end`、同时未观察到 terminal frame 时仍为 `partial/true`；若断连前已经观察到
权威 terminal，则保持历史 evidence verdict。这个例外不代表证据真实完整；待这些 parser
都产生独立 snapshot 后必须删除，不能把例外扩展到 Anthropic、空协议或未知协议。

`token_source` 只描述最终数值来自 provider 还是 Gateway 估算，不等同于证据完整度。
例如 GLM-5.2 Anthropic 终帧提供 input/cache-read/output、但省略 cache-creation 时，数值仍
可标记 `token_source=provider`，同时 `usage_evidence.status=partial` 且
`provider_reconciliation_required=true`。此时 Gateway 继续输出已知数值，Billing 根据 tariff
判断客户金额；后两个字段只用于内部供应商证据核验，不能自动创建客户侧 OPEN/hold。

GLM Anthropic 在输入超过上下文窗口时可能先在 `message_start` 明确返回
`output_tokens=0`，再于终止 `message_delta` 返回更新后的 `input_tokens` 和
`stop_reason=model_context_window_exceeded`，但不重复 output 维度。仅当该零值确实来自
provider、流内没有观察到输出内容且随后收到协议终帧时，Gateway 将先前的零输出视为终止
数值并保留 `token_source=provider`。普通终止、从未报告 output、出现过输出内容、无协议
终帧或数值非法的请求不得套用此例外，仍按不完整 usage 进入估算/对账路径。

`terminal_frame_seen` 只反映解析器是否明确看到协议终帧，直接取
`RequestContext.SSETerminalFrameSeen`。不得根据 `stream_end_reason=normal` 推断为
`true`。

`dimensions_present` 必须来自 provider payload 的请求级 presence 状态，不能因为 Go
数值默认值为 0 就声明完整。Anthropic 完整证据必须显式包含
`input_tokens`、`output_tokens`、`cache_read_input_tokens` 和
`cache_creation_input_tokens`；协议若明确约定 omitted=0，须先以真实响应验证并在
profile/合同中记录后才可声明权威 0。这里的“完整”仅指证据完整度，不代表缺少任一维度
时计量数值整体无效。

当 Anthropic 累计 usage 非单调时，Gateway 为防止少算会保留上一较大值，但必须把
证据标为 `invalid` 并设置 `provider_reconciliation_required=true`；保守计量值不等于
精确 provider truth。

## 3. 生产告警边界

只要 Anthropic 终帧快照明确满足：

```text
input_tokens_reported = true
input_tokens > 0
UsageEvent.prompt_tokens - cache_read - cache_creation != input_tokens
```

Gateway 必须立即产生 `usage_merge / merge_mismatch` critical 告警。该检查不依赖
`ProviderUsageComplete`，所以 output/cache 维度不完整时也不能漏报；完整快照路径不得
重复增加同一指标。

## 4. 上游身份合约

HTTP 请求关联 ID 的优先级固定为：

1. `Anthropic-Request-Id`
2. `Request-Id`
3. `X-Request-Id`

`upstream_request_id` 写最高优先级的第一个非空值；所有候选值保存在
`provider_response_headers`，用于冲突取证。

Anthropic `message_start.message.id` 和非流式 JSON 顶层 `id` 是生成结果对象 ID，写入
`upstream_response_id`，不得覆盖 HTTP 请求关联 ID。

Fallback 每次真实 transport 调用前必须清空上一 attempt 的 request/response ID、候选
headers、TTFB 和 Retry-After；清空前上一 attempt 的事实必须已经复制到
`RequestEvent.decision.attempts[]`。响应 adapter 晚于 attempt 记账解析出的 ID，必须回填
到最后一次真实 attempt。

## 5. Publisher → Gateway 准入失效

Redis 仍是 allow/deny 的唯一真值。Publisher 在原子提交 Redis 投影后发布：

```json
{"type":"key_admission_update","key_id":"<uuid>","decision_version":42,"allowed":false}
```

或全量快照替换通知：

```json
{"type":"admission_snapshot_replaced","decision_version":43}
```

频道固定为 `gw:admission:update`。

- `allowed` 只用于诊断；Gateway 不直接相信它，只失效缓存并重新读取 Redis。
- 旧 Publisher 的 `decision_version=0` 或字段缺失仍然必须失效；version 只记录 warning，
  不能阻止安全的 invalidation hint。
- go-redis 自动重连后 Pub/Sub 不会补发断线期消息。Gateway 使用 subscription event
  检测重连，并执行 `InvalidateAll`。
- 每次显式重新订阅成功也执行 `InvalidateAll`。

## 6. 上线开关与顺序

1. Gateway 的 additive 解析、证据、告警和独立 AdmissionSubscriber 可先灰度；
   `GATEWAY_BALANCE_GATE_CACHE_TTL_MS=0`、
   `GATEWAY_BALANCE_MISSING_FAIL_CLOSED=false` 保持默认。
2. Publisher 先以兼容模式部署：原子提交 Redis 后发布 `gw:admission:update`，但暂不把
   缺失状态当作 deny；验证真实消息、断线重连和 Gateway 重读行为。
3. Billing 必须将客户结算与 provider evidence case 分开：先按计量数值和 tariff 完成客户
   结算或采用客户保护的最小金额/平台吸收策略，再把 `usage_evidence` 和
   `provider_reconciliation_required` 落入内部证据核验；内部 OPEN 不得占用客户余额。
4. Publisher 回填所有 active key 的 admission 投影，并验证 coverage 达到 100%。
5. 上述消费者和覆盖率均就绪后，才启用 Publisher strict，再设置
   `GATEWAY_BALANCE_MISSING_FAIL_CLOSED=true`。
6. 只有在通知、自动重连全量失效和监控均验证后，才考虑把 balance cache TTL 配置为
   正数；TTL 仅是失效提示遗漏时的上限，不是主要一致性机制。

Gateway 与 Publisher 两个 PR 单独上线只提供事实和失效基础设施，**不构成完整结算闭环**；
Billing 的客户结算/provider evidence case 解耦是上线前置依赖。
