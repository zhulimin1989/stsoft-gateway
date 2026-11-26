# key spend runtime state 对接契约

> 本文定义 control-server 与 gateway 之间关于 `key spend runtime state` 的最小对接协议。目标是把 key spend 的动态金额状态从 `KeyMeta.Policies[]` 中拆出来，让 gateway 能在不承担完整计费系统职责的前提下，做 **只读运行态拦截** 与 **可观测输出**。

---

## 1. 目标与边界

### 1.1 这份契约解决什么问题

当前 key 级 `amount_usd + settle_only` policy 只表达：

- 这个 key 有 spend limit 配置
- limit 的静态上限是多少

但它本身不表达：

- 已消费多少
- 在途 pending 多少
- 当前剩余额度多少

所以需要额外的 runtime state，供 gateway 热路径只读消费。

### 1.2 这份契约不解决什么问题

当前阶段 **不做**：

- gateway 侧金额预占
- gateway 侧 finalize / release
- gateway 侧真实记账
- gateway 侧价格计算

因此当前能力边界是：

- **gateway 只读 runtime state**
- **control-server 仍是真值写入方**

---

## 2. Redis 数据合同

### 2.1 Redis Key

- Redis Hash：`gw:key_spend_state`
- field：`key_id`
- value：`JSON(model.KeySpendState)`

### 2.2 JSON 结构

```json
{
  "key_id": "k-123",
  "limit_value": 1000000,
  "used_value": 320000,
  "pending_value": 80000,
  "remaining_value": 600000,
  "revision": 17,
  "updated_at": "2026-05-09T12:30:00Z"
}
```

### 2.3 字段语义

| 字段 | 含义 | 是否必填 | 说明 |
| - | - | - | - |
| `key_id` | 平台内部 key 标识 | 是 | 必须等于 `KeyMeta.KeyID` / `RequestContext.KeyID` |
| `limit_value` | 当前 key spend 上限 | 建议填 | 单位应与 policy 的 `limit_value` 保持一致 |
| `used_value` | 已结算消费 | 否 | 建议填，缺省按 0 处理 |
| `pending_value` | 在途消费 | 否 | 建议填，缺省按 0 处理 |
| `remaining_value` | 当前剩余额度 | 建议填 | 若缺失且 `limit_value > 0`，gateway 可退化为 `limit - used - pending` |
| `revision` | runtime state 版本号 | 建议填 | 用于日志与排障 |
| `updated_at` | 生成时间 | 否 | 仅用于审计与排障 |

### 2.4 单位要求

必须与 gateway 当前 `amount_usd` policy 的 `limit_value` 单位保持一致。

当前建议统一为：

- `micro_usd`

也就是说：

- `policy.limit_value`
- `KeySpendState.limit_value`
- `used_value`
- `pending_value`
- `remaining_value`

必须全部使用同一单位，不能混用 `usd / micro_usd / nano_usd`。

---

## 3. Pub/Sub 消息合同

### 3.1 增量更新消息

当前 gateway 已支持：

- `type = "key_spend_update"`

建议消息体：

```json
{
  "type": "key_spend_update",
  "key_id": "k-123"
}
```

### 3.2 兼容复用消息

gateway 当前也会在下面两类消息到来时顺带失效 key spend LRU：

- `key_update`
- `key_revoke`

因此 control-server 可以按变更类型选择：

1. 只更新 spend runtime：
   - 发 `key_spend_update`
2. 同时更新 key contract / key status / key spend：
   - 发 `key_update`
3. 撤销 key：
   - 发 `key_revoke`

### 3.3 发布顺序要求

必须遵守：

1. 先写 `gw:key_spend_state`
2. 再发布 `key_spend_update`

不要反过来。

否则 gateway 收到失效通知后，下一跳回源仍可能读到旧值。

---

## 4. gateway 当前消费语义

### 4.1 命中 key spend policy，但没有 runtime state

当前行为：

- `record_only`
- 不拒绝请求
- 事件里记 `key_spend_runtime_not_enabled`

适用场景：

- control-server 还未接入 `gw:key_spend_state`
- 某些老 key 尚未回填 runtime state

