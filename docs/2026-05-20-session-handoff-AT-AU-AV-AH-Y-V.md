# 会话交接 — PR-22AT/AU+AW+AY/AV/AH/Y/V + 观测补强 + 测试 backfill(2026-05-19→20 通宵)

> 上一会话(2026-05-19 晚 PR-22AP/AQ/AR/AS)→ 本会话续推 9 commit。用户在睡眠中授权 blanket 自主推进,记录于 [[authorization-boundary]] 已更新。clear 后照此恢复上下文。

## 1. 本会话 ship 的 commit(已全部 push origin/main)

| Commit | PR | 主旨 |
|---|---|---|
| `036f556` | **PR-22AT** | provider 并发 per-key 公平份额(慢 key 不再独占总闸):effective_per_key_cap = max(min_per_key, ceil(provider_total/N_active)) + yaml 加 provider_cc.min_per_key |
| `4813345` | **PR-22AU+AW+AY** | account 维度全链路清理:删 CB accountModel 层 + 删 provider_account CC/RPM/TPM + 删 ErrClassRateLimitAccount/AuthAccountDisabled 常量(33 文件,-378 净行)|
| `d4b1450` | **PR-22AV** | 删 logical-model RPM/TPM 维度 — 调研主流厂商(OpenAI/Anthropic/Gemini/Azure/Kimi/Qwen/Zhipu/Doubao/Hunyuan/DeepSeek)发现 RPM/TPM 都是 (account, model) 维度,网关侧 upstream_key + provider 已覆盖,logical-model 跨 provider 聚合无产品语义 |
| `bc75b22` | **PR-22AH** | 排查"5xx CB 跨 provider 污染"bug — 跨 provider 污染主路径 PR-22AT/AU 已带掉。剩 2 个 bug:(a)executor 用 non-RC HandleResult 丢了 DisconnectStage 导致 stream mid-abort 错开 CB,(b)config_subscriber 还 SCAN "am" scope。修 + 加 startup migration UNLINK gw:health:state:am:* |
| `2a1acf8` | flaky 修 | TestConfigSubscriber_SecurityUpdate_ReloadsPolicyAndUpdatesBlocklist 比较 SMembers 返回顺序,sort 后比较 |
| `cb6571d` | **PR-22Y** | half-open probe lease panic 防泄漏 — TryPlans 顶层装 recover() defer,任何 panic 释放 active lease 再 re-panic |
| `631c10c` | **PR-22V** | RequiresUpstreamBodyRewrite 改用 fieldpolicy registry 数据驱动 — 新加字段不再需要回改 ingress/decoder.go,只 register PolicyFor + IsFieldSet。修了 3 个原 if-chain 漏掉的字段(Reasoning/ResponsesStateful/GeminiNativeTools)|
| `31ffdee` | 观测补强 | provider_concurrency / provider_key_concurrency reject 加 current_count;CB probe reject 加 rejected_layer(kr/pm/pe)— 操作面 503 时直接可见是哪一层挡的 |
| `5260ff0` | 测试 backfill | least-busy selector Redis Eval-error 时确定性回退到 first input(20 次循环验证)|
| `31b3743` | docs | 通宵会话 handoff doc(本 doc 初版)|
| `cfc2e2d` | test audit #21 | 删 dead 单 gate(ProviderConcurrencyGate/UpstreamKeyRPMGate)|
| `2876f6a` | test audit #20 | PlatformApplier 加 ResponsesAffinityEnabled 运行时 wiring 断言 |
| `5b66f5a` | test audit #15 | anonymizeUpstreamErrorMessage 7 个 anti-leak 测试 |
| `1ae1776` | test audit #19 | 删 dead TenantRPMChecker/TenantTPMChecker no-op shells |
| `3ba380b` | test audit #16 | planner 跨 provider fallback kill-switch 行为测试 |
| `80e5602` | test audit #17 | IP blocklist 7 个 pre-auth deny 测试(取代 t.Skip)|
| `10cb4ec` | test audit #29 | SSEConverter multi-event 批量解析覆盖 |
| `5df4763` | docs | handoff doc v2 |
| `60e5809` | test audit #41 | ReloadProviders / ReloadPlatform 增量加载测试 |
| `a1a7ac2` | test audit #35(部分) | ConfigSubscriber provider_update / provider_delete 测试 |
| `f59a15a` | test audit #25 | IdempotencyChecker fail-open + runtime knob 测试(**sub-agent A produced**)|
| `bde5fff` | test audit #28 | SSETransformWriter Responses-formatter 分支测试(**sub-agent B produced**)|
| `d7c00a1` | docs | handoff doc v3 |
| `cbdedc3` | **PR-22AN.1** | ProviderInfo.ApiTypes 多协议 schema + ResolveApiType — 用户两次反馈让 schema 比 doc 简化(no transition, no admin URL prefix typing) |
| `430072f` | docs | handoff doc v4 |
| `28820c1` | **PR-22AN.2** | ProviderSnapshot interface + ConfigSubscriber.Get + planner.SetProviderSnapshot + 4 race tests |
| `be16452` | **PR-22AN.3+5** | AttemptPlan/RC.Resolved*/Executed* 字段(简 5+4→2+2)+ providerprofile.ResolveAPITypeSpec 统一 helper + 4 tests |

