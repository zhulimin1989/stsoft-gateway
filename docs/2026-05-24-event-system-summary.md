# 网关事件体系总结

> 状态：现状汇总 / 决策支撑
> 日期：2026-05-24
> 范围：网关 event 体系一图全局视图 + 与 publisher tenant 合约的衔接 + UsageEvent 瘦身判断
>
> 与既有文档关系：
> - `docs/2026-05-22-event-system-master-design.md` —— 目标态设计意图（权威）
> - `docs/2026-05-24-event-system-walkthrough.md` —— 当前实现快照（基线）
> - `docs/publisher-gateway-tenant-contract-change.md` / `docs/billing-gateway-usage-api.md` —— 与 publisher / billing 的上下游契约
>
> 本文不替代上述任何文档，定位是"5 分钟掌握 event 全局 + 当前可执行的待办判断"。

---

## 一句话定位

单次请求结束时统一发出 **UsageEvent v2（billing/metering 权威）+ RequestEvent（audit/debug 请求事实）**；后台异步发 **OpsEvent（平台事件）/ RawBodyEvent（原文采集）**。`ScopeAttrs` 整张 map 透传到 UsageEvent.Labels 和 RequestEvent.Base.Labels，业务方 k/v 完全自定义。

---

## 1. 事件分类（6 → 4 演进中）

| 事件 | 当前 | 目标态 | 主语 | 消费方 | 状态 |
|---|---|---|---|---|---|
| **RequestEvent** | 在用 | 保留 | 单次请求 | audit / debug / 分析 | audit/debug 请求事实 |
| **UsageEvent** | 在用 | 保留 | 单次请求的计量事实 | billing / metering | billing 唯一权威 |
| **OpsEvent** | 在用 | 保留 | 平台本身（无 request） | ops / 告警 | 4-6 项白名单，已 slim |
| **RawBodyEvent** | 在用 | 保留 | 内容捕获动作 | 推荐 / 调用分析 | 主语决定它该肥 |
| ~~ErrorEvent~~ | 在用 | 退役 | (合并到 RequestEvent.Error) | alerting / SLO | Phase 1 冻结 |
| ~~ProcessEvent~~ | 在用 | 退役 | (合并到 RequestEvent.Decision) | observability | Phase 1 冻结 |

参考：master design §4.1（目标态）/ walkthrough §1.1（当前快照）。

---

## 2. 每个事件的定位 vs 字段健康度

### RequestEvent —— audit/debug 请求事实（健康）

- 文件：`internal/model/request_events.go`
- 结构：`Base / Request / Usage / Error / Decision / Alerts / Audit / Trace / RawBodyRefs`
- **边界已落地**：`request_events.go:80-87` 显式声明 "NO token fields" —— token 计量在 2026-05-21 全部外移到 UsageEvent
- 吸收语义（master design §6.4）：
  - ErrorEvent 失败详情 → `Error`
  - ProcessEvent 阶段步骤 / attempts → `Decision.steps / Decision.attempts`

### UsageEvent —— billing/metering authority（不健康，待瘦身）

- 文件：`internal/model/events.go:112-325`
- 当前 ~73 字段；按 §10.3 应只保留 5 类：
  - token 主字段 / token source / vendor token breakdown / vendor usage metadata / settlement
- 实际堆积了：routing chain(17) + module trace(8) + failure 镜像(6) + 审计字段(6) + request 静态属性(3)
- **40 个字段可立即砍**（详见 §8 待办）

### OpsEvent —— 平台事件（健康）

- 文件：`internal/model/request_events.go:248+`
- 白名单：`kill_switch_change / operation_mode_change / config_sync_kms_decrypt_failed / provider_keypool_degraded`
- 主语跟 request 无关，不能合并到 RequestEvent
- 字段含量与定位匹配

### RawBodyEvent —— 原文采集（健康）

- 文件：`internal/model/raw_body_event.go`
- 4 个采集点：`client_request / upstream_request / upstream_response / client_response`
- 异步走 S3/File 上传后再发 Kafka，URI 不指向孤儿对象
- 脱敏在 `raw_body_capture.go:204-225`（4 类正则 + header denylist）

### ErrorEvent / ProcessEvent —— 退役中

- 当前活着但 master design §12.1 Phase 1 冻结：不允许加新字段
- Phase 4-5 才真正删 schema / builder / topic
- **不是瘦身问题，是消失问题**

---

## 3. 业务身份透传（与 publisher tenant 合约对接）

### 设计哲学

网关**完全透传**业务 k/v，不硬编码业务字段名。代码里唯一的 `"tenant_id"` 字面量出现在 Kafka 分区默认值（可热配置覆盖），不是业务硬约束。

### 完整链路