### 4.2 命中 key spend policy，查 runtime state 失败

当前行为：

- fail-open
- 不拒绝请求
- 事件里记 `key_spend_state_unavailable`

原因：

- 首发阶段优先保证 gateway 可用性，不因为 runtime state 读取异常放大故障面

### 4.3 命中 key spend policy，且 runtime state 存在

当前行为：

- 只读判定
- `remaining > 0`：放行
- `remaining <= 0`：拒绝

返回错误：

- `429`
- `code = "key_spend_exceeded"`

注意：

- 当前仍然**不是** hard reserve
- 只是 control-server 真值驱动下的 **runtime read-only gate**

---

## 5. gateway 对字段的解释规则

### 5.1 limit_value

优先级：

1. `KeySpendState.limit_value`
2. 若其为空或 `<= 0`，回退到 policy 的 `limit_value`

这样做的原因是：

- runtime state 可能代表控制面已经重编后的最新预算快照
- 但 gateway 仍保留静态 policy 作为兜底值

### 5.2 remaining_value

解释规则：

1. 如果 `remaining_value != 0`，直接使用
2. 否则如果 `limit_value > 0`，按 `limit - used - pending` 计算
3. 否则视为 0

注意：

- 这里的 `remaining_value == 0` 目前会和“真实剩余为 0”复用同一数值语义
- 所以 control-server 最好显式写出 `remaining_value`

### 5.3 used / pending

gateway 当前只用于：

- 日志
- RequestEvent / UsageEvent
- request_end event attributes

当前不会基于它们做 reserve / finalize。

---

## 6. control-server 侧建议写入时机

建议至少覆盖下面几类时机：

1. key 创建后首次初始化
   - 给有 spend_limit 的 key 写一条初始 runtime state
2. key spend usage 聚合值变化后
   - 更新 `used_value` / `pending_value` / `remaining_value`
3. key spend limit 配置变化后
   - 更新 `limit_value`
4. key 撤销后
   - 可删除 Hash field，或保留终态并同时发 `key_revoke`

---

## 7. 当前推荐的 control-server 写入策略

### 7.1 最小可落地版本

最小版本只需要保证：

- `key_id`
- `limit_value`
- `used_value`
- `remaining_value`
- `revision`

这已经足够让 gateway 做 read-only gate。

### 7.2 更完整版本

建议完整写入：

- `key_id`
- `limit_value`
- `used_value`
- `pending_value`
- `remaining_value`
- `revision`
- `updated_at`

这样后续如果要升级为：

- request 级 pending 可视化
- hard reserve
- reconcile / 对账

就不需要重新改数据合同。

---

## 8. 异常与兜底原则

### 8.1 gateway 兜底原则

当前 gateway 采用：

- runtime state 缺失：`record_only`
- runtime state 读取失败：fail-open
- runtime state 存在且剩余耗尽：拒绝

### 8.2 control-server 兜底要求

control-server 应避免：

- 发布消息但未先写 Redis
- 写入单位不一致
- `key_id` 与 KeyMeta 不一致
- `remaining_value` 和 `used/pending/limit` 严重矛盾

如果出现这些问题，gateway 侧虽然仍能保持可用，但会出现：

- 错误放行
- 错误拒绝
- 日志与账务口径不一致

---

## 9. 当前代码已支持的接入点

当前 gateway 已支持以下内容：

- 读取 `gw:key_spend_state`
- 本地 LRU + TTL
- `key_spend_update` 单 key 失效
- `key_update` / `key_revoke` 联动失效
- request 级 decision / event / request_end 日志输出
- 独立错误码 `key_spend_exceeded`

因此 control-server 只要开始写：

- `gw:key_spend_state`
- `key_spend_update`

就可以让这条链真正工作起来。

---

## 10. 一句话结论

当前推荐的落地顺序是：

1. control-server 先写 `gw:key_spend_state`
2. gateway 先按 **read-only runtime gate** 消费
3. 跑稳定后，再决定是否升级为 hard reserve / finalize

这样风险最低，也最符合当前网关“高性能 + 控制面真值”的架构边界。
