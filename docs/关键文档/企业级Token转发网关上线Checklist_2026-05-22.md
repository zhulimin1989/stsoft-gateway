# 企业级 Token 转发网关上线 Checklist

> 状态：新建基线版  
> 日期：2026-05-22  
> 适用对象：`tokenplatform-gateway` 数据面服务上线 / 灰度 / 回滚  
> 配套范围：可联动 `publisher`、Redis、Kafka、PG、KMS、多 region，但**本清单以网关服务上线为中心**

---

## 0. 这份清单解决什么问题

原有“产品上线前 Checklist”更偏 Portal / SaaS 首发视角，重点是：

- 注册 / 登录 / JWT / Cookie
- 页面交互 / 页面美观 / i18n
- 工作区 / 租户 / 后台运营页面
- 前端资源发布与测试数据清理

这些内容对“企业级 Token 转发网关”不是零价值，但**不是上线主焦点**。

网关上线真正要回答的是 5 个问题：

1. **请求能否继续被正确接入、鉴权、路由、转发、返回**
2. **控制面配置变更能否被所有 gateway 节点正确消费并生效**
3. **事件、计费、观测链路是否仍然正确，不发生静默漂移**
4. **灰度、回滚、跨仓协同是否可控**
5. **多 provider / 多协议 / 多 region 下是否仍满足稳定性与 SLO**

---

## 1. 上线思考框架：先看范围，再看维度

### 1.1 先识别“这次上线改了什么”

每次上线先分类，禁止一上来就跑 checklist：

| 变更类型 | 示例 | 风险级别 |
| --- | --- | --- |
| 网关纯代码改动 | 路由逻辑、响应转换、错误处理修复 | 中 |
| 网关 + publisher 联动 | 新配置域、notify type、reload 逻辑 | 高 |
| Redis schema 变更 | `api_type -> api_types`、新 hash field、新 revision key | 高 |
| Wire schema 变更 | `UsageEvent` / `ErrorEvent` / `RequestEvent` 字段变化 | 高 |
| 安全/密钥链路变更 | KMS、KeyPool、吊销链路、HMAC | 高 |
| 基础设施变更 | Kafka topic、PG migration、region failover | 很高 |
| 纯配置发布 | model catalog / provider / route / platform config 更新 | 中到高 |

### 1.2 再按 8 个维度规划

网关上线必须同时从下面 8 个维度看：

1. **数据面主链路**
2. **协议兼容与外部契约**
3. **控制面到数据面的配置生效**
4. **事件 / 计费 / 观测链路**
5. **安全与密钥体系**
6. **性能、容量与退化行为**
7. **灰度、回滚与故障处置**
8. **跨仓 / 多 region / 组织协同**

---

## 2. 不纳入本清单主焦点的内容

下面这些不是数据面网关上线的主 checklist，必要时另走专门清单：

- 页面美观 / 视觉一致性
- i18n / 中英文切换
- 注册 / 登录 / Cookie / Portal 交互体验
- 工作区、租户、后台运营页面细节
- 前端静态资源发布
- 首发测试账号 / 测试租户 / 演示数据清理

如果这次发布同时包含 Portal / 控制台首发，应该拆成：

- **网关上线清单**
- **Portal/控制台上线清单**

不要混成一张表。

---

## 3. 网关上线信息卡（每次必填）

| 字段 | 值 |
| --- | --- |
| 上线名称 |  |
| 日期 / 时间窗 |  |
| 发布等级 | L0 / L1 / L2 / L3 |
| Gateway commit SHA |  |
| Publisher commit SHA（如涉及） |  |
| 变更类型 | 代码 / 配置 / schema / infra / security / multi-region |
| 影响协议 | OpenAI / Anthropic / Gemini / GLM / Responses / SSE / 其他 |
| 影响配置域 | topology / credential / platform / security / override |
| 影响事件域 | UsageEvent / RequestEvent / ErrorEvent / ProcessEvent / OpsEvent |
| 是否涉及 Redis schema | yes / no |
| 是否涉及 PG migration | yes / no |
| 是否涉及 KMS / KeyPool | yes / no |
| 是否涉及多 region | yes / no |
| 上线 owner |  |
| 回滚指挥 |  |
| Oncall |  |
| 跨仓 owner | gateway / publisher / billing / data |
| 通知群 / 工单 / 变更单 |  |

