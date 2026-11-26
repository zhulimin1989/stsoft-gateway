# Publisher + Gateway 发布上线 checklist

> **状态**:模板 — 每次正式发布前 fork 一份,按勾选项推进
> **范围**:publisher(控制面)+ gateway(数据面) 双仓协调上线
> **适用**:从单 commit hotfix 到 schema 跨仓 breaking 升级全部场景
> **使用规则**:
> - 按阶段顺序推进,**不允许跳阶段**(尤其是 T-3 staging dry-run)
> - 每个 checkbox 必须有具体 owner + 完成时间戳
> - 风险标 `[P0]` 的项缺一不可,缺则 abort 上线
> - 标 `[N/A]` 的项需写明跳过理由

---

## 0. 上线信息卡(每次必填)

| 字段 | 值 |
|---|---|
| 上线日期 / 时间窗 | YYYY-MM-DD HH:MM — HH:MM (UTC+8) |
| Gateway commit SHA | `xxxxxxx` (含 PR# / 主要变更) |
| Publisher commit SHA | `xxxxxxx` |
| 涉及 Redis schema 变更 | yes / no(如 yes,见 §3.3)|
| 涉及 PG 迁移 | yes / no(如 yes,见 §3.4)|
| 涉及 wire schema breaking | yes / no(如 yes,见 §3.5 + §8.3)|
| 涉及 KMS / Key pool 数据 | yes / no |
| 涉及 catalog model 变更 | yes / no |
| 上线 owner | name |
| 二审 owner | name(必须不同人)|
| Oncall 覆盖 | name |
| 回滚指挥 | name |
| 变更通告群 / 工单 | URL |

---

## 1. 上线 scope 分级(决定后续 checklist 严格程度)

| 等级 | 触发条件 | 后续要求 |
|---|---|---|
| **L0 hotfix** | 单 commit bug fix,无 schema 变更,无配置变更 | 简化版 — 跳过 §3 / §4,直接 §5 staging smoke 后上 |
| **L1 minor** | 多 commit 功能改进,配置 yaml 变更,无 schema 变更 | 走全 checklist,可压缩到 1 天 |
| **L2 major** | Wire schema 变化(UsageEvent v1→v2 这种)或跨仓数据格式联合升级(api_type→api_types) | **全 checklist 必走,3-7 天** |
| **L3 infra** | KMS key rotation / Kafka topic 重建 / PG migration / Region failover | 单独走 §11 special procedure,绝不能塞进常规上线窗 |

**当前上线评估等级**:____ ( L0 / L1 / L2 / L3 )

---

## 2. T-7+ 前置准备(决策 + 设计阶段)

### 2.1 代码评审

- [ ] [P0] 所有变更走过 PR review,至少 1 reviewer approve
- [ ] [P0] 每个 PR 关联 task / issue / 设计 doc,讲清楚 "为什么改"
- [ ] [P0] Breaking change PR 在 PR description 显式标 `BREAKING:` 前缀
- [ ] 代码改动遵循现有 memory 原则(见 CLAUDE.md / memory)
  - [ ] gateway 不造业务子系统(不引入 tenant/RBAC/审计面)
  - [ ] event 只放事实,不放派生字段
  - [ ] 字段正交先经验验证,无投机字段
  - [ ] 写 Redis 必须带 TTL(任一 SET/HSET/ZADD 无 TTL 视 bug)
  - [ ] 日志禁打 API key(Authorization/Bearer/raw key 全部 redacted)
  - [ ] TDD 严格先后:测试先红 → 实现 → 跑绿
- [ ] golangci-lint 0 warning(`make lint`)
- [ ] govet 0 warning

### 2.2 测试覆盖

- [ ] [P0] 单测全过:`make test`(GOARCH=amd64 兼容 32-bit 工具链)
- [ ] [P0] e2e 测试全过:`go test ./internal/e2e/...`
- [ ] [P0] 涉及上游协议适配的改动,有 `per_vendor_realistic_test_bodies` 真实 wire shape fixture
- [ ] [P0] 新 endpoint / 新 emit point 有 endpoint test(不允许只 build pass + 包级测试 pass 就推 — atomic.Value/UI/handler 真相只在 endpoint test 才暴露)
- [ ] e2e 测试覆盖 UsageEvent 真实带 token info(参 `responses_streaming_usage_e2e_test.go` 模式)
- [ ] race 检测如本机/CI 可启用就跑(本仓 Windows 32-bit 工具链 cgo 不可用是已知限制,Linux CI 必须跑)

### 2.3 跨仓 schema 一致性

- [ ] [P0] gateway / publisher / billing 消费方对 wire schema 版本一致
  - UsageEvent: 当前 v2(BUG-16 之后 token 字段集中在 UsageEvent)
  - ErrorEvent: 当前 v1
  - RequestEvent: 当前 v1(token 字段已移除,billing join request_id)
  - ProcessEvent: 当前 v1
  - OpsEvent: 当前 v1
- [ ] [P0] 如涉及 schema bump:消费方先升级一轮 双读 → gateway 切 → 消费方下旧版,**不允许并行硬切**
- [ ] [P0] 跨仓 commit lockstep:publisher schema migration 跟 gateway schema 读改动必须配对,**不允许 gateway 先发**

### 2.4 设计 doc 落盘

- [ ] 涉及非平凡功能:有设计 doc 进 `docs/YYYY-MM-DD-*.md`
- [ ] 设计 doc 明确"不做的事"清单(防 scope creep)
- [ ] 设计 doc 跟 memory 原则对账段
- [ ] 设计 doc 11+ 决策点全收口,不留 ack

---

## 3. T-3 staging 灰度准备

### 3.1 Staging 环境就绪

- [ ] Staging gateway 已部署最新代码 SHA
- [ ] Staging publisher 已部署最新代码 SHA
- [ ] Staging Redis 数据状态跟 prod 同 schema(关键:provider/model_catalog 数据 shape 一致)
- [ ] Staging Kafka topic 已建,partition 数 ≥ prod
- [ ] Staging PG migration 已跑通(如有)

### 3.2 Staging 验证

- [ ] [P0] Staging 跑 smoke test 全过(可参 `test/connectivity_test.py`)
- [ ] [P0] 端到端跑通至少 5 个 provider 的 chat 调用(覆盖 OpenAI / Anthropic / Gemini / Zhipu / DeepSeek 各一)
- [ ] [P0] SSE 流式调用至少跑通一次,**captured UsageEvent 含 token info**(参今天 `connectivity_result_*.json` 验证形态)
- [ ] [P0] 失败路径至少跑通:model_not_found / upstream_unavailable / 上游 4xx — 验 ErrorEvent fail_stage 标对(今天修过 panic/routing 误标 response 的 bug)
- [ ] 配置 hot reload 验证(改一条 Redis hash → 看 Pub/Sub 是否触发 gateway 重新加载)
- [ ] 灰度跑 24 小时后无异常告警

### 3.3 Redis schema 变更(如有)

- [ ] [P0] Redis schema 变更走过 dry-run:用 publisher 写一份新 schema 数据 → gateway 加载 → 验证不 panic 不 reject
- [ ] [P0] 旧 schema 数据兼容性:`configsync.ProviderInfo.UnmarshalJSON` 等 promote 逻辑覆盖
- [ ] [P0] Redis Pub/Sub channel 变更?如有,gateway 端订阅者跟 publisher 端发布者必须同步切
- [ ] [P0] 涉及 TTL 变更?gateway 写 Redis 任何 key 都必须带 TTL,不允许永久 key
- [ ] 旧字段下架时间表:gateway 永远不回写旧字段,等 publisher migrate 完毕后再删 gateway 兼容代码(一次性 ratchet)

### 3.4 PG migration(如有)

- [ ] [P0] Migration 跑 backup 后 dry-run
- [ ] [P0] Migration 可逆(down migration 存在)
- [ ] [P0] 50M+ 行表的 NOT NULL / 列改动有 backfill 计划 + 锁分析
- [ ] [P0] Migration 不会触发长时间锁(用 `EXPLAIN`/`pg_locks` 验)
- [ ] 灰度 staging 先跑 + 监控 PG 性能 24h
- [ ] Migration 跟 gateway/publisher 代码 SHA 关联(防 schema 已升但代码未跟上的窗口)

### 3.5 Wire schema breaking(如有)

- [ ] [P0] 所有消费方(billing / 审计 / 推荐分析)收到通告 + 阅读了 schema diff
- [ ] [P0] 双读期 dual-write 实现:gateway 同时发新旧两种 wire 至少 1 周
- [ ] [P0] 消费方升级 → gateway 停发旧版 → 消费方下旧版 三步 lockstep,**禁止并行硬切**
- [ ] schema 版本字段顶层 Version 必须 bump(`UsageEventVersion = "v3"` 这种)
- [ ] 文档更新:`docs/event-schema-evolution.md` 或类似落新版规约

### 3.6 KMS / Key pool 数据变更(如有)

- [ ] [P0] 新 KMS key id 跟 gateway 进程身份(IRSA / Workload Identity)绑定
- [ ] [P0] 旧 key 在新 key 部署生效之前**禁止 disable**(双 key 并行至少 24h)
- [ ] [P0] vendor API key 加密用新 KMS key 后,publisher 同步把存量 key 重新加密一遍存 Redis
- [ ] gateway 启动时所有 vendor key 解密成功率 100%(看 admindebug `/state/keypool` 的 decrypt_failed 数为 0)

### 3.7 Catalog model 变更(如有)

- [ ] [P0] 新增 model alias 不带 `/`(`feedback_model_name_bare_only`)
- [ ] [P0] 新增 model 有 routes 配置(0 routes 的 model alias 视为 bug — 见今天 `glm-4.7` 0 routes 案例)
- [ ] [P0] capabilities 字段如实声明(`chat` / `vision` / `tools` / `reasoning` / `caching` 等),**不允许虚标**
- [ ] 新 provider 加 ProviderInfo 时,api_types 数组非空,**不允许 legacy api_type 单值**(已 PR-22AN 严格化)
- [ ] 新 provider 的 multi-binding 不要有 InboundPathPrefix 冲突

---

## 4. T-1 上线前最终检查

### 4.1 配置 / 环境变量

- [ ] [P0] `GATEWAY_HMAC_SECRET` 生产值已落 K8s Secret,gateway 拉到
- [ ] [P0] `KMS_KEY_ID` / `KMS_REGION` 正确
- [ ] [P0] `GATEWAY_CONFIG` 指向正确 yaml(prod / staging 不要混)
- [ ] [P0] Kafka brokers / SASL credentials 正确
- [ ] [P0] Redis 连接串正确
- [ ] [P0] S3 bucket + IRSA(如启用 raw body capture)
- [ ] `GATEWAY_DISPATCH_FAST_PATH` 状态明确(默认开,如为这次发布关闭需写明)
- [ ] `GATEWAY_RESPONSES_COMPATIBLE_STRICT` 状态明确
- [ ] `GATEWAY_RESPONSES_MODE_HEADER_STRICT` 状态明确
- [ ] strict 模式相关 env 全部清单核对一遍

### 4.2 基础设施容量

- [ ] [P0] Kafka 单 topic 容量按 `sample_rate × QPS × avg_event_size` 估算,有 50% headroom
- [ ] [P0] PG 容量估算覆盖未来 30 天数据增长
- [ ] [P0] Redis 内存使用 < 70% 容量
- [ ] [P0] Gateway pod CPU / 内存 limit 跟基线对比无显著退化(可参 `docs/2026-05-20-capacity-bottlenecks.md`)
- [ ] L2 outbox PG 容量评估(异常时短时存事件)

### 4.3 监控 / 告警

- [ ] [P0] Grafana 看板已就绪 — gateway 健康/事件率/上游成功率/p99 延迟
- [ ] [P0] 告警阈值已 review(本次变更可能改动哪些 metric)
- [ ] [P0] Alertmanager 路由正确,oncall 能收到 P2 告警
- [ ] 新加 metric 已注册(Prometheus 注册码 review)
- [ ] 日志 schema 兼容现有 ELK / Datadog query

### 4.4 团队就绪

- [ ] [P0] 上线 owner 当天在线
- [ ] [P0] Oncall 当天覆盖
- [ ] [P0] 回滚指挥已确认 SHA / 步骤
- [ ] [P0] 客户支持知晓上线时间窗
- [ ] [P0] 跨仓团队(publisher / billing)知晓
- [ ] 上下游消费方(billing pipeline / 推荐分析)知晓

### 4.5 回滚预案

- [ ] [P0] 回滚 commit SHA 明确(通常是上线前 prod 跑的 SHA)
- [ ] [P0] 如有 schema 变更:回滚是否破坏 schema 兼容性已评估
- [ ] [P0] PG migration 有 down migration 可跑
- [ ] [P0] Redis 数据回滚策略(快照?重写?)
- [ ] 回滚演练:staging 跑过一次完整 deploy → rollback 流程

### 4.6 长流式连接与 timeout 链路(P0-2 引入,2026-05-25)

> **背景**:2026-05-25 token-gateway-prod-alb mid-stream 截断事故。任何一跳的
> idle timer 都可能在上游"思考"(长寂静段)时杀流。完整分析:
> `docs/2026-05-25-long-stream-timeout-strategy.md`

#### 网络层 timer 配置(全链路必须协调,任一过短即穿)

- [ ] **[P0] ALB idle_timeout = 4000s**(AWS ALB 默认 60s,**这是事故主因**)
  - IaC 检查:`aws_lb` resource 的 `idle_timeout` 属性
  - 验证命令:`aws elbv2 describe-load-balancer-attributes --load-balancer-arn ... | jq '.Attributes[] | select(.Key=="idle_timeout.timeout_seconds")'`
  - 必须 `> max(预期上游静默时长 60-90s, SSEKeepaliveIntervalMs)` 至少 20x
- [ ] **[P0] 网关 SSE keepalive 已启用** —— `PlatformConfig.sse_keepalive_interval_ms` 在 publisher 端配置(默认 15s)
  - 验证:发一笔 SSE 请求,观察网关 → 客户端 wire 上每 15s 有 `: keepalive\n\n` 注释帧
  - 必须 `<` 链路上最短 idle timer 的 1/2,留出双倍 margin
- [ ] [P0] 网关 HTTP `server.write_timeout_ms` ≥ 300000(5 min)—— 非 SSE 路径(普通 POST)的硬上限
  - SSE 路径已在代码内单独解除(`sse_transport.go:177-180`)
- [ ] [P0] 客户端 SDK 端 read timeout:**不允许**用 `http.Client{Timeout: ...}`(会把 SSE 一起杀);必须 per-request ctx
  - 后端代码 review,新接入的 client 必须按此规则写
- [ ] NAT / 中间防火墙 idle / TCP keepalive 表项时长 ≥ 30 min(运维侧确认)

#### 上游硬上限(无法绕开,仅能避让)

- [ ] 评估本次发布是否引入新的长输出场景(`max_tokens > 16k` 的请求路径)
  - 是 → 跳到 §4.6.X(尚未编写,长任务异步化属 P2 roadmap;暂时确认上层产品有"任务分解"兜底)
  - 否 → 跳过本节
- [ ] 上游 Provider 的"单次 streaming 硬上限"已知:
  - Anthropic Messages API:~10 min
  - OpenAI Chat Completions / Responses:~10 min
- [ ] 预期生成时长 < 上游硬上限 80% —— 否则必须改走分段生成 / background job

#### 观测就绪

- [ ] `disconnect_stage` metric / 事件维度已上 Grafana(`stream_start` / `stream_mid`)—— 见 §4.3
  - 没观测 = 下次断流不知道在哪一跳,优化全靠猜
- [ ] alert rule:`rate(disconnect_stage{stage="stream_mid"}[5m]) > baseline × 3`
- [ ] ALB target-group 5xx / RST 速率纳入告警

---

## 5. T-0 部署执行

### 5.1 部署前 5 分钟

- [ ] [P0] 跑一次 `git diff prod-current..deploy-sha` 复核(防误推)
- [ ] [P0] **本仓没有未提交的别 session 修改**(参 session 内 `save-codex-*` 分支管理实践)
- [ ] [P0] `git log origin/main..HEAD` 空(本地全推)
- [ ] [P0] 跑最后一次 `make build` 确认能编译
- [ ] [P0] **publisher 已部署到生产**(如 schema 联合升级,publisher 必须先 ready)
- [ ] 通告群里发"上线开始"消息

### 5.2 数据/配置先行

- [ ] [P0] 如有 PG migration:跑 + 验证 + 切回滚预案
- [ ] [P0] 如有 Redis 数据更新(publisher 写新 schema):publisher 跑数据写,gateway **暂不重启**
- [ ] [P0] 验证 Redis 数据形态(`admindebug /state/providers` / `/state/profiles` 跟期望一致)

### 5.3 灰度策略(选一)

- [ ] **金丝雀**:先 1 pod / 1 region / 1% 流量,观察 30 分钟无异常再扩
- [ ] **滚动**:K8s rolling update,每 1 pod 间隔 60s,新 pod readiness OK 才下一个
- [ ] **蓝绿**:新版本起一套并行,ALB 切流(适合 schema 不兼容场景)

**本次选择**:____

### 5.4 部署执行

- [ ] [P0] CI/CD 部署任务启动,记录开始时间戳
- [ ] [P0] 新 pod readiness probe 通过(`/health` 200)
- [ ] [P0] 新 pod 日志 grep "provider profiles registered" — 验证 catalog 加载成功
- [ ] [P0] 新 pod 日志验证关键 env 都被读到(`GATEWAY_HMAC_SECRET` 等不能是 empty fallback)
- [ ] [P0] startup decryption 全过(`decrypt_failed_keys: 0`)
- [ ] Gateway 与 publisher 间 Pub/Sub 订阅链路验通(可观察一次 `gw:providers` 更新被 gateway 接到)

---

## 6. T+1 上线后验证(必跑 30 分钟)

### 6.1 实时 metric 监控(0-10 分钟)

- [ ] [P0] 5xx 率没飙升(对比上一小时基线)
- [ ] [P0] p99 latency 没退化超过 20%
- [ ] [P0] upstream 成功率 > 95%
- [ ] [P0] Kafka emit 速率正常,outbox 没堆积
- [ ] [P0] 没出现新 oncall 告警

### 6.2 真实流量验证(10-30 分钟)

- [ ] [P0] 跑一次完整 connectivity probe:`test/connectivity_test.py` 主要 model 全过
- [ ] [P0] 抓一条线上真实请求的 UsageEvent,验证字段完整 + token info 正确
- [ ] [P0] 抓一条失败请求的 ErrorEvent,验证 fail_stage 跟实际 stage 一致(参今天 panic→routing→upstream→response 修复)
- [ ] [P0] 验证 X-Request-Id 在 client / gateway / upstream 三段链路里能 join
- [ ] 验证 Content-Type 在非流响应是 `application/json`(今天修过 Zhipu / 代理上游错误标的 bug)
- [ ] 验证 disclosure mode 设置生效(anonymized 模式不漏 system_fingerprint)

### 6.3 事件链路验证(30+ 分钟)

- [ ] [P0] 消费方(billing pipeline)收到的 UsageEvent 字段完整
- [ ] [P0] 计费数据按 request_id join UsageEvent / RequestEvent 不丢
- [ ] [P0] L2 outbox 没异常增长(说明 Kafka 写得动)
- [ ] 推荐分析消费方收到 raw_body_refs(如启用了 raw body capture)
- [ ] admindebug `/state/summary` 数据正常

---

## 7. T+1d / T+7d 长尾检查

### 7.1 24 小时后

- [ ] 每个 provider 的请求成功率不低于上线前基线
- [ ] 每个 model 至少跑过一次,无 model_not_found 异常增长
- [ ] 没有新 panic 或异常的 fail_stage 分布
- [ ] Redis 内存增长正常,无 unbounded 增长 key
- [ ] PG 表增长正常,outbox 表 < 1MB

### 7.2 7 天后

- [ ] 关闭灰度,全量切新版本
- [ ] 关闭 dual-write(如有 schema breaking)
- [ ] 删除 deprecated 代码路径
- [ ] 旧版本 image 从 registry 清退(留 2-3 个版本回滚 buffer 即可)
- [ ] 文档更新:CLAUDE.md / docs/* 反映新行为
- [ ] memory 更新:新原则 / 学到的教训进 memory

---

## 8. 上线异常 / 回滚决策

### 8.1 立即回滚 trigger(任一触发)

- [ ] 5xx 率超过基线 3 倍持续 5 分钟
- [ ] p99 latency 退化超过 100% 持续 5 分钟
- [ ] **panic 数量 > 5 / 分钟**(参今天修过的 panic fail_stage 标错 bug — 现在容易识别)
- [ ] Kafka write 持续失败 + outbox 堆积 > 1万条
- [ ] PG migration 失败且不可向前修
- [ ] 客户大规模报错(收到 SDK 报错工单 > 3)

### 8.2 回滚执行步骤

1. 在 oncall 群里**先广播**"准备回滚",拿一审 ack
2. CI/CD 切回上一稳定 SHA
3. 如有 PG migration:跑 down migration **OR** 接受 schema 不一致先回 gateway 再修
4. 如有 Redis schema 变更:publisher 也回退,**两边一起回**
5. 回滚后再跑 §6 验证清单
6. 写 incident report

### 8.3 不可逆变更回滚特殊处理

| 变更类型 | 是否可回滚 | 备注 |
|---|---|---|
| Gateway 代码 SHA | ✅ 可回 | image 还在 registry |
| Publisher 代码 SHA | ✅ 可回 | 同上 |
| Redis 数据(publisher 写) | ⚠️ 部分 | 旧 schema 兼容期内可回 |
| PG add column / new index | ✅ 可回 | down migration 删掉就行 |
| PG drop column | ❌ **不可回** | 数据已丢,只能向前修复 |
| Kafka topic 删除 | ❌ **不可回** | 消息已丢 |
| Wire schema breaking | ⚠️ 看消费方 | dual-write 期内可回 |
| KMS key disable | ⚠️ | 24h 内可重 enable |

**结论**:任何 ❌ 项目**必须**等 §3.5/3.6 全程跑通后才能动。

---

## 9. 通信 / 协调

### 9.1 上线前通告

- [ ] 提前 24h 在公告群发上线计划
- [ ] 涉及消费方接口变化:**提前 1 周**专项通告
- [ ] 客户支持知晓上线时间窗 + 预期影响

### 9.2 上线中

- [ ] 每 15 分钟同步进度
- [ ] 异常立即广播,**不要等"再观察一下"**

### 9.3 上线后

- [ ] 完成 + 验证后发"上线完成"
- [ ] 7 天内若出问题溯源到本次上线,补一份 RCA

---

## 10. 跟 memory 原则对账(每次必走)

| 原则 | 本次发布是否符合 |
|---|---|
| [gateway 不造业务子系统] | ✓ / ✗ |
| [event 只放事实不放派生字段] | |
| [写 Redis 必须带 TTL] | |
| [日志禁打 API key] | |
| [删除文件必须二次确认] | |
| [model 参数只接受 bare 名] | |
| [新 endpoint push 前必须 endpoint test] | |
| [TDD 流程严格先后] | |
| [测出 bug 必须汇报] | |
| [设计阶段不加 scope] | |
| [聚合表 YAGNI] | |
| [字段正交需经验验证] | |
| [独立任务用 subagent] | |
| [授权边界] | |
| [account 维度遗弃] | |
| [gpt-5.4 路由到 mockllm 的产品异常] | 此次上线是否避免 / 修复? |

---

## 11. 特殊场景手册

### 11.1 KMS key rotation

不走常规上线,走 KMS-specific procedure:
1. 新 KMS key 创建 + IRSA 绑定
2. publisher 用新 key 重新加密所有 vendor key,**双 key 写**到 Redis(`gw:keymeta_v2` 加 `kms_key_version` 字段)
3. gateway 灰度部署支持双 key 解密的版本
4. 至少观察 24h
5. publisher 删除老 key 加密的数据
6. gateway 下线 legacy 解密支持
7. 老 KMS key disable(再过 24h 之后)
8. 老 KMS key delete(再过 7 天)

### 11.2 Kafka topic 重建

不允许直接删 + 重建。走:
1. 新 topic `gw.events_v2` 起来
2. consumer 双订阅 v1 + v2
3. gateway 切到 v2 发
4. consumer 看到 v1 流量归零,关 v1
5. v1 topic 保留 7 天后删

### 11.3 Region failover

参 `docs/2026-05-20-multi-region-load-test-plan.md`(已存在的方案文档)。

### 11.4 跨仓 schema lockstep(如 api_type → api_types)

回顾这次 session 的实操经验:
1. gateway 端先实装兼容代码(`UnmarshalJSON` auto-promote 旧字段)
2. gateway 部署,无破坏行为(读两边都行)
3. publisher 改 schema + 重新推一份数据
4. 验证 Redis 里 api_types 数组形态
5. gateway 端的 alias builder 保留 1-3 个月,等 publisher 把所有存量数据推完一遍才能删
6. **不允许**:publisher 先发新 schema,gateway 还在等

---

## 12. 一句话

**上线 = 多维度 lockstep。任一维度 ❌ 立即停下来,不要"看看吧"。回滚成本永远比上线后修要低。**

---

## 13. 模板使用说明

每次发布前:
1. 复制本文件 → `docs/deploys/YYYY-MM-DD-<short-name>-deploy.md`
2. 填 §0 信息卡
3. 按 §1 评估等级
4. **从 §2 顺序勾选,不允许跳**
5. §5/§6 现场记录时间戳
6. 上线完关掉这条 → 归档到 `docs/deploys/archive/`
7. 复盘要点更新本模板,**让下次发布更顺**

---

# Appendix A — 当前代码现状评估(2026-05-22)

下面是基于当前 gateway 代码状态对"灰度能力 + 兼容/数据清洗债务"的具体分析,**会直接影响下次发布**。

## A.1 当前可用的灰度发布维度

### A.1.1 Pod 级渐进(✓ 完整支持)

- **K8s rolling update** — `cmd/gateway/main.go` 启动 → `/health` endpoint(`internal/ingress/server.go` 注册)— readiness probe 可挂这个
- **优雅关闭** — 现有 BufferedEmitter `Close()` + drainGoroutine 配合 K8s `terminationGracePeriodSeconds` 可干净下线
- **L2 outbox 兜底** — `internal/outbox` PG 持久化层在 Kafka 抖动时仍能写,跨 pod 重启不丢事件

**评估**:K8s 滚动 + `maxUnavailable: 1` + readiness probe + 60s 间隔几乎是免费的能力,无代码改动需求。

### A.1.2 流量 % 级渐进(△ 需 infra 配合)

- **ALB weighted target group** — gateway 是无状态(状态在 Redis/PG/Kafka),可起两套 deployment 用 ALB target group 权重分流。**当前 prod ALB 是否已配置 weighted routing 未知**,需运维确认。
- **service mesh** — 没看到 Istio/Linkerd 痕迹,大概率没用

**评估**:**改动在 infra/部署 yaml,不在 gateway 代码**。蓝绿 / 金丝雀切流要求两套 Redis 数据/Kafka topic 可共享,验证完毕再切。

### A.1.3 模型级渐进(✓ 通过 catalog 实现)

- **逐 model 推出** — 改 `gw:model_catalog` 里某个 model 的 routes 优先级 / 权重 / 启用状态。新功能可先只挂在某个 model 上验证
- **routing strategy 切换** — RoutePolicy 支持 weight/priority,可灰度 % 流量到某个 provider

**评估**:✓ 这是现成能力。新 model 上线常用法:先 publisher 加 catalog 数据,gateway 自动通过 Pub/Sub 拉到,无需重启。

### A.1.4 Provider/Key 级渐进(✓ 通过 KeyMeta 实现)

- **KeyMeta.AllowedModels** — 限制特定 key 只走某个 model
- **PoolKey priority + status** — 可逐 key 启用 / 禁用 / 调权
- **Disclosure policy** — `internal/configsync/DisclosurePolicy` 平台级 hot reload,可切 anonymized/debug

**评估**:✓ 现成,粒度足够。

### A.1.5 Tenant 级渐进(✗ **不支持,且故意不做**)

- 没有"per-tenant feature flag"系统
- 符合 memory `feedback_gateway_no_business_subsystem`:gateway 不引入 tenant 维度的业务逻辑
- 真要 tenant 级渐进:`KeyMeta` 加单个 `*bool` 字段(参 raw body capture 设计 Phase 2),**不引入完整 AuditMode 体系**

**评估**:✗ 没有,且是有意识不做。需要 tenant 灰度时单独评估加字段成本。

### A.1.6 Region 级渐进(✓ 各 region 独立)

- 每个 region 独立 Redis + Kafka + PG
- gateway 多 region 部署可错峰升级
- 跨 region 版本 skew 是 OK 的(各 region client → 各 region gateway → 各 region 上游)

**评估**:✓ 这是免费的,只要 publisher 也按 region 部署。

### A.1.7 Strict 模式开关(✓ 单 pod 粒度)

env 变量驱动的 strict 开关,作为"软切换"机制:

| Env | 作用 | 灰度建议 |
|---|---|---|
| `GATEWAY_DISPATCH_FAST_PATH` | 同协议零拷贝转发开关 | 默认 on,出问题先关一半 pod 看延迟差 |
| `GATEWAY_RESPONSES_COMPATIBLE_STRICT` | /v1/responses Compatible 模式 stateful 字段是否拒 | 紧切换前先一半 pod true / 一半 false 比对 ErrorEvent |
| `GATEWAY_RESPONSES_MODE_HEADER_STRICT` | legacy X-Gateway-Responses-Mode header 是否硬拒 | 同上 |
| 启动 strict mode(provider validate) | 默认 false(BUG-15),非 strict 容忍坏 provider | 真要 strict 需先 admindebug 排清所有 invalid provider |

**评估**:✓ env-level 切换是事实上的小颗粒度灰度,可结合 K8s pod label + deployment 拆成"new 行为"/"old 行为"两组对比。

## A.2 已知兼容性债务(影响下次发布)

下面这些是当前**已经存在的兼容层**,要么影响下次升级路径,要么需要跨仓 lockstep 才能清。

### A.2.1 Zhipu api_type 别名

- **位置**:`internal/providerprofile/builtin_glm.go:16-22` `RegisterProfileBuilderAlias("zhipu", "glm")`
- **现状**:publisher 还在推 `api_type:"zhipu"` 的 legacy ProviderInfo,gateway 必须兜住
- **数据清洗需求**:publisher migrate 所有 zhipu provider → `api_types:["glm","glm_coding","anthropic"]`
- **删除时机**:
  - publisher 完成 + 验证 Redis 里没 `api_type` 单值字段
  - gateway 端 alias builder 保留 1 个上线周期(防 publisher 回滚)
  - 之后才能删
- **不清的风险**:gateway 启动 strict 模式时 `zhipu` 还在被 publisher 推,strict 校验会触发未知 api_type,需要保留兜底
- **后续上线影响**:**不能贸然删 alias 行**,删之前必须跨仓确认数据迁移完毕

### A.2.2 `api_type → api_types` 自动 promote

- **位置**:`internal/configsync/provider_info_unmarshal.go` `ProviderInfo.UnmarshalJSON` auto-promote
- **现状**:gateway 兜底,把存量旧字段 `api_type` 当 `ApiTypes=[api_type]` 单元素数组处理
- **数据清洗需求**:publisher 重新推所有 ProviderInfo,完整用 `api_types` 数组
- **删除时机**:同 A.2.1,跨仓 lockstep
- **后续上线影响**:gateway 永远不回写 `api_type` 单值,**这是单向 ratchet**

### A.2.3 PolicyBindings 永远 nil

- **位置**:`internal/observe/event_builders.go:39-41` `buildPolicyBindings()` 硬编码返 nil
- **现状**:token-quota policy_type 已在 2026-05-20 retire,但 UsageEvent + RequestEventUsage 上仍保留 `policy_bindings` 字段以兼容 publisher wire
- **数据清洗需求**:消费方(billing pipeline)确认不再解析此字段后,可 schema bump 删
- **删除时机**:UsageEvent v3 或 RequestEvent v2 wire breaking 时一起
- **后续上线影响**:**不能在 UsageEvent v3 之前删**,会破坏 publisher / billing 的 wire 期望

### A.2.4 UsageEvent v1 → v2 token 字段迁移(BUG-16 已完成,但需消费方核对)

- **现状**:UsageEvent v2 token 字段集中,RequestEvent.Usage 已无 token
- **风险**:消费方如果是新接入的(2026-05-21 之后)不受影响;**旧版消费方如果还从 RequestEvent.Usage 读 token,会读到 0**
- **数据清洗需求**:消费方代码确认全切到 UsageEvent
- **删除时机**:N/A — 已经一次性 ratchet,不再回头
- **后续上线影响**:**未来加新 token 字段不要回写 RequestEvent.Usage**(memory 已锁:"Maintenance rule: NO token fields in this struct")

### A.2.5 vestigial `account` 维度

- **位置**:`model.PoolKey.AccountID` / UsageEvent.AccountID / 各处 CB AccountID bucket
- **现状**:per memory `feedback_account_abandoned`:`AccountID` 早是空串,CB 桶 vestigial,**不该再补 account 维度功能**
- **数据清洗需求**:无 — 字段保留是 wire 兼容性
- **后续上线影响**:**禁止 "补 account RPM/TPM"** 这类回头扩展

### A.2.6 HasLoggedContent / Attributes 顶层 map

- **位置**:`internal/model/events.go` UsageEvent / ErrorEvent 都有
- **现状**:没写者,空字段
- **后续上线影响**:
  - HasLoggedContent 计划被 raw body capture(`docs/2026-05-21-raw-body-capture-design.md`)激活 — `raw_body_refs` 非空时设 true
  - Attributes 保留为最后扩展槽位
  - 当下不删,但**不要再加同类空 slot**

### A.2.7 `fail_stage` 历史误标

- **现状**:今天 commit `65eea19` 之前 prod ErrorEvents 大量 `fail_stage="response"` 但实际是 routing/upstream/panic 阶段
- **数据清洗需求**:
  - **历史数据** Kafka / PG 里已有的标错事件**不回填**(成本太高)
  - 文档化"cutover 时点":消费方按 ts > 2026-05-22 部署时间分析才用 fail_stage 维度
- **后续上线影响**:消费方按 fail_stage 做分析要看 cutover 后数据

### A.2.8 Content-Type 历史误标 `text/event-stream`

- **现状**:今天 commit `16b08f8` 之前 Zhipu / 代理上游非流响应 Content-Type 标错 SSE
- **数据清洗需求**:无(响应已发给客户端,过去式)
- **后续上线影响**:升级后客户端会看到 `application/json` 正确 — 严格 SSE 客户端从挂变成 OK,**无 regression**

### A.2.9 gpt-5.4 路由到 mockllm 的 catalog 配置异常

- **位置**:prod `gw:model_catalog`
- **现状**:今天验证发现 gpt-5.4 实际命中 mockllm provider(返 `chatcmpl-mock` + 桩文本),但 `X-Token-Source: provider` — misleading
- **修复责任**:**admin/publisher 侧**,gateway 代码 OK
- **数据清洗需求**:publisher 检查 catalog,删除/纠正 gpt-5.4 的 mockllm provider route
- **后续上线影响**:**不要在 gateway 代码层加 "mockllm provider 自动标 X-Token-Source: estimated"** 这种 hack — 这是 catalog 数据问题,代码层不该承担

## A.3 即将到来的上线对当前债务的影响矩阵

下面给出**即将要做但还没做**的几个变更,跟现有兼容债务的交互:

| 即将要做 | 文档 / Doc | 跟现有债务的关系 |
|---|---|---|
| **P2 catalog `vendor_extras_supported`** | `docs/2026-05-22-usage-event-vendor-extras-gap-analysis-and-fix-plan.md` | 增加新字段到 catalog schema,publisher 需配合写入。**跟 A.2.1/A.2.2 同属"等 publisher 升级 ProviderInfo schema"** — 可以打包在一次 publisher schema bump 一起做 |
| **P3 消费方文档** | 同上 | 纯文档,无代码 |
| **Raw body capture P1** | `docs/2026-05-21-raw-body-capture-design.md` + `docs/2026-05-22-event-system-master-design.md` §9 / §9.6 / §9.6.7 / §9.7 | 激活 A.2.6 的 HasLoggedContent。新建 Kafka topic `gw.raw_body`,需要运维建 topic + 配 S3 bucket(IRSA / lifecycle) |
| **Rerank /v1/rerank** | `docs/2026-05-22-rerank-wiring-gap-and-rollout-plan.md` | 6h POC 或 22h 全功能。跨仓阻塞:publisher 必须先写 cohere ProviderInfo + rerank model 进 catalog |
| **/v1/responses Native + raw body capture 解互斥** | raw body capture design §10.bis | Phase 2 工作,当前 Phase 1 接受互斥 |

## A.4 下次发布前必读的"代码债清单"

按优先级排,**任一项目影响下次大版本上线时要先处理**:

1. **[P0]** Publisher 是否完成 ProviderInfo → `api_types` 数组迁移(影响 A.2.1 + A.2.2 删除路径)
2. **[P1]** 消费方(billing pipeline)是否完全切到 UsageEvent token 字段(影响 A.2.4 验证)
3. **[P1]** 消费方是否还解析 `policy_bindings`(影响 A.2.3 是否可删)
4. **[P2]** catalog 里有没有"假"路由(如 gpt-5.4 → mockllm)— admin 自查(A.2.9)
5. **[P2]** Kafka topic / partition 是否覆盖未来 3 个月增长 — 容量评估
6. **[P3]** 老 PG outbox 表是否需要 retention 策略(目前会持续增长)
7. **[P3]** 各 region 数据库 / Kafka 是否完全独立(多 region 升级前提)

## A.5 灰度发布"现成可用"工具箱

按你下次发布想用什么粒度灰度,从下表挑:

| 想做的事 | 工具 | 工时 |
|---|---|---|
| 单 pod 渐进 | K8s rolling + readiness | 免费 |
| 流量 % 切 | ALB weighted target group | 改 infra,~半天 |
| 单 model 灰度 | 改 catalog routes | 改 publisher 数据,~10 分钟 |
| 单 key 灰度 | KeyMeta `AllowedModels` | 改 publisher 数据,~10 分钟 |
| 多 region 错峰 | 各 region 独立部署 | 免费(假设 region 已经多套) |
| 紧急功能开关 | env var strict 模式 | K8s 改 deployment env,~5 分钟 |
| 单 provider 灰度 | 改 ProviderInfo `Status` 字段 | 改 publisher 数据 |
| 单 binding 灰度 | 改 ApiTypes 数组 + InboundPathPrefixes | 改 publisher 数据 |
| **per-tenant 灰度** | **不支持,且不打算支持** | — |

## A.6 一句话

**gateway 端兼容债务主要等 publisher 迁移完才能清**(A.2.1/A.2.2)。新功能上线优先用 catalog / KeyMeta / ProviderInfo 这些**数据层灰度**而不是代码层 feature flag — 跟 memory `feedback_gateway_no_business_subsystem` 原则一致。绝大多数发布走 §1 L1 级,跨仓 schema 变更(L2)严格按 §3.3 / §3.5 lockstep,**不要图省事并行发**。

