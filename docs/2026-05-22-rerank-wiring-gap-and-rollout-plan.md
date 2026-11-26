# /v1/rerank 现状盘点与落地方案

> **状态**:Backlog,待优先级排期
> **范围**:gateway data plane(主)+ publisher catalog 数据(跨仓阻塞)
> **结论**:比预想乐观 — 入口/decoder/model/Cohere adapter 都全了,断裂在装配层

---

## 1. 现状盘点(按层级)

| 层 | 状态 | 关键证据 |
|---|---|---|
| 路由注册 / Decoder / Model / RequestContext | ✓ 完整 | `decoder_registry.go:184` decoder_rerank.go 全 + 5 单测,`standard.go:520-560` 全 |
| Routing planner | △ 半成品 | `policy_filter.go:327` 已能推 CapabilityRerank,但 catalog 没 rerank route → planner 无候选 |
| providercaps | △ 半成品 | Cohere 已注 ProtocolCohereV2,但全仓零 provider 声明 CapabilityRerank;Voyage/Jina 未注 |
| providerprofile | △ 半成品 | Cohere profile 在但不区分 chat/rerank;Voyage/Jina 缺 |
| Convert | N/A | rerank 不需要转换层 |
| 协议层 adapter (Cohere V2) | ✓ 完整 | `protocol/rerank/cohere_v2.go` 全 + 6 单测 |
| 装配层(transport / bundle / registry)| ✗ 缺失 | `transport.go:422-457` 只有 chat/embed/count_tokens 三分支,无 rerank;`protocol.Registry.RegisterRerank` 全仓零 production 调用 |
| Response formatter | ✗ 缺失 | `builtin_registry.go` 没注 `ResponseContractRerank`,`protocol_error.go:86` 不识别 `/v1/rerank` |
| Dispatch | 主动短路 | `server.go:701-715` `if rc.RerankRequest != nil → 501 rerank_dispatch_unwired`(人为护栏,E2E 锁定)|

**第一道断裂**:`server.go:701` 主动 501,但即使去掉护栏,下游 transport / registry 装配 / response 三处也跑不通。

---

## 2. 总成本

| 路径 | 工时 | 改动包数 |
|---|---|---|
| Cohere POC + passthrough 模式(推荐渐进) | ~6h | 3 包 (ingress/upstream/response) |
| Cohere 全功能(含 formatter / usage / error 归一化)| ~22-26h | 9 包 |
| 加 Voyage + Jina | +~4h | + `protocol/rerank/voyage.go` `jina.go` |

---

## 3. 跨仓阻塞

publisher 必须先写:
- Cohere `ProviderInfo`(`api_types=["cohere_v2"]`)
- rerank model 进 `ModelCatalog`(`capabilities=["rerank"]`)

没有 Redis 数据 gateway 起来 catalog 是空的。

**最大隐性 blocker**:rerank model 不走 chat catalog 路径,selector 能否拿到含 rerank capability 的 route 完全取决于 publisher 写法。

---

## 4. 关键建议

### 4.1 POC 路径(~6h 跑通端到端)

单 provider Cohere + passthrough 模式(不走 formatter,response 半段直接转发上游 body)— 仿 count_tokens 范式(`responder.go:286`)。只需改 3 处:

1. `transport.go:422` 加 rerank 分支 + `AdapterRegistry.ResolveRerankForPlan(plan)` 复用 PR-22AN.6 binding-aware 查找
2. `providercaps/openai_compatible.go` Cohere 加 `CapabilityRerank` 声明
3. 删 `server.go:701-715` 短路 + 改 `count_tokens_rerank_e2e_test.go:78` 为 happy-path

### 4.2 第二轮(再 ~16h)

Voyage/Jina + formatter 抽象 + UsageEvent rerank 字段 + 错误归一化 + `InferResponseContractFromPath` 识别。

### 4.3 设计岔路提醒

response 路径选 passthrough 还是 formatter:
- **passthrough**:简单但锁死 Cohere V2 wire
- **formatter**:灵活但要为 "OpenAI-style rerank wire" 定标(目前业界没标准)

**建议先 passthrough**。

---

## 5. 实施前必须确认

- [ ] publisher 计划 / 时间表 (跨仓)
- [ ] Cohere ProviderInfo 数据(api_key / base_url)
- [ ] rerank model 命名规范(catalog id 用 cohere 官方 model 名还是自定义别名)
- [ ] 启用 capacity 评估(rerank QPS 与 chat 路径资源关系)
- [ ] 是否需要 admindebug UI 支持 rerank 维度展示

---

## 6. 一句话

`/v1/rerank` 砸入了 80% 的零部件(decoder / model / Cohere adapter),只差 transport 装配 + response 出口 + publisher 数据 — POC 6 小时,全功能 22-26 小时,跨仓 publisher migration 阻塞。
