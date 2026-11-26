# Gateway Probing — Executive Summary

> **Session 时间**:2026-05-22 ~ 2026-05-23(continuous)
> **Probes 总数**:100(probe-001 ~ probe-100)
> **Bug 总数(原)**:15
> **Bug 总数(2026-05-23 第三方 code review 订正后)**:**10 真实 + 5 已修/误判**
> **Medium Findings**:53
> **Setup-bug**:5(dev infra)
> **Setup-gap**:5(catalog / mockllm)
> **Positive Verifications**:8 个 0-major-finding feature
> **完整 probe 记录**:`docs/2026-05-22-gateway-probe-report.md`(~6900+ 行)
> **场景状态矩阵**:`docs/2026-05-22-gateway-probe-state.md`(58 行 100% 覆盖)

---

## 🔄 第三方 Code Review 订正(2026-05-23,基于 main 工作区静态核对)

第三方 review 对 100 个 probe 结论做了 main 分支静态代码核对,**5 个 bug 已被订正/降级**,**5 个 bug 确认仍存在**。下表更新所有 bug 严重度。

### ✅ 已修复(probe-time 与代码现状不一致 → 报告过期)

| ID | 原 verdict | Review 核对(main 当前代码) | 真实状态 |
|---|---|---|---|
| **BUG-6** | High P1 "Responses stateful 字段未 strip" | `internal/convert/openai.go:49,55` 已 strip `previous_response_id`/`store`/`truncation` | ✅ **已修** — 仅需加 fast-path eligibility regression test |
| **BUG-8** | M-H "跨协议 token 翻译丢失" | OpenAI parser 写 StandardUsage(`upstream/protocol/chat/openai.go:126`)+ Anthropic formatter 正确 Normalize 转 `input_tokens/output_tokens`(`response/formatter_anthropic.go:143,150`) | ✅ **已修** — probe-055 看到的 0 tokens 是 mockllm 返回的状态而非 gateway 转换 bug。需补 cross-protocol regression test |
| **BUG-9** | Low-M "log status:405 vs 客户端 400" | Zhipu adapter 已用 `/api/paas/v4/chat/completions`(`zhipu.go:111`),probe-060 看到的 `/v1/chat/completions` 是 dev provider config 错配(setup-bug-005 同根) | ✅ **adapter 已修** — 真实问题是 provider config 校验缺失,setup-bug-005 仍需修 |
| **BUG-14** | M-H P1 "AuthHealth 从未生效" | `dispatch/executor.go:725,730` 在每次 upstream attempt 后调 `RecordFailure`,CB 不阻止 AuthHealth 记录 | ✅ **已修** — probe-086 分析有误,需补 401 burst → AuthHealth degraded marker 写入 regression test |
| **BUG-15** | CRITICAL P0 "pprof 公开" | `/metrics` 和 `/debug/pprof/*` 已包 `LoopbackOnly`(`wire_server.go:44,55`)| ⚠️ **大幅缓解** — 残留边界:`/debug/pprof`(无 trailing slash)仍可能被 ServeMux 301 redirect,需显式注册 exact path。另 `main.go:200` 注释 drift 需更新 |

### ❌ 仍存在(第三方静态核对 confirmed real)— 高优先级

| ID | Review 核对结果 |
|---|---|
| **BUG-1** | `server.go:239/255/263` 只注册 exact method/path,无 mux 兜底。ServeMux 自带 404/405 不走 `WriteProtocolErrorForPath`(`response/protocol_error.go:105` 已有写好的方法)。**修复路径明确:加协议感知 fallback handler,~1-2h** |
| **BUG-2 / BUG-10** | `decoder.go:42-50` 只校验 model/messages,无 numeric range 校验。Anthropic `decoder_anthropic.go:58` 把 `max_tokens<=0` 全归 missing 不分 invalid。response 侧也无 LimitReader/cap。**需统一 `ValidateStandardRequest`** |
| **BUG-7** | `platform_limiter.go:67/72/91` 全返 `ErrLocalRateLimited`(503),`errors.go:281/293` 已有正确 429 `ErrRPMExceeded`/`ErrConcurrencyExceeded`,**修复仅 3 行**。还要同步 provider gate 的 per-key RPM/TPM/CC(probe-100 BUG-7 scope 扩大)|
| **M-18** | `key_validator.go:89` 只用 `Header.Get` 取一个 Authorization。**应改 `Header.Values` 多个值 → 400 `multiple_authorization_headers`** |
| **M-10** | `idempotency_checker.go:172` 只判空,直接拼 Redis key。**需长度 1-128 + ASCII/UUID/token-safe 字符集 + Redis key escaping/hash** |