---

## 4. 发布等级

| 等级 | 触发条件 | 要求 |
| --- | --- | --- |
| L0 | 单点 hotfix，无 schema、无配置形态变化 | 走精简 smoke + 回滚确认 |
| L1 | 普通代码改动或 model/provider/config 更新 | 走全链路验证 |
| L2 | 网关 + publisher 联动、Redis schema、wire schema、mixed-version 风险 | 必走 staging、灰度、兼容矩阵 |
| L3 | PG migration、Kafka topic、KMS 轮转、region failover 等 | 单独专项上线，不与普通发布混发 |

规则：

- **L2/L3 不允许“凭感觉上线”**
- **L3 不允许塞进普通发布窗口**

---

## 5. 真正需要盯住的 8 大范围

### 5.1 数据面主链路

核心链路是：

`client -> ingress -> auth -> routing -> upstream -> response -> emit`

上线前必须确认：

- 请求命中正确协议入口
- 鉴权链无误拒 / 漏拒
- 模型解析、alias、fallback、degrade 行为符合预期
- provider 选择、key 选择、上游转发正常
- 非流式 / 流式响应都正确
- 失败路径能落到正确 fail_stage，而不是统一糊成 500

### 5.2 协议兼容与对外契约

重点不是“接口能通”，而是“现有客户 SDK 不改代码也能继续用”：

- OpenAI-compatible 请求体 / 响应体是否稳定
- `/v1/chat/completions`、`/v1/responses`、SSE 是否兼容
- 错误码、错误体、header、Content-Type 是否符合契约
- provider-specific shape 是否仍被正确适配

### 5.3 控制面配置生效

这是网关上线最容易出“静默事故”的地方。必须验证：

- publisher 写成功
- Redis 数据形态正确
- domain revision 正确递增
- Pub/Sub 消息正确发送
- gateway 正确 reload
- 各节点收敛到目标 revision

### 5.4 事件 / 计费 / 观测链路

重点验证：

- UsageEvent 字段完整，token 信息正确
- ErrorEvent fail_stage 与真实阶段一致
- RequestEvent / UsageEvent 可按 `request_id` join
- Kafka / outbox / fallback 路径正常
- billing / 消费方未被 schema 漂移打断

### 5.5 安全与密钥体系

企业级网关的上线必须单独看安全闭环：

- HMAC / KMS / vendor key / admin secret 配置正确
- 吊销 key 秒级生效
- key pool 解密成功率 100%
- 日志、事件、错误响应不泄露 API key / bearer token / 明文 key
- debug 能力不外露到公网

### 5.6 性能、容量与退化行为

网关不是“能跑就行”，必须确认：

- P95 / P99 延迟不明显恶化
- 5xx 不飙升
- Redis / Kafka / PG 有容量余量
- provider timeout / fallback / retry 没有放大风暴
- strict mode / fast path / responses compatibility 开关状态明确

### 5.7 灰度、回滚与故障处置

上线前要明确：

- 灰度按什么维度切：pod / region / provider / model / key / env 开关
- 什么情况下立即回滚
- 哪些改动可逆，哪些不可逆
- publisher 和 gateway 的先后顺序
- Redis / PG / schema 的回退策略

### 5.8 跨仓 / 多 region / 组织协同

网关上线通常不是单仓动作，必须确认：

- publisher、gateway、billing、数据消费方是否同步知情
- schema 变更是否走 lockstep
- 多 region 是否按区错峰
- security domain 是否需要双区同步确认
- 响应会话、response store、key balance 等是否需要粘区 / 同步

---

## 6. 上线前检查清单（按阶段）

## 6.1 T-7：范围冻结与设计评审

- [ ] 本次变更已完成分级（L0/L1/L2/L3）
- [ ] 已写清“这次改什么 / 不改什么”
- [ ] 已识别是否涉及 gateway + publisher lockstep
- [ ] 已识别是否涉及 Redis schema / wire schema / PG migration / KMS
- [ ] 已明确灰度维度：pod / region / provider / model / key / env 开关
- [ ] 已明确回滚策略：代码回滚 / 数据回滚 / 配置回滚 / 仅向前修
- [ ] 已明确外部消费方：billing / audit / analytics 是否受影响
- [ ] 设计文档已落盘，且列出 mixed-version 兼容窗口

