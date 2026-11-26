# 会话交接 — PR-22AS shipped(2026-05-19 晚)

> 上一会话 ship 的范围、当前待办、决策点、下一步入口。clear 之后照此恢复上下文。

## 1. 本会话 ship 的 PR(已 push origin/main)

| Commit | PR | 主旨 |
|---|---|---|
| `318eddf` | **PR-22AP** | Quarantine 永久锁定 bug 修复 — 加 TTL(默认 30s)+ admindebug unquarantine endpoint |
| `c8155fe` | **PR-22AQ** | admindebug CB introspection tab(`GET /admindebug/state/cb` + UI 4 层展示)+ KeyPool label 澄清 |
| `ce69517` | **PR-22AR** | admindebug CB remove-entry endpoint(`POST /admindebug/cb/remove` + UI 🗑 按钮,任意 entry 可清)|
| `233982d` | **PR-22AS** | Redis 健康镜像 per-key TTL + 指数退避 schema 重构(详见下)|

### PR-22AS 关键改动(本会话末尾 ship 的大头)

- **Schema**:`gw:health:states:{scope}` HSET(无 TTL,导致幽灵 entry) → `gw:health:state:{scope}:{key}` 每条独立 SET key,带 per-entry TTL
- **指数退避**:`cbEntry.consecutiveOpens` 计数,TTL = `MirrorTTLBase * 2^(N-1)` capped at MaxMultiplier
- **默认值**:base 60s/120s/300s/600s per CB layer(kr/am/pm/pe),cap 32/32/16/8
- **恢复**:HalfOpen → Closed → consecutiveOpens=0 + Redis DEL key
- **跨节点**:`syncHealthSnapshot` 改 SCAN + Get;wire_dispatch callback 改 SET EX/DEL
- **migration**:`main.go` 启动 best-effort UNLINK 老 `gw:health:states:*`
- **顺手**:admindebug del handler 改 exact Del(修了 prefix-vs-exact bug)
- **测试**:3 个 backoff 测试(exponential / cap / quarantine base / recovery reset);22 个 mock 补 Del stub;6 处 callback 签名加 ttl 参数

## 2. 待办按优先级排(按 task ID 引用)

### P0 — 下次会话第一件事(即将开工的 PR-22AT)

| Task | PR | 简述 |
|---|---|---|
| #148 | **PR-22AT** | **provider 并发坏 key 占满放大器** — 慢 key 拖死同 provider 健康 key。**已经讨论完设计**,下次直接开工 |

**PR-22AT 设计(已 align)**:
- 默认**平分**:`effective_per_key_cap = max(min_per_key, ceil(provider_total / N_active))`
- yaml 只加 1 个字段:`provider_cc.min_per_key: 1`(兜底)
- **不**搞 per-provider override(B 选项)和 per-key 绝对值(C 选项),保持极简
- 实现位置:`internal/providerctl/provider_cc_gate.go` + executor 路径
- ⚠️ 注意和现有 per-key RPM/TPM 不重复:RPM/TPM 是计数维度对齐厂商配额,本 PR 是**槽位维度**防慢调用 fan-out
- 工作量:~0.5d

### P0 — account 全链路清理 wave(三个 task 一起做)

[[account-abandoned]] 已经定调,这三个 task 是**删除**不是**补**:

| Task | PR | 内容 |
|---|---|---|
| #149 | **PR-22AU** | **删除 accountModel CB 层** — ScopedCB 砍 accountModel 字段、4 method、AccountModelScope helper;promotion 改 keyRoute → providerModel 直跳 |
| #151 | **PR-22AW** | **删除 provider_account 限流维度** — gw2:cc:provider_account:* 整套 Gate 退役 |
| #153 | **PR-22AY** | **删 RateLimitAccount + AuthAccountDisabled 常量** — ClassifyError 收敛到 ErrClassRateLimitProvider / ErrClassAuthInvalidKey |

**建议合并成一个 PR(PR-22AU+AW+AY)**,因为它们改的是同一个语义维度,分开会出现中间态不一致。~2d。

### P0 — 待决策

| Task | PR | 决策点 |
|---|---|---|
| #150 | **PR-22AV** | **model 级 RPM/TPM 跨 provider 串扰** — 决定是改成 per-provider 限流(key 加 providerID)还是保留平台全局语义但在文档明示。**需要用户拍板**:per-provider 还是 platform-wide |

### P1