```
admin/billing
  │ PUT /user/api/v1/keys   body.scope_attrs (map<string,string>, ≤10 对)
  ▼
publisher  HSET gw:keymeta {key_hash} {JSON 含 scope_attrs}
  │ PUBLISH gw:config:update
  ▼
gateway:
  auth/keymeta_store_redis.go:121  HGet → KeyMeta.ScopeAttrs map
  auth/key_validator.go:64          rc.ScopeAttrs = meta.ScopeAttrs（透传不重命名）
  ▼
RequestEvent.Base.Labels
UsageEvent.Labels             ← cloneScopeLabels(rc) 同一函数
ErrorEvent.Labels (退役前)
```

### Publisher → Gateway 关键字段对应

| billing 要的 | Publisher 接口字段 | 网关接收 | 网关 emit |
|---|---|---|---|
| `apiKeyId` | `key_id` | `KeyMeta.KeyID` | `event.base.key_id` |
| `tenant_id` | `scope_attrs.tenant_id` | `KeyMeta.ScopeAttrs["tenant_id"]` | `event.base.labels.tenant_id` |
| 任意业务 k/v | `scope_attrs.<key>` | 同 key 透传 | `event.base.labels.<同 key>` |

**结论**：网关 0 改动支撑 `publisher-gateway-tenant-contract-change.md` 全部要求。唯一需联动核对的是 publisher 端 `scope_attrs` JSON key 命名是否为 snake_case（`tenant_id` 而非 `tenantId`）—— 这归 publisher 仓库。

---

## 4. 关键设计原则

1. **单一真相源（master design §5.2）**：request audit/debug 维度只能有一个权威模型 = RequestEvent；billing/metering 维度只能有一个权威模型 = UsageEvent v2
2. **主语原则（§5.1）**：新增字段先回答主语是谁
3. **字段纪律（§6.6）**：只放事实不放派生（总耗时 = end - start 不写）
4. **大内容分流（§5.3）**：原始 body 必须进 RawBodyEvent，RequestEvent 只保留 `raw_body_refs`
5. **禁止镜像（§10.6）**：失败原因 / attempts / 过程步骤不允许在多事件双写
6. **业务字段透传**：scope_attrs 整张 map 透传到 Labels，不挑字段、不重命名、不补默认

---

## 5. 发送链路

```
请求结束:
  Dispatch.postProcess OR Ingress.emitRequestEnd
      │
      ▼
  observe.EmitTerminalFacts(emitter, rc, quotaSettlement)
      │ ← 单一出口，rc.RequestEventEmitted 锁住幂等
      ├── RequestEvent  (恒发)
      ├── UsageEvent    (有 token-fact 就发)
      └── ErrorEvent    (only failure，退役中)

异步独立时序:
  OpsEvent      (健康降级 / kill switch / KMS retry)
  RawBodyEvent  (4 个采集点)
```

主文件：`internal/observe/terminal_emit.go`（单一终点）

---

## 6. 投递可靠性

| 层级 | 文件 | 行为 |
|---|---|---|
| L0 capture | `BufferedEmitter` | 非阻塞写 ring buffer，满 → drop+counter |
| L0 overflow | `*OverflowCh` | usage/request/ops 有二级 ring；满 → 同步写 |
| L1 sink | `KafkaEmitter` | 写 Kafka，ack=all sync delivery |
| L2 outbox | PG `publisher_outbox` | Kafka 失败 → 入表 → worker 重投 |
| RawBody 异步 | `drainRawBody` | 先 S3/File PUT 拿 URI，再发 Kafka（永不孤儿引用） |
| **本地 dev** | `LogEmitter` | 无 Kafka brokers 配置时，所有事件落 slog（取代了 2026-05-24 前的 RedisStreamEmitter dev backend）|

---

## 7. 关键约束

| 约束 | 落地位置 |
|---|---|
| Kafka 分区按 `tenant_id`（可热配，OpsEvent 走 4 级 fallback）| `kafka_emitter.go` EmitOps |
| OpsEvent 分区 fallback 链 | `Labels[attr]` → `ProviderID` → `Attributes[pool_key_id]` → `EventID`（F2 修复）|
| Disclosure 不影响事件 | `responder.go` 只作用响应头/体，事件永远 transparent |
| Schema 严格 type+version 校验 | `events.go:21` + 4 份 JSON Schema contract（Request/Usage/Ops/RawBody）|
| OpsEvent 字符串值不漂移 | `model.OpsOperation*` + `model.OpsSeverity*` 常量 + golden test |

## 7.5 消费方关键 join 规则（doc 化避免漏看）