## 6.2 T-3：staging 验证

### A. 数据面主链路

- [ ] 至少 5 个主力 provider 真实调用跑通
- [ ] 非流式请求返回正确，结构符合预期
- [ ] SSE 流式请求正常分块、正常结束、无挂连
- [ ] fallback / provider 切换路径至少验证 1 次
- [ ] 典型失败路径已验证：`model_not_found` / upstream 4xx / upstream timeout / upstream unavailable

### B. 协议兼容

- [ ] OpenAI-compatible 主路径跑通
- [ ] `/v1/responses` 相关兼容模式验证过
- [ ] Content-Type / header / error body 与当前契约一致
- [ ] 修改过的 provider-specific adapter 有真实 fixture 或真实请求验证

### C. 配置生效链路

- [ ] publisher 写入后 Redis 数据形态符合预期
- [ ] revision key 正常递增
- [ ] gateway 收到正确 notify type
- [ ] gateway 对应 reload 函数被触发
- [ ] `admindebug`/状态端点可看到新配置已生效
- [ ] 多 pod / 多实例情况下配置收敛正常

### D. 事件与观测

- [ ] UsageEvent 可收到，字段完整
- [ ] token 信息正确，非空且不漂移
- [ ] ErrorEvent fail_stage 正确
- [ ] `request_id` 能在日志、事件、上游链路中串起来
- [ ] Kafka 正常写入，无 outbox 异常增长

### E. 安全与密钥

- [ ] HMAC secret、KMS、vendor key 配置正确
- [ ] key pool 启动解密成功率 100%
- [ ] 吊销 key 后请求立即失效
- [ ] 日志抽查无 API key / bearer / 明文 key 泄露

## 6.3 T-1：生产前最终确认

### A. 版本与变更面

- [ ] 已确认最终 deploy SHA，无脏变更混入
- [ ] gateway / publisher / billing / consumer 的目标版本都已记录
- [ ] 已确认发布说明与设计文档一致

### B. 容量与基础设施

- [ ] Redis 内存、连接数、慢查询风险可接受
- [ ] Kafka topic 容量与告警阈值已确认
- [ ] PG 连接、磁盘、迁移窗口已确认
- [ ] 新增事件 / raw body / 观测能力的存储预算已确认

### C. 监控与告警

- [ ] 5xx、p99、provider success rate、Kafka/outbox、Redis、PG 看板可用
- [ ] 告警路由已验证可送达 oncall
- [ ] 新增 metric 已注册并被看板消费

### D. 回滚准备

- [ ] 上一个稳定 SHA 已记录
- [ ] 哪些项可回滚、哪些只能 forward fix 已明确
- [ ] 如涉及 schema 变更，已明确兼容窗口
- [ ] 如涉及 PG migration，down migration 已确认
- [ ] 如涉及 Redis schema，旧/新 reader writer 顺序已确认

## 6.4 T-0：生产部署执行

### A. 部署顺序

- [ ] 如涉及跨仓 schema，已确认 publisher 是否必须先发
- [ ] 如涉及数据写入，已确认“先写数据还是先发 gateway”
- [ ] 如涉及 region rollout，已确认顺序与观察窗口

### B. 灰度执行

- [ ] 先从最小 blast radius 开始：1 pod / 1 region / 1 provider / 1 model
- [ ] readiness 正常后再扩
- [ ] 新 pod 启动日志确认关键配置已生效
- [ ] key pool 解密成功，`decrypt_failed` 为 0
- [ ] gateway 已接通 publisher Pub/Sub 链路

### C. 现场核验

- [ ] 跑 1 组真实 smoke：主力模型 + 主力 provider
- [ ] 跑 1 组失败 smoke：非法模型 / 上游失败 / revoke key
- [ ] 抽 1 条 UsageEvent、1 条 ErrorEvent、1 条日志串联核对

## 6.5 T+30 分钟：发布后实时观察

- [ ] 5xx 无显著抬升
- [ ] p99 无明显恶化
- [ ] 上游成功率维持在基线附近
- [ ] fallback 次数没有异常激增
- [ ] Kafka / outbox 无堆积
- [ ] Redis / PG / provider error 无异常尖峰
- [ ] 无新增 panic / crash loop