### ⚠️ Partial 真实 / 需重新分类

| ID | Review 订正 |
|---|---|
| **BUG-5** | Anthropic beta 支持是**配置注入**(`plan` 时 adapter 注入)**不是 client header 透传**。当前不兼容 Anthropic SDK 的 prompt-caching header 用法 — 仍需修但 scope 缩小 |
| **BUG-4 / M-5** | Capability 推断**硬编码子集**与请求参数识别不是同一套模型,产生两种不一致(能力缺失 503 vs 能力未声明却透传)。**需统一 capability requirements 机制** |
| **BUG-13** | ✅ **已 confirm 修**:`InferResponseContractFromPath`(`protocol_error.go:94`)用 `HasPrefix("/v1/messages/")` 涵盖 `/count_tokens`,unit test `TestInferResponseContractFromPath` + `TestWriteProtocolError_CountTokens_UsesAnthropicEnvelope` 已锁住;live curl 验证 decoder error(missing model)返 Anthropic envelope(`type:"error"` 顶层 + `request_id` 顶层)。probe-084 看到的 OpenAI envelope 是 stale gateway binary。**仅 405/404 path 仍走 BUG-1 family text/plain 兜底**(由 BUG-1 修复覆盖)|
| **M-3 / M-9** | **probe 测试 header 名错** — 当前代码用 `X-Route-Provider-Order` / `X-Route-Strategy`,probe 测的 `X-Provider` / `X-Gateway-Routing-Strategy` 是 SDK compat doc 老版本。**修复方向:加 alias 或更新 probe 文档,不是代码 bug** |
| **M-8** | `formatter_responses.go:199/209` 只输出 `data:` 不输出 `event:` 行 — 严格 SDK 兼容仍需补 |
| **M-45** | Gemini decoder 只检查 `/v1beta/models/` 前缀,`:method` suffix 几乎不校验 — confirm 仍真 |

### 📌 配置/契约类(reviewer 新角度)

- **setup-bug-001** 仍存在但 reviewer 给出更精确处方:env 变量名 drift(`GATEWAY_HMAC_SECRET` / `HMAC_SECRET` / `KMS_HMAC_SECRET`)— 统一 + 弃用 + 迁移 warn
- **setup-bug-002**:看 publisher 是否还发 `policy_type=quota`。gateway 已退休 quota(`policy.go:10`),如果 publisher 还发就 contract 拒
- **M-16 / M-46** 不是单点 bug 而是**架构选择**:`platform_rpm` 当前 per-pod 但配置名暗示 cluster-wide → 应改名 `platform_node_rpm` 或加 Redis-backed cluster limiter

### 📊 订正后 bug count

| 类别 | 数量 |
|---|---|
| **真实 P0/P1**(立即修)| BUG-1 / BUG-2 / BUG-7 / BUG-10 + M-18 / M-10 = **6** |
| **真实 P2**(可计划)| BUG-4 / BUG-5(scope 缩小) / BUG-11 / BUG-12 / BUG-13 / M-8 / M-45 + 其他 medium-finding = **若干** |
| **已修 / 误判**(代码核对后撤销)| BUG-6 / BUG-8 / BUG-9 / BUG-14 / BUG-15 大部分 = **5** |
| **header 名错误**(probe 测试 schema 与代码漂移)| M-3 / M-9 → 不是 bug |
| **配置/契约**(setup) | setup-bug-001 等 = **若干** |

---

## 🔴 CRITICAL / HIGH Bugs(production blocker,P0/P1)

| ID | 严重度 | 范围 | 描述 | Probe | 修复工时 |
|---|---|---|---|---|---|
| **BUG-15** | **CRITICAL P0** | Security | `/debug/pprof/*` 在主 port 完全公开无 auth,heap dump 暴露 in-memory secrets,goroutine stack 暴露源码,profile=600s 是 DoS vector。同根 M-31 / M-48(admin port 未起) | probe-088/089 | ~3-4h |
| **BUG-10** | **HIGH P0** | DoS 放大 | `n=999999` 触发 ~104 MB 响应(放大 1,082,000×),37 秒延迟。数值参数完全无校验 + fast_path 无 response size 上限 | probe-064 | ~3h |
| **BUG-5** | **High P1** | Anthropic prompt caching | fast_path 丢弃 `anthropic-beta` header,客户端 prompt-caching 功能完全不可用 | probe-040 | ~1h |
| **BUG-6** | **High P1** | OpenAI Responses Compatible | `previous_response_id`/`store`/`truncation` 字段不 strip,Compatible 模式下直接发到 Chat Completions upstream → upstream 拒 | probe-044 | ~30min |
| **BUG-14** | M-H P1 | Reliability/Architecture | AuthHealth feature(PR-22BA)**实测从未生效** — CB 1 次 trip 就抢占,AuthHealth.RecordFailure 永远到不了 threshold 3。跨实例 degraded awareness 完全失效 | probe-086 | ~2-3h |

