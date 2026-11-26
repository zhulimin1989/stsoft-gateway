# Gateway Probing — 探测状态文件

> **用途**:Cron 每分钟唤醒一个 probe 时,先读本文找未覆盖的 scenario,probe 它,把发现写进 `2026-05-22-gateway-probe-report.md`,然后**更新本文标记该 scenario 为 done**。
>
> **设置**(2026-05-22 18:00 开始):
> - Gateway: PID 848, :8082, HMAC 真 secret = `your-hmac-secret-change-me` (yaml 字面值,**非** env var `GATEWAY_HMAC_SECRET`)
> - Mockllm: :18080, 路径前缀 `/openai/v1/chat/completions` 等
> - Probe key:`tk-probe-key-001` (alias=probe001-minimal, key_id=probe-key-id-001, **policies/bindings 全空**,enforce_model_whitelist=false)
> - Provider openai (id `d497baea-...`) base_url 已切到 `http://127.0.0.1:18080/openai`
> - Mockllm 已 seed 默认 scenarios:`openai:gpt-4o:chat`, `openai:gpt-4o:stream`, `openai:gpt-4.1:chat`

## Setup 摩擦 — 记一下供改进(已经是 bug 候选)

| # | 摩擦点 | 文件 / 行 | 改进建议 |
| --- | --- | --- | --- |
| S1 | yaml `auth.hmac_secret` 用字面值 `"your-hmac-secret-change-me"`,**不读 env**;但 `start-all.ps1` 又 export `GATEWAY_HMAC_SECRET=dev-gw-hmac-secret`,误导性极强 | `config/gateway.local.yaml:150`, `scripts/local/start-all.ps1:46` | yaml 用 `${HMAC_SECRET:-your-default}` 插值 + 文档统一 env var 名 |
| S2 | 现有 3 个 keymeta(test001 / test003 / smoke-test...)的 raw key 全不可知 — secret 改过但 keymeta 未重 seed | `internal/configsync/seed*` | 在 `scripts/seed_redis.sh` 里输出 raw_key 给 stdout |
| S3 | 注入 keymeta 后 gateway LRU 负缓存 5s,中间任意一次失败请求都会 cache 5s 拒绝;首次 inject 必须**等 5s** 或 trigger reload | `auth/keymeta_store_redis.go:63` (defaultKeyMetaNegativeTTL) | 期间应该有 admindebug API 强制 InvalidateAll |
| S4 | `seedDefaults` 只 seed `gpt-4o`,但 catalog 默认 routes 用 `gpt-4.1` / `claude-opus-4-7` etc.;mockllm 跟现实脱节 | `cmd/mockllm/main.go:74-93` | seedDefaults 同步 catalog 主流 model 列表 |
| S5 | Provider base_url 不自动 append `/openai` 前缀,需要手工补 | `internal/configsync/types.go ProviderInfo.base_url` 语义 | 文档说明 base_url 必须包含完整 path 前缀 |
| S6 | Platform_limiter 用 IP RPM 默认值,localhost 调试时会被自家 trip;`pre_auth_ip_rpm: 1000` 在 yaml 里有但 platform_limiter 走另一个 limit | `internal/auth/platform_limiter.go` | yaml dev 模板加 `disable_platform_limiter_in_dev: true` |
| S7 | KeyMeta contract validation 在 schema_version=2 上对 policy_type=quota 报"invalid"(test001 keymeta 自身) | `internal/auth/policy_contract.go:14-21` + `internal/model/policy.go` | 跨仓:control-server 写的 policy 跟 gateway validate 期望不一致 |
| S8 | **Redis seed 默认 `platform_rpm: 10 / platform_cc: 10`**,localhost dev 3-5 个 probe 就 trip 全平台 503;dev 必须改成 10000/1000 才能 probing | `scripts/seed_redis.sh` + control-server publisher 写 platform config | dev 模板默认值应该 ≥ 1000 RPM,seed_redis.sh 提供 `DEV_PLATFORM_RPM=10000` env override |

## Endpoint 覆盖矩阵(每 cron tick 选一个未做的)

> **Status 列说明**:`☐ pending` / `🔄 in-probe` / `✅ pass` / `❌ bug-found` / `⚠️ blocked`

### 6 个对外 endpoint