**累计 27 个 commit,净 ~+3300 / -2100 行(cleanup + 测试 backfill + PR-22AN.1/2/3+5 三个子任务)**

### PR-22AN umbrella 进度(3/17 完成)

| 子任务 | 状态 | commit |
|---|---|---|
| AN.1 ApiTypes schema | ✅ | cbdedc3 |
| AN.2 ProviderSnapshot interface | ✅ | 28820c1 |
| AN.3 AttemptPlan/RC Resolved/Executed 字段 | ✅(简化) | be16452 |
| AN.4 Planner 填 Resolved* | 🔧 待做 |
| AN.5 ResolveAPITypeSpec helper | ✅(合并 AN.3) | be16452 |
| AN.6 transport.go 3 处迁移 | 🔧 待做 |
| AN.7 sse_transport.go 2 处迁移 | 🔧 待做 |
| AN.8 executor.go 3 处迁移 | 🔧 待做 |
| AN.9 responder.go 2 处迁移 | 🔧 待做 |
| AN.10 UpstreamURL log 改 ResolvedBaseURL | 🔧 待做 |
| AN.11 catalog_loader 停烧 AuthType | 🔧 待做 |
| AN.12 provider_precheck per-binding | 🔧 待做 |
| AN.13 decoder_responses Native/Compatible | 🔧 待做 |
| AN.14 zhipuCodingChatDecoder | 🔧 待做 |
| AN.15 UsageEvent resolved_api_type | 🔧 待做 |
| AN.16 e2e 三场景测 | 🔧 待做 |
| AN.17 docs 定稿 | 🔧 待做 |

剩 14 个子任务,绝大多数是 callsite 迁移(transport / executor / responder 共 10 处 callsite 把 `adapters.Resolve*(plan.ProviderID)` 切到读 `plan.ResolvedApiType`)。可以并行 sub-agent 跑(每处独立)。但 AN.4 必须先做 — 它是数据源,Planner 不填 ResolvedApiType 字段就一直是空,后续迁移没意义。

### PR-22AN.1 设计 pivot(影响后续 AN 子任务)

设计 doc v3.2 里 `ApiTypeBinding struct` 含 `InboundPathPrefixes []string`,会让 admin 填 URL 前缀。本会话用户反馈两次:

1. "两个字段,后面一个包含前一个不行?" → wire schema 删掉 legacy `ApiType string`,只剩 `ApiTypes []string`
2. "admin 填的内容需要思考就是不合理" → 删 ApiTypeBinding struct,改成 `[]string`(只 api_type 名);path prefixes 移到 `providerprofile.Profile.InboundPathPrefixes`(代码 init 一次注册,admin 不碰)

**设计文档 v3.2 需要修订到 v4** 反映:
- §4.1 ApiTypeBinding struct 删,ApiTypes 改 []string
- §4.4.1 算法签名变 `ResolveApiType(apiPath, lookup)`,paths 从 lookup 注入
- §4.5 迁移清单里大多数 callsite 现在读 `plan.ResolvedApiType` 而不是 ResolvedBindingKey
- §4.7 precheck 改成 per-api-type-name 校验

**Cross-repo blocking**:publisher 写入侧必须同步从 `api_type` 改成 `api_types`,否则 gateway 不能装载任何 provider。本仓库 ship 后必须先暂停滚动升级,等 publisher 配套 PR ready 再一起 deploy。

## 并行 sub-agent + worktree 实验数据(2 个并行 + 主 agent 同时跑)