## 🟡 Medium Bugs(P2)

| ID | 范围 | 描述 | Probe |
|---|---|---|---|
| BUG-1 | 全 5 EP,4xx/5xx 兜底 | 405/404 用 `text/plain` 不是 JSON envelope,break OpenAI/Anthropic/Gemini SDK。修复 ~1-2h(已存在 protocol writer,只需接入 mux) | probe-009/010/061/068/076/082/083 |
| BUG-2 | 全 EP,数值参数 | `max_tokens=-1/0/超大` OpenAI/Responses 全 200 通过,Anthropic 部分校验但 message 错。三 EP 都不校验上界 | probe-012/062 |
| BUG-4 | EP-1 capability filter | 请求带未声明 capability(tools/json_mode/reasoning_effort)→ 503 `no_available_provider` 应是 400 `capability_not_supported`。配合 gap-5(catalog 数据残缺) | probe-024/025/030/071 |
| BUG-7 | 平台限速 | RPM/CC trip 返 503 `overloaded` 而非 429 `rpm_exceeded`/`concurrency_exceeded`,无 Retry-After header。`errors.go:281-298` 已存正确 429 errors,**修复仅需 3 行**改 platform_limiter | probe-048/051 |
| BUG-8 | 跨协议 token 翻译 | Anthropic in + OpenAI up 下 `usage.input_tokens=0`,token_source 退化到 estimator,**计费/quota 失效**。其他方向正常(转换链不对称) | probe-055 |
| BUG-9 | Observability | gateway log `response.write_back status:405` 但客户端实际收 HTTP 400 — log 与真实 status 不一致,SRE debug 困惑 | probe-060 |
| BUG-11 | Decoder error msg | typed field type mismatch(`metadata` 期望 map[string]string 但传 nested)返"Request body is not valid JSON",JSON 实际合法,误导客户端 | probe-067 |
| BUG-12 | Stream idempotency | stream replay 返 409 `idempotency_conflict` "Request is being processed",实际请求已完成。非流路径正确,流式路径行为不一致 | probe-073 |
| BUG-13 | Anthropic count_tokens | `/v1/messages/count_tokens` 返 OpenAI envelope 而非 Anthropic shape,Anthropic SDK 找不到 `type:"error"` 顶层字段解析失败 | probe-084 |
| BUG-3 | Setup 集合 | 8 个 dev 环境摩擦点(yaml secret / platform_limiter / contract / platform_rpm=10 等)— S1-S8 | probe-001~005 |

## 🔍 Medium Findings(51 个)— 高价值列表

### Security 相关

| ID | 描述 |
|---|---|
| M-18 | 多个 `Authorization` header 被接受(违反 RFC 9110)— request smuggling vector |
| M-31 | `/metrics` 完全公开无 auth — production 一旦 labels 含 tenant_id 即客户情报泄漏 |
| M-37 | Anthropic `/v1/messages` 透传 unknown 字段给 upstream(其他 EP 已 strip)— forward-compat 安全风险 |
| M-38 | `?key=` query auth scope 过宽(4 EP 全接受,实际只应 Gemini)— browser 日志泄漏 API key |
| M-40 | `x-api-key` / `x-goog-api-key` 同 M-38 同根 |
| M-30 | `/health` 返 `{"active_connections":1}` — info leak / timing attack 辅助 |
| M-48 | `admin_port:8083` 死配置,代码无 ListenAndServe — pprof/metrics 全 fall back 到主 port |
| M-46 | CB state 完全 in-memory per-pod,多 pod 部署不一致 |
| M-16 | platform RPM 用进程内 `LocalTokenBucketLimiter` — 多 pod 部署 RPM = N × config(意外放大) |
| M-29 | 完全无 CORS 支持 — browser 客户不可用 |

### Observability / 错误码语义