| ID | Endpoint | 协议 | Status |
| --- | --- | --- | --- |
| EP-1 | `POST /v1/chat/completions` | OpenAI | ☐ |
| EP-2 | `POST /v1/messages` | Anthropic | ☐ |
| EP-3 | `POST /v1beta/models/{model}:generateContent` | Gemini | ☐ |
| EP-4 | `POST /v1beta/models/{model}:streamGenerateContent` | Gemini SSE | ☐ |
| EP-5 | `POST /v1/embeddings` | OpenAI | ☐ |
| EP-6 | `GET /v1/models` | OpenAI | ☐ |
| EP-7 | `POST /v1/responses` | OpenAI Responses | ☐ |
| EP-8 | `POST /v1/messages/count_tokens` | Anthropic | ☐ |

### 异常场景矩阵(每 endpoint 都要测)

| ID | 异常场景 | 期望 status | 覆盖目标 |
| --- | --- | --- | --- |
| EX-1 | 无 Authorization header | **401 missing_api_key** | 全部 endpoint | ✅ (probe-002 after platform_limiter unblock) |
| EX-2 | Authorization 非 Bearer | 401 | 全部 | ✅ (probe-003,与 EX-1 共用 `missing_api_key` code,粒度可改进) |
| EX-3 | 无效 raw key(不在 keymeta) | 401 | 全部 | ✅ (probe-004 401 invalid_api_key) |
| EX-4 | 已 revoked key | 401 key_revoked | 全部 | ✅ (probe-014) |
| EX-5 | Body 非 JSON / 非法 | 400 | 全部 POST | ✅ (probe-005) |
| EX-6 | Body 超大(>10 MB MaxBodySize) | 413 | 全部 POST | ✅ (probe-013) |
| EX-7 | Content-Type 缺失 / 错误 | 400 / 415 | 全部 POST | ⚠️ (probe-006 lenient,无 415) |
| EX-8 | Model 字段 provider-prefixed (`openai/gpt-4o`) | 400 | EP-1/2/3/7 | ✅ (probe-007) |
| EX-9 | Model 不存在 | 404 / model_not_found | EP-1/2/3/5/7 | ✅ (probe-008) |
| EX-10 | RPM 突破上限 | 429 rpm_exceeded | EP-1(主入口) | ❌ (probe-048 BUG-7: 503 `overloaded` 而非 429 `rpm_exceeded`,无 Retry-After / X-RateLimit-* header,根因 `errors.go:317` 硬编码) |
| EX-11 | TPM 突破上限 | 429 tpm_exceeded | EP-1 | ⚠️ (probe-049 partial: probe key 无 TPM policy 无法 end-to-end 触发;代码静态验证 TPM checker 返 ErrTPMExceeded 正确 429。M-11 platform_tpm 不存在,架构选择待 review) |
| EX-12 | Provider 全部不可用 | upstream-error / plans_exhausted | EP-1 | ✅ (probe-050 502 upstream_unavailable;M-12 应改 plans_exhausted/M-13 metadata.request_id 重复/M-14 单 key 无 retry) |
| EX-13 | 上游 5xx | fallback / 502 | EP-1 | ✅ (probe-020 502 upstream_unavailable + fallback_reason=upstream_5xx) |
| EX-14 | 上游 timeout | timeout | EP-1 | ⚠️ (probe-021 504 OK but fail_code=empty_error_body 应该是 upstream_timeout) |
| EX-15 | 上游 stream 中途断开 | disconnect_stage=stream_mid | EP-1 | ⚠️ (probe-039 M-7: gateway 把 truncated 流当 upstream.success 收尾,无 disconnect_stage 日志) |
| EX-16 | Idempotency-Key 重复 | replay 标识 | EP-1/2 | ✅ (probe-022 X-Idempotent-Replayed:true) |
| EX-17 | HTTP 方法错误(GET 到 POST endpoint) | 405 | 全部 | ❌ (probe-009 BUG-1: text/plain 不是 JSON envelope) |
| EX-18 | Endpoint 不存在 | 404 | path /v1/wrong | ❌ (probe-010 同 BUG-1) |
| EX-19 | messages 数组为空 / 字段缺 | 400 | EP-1/2 | ✅ (probe-011) |
| EX-20 | max_tokens 负数 / 0 / 超大 | 400 或 上游拒 | EP-1/2/7 | ❌ (probe-012 BUG-2: 不校验全 200) |
| EX-21 | stream:true 但 mockllm 没 stream scenario | 502 / fallback | EP-1/2/3 | ✅ (probe-023 mockllm 永远 default SSE 响应,gateway 透传 200 SSE) |
| EX-22 | Concurrency 突破 | 429 cc_exceeded | EP-1 | ⚠️ (probe-051 5 并发全 503 同 BUG-7;新 M-15 reject_reason 不可区分 RPM/CC/Redis 故障;M-16 platform_rpm 用进程内 token bucket 多 pod 部署 N 倍泄露) |
| EX-23 | Budget exceeded(key-level) | 429 budget_exceeded | EP-1 | ⚠️ (probe-052 blocked: probe key 无 budget policy,注入风险大;建议 setup 加预设 tk-probe-budget-001) |