## 6.6 T+1d / T+7d：长尾验证

- [ ] 每个主力 provider 都有真实流量跑过
- [ ] 每个主力 model 至少被验证一次
- [ ] 无持续内存上涨 / Redis 异常增长 key
- [ ] 若有 dual-read / dual-write，确认退出窗口与下线计划
- [ ] 将本次线上问题、灰度经验补回文档和 runbook

---

## 7. 重点验证维度的“证据要求”

上线不是口头确认，必须有证据。建议每类至少留 1 个证据：

| 维度 | 至少留什么证据 |
| --- | --- |
| 主链路 | smoke 请求结果、关键日志、状态码截图或记录 |
| 协议兼容 | 真实请求/响应样本、fixture 测试结果 |
| 配置生效 | revision 值、Pub/Sub 消息、状态端点结果 |
| 事件链路 | 1 条 UsageEvent、1 条 ErrorEvent、1 条 join 成功样本 |
| 安全 | 吊销验证、日志抽查结果、key pool 解密结果 |
| 容量 | 发布前后 p99 / CPU / Redis / Kafka 基线对比 |
| 回滚 | 上个稳定 SHA、回滚步骤、是否可逆说明 |

---

## 8. 灰度建议：优先按这些维度切

### 8.1 推荐优先级

1. **Pod 级灰度**：最简单、最常用
2. **Region 级灰度**：适合高风险发布
3. **Model 级灰度**：最适合新能力、小流量验证
4. **Provider 级灰度**：适合 adapter / 协议修复
5. **Key / Pool 级灰度**：适合定向客户验证
6. **Strict mode / fast path 开关灰度**：适合行为切换验证

### 8.2 不推荐的做法

- 一次同时改协议、schema、KMS、region 路由
- 没有观察窗口就直接全量
- schema 联动时 publisher / gateway 并行硬切
- 出现异常后继续“再观察一下”

---

## 9. 立即回滚触发器

满足任一项应优先回滚，而不是继续试探：

- [ ] 5xx 超过基线 3 倍并持续 5 分钟
- [ ] p99 超过基线 100% 并持续 5 分钟
- [ ] 出现持续 panic / crash loop
- [ ] Kafka 写失败且 outbox 持续堆积
- [ ] 配置发布后部分 gateway 节点长期不收敛
- [ ] 主力 provider 成功率显著下降
- [ ] key revoke / auth / routing 出现安全级别错误
- [ ] billing / event 消费链路被打断

---

## 10. 一页式上线复盘问题

每次上线后至少回答下面 6 个问题：

1. 这次问题更像是**代码问题**、**契约问题**、**配置问题**还是**协同问题**？
2. 这次是否出现了“写成功但未正确消费 / 应用”的静默问题？
3. 哪个阶段最耗时：设计、staging、灰度、回滚准备、发布后观察？
4. 哪个监控最早发现问题？哪个本来应该发现但没发现？
5. 哪条经验应该升级为固定 checklist 项？
6. 哪条能力应该升级为自动化测试或 lint，而不是继续靠人工？

---

## 11. 与现有文档的分工

这份文档是**网关服务上线总纲 + 执行清单**，不替代下面文档：

- `docs/2026-05-22-publisher-gateway-deployment-checklist.md`
  - 更细的双仓发布清单，可作为执行细表
- `docs/2026-05-22-publisher-gateway-upgrade-compatibility-review.md`
  - 用于分析 schema / mixed-version / 配置兼容风险
- `docs/首发排障日志Checklist_2026-05-08.md`
  - 用于线上故障排查
- `docs/2026-05-18-multi-region-deployment-design.md`
  - 用于多 region 发布时的架构判断

建议使用方式：

1. 先用本文判断发布范围、维度和节奏
2. 再到双仓 checklist 填执行项
3. 如涉及 schema / mixed-version，先看兼容评审文档
4. 如发布中出故障，直接切排障 checklist

---

## 12. 一句话原则

**企业级 Token 转发网关上线，不是“功能能不能点”，而是“协议、路由、配置、事件、安全、回滚这 6 条生命线能否继续被证明为正确”。**