| ID | 描述 |
|---|---|
| M-2 | upstream timeout fail_code=`empty_error_body` 而非 `upstream_timeout`(catch-all 污染) |
| M-12 | EX-12 错误码 `upstream_unavailable` 应更精确 `plans_exhausted` |
| M-15 | platform_limiter reject 无 `reject_reason` 字段,RPM/CC/Redis 故障共用 `overloaded` |
| M-23 | 双斜杠 POST 返 301 redirect(Go ServeMux cleanPath)— API gateway 不应该 |
| M-24 | trailing slash / uppercase / URL-encoded 全 text/plain 404(BUG-1 family) |
| M-28 | 客户端 mid-flight 断开归 `upstream_error / empty_error_body`,污染 CB 健康 |
| M-42 | Client `X-Request-Id` 静默丢弃 — 分布式 tracing 体验差 |
| M-49 | UsageEvent 实际 33 字段超丰富,但 6 个 CLAUDE.md 列字段缺失(has_tool_calls / is_idempotent_replay 等)|
| M-50 | 正常完成 stream 也写 `disconnect_stage:"stream_mid"` — billing 误标 |
| M-51 | `token_source` 字段值不一致(`estimated_tokenizer` vs `estimated`)|
| M-52 | ErrorEvent v1 schema 简陋 — 缺 `labels.tenant_id / workspace_id` |
| M-53 | `ops_events / process_events` 长期 0 emit — CB / reload / health 事件全缺 |

### Spec / 兼容性

| ID | 描述 |
|---|---|
| M-3 | `X-Provider` header silently ignored |
| M-4 | `X-Gateway-Disclosure` 三种 mode 响应完全相同,无可观测差异 |
| M-5 | capability filter 是 partial 白名单(logprobs 透传,tools 硬拒) |
| M-6 | Responses `usage._gateway` debug 块无条件暴露(M-32 同) |
| M-7 | stream 断开无 `disconnect_stage=stream_mid` 观测事件(M-28 关联) |
| M-8 | Responses Compatible SSE 缺 `event:` line |
| M-9 | `X-Gateway-Routing-Strategy` header 未实现 |
| M-10 | Idempotency-Key 无长度/charset 校验,潜在 DoS |
| M-25 | 大小写敏感时 404 不告知"path case-sensitive" |
| M-26 | trailing slash 不容忍 |
| M-32 | gzip request body 返误导 "not valid JSON" |
| M-34 | `/v1/models?filter=` silently ignored,无 warn 日志 |
| M-35 | `anthropic-version` 缺失时 gateway 注入 default `2023-06-01`(undocumented) |
| M-36 | `role:system` 在 messages 数组被透传(Anthropic spec 禁止) |
| M-43 | model 字段不 trim whitespace |
| M-44 | whitespace-only model "   " 走 model_not_found 而非 missing_param |
| M-45 | Gemini `:method` suffix 完全不校验 |
| M-54 | SSE 末尾无 terminator(`[DONE]` / `message_stop`)— SDK 兼容性问题 |

### Performance / 资源

| ID | 描述 |
|---|---|
| M-11 | 平台级无 `platform_tpm` 配置项,只 per-key 强制 |
| M-13 | error envelope 内 `metadata.request_id` 重复 `error.request_id` |
| M-14 | 单 key/单 provider 时无 retry 同一 attempt |
| M-19 | Bearer parsing 宽容(双空格 / trailing)缺 non-canonical 日志 |
| M-20 | 200K messages 数组无 input-side limit,gateway 完整处理 1.5s |
| M-21 | Unicode content hygiene(NUL byte / RTL / 控制字符)完全透传 |
| M-22 | mockllm setup gap(已规避) |
| M-27 | `trusted_proxies` 未配 + 启动无 warn — production 部署易忘 |
| M-33 | 并发 same-key idempotency in-flight vs completed 行为不一致 |
| M-39 | content array 边界(空 / 非法 type / null)无校验 |
| M-41 | stream_options:null cosmetic |
| M-47 | CB 时间常量未文档化 |

## 🟢 ✅ 6 个 0-major-finding 正向验证

| Feature | 验证位置 |
|---|---|
| **1. Idempotency 串行 dedupe** | probe-068:同 key+同 body → 200+`X-Idempotent-Replayed:true`,同 key+不同 body → 409 collision |
| **2. Idempotency 并发 dedupe** | probe-075:10 并发同 key burst → 1 real + 9 cache hit,mockllm 只收 1 个 |
| **3. XFF / X-Real-IP 防御** | probe-069:4 个 spoof 尝试全忽略,`realip.go` textbook 正确 |
| **4. Bearer parsing 边界** | probe-063/080:嵌套 Bearer / quoted token / 多 token 全 reject |
| **5. Timing 侧信道** | probe-090:30 samples 无观察到 leak |
| **6. HMAC 比较设计层** | probe-091:T52 ratchet,HGET-by-hash 设计安全(无 byte-compare) |

## 🟠 Setup-bugs / Gaps(5+5)