### 正常场景矩阵(每 endpoint × 关键参数)

| ID | 正常场景 | 关键参数 | 覆盖目标 |
| --- | --- | --- | --- |
| OK-1 | 非流 chat happy path | temperature=0 / max_tokens=10 | EP-1 | ✅ (probe-015) |
| OK-2 | 流式 chat happy path | stream:true / stream_options.include_usage | EP-1 | ✅ (probe-016 SSE chunks + [DONE]) |
| OK-3 | tools / tool_choice | tools=[…] / tool_choice="auto" | EP-1 | ❌ (probe-024 BUG-4: 503 no_available_provider — gpt-4.1 capabilities 没声明 tools) |
| OK-4 | vision content parts | image_url / base64 image | EP-1 | ✅ (probe-029) |
| OK-5 | json mode | response_format=json_object | EP-1 | ❌ (probe-025 同 BUG-4: 503 no_available_provider) |
| OK-6 | reasoning_effort | reasoning_effort="medium" | EP-1 | ❌ (probe-030 同 BUG-4) |
| OK-7 | logprobs | logprobs / top_logprobs | EP-1 | ⚠️ (probe-031 M-5: capability filter 不一致 — logprobs 不在白名单,透传 200) |
| OK-8 | frequency/presence_penalty / seed | full param set | EP-1 | ✅ (probe-032) |
| OK-9 | metadata / tags | metadata={...} / tags=[...] | EP-1 | ✅ (probe-026) |
| OK-10 | Anthropic native | system / tools / streaming | EP-2 | ✅ (probe-017 native /v1/messages 200) |
| OK-11 | Anthropic anthropic-beta header | anthropic-beta:prompt-caching-2024-07-31 | EP-2 | ❌ (probe-040 BUG-5: fast_path 转发丢失 anthropic-beta header,prompt caching feature 不可用) |
| OK-12 | Anthropic cache_control | cache_control={"type":"ephemeral"} | EP-2 | ✅ (probe-041 cache_control body 字段 1:1 透传 OK;但需 BUG-5 修了才能真启用) |
| OK-13 | Gemini native | generationConfig / safetySettings | EP-3 | ✅ (probe-018 generateContent 200) |
| OK-14 | Gemini stream | streamGenerateContent | EP-4 | ✅ (probe-042 Gemini in → OpenAI up 跨协议链路 OK,SSE 帧 Gemini-shape;SSE 默认格式偏 Google ndjson 但可接受) |
| OK-15 | Embeddings 单 input | input:"text" | EP-5 | ⚠️ (probe-033 gap-1: catalog 无 embedding model,400 model_not_found) |
| OK-16 | Embeddings 数组 input | input:["a","b","c"] | EP-5 | ⚠️ (probe-034 同 gap-1) |
| OK-17 | Embeddings dimensions / encoding_format | dimensions=512 / encoding_format=float | EP-5 | ⚠️ (probe-035 同 gap-1) |
| OK-18 | Models list | (无 body) | EP-6 | ✅ (probe-019 18 models) |
| OK-19 | Count tokens | (Anthropic count_tokens body) | EP-8 | ⚠️ (probe-036 gap-2: mockllm 不实现 /anthropic/v1/messages/count_tokens,gateway 转发对但 mockllm 404) |
| OK-20 | OpenAI Responses 非流 | input:"text" / instructions | EP-7 | ✅ (probe-037 Compatible 模式 200 + Responses shape;M-6: usage._gateway debug 块无条件暴露) |
| OK-21 | OpenAI Responses stream | stream:true | EP-7 | ⚠️ (probe-043 M-8: Compatible SSE 缺 `event:` line,只有 `data:`,严格 SDK 可能 broken) |
| OK-22 | OpenAI Responses native binding (previous_response_id / store / truncation) | stateful 字段 | EP-7 | ❌ (probe-044 BUG-6: Compatible strict=false 时 stateful 字段未 strip,直接转给 Chat Completions 上游) |
| OK-23 | Idempotency-Key 首次 | Idempotency-Key:<uuid> | EP-1/2 | ✅ (probe-045 200 + 无 X-Idempotent-Replayed,二次同 UUID replay 正常) |