| Task | PR | 内容 |
|---|---|---|
| #152 | **PR-22AX** | providerEndpt scope 粒度过粗(provider+baseURL,同 baseURL 多 model 一起挂) — 收紧到 (provider, base_url, protocol/path-prefix/model-family) |
| #136 | **PR-22AG** | GLM Coding 套餐 `/api/coding/paas/v4` 支持 — 已在 PR-22AN 设计文档(v3.2)规划 |
| #140 | **PR-22AL** | Zhipu Anthropic-compat inbound + Gemini EmbedContent 别名 — 已在 PR-22AN 设计 |
| #137 | **PR-22AH** | 排查 "5xx CB 跨 provider 污染" bug(本次 review 已部分定位,PR-22AT/AU 会带掉一部分) |
| #105 | **PR-22R** | 协议适配体系强校验 + 收口(parent task) |
| #112 | **PR-22R.4** | 协议合同清单(machine-readable + corpus 回放) |
| #116 | **PR-22R.5** | 新旧 AdapterRegistry / protocol.Registry 收口 |
| #118 | **PR-22T** | 熔断降级决策语义收口(parent) |
| #126 | **PR-22W** | structured output / json_schema 跨协议贯通 |
| #127 | **PR-22V** | RequiresUpstreamBodyRewrite 手工列表改数据化 |
| #16 | T54 | gw:allow:* 极简化(in_progress 状态) |
| #125 | PR-22Y | Half-open probe 槽位 defer 防泄漏(in_progress) |
| #78 | PR-19 | Rerank dispatch wire-up |
| #79 | PR-20 | 其他厂商 rerank 实装(jina / voyage / dashscope) |
| #81 | PR-22 | Batch async 端点(Anthropic batches / Gemini batch / Zhipu async) |
| #82 | PR-23 | dispatch 真切到 protocol.Registry |
| #83 | PR-24 | Qwen/Hunyuan native body 扩展(低优) |
| #84 | PR-25 | AWS 上线后回归验证 |

### P2 / 低

| Task | PR | 内容 |
|---|---|---|
| #106 | PR-22S(parent) | 错误码适配标准化体系 |
| #107 | PR-22S.3 | 错误码映射表数据化(per-bundle) |
| #109 | PR-22S.5 | 未识别 provider_code 采样回流 |
| #117 | PR-22T.5 | dry-run / observe-only breaker 模式 |
| #123 | PR-22U | Stream mid-abort 后 quota 预扣回滚 |
| #124 | PR-22X | OpenAI 响应字段透传修复(system_fingerprint / service_tier 等) |
| #139 | PR-22AK | catch-all 404 handler |
| #147 | (legacy) | **countFailures 索引错位 bug** — PR-22AS 加 backoff 测试时暴露的 legacy bug,results[0..totalCount-1] 读法与 results[index%Window] 写法不对齐。改成 ring-buffer 语义。独立 PR,不阻塞别的 |

## 3. 强约束 / 项目原则(memory 已固化,clear 不会丢)

- **account 维度已遗弃** — 见 `feedback_account_abandoned.md`,不复活、不修缮、不补 namespace,直接删
- **网关写 Redis 必须带 TTL** — `feedback_redis_ttl_required.md`,任何 SET/HSET/ZADD 都不能无 TTL
- **不打断流** — `feedback_dont_interrupt_flow.md`,用户授权自主推进后,一口气写到完再总结
- **TDD 流程严格先后** — `feedback_tdd_strict_order.md`,非琐碎任务先 TaskCreate → 设计测试用例 → 用户确认 → 再写代码
- **新 endpoint push 前必须 endpoint test** — `feedback_endpoint_tests_required.md`
- 完整列表见 `MEMORY.md`

## 4. 现存设计文档(可能 v3.3 / v4 需要继续修订)

- **PR-22AN 单 provider 多协议设计** — `docs/2026-05-19-multi-protocol-single-provider-design.md` 已迭代到 v3.2,**未实施**。包含 Zhipu 三入口(Standard/Coding/Anthropic-compat)用同一个 provider+key 服务的整套设计:ApiTypes []ApiTypeBinding schema + ProviderSnapshot 注入 planner + 11 处运行时 ProviderID→bundle 派生点迁移清单 + 启动预检 per-binding + /v1/responses Native vs Compatible 立场。工作量 ~12d
- **endpoint coverage 审计**(`docs/2026-05-19-endpoint-coverage-audit.md`,已 commit 5bb56bf)

## 5. 工作区未跟踪的 docs(没 commit,clear 后注意)

```
docs/2026-05-19-content-audit-event-design.md       (unknown provenance)
docs/2026-05-19-multi-protocol-single-provider-design.md  (PR-22AN 设计 v3.2)
docs/2026-05-19-test-audit-findings.md              (unknown provenance)
test/  (Python 测试脚本,unknown provenance)
```

这些都是 untracked,clear 不影响磁盘,但**这些文件仍在工作区**。

## 6. 下次会话入口建议

```
1. 读这个 handoff doc + MEMORY.md 索引下的几个 feedback
2. 跑 git log --oneline -10 确认当前 HEAD=233982d
3. 跑 make test 确认仓库健康
4. 开 PR-22AT(已经 align 设计,直接动手)
5. 或者先 wait 用户拍板 PR-22AV 的 per-provider vs platform-wide model quota 语义
```

## 7. 本会话已删除/无效的 task

| Task | 状态 | 原因 |
|---|---|---|
| #135 PR-22AF | deleted | 补 account 维度 RPM/TPM gate — account 已遗弃,反方向 |
| #18 T55 provider_account 全链路清理 | deleted | 拆分到 PR-22AU/AW/AY 三个 task,本任务过于笼统 |
| #142 PR-22AP(旧编号) | deleted | 重新编号成 #143 |

---

**HEAD = `233982d` @ origin/main**,**clean working tree(除了 3 个 untracked doc)**。