- **billing 判断 SSE 异常 token 可信度**：`UsageEvent` 不再单独承载 `disconnect_stage` 字段（§7.3 移到 RequestEvent.Usage）。billing 需要按 `request_id` join `RequestEvent.usage.disconnect_stage`：值为 `stream_start` / `stream_mid` 表示估算 token 可信度低，组合 `usage.token_source` 决定是否对账。
- **alerting 区分 request-scoped vs platform-scoped 失败**：4xx/5xx 请求级失败只产 `RequestEvent.Error`，不再产独立 ErrorEvent；平台级（KMS / PoolKey 健康）走 `OpsEvent` 独立 topic，按 `Operation` 字段订阅告警规则。
- **trace 关联**：所有 4 类 event 的 `Labels["trace_id"]` 来自客户端入站 `traceparent` header 的 W3C trace_id 段，可用于 join 外部 OTEL / Tempo / Jaeger。

---

## 8. 当前问题与待办

### 8.1 UsageEvent 瘦身（中优先级，需先跨仓 audit）

按 master design §10.3 严执行后，**A 类 40 字段可立即砍**：

| 类别 | 字段数 | 字段示例 |
|---|---|---|
| Routing/Fallback chain | 17 | RoutingStrategy / FallbackChain / RerouteChain / PlansExhausted / ... |
| Module trace | 8 | IngressUs / AuthUs / RoutingUs / ... |
| Failure 镜像 | 6 | FinishReason / DisconnectStage / FailStage / FailCode / FailType / ResponseSizeBytes |
| 审计 / 客户端属性 | 6 | APIPath / IsStream / InboundProtocol / RequesterIP / UserAgent / SessionID |
| Request 静态属性 | 3 | MessageCount / ModelParameters / HasToolCalls |
| 独有但不属 §10.3 | 2 | AuthCacheHit / HasLoggedContent |

砍后从 ~73 字段降至 ~33 字段，对得上 §10.3 严格定义。

**实操约束**：
- A 类是删 canonical 字段 → §13.3 算 **MAJOR**，UsageEvent.Version `v2 → v3`
- billing 现在订 UsageEvent v2；删除 UsageEvent 字段必须按事件版本规则评估影响
- 推荐分析 / 数据团队**有可能订** UsageEvent
- **砍前必须跨仓 grep `gateway.usage_events` topic 订阅方**，确认无人依赖 A 类字段

**真·零成本子集**：只砍 Module Trace + AuthCacheHit + HasLoggedContent = 10 字段，几乎肯定无人订，但收益只是 ~15%。

### 8.2 ErrorEvent / ProcessEvent 退役（中长期）

按 master design §12 走 Phase 1（冻结，已落地）→ Phase 2（补齐 RequestEvent，已大部分完成）→ Phase 3（收敛主链）→ Phase 4/5（删除）。不是瘦身问题，是消失问题。

### 8.3 其他

| 类型 | 内容 | 优先级 |
|---|---|---|
| schema 演化 | 缺消费方版本协商机制（v2 → v3 时旧消费方无降级路径） | 低 |
| 配置整治 | `events.raw_body_*` 与 `kafka.raw_body_topic` 拆在两个 yaml block | 低 |

---

## 9. 这次 publisher tenant 合约升级的网关侧影响

**零改动**。理由：

1. `base.key_id` 一直填的就是 publisher `ApiKey.id`（不是 hash 也不是 raw key）
2. `tenant_id` 走 `base.labels.tenant_id` 路线，满足 doc 的"或"二选一
3. 限流 / 路由 / 日志维度全部用 `KeyID`，**没把 tenant_id 当 user_id**
4. 不调 `/usage/quote|authorize|deduct` HTTP fallback，纯 Kafka

唯一需联动确认：publisher 端 KeyMeta JSON 里 `scope_attrs` 的 key 名是 snake_case（`tenant_id`），归 publisher 仓库。

---

## 附录 A：文件位置 quick lookup

| 关注点 | 主文件 |
|---|---|
| Event struct | `internal/model/events.go` / `request_events.go` / `raw_body_event.go` |
| Emitter 接口 | `internal/observe/emitter.go` |
| 单一终点 | `internal/observe/terminal_emit.go` |
| Event builders | `internal/observe/event_builders.go` / `request_event_builder.go` |
| Kafka sink + outbox | `internal/observe/kafka_emitter.go` / `internal/outbox/writer.go` |
| RawBody 采集 + 上传 | `internal/observe/raw_body_capture.go` / `raw_body_store_s3.go` |
| Startup wiring | `cmd/gateway/wire_observe.go` |
| 默认 yaml | `config/gateway.yaml`（events + kafka block） |
| Schema contracts | `internal/observe/contracts/*.schema.json` |
| Master design | `docs/2026-05-22-event-system-master-design.md` |
| Walkthrough | `docs/2026-05-24-event-system-walkthrough.md` |
| Publisher tenant 合约 | `docs/publisher-gateway-tenant-contract-change.md` |
| Billing 接口 | `docs/billing-gateway-usage-api.md` |