| ID | 描述 |
|---|---|
| S1 / setup-bug-001 | yaml 字面 `hmac_secret` + start-all.ps1 export 误导 env var |
| S6 / setup-bug-003 | platform_limiter localhost 易自爆 |
| S7 / setup-bug-002 | schema_version=2 + policy_type=quota → contract 报 invalid |
| S8 / setup-bug-004 | 默认 `platform_rpm:10 / platform_cc:10` dev 立刻撞限 |
| **setup-bug-005** | **HIGH** — Zhipu provider `base_url` 指向**生产 https://open.bigmodel.cn**,dev probe 误打到生产 API(只因 path 不对没付出代价) |
| gap-1 | catalog 完全无 embedding model — OK-15/16/17 无法测 |
| gap-2 | mockllm 不实现 `/anthropic/v1/messages/count_tokens` |
| gap-3 | catalog 无 gemini provider — XPRO-2/4 无法测 |
| gap-4 | probe key 无 budget policy — EX-23 无法测 |
| gap-5 | **catalog 0 个 model 同时具备 chat + tools capability** — production agent 模式全 503 |

## 📈 修复优先级排序

### P0 production blocker(立即修)

1. **BUG-15 + M-48**(~3-4h):pprof/metrics 移到 admin port,实现 admin server bound 127.0.0.1
2. **BUG-10**(~3h):数值参数 validation + fast_path response size cap
3. **setup-bug-005**(~30min):Zhipu provider base_url 改 mockllm,加 dev guard

### P1(High priority)

1. **BUG-5**(~1h):fast_path 加 `anthropic-*` header 白名单透传
2. **BUG-6**(~30min):Responses Compatible 模式 strip stateful 字段
3. **BUG-14**(~2-3h):CB 删 `OnAuthFailure` 路径让 AuthHealth 工作
4. **gap-5**(跨仓 publisher fix):补全 catalog model capabilities

### P2(可计划)

1. **BUG-1**(~1-2h):mux 404/405 兜底接入现有 envelope writer
2. **BUG-7**(~3 行 + 测试):platform_limiter 改用 errors.go 已存在的 ErrRPMExceeded 等
3. **BUG-8**(~2-3h):跨协议 token 翻译 e2e 测试矩阵 + Anthropic-inbound 修复
4. **BUG-13**(~30min):envelope writer path prefix 匹配
5. **BUG-11**(~1-2h):decoder JSON err 分类 typed-mismatch
6. **M-37 + M-38 + M-40**(~50 行):auth 字段 path-aware
7. **M-29 CORS**(~1-2h):标准 CORS middleware
8. **M-53 ops_events emit**(~半天):补 CB/reload/auth_health 事件 emit

## 📊 数据观察

- **15 bugs 中 12 个集中在 5 个 module**:
  - 错误处理 / envelope:BUG-1 / 11 / 13
  - 数值参数 validation:BUG-2 / 10
  - Auth / capability:BUG-4 / 7 / 14
  - 跨协议转换:BUG-5 / 6 / 8 / 12
  - Security infra:BUG-15
- **96 probes 覆盖**:8 EPs / 23 EX / 23 OK / 7 XPRO / 5 HDR + 38 deep-dive variants
- **51 medium-findings**:其中 19 个 security 相关,10 个 observability,17 个 spec compliance,5 个 perf/resource

## 💡 优先 hardening 建议(production checklist)

1. **endpoint exposure pen-test** — production 上线前扫所有 path
2. **disable pprof on main port** 或强制 auth
3. **CORS policy** 显式配置 even if disabled
4. **rate-limit error envelope** 升级 429 + Retry-After
5. **数值参数 validation** 覆盖 max_tokens / n / temperature / top_p / penalties
6. **multi-pod 测试** — CB / RPM / AuthHealth 跨 pod 一致性 e2e 验证
7. **mockllm 补 OpenAI [DONE] + Anthropic message_stop terminator** + gateway 加 defensive inject
8. **CLAUDE.md 同步**:UsageEvent 33 字段 + RequestEvent / token_source 3 个合法值 + T52 ratchet 设计

---

## 📂 文件位置

- 完整 96 probe 记录:`docs/2026-05-22-gateway-probe-report.md`(~6500+ 行)
- 58 scenario 状态矩阵:`docs/2026-05-22-gateway-probe-state.md`
- **本 summary**:`docs/2026-05-22-gateway-probe-summary.md`(本文件)
- Memory:5 条新 feedback / project entries in `C:\Users\issuser\.claude\projects\D--github-tokenplatform-gateway\memory\`

## 📜 本 session 提交历史(probe-related)

```bash
git log --oneline | grep "probe-" | head -50
```

每个 probe 对应 1 个 commit,完整链路 traceable。