### 跨协议矩阵(关键)

| ID | 跨协议组合 | 覆盖目标 |
| --- | --- | --- |
| XPRO-1 | OpenAI inbound → Anthropic upstream | EP-1 X provider=anthropic | ✅ (probe-053 200,token 双协议都有,M-6 _gateway 复现) |
| XPRO-2 | OpenAI inbound → Gemini upstream | EP-1 X provider=gemini | ⚠️ (probe-054 blocked gap-3: catalog 无 gemini provider) |
| XPRO-3 | Anthropic inbound → OpenAI upstream | EP-2 X provider=openai | ❌ (probe-055 BUG-8: usage input_tokens/output_tokens=0,token_source 退化到 estimated_tokenizer,计费失效) |
| XPRO-4 | Anthropic inbound → Gemini upstream | EP-2 X provider=gemini | ⚠️ (probe-056 同 gap-3) |
| XPRO-5 | Gemini inbound → OpenAI upstream | EP-3 X provider=openai | ✅ (probe-018/042/057 全 200) |
| XPRO-6 | Gemini inbound → Anthropic upstream | EP-3 X provider=anthropic | ✅ (probe-058 200,usageMetadata 完整 5/3/8) |
| XPRO-7 | Responses inbound → OpenAI/Anthropic/Gemini | EP-7 各组合 | ✅ (probe-037 + probe-059 Compatible 模式 → Anthropic up 200) |

### Header / disclosure 矩阵

| ID | Header 场景 | 覆盖目标 |
| --- | --- | --- |
| HDR-1 | X-Provider hint | EP-1 | ⚠️ (probe-027 200 OK 但 log 显示 provider_hint:"" — header 似乎被 silently ignore) |
| HDR-2 | X-Gateway-Disclosure: anonymized/transparent/debug | 全部 | ⚠️ (probe-028 三 mode 都 200 但响应 header 完全相同,无可观察 disclosure 差异) |
| HDR-3 | X-Gateway-Responses-Mode (legacy retired) | EP-7 (期望 warn) | ✅ (probe-038 200 + gateway warn log "header is deprecated; configure provider.api_types instead" 已发出) |
| HDR-4 | X-Gateway-Routing-Strategy | EP-1 | ⚠️ (probe-046 M-9: header 完全未实现,silently 忽略,X-Routing-Strategy 永远 priority) |
| HDR-5 | Idempotency-Key 格式异常 | EP-1/2 | ⚠️ (probe-047 M-10: 特殊字符 / 300-char / 空 全 200 accept,无 length / charset 校验,有 DoS / cache 污染风险) |

---

## Cron 执行规则

每次 cron tick:
1. 读本文找第一个 `☐ pending` 的 scenario
2. 设计 1 个具体 probe 请求 — 准确的 method/URL/headers/body
3. 发起 probe(curl 或等价)
4. 抓 gateway log 的对应 request_id 完整片段
5. 追加到 `2026-05-22-gateway-probe-report.md`:
   - **§ probe-001 / probe-002 / ...** 顺序编号
   - 标题:`[EX-N / OK-N / XPRO-N] 场景名`
   - 表格:method / URL / headers / body / status / response body / mockllm 请求镜像(若涉及)
   - 是否疑似 bug(Y/N + 理由)
6. **修改本文,把该 scenario status 改为 `✅ pass` / `❌ bug-found` / `⚠️ blocked`**

未来 probe 不要重复跑已完成的 scenario。如果所有 ☐ 都做完了,从已 pass 的 scenario 里**深挖参数变体**继续。