| | 工作量 | 耗时(wall-clock)| 结果 |
|---|---|---|---|
| Sub-agent A(audit #25 idempotency)| 12 tests / 434 行 | ~7.5 min | clean commit,无产线代码改动 |
| Sub-agent B(audit #28 SSE Responses)| 5 tests / 279 行 | ~7.7 min | clean commit,有一个 "file written to main repo path 而非 worktree" 的中途纠错 |
| 主 agent(audit #41 + #35 test gap)| 7 tests / 211 行 | ~5 min(并行段)| 2 commit |
| **总产出** | **24 tests / 924 行 / 4 commit** | **~8 min wall-clock** | **比纯串行省 ~30%** |

观察:
- worktree 隔离有效,merge 是 trivial cherry-pick(无 conflict)
- sub-agent 写文件到主 repo 而非 worktree 的 issue 真实存在 — agent 自己 catch 到了,但下次 prompt 里要强调"all writes MUST go to your worktree path"
- 选独立 package(/auth + /response + /configsync + /runtime 4 个互不相邻)是关键,任意 2 个共享文件就会卡 merge

## 关于"长任务并行化"(用户元问题答复)

用户问"是否先主 agent 分析依赖再 sub-agent 并行 + 多 worktree"。结论:

**适合并行:**
- 任务**独立**(改不同 file/package,不共享 helper)
- 黑盒可验证(每个 agent 自己跑测试)
- 主 agent 上下文容易爆

**不适合并行(本会话刚好是):**
- 任务有**隐性共享**(PR-22AU 删 accountModel → 30+ file 联动;PR-22AV 删 ModelRPMGate → combined_gate / matchesProviderScopedPolicy / 4 测试文件联动)
- audit-driven 串行决策树 — 每个 PR 完成后才看清楚下个 PR 的真实范围
- 单 PR ≤ 200 行,sub-agent spin-up 反而拖效率

**下次会话推荐策略:**
- 启动用 5 分钟分组(独立组 → 4-5 个 sub-agent 并行;有共享组 → 主 agent 串行)
- PR-22AN 17 个子任务里:AN.1-AN.5 基础设施串行;AN.6-AN.10(transport / sse_transport / executor / responder / log 五处迁移)可以并行
- 60+ test gap 里挑独立的(比如剩下的 #6/#22/#23/#24/#25/#28 各自独立),用 worktree + sub-agent 并行

## 2. 主要架构决策落定(本会话用户拍板)

| 决策 | 拍板理由 | 影响 |
|---|---|---|
| **删 model 维度 RPM/TPM** | 主流厂商都是 (account, model) 维度,网关侧 upstream_key + provider 已覆盖。"logical model 跨 provider 聚合 RPM" 无产品语义。SKU 级封顶走 token budget(累计配额),不走 rate limit | scope=model 的 rate_limit policy 在 gateway 静默 drop;budget policy 保留 |
| **account 维度全废** | 早被遗弃,scope key 残留只放大 blast radius | accountModel CB 层删;provider_account CC/RPM/TPM 全删;ErrClassRateLimitAccount/AuthAccountDisabled 折叠到 AuthInvalidKey/RateLimitProvider |
| **per-key 公平份额** | 主流厂商 RPM/TPM 是 per-key 的天然语义。本会话引入 cap = max(min, ceil(total/N)) | yaml 加 provider_cc.min_per_key 默认 1 |
| **自主推进模式** | 用户明确"后面别找我授权,我都同意"(2026-05-19 晚) | memory [[authorization-boundary]] 已更新:仅 4 类硬红线(未版本控制删除/高敏感/删库/远端 main force-push)需停;其他全自动 |

## 3. 待办按优先级(本会话已录入 12 个 task,内存可查)

### Pending(未做)

| Task ID | 内容 | 估计工作量 |
|---|---|---|
| #9 | **PR-22AN** 单 provider 多协议路由(Zhipu Coding + Anthropic-compat) | ~12d,17 个子任务,设计 v3.2 落在 docs/2026-05-19-multi-protocol-single-provider-design.md。9 个决策点已在 §9 列 |
| #10 | **Content Audit Event** 链路 — 客户端请求+上游请求/响应+客户端响应全量审计 | 4 phase,跨 model/ingress/upstream/response/dispatch/observe/outbox 7 包,大型;design doc:docs/2026-05-19-content-audit-event-design.md |
| #11 | **Test Audit Findings** 60+ 测试缺口待审 | docs/2026-05-19-test-audit-findings.md(2554 行)。本会话 #10 audit findings 部分被 PR-22AH 带掉。剩 #1 E2E wiring/#2 /v1/responses native/#5 disclosure/#6 fast path/#7 affinity flag/#8 partial-stream/#11 RedisResponseStore/#12 affinity 语义 等 |

### Completed(本会话)

#2 PR-22AU+AW+AY,#3 flaky 修,#4 PR-22AV,#5 PR-22AH,#6 观测补强,#7 PR-22AX(defer 到 #9),#8 测试 backfill,#12 PR-22Y,#13 PR-22V

### 从 P1 列表派生但未开 task 的项

- **PR-22AG**(#136):GLM Coding paas v4 — 包含在 PR-22AN umbrella
- **PR-22AL**(#140):Zhipu Anthropic-compat inbound + Gemini EmbedContent 别名 — 包含在 PR-22AN
- **PR-22R 系列**(#105/#112/#116):协议适配体系强校验 + 收口 + AdapterRegistry 收口 — 大型,需独立 plan
- **PR-22T**(#118):熔断降级决策语义收口 — 大型,本会话 PR-22AH/Y 修了部分外周
- **PR-22W**(#126):structured output / json_schema 跨协议 — 中型
- **task #16 T54** 跨仓库(gateway 端 Phase 1 done,Phase 2 在 control-server)
- **PR-19/PR-20** Rerank — task #78/#79,需检查现状
- **PR-22**(#81)Batch async 端点
- **PR-22S** 错误码体系(#106/#107/#109,P2)
- **PR-22U** stream mid-abort quota 回滚(#123)

## 4. 项目原则 / Memory 状态

[[authorization-boundary]] **已更新 2026-05-19 晚** — 自主推进会话用户给了 blanket 授权,4 类硬红线外不停。

其余原则(memory 中)不变:
- account 维度遗弃 [[account-abandoned]]
- 写 Redis 必须带 TTL [[redis-ttl-required]]
- 不打断流 [[dont-interrupt-flow]]
- TDD 严格先后 [[tdd-strict-order]](自主模式下可弱化为先写最小 endpoint test 验证)
- 完整列表 MEMORY.md

## 5. 工作区未跟踪的 docs(没 commit,clear 后注意)

```
docs/2026-05-19-content-audit-event-design.md       (PR-22AN 邻 doc,任务 #10)
docs/2026-05-19-multi-protocol-single-provider-design.md  (PR-22AN v3.2 设计,任务 #9)
docs/2026-05-19-test-audit-findings.md              (60+ 测试缺口,任务 #11)
test/                                                (Python 测试脚本)
```

## 6. 下次会话入口建议

```
1. 读这个 handoff doc + 检查 task list 状态
2. git log --oneline -10 确认 HEAD=5260ff0
3. 跑 make test 确认全仓 ok
4. 选下一项:推荐顺序
   - PR-22AN.1 ApiTypes schema(0.5d,启动 PR-22AN 第一步,无依赖)
   - PR-22R parent task plan(需先和用户走 review)
   - PR-22W structured output 跨协议(中型,可独立)
   - Content Audit Phase 1(client_request/client_response,可独立 ship)
5. 跨仓库待跟:control-server T54 Phase 2、publisher 端 provider_account 维度发布退役
```

## 7. 本会话已删除/无效的 task

无新增。task #7 PR-22AX(providerEndpt scope)在调研后 defer 到 task #9(PR-22AN),因为依赖 ProviderSnapshot/Resolved* 基础设施。

---

**HEAD = `bde5fff` @ origin/main**,**clean working tree(除 4 个 untracked doc + test/)**。

## 后续 audit findings 已处理列表(本会话内)

| Finding | Status |
|---|---|
| #15 empty-body upstream error anonymization | ✅ 7 anti-leak 测试(commit 5b66f5a)|
| #16 cross-provider fallback kill-switch behavior | ✅ 2 planner 行为测试(commit 3ba380b)|
| #17 IP blocklist pre-auth deny | ✅ 7 测试取代 t.Skip(commit 80e5602)|
| #19 tenant limiter no-op shells | ✅ 全删(commit 1ae1776)|
| #20 ResponsesAffinity runtime wiring assertion | ✅ 2 测试(commit 2876f6a)|
| #21 dead 单 gate | ✅ 删 struct + tests(commit cfc2e2d)|
| #25 IdempotencyChecker fail-open + runtime knob | ✅ 12 测试(**sub-agent commit f59a15a**)|
| #28 SSETransformWriter Responses-formatter 分支 | ✅ 5 测试(**sub-agent commit bde5fff**)|
| #29 SSEConverter multi-event 批量解析 | ✅ 4 测试(commit 10cb4ec)|
| #35 ConfigSubscriber provider_update/delete | ✅ 2 测试(test gap 部分,commit a1a7ac2);production bug 部分(wire_runtime.go 缺 precheckProviderBundles)未做 |
| #41 ReloadProviders / ReloadPlatform | ✅ 5 测试(commit 60e5809)|

未处理(留下次):#1 E2E wiring / #2 Responses native mode / #3 compat matrix / #4 CB E2E / #5 fallback disclosure / #6 fast path behavior / #7 affinity flag e2e / #8 partial-stream / #11 RedisResponseStore / #12 affinity 语义 / #18 upstream-key RPM(因 #21 删除 standalone gate 而部分作废)/ #22 / #23 / #24 / #25 / #26 / #27 / #28 / #30~#60+。下次会话可以从 #6 / #22 / #25 入手(都是 medium 范围、独立)。
