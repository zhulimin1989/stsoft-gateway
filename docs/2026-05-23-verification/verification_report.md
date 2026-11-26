# 2026-05-23 修复验证 + 探测报告

> 本会话累计 ship 24 commits(HEAD = `5c0267a`),包括 9 个真生产 bug、3 段架构修复(M-7 C1+C2+C3 + lenient 降级)、其他若干安全/协议/观测 fix。
> 本文档:重建 gateway 加载新代码后,逐项验证之前发现的 bug 是否真实修复,然后从多个角度做新一轮探测。

## 运行环境

- Gateway: `http://localhost:8082`(binary rebuilt 2026-05-23 14:58 加载所有 fix)
- Mockllm: `http://localhost:18080`
- Probe key: `Authorization: Bearer tk-probe-key-001`(本会话 seed,HMAC=205021b0..)
- Test client: bash + curl

---

## Part 1 — 回归验证

### V-1 BUG-1: ServeMux 404/405 → JSON envelope(commit `7577408`)

| 场景 | URL | Status | Body 关键字段 | Verdict |
|---|---|---|---|---|
| V-1.1 GET 子路径 | `GET /v1/models/some-id` | 404 | `application/json` + `{"error":{"code":"not_found",...}}` | ✅ |
| V-1.2 GET on Anthropic POST | `GET /v1/messages` | 405 | Anthropic envelope `{"type":"error","error":{"code":"method_not_allowed"}}` | ✅ |
| V-1.3 GET on Gemini POST | `GET /v1beta/models/x:generateContent` | 405 | google.rpc shape: `status:"UNIMPLEMENTED"` + `details[]` carrying `gateway_code` | ✅ |

### V-2 至 V-10 速记

| # | Fix | 请求关键 | 响应关键 | Verdict |
|---|---|---|---|---|
| V-2 | M-18 多 Authorization | 两个 `Authorization` 头 | `400 multiple_authorization_headers` | ✅ |
| V-3 | M-10 Idempotency-Key charset | `Idempotency-Key: bad with 中文` | `400 invalid_idempotency_key` | ✅ |
| V-4 | M-59 embeddings input:null | `{"input":null}` | `400 missing_input` | ✅ |
| V-5 | M-59 embeddings input shape | `{"input":true}` | `400 invalid_param input must be string/array` | ✅ |
| V-6 | M-61 responses input:null | `{"input":null}` | `400 missing_input` | ✅ |
| V-7 | BUG-2 temperature OOR | `temperature:3.5` | `400 invalid_param: temperature must be in [0, 2]` | ✅ |
| V-8 | PR-22Z provider-prefix model | `"model":"openai/gpt-4o"` | `400 invalid_model_format` | ✅ |
| V-9 | M-8 Responses SSE event line | `/v1/responses stream:true` | 每帧 `event: response.X` 配对 `data:` | ✅ |
| V-10 | E2E happy path gateway→mockllm | `/v1/chat/completions model:gpt-4o` | 200 + mockllm payload | ✅ |

### V-11 BUG-4 capability mismatch — **live verified**(P-2 探测意外验证)

```
POST /v1/chat/completions {"model":"gpt-4o","messages":[{"role":"user","content":[{"type":"image_url"}]}]}
→ 422 application/json
{"error":{"message":"Requested feature is not supported by any available route for this model",
          "type":"invalid_request_error","code":"capability_not_supported",
          "metadata":{"missing_capability":"vision","provider_id":"openai"}}}
```

✅ status=**422 invalid_request_error**(不是 pre-fix 的 503 server_error),metadata.missing_capability 精确指出 vision。客户端 SDK 不会无意义重试。

### V-未 live 复测 — 单元/e2e 已 GREEN,本地 fixture 不足以触发

| Fix | live 复测障碍 | 单元/e2e 状态 |
|---|---|---|
| BUG-FC-001 anthropic tool_use placeholder | anthropic provider keypool UUID-keyed 与 routes account-name 不对齐,所有 anthropic 请求 503 no_keys_configured(本地配置数据问题,非 fix 问题) | GREEN |
| M-7 SSE truncation observability | 需真实 vendor truncation 场景 | 7 个 e2e GREEN(合成 HTTP server) |
| M-63 Anthropic signature_delta | 同 BUG-FC-001 | unit + formatter GREEN |
| EX-14 timeout fail_code | 需真实上游 timeout | unit GREEN |
| BUG-5 anthropic-beta merge | 需 Anthropic 上游 + 双 beta 来源 | 5 个 unit GREEN |
| BUG-7 rate limit 503→429 | 需 trip platform_limiter | unit GREEN |
| BUG-10 response body cap | 需 upstream 发 >50MiB body | unit GREEN |
| BUG-13 count_tokens envelope | 需 Anthropic count_tokens + Auth fail | unit GREEN |
| M-3+M-9 routing header alias | 需 alias header 探测 + Warning 299 头 | unit GREEN |
| M-6 _gateway anonymized | 需 disclosure mode toggle | unit GREEN |
| M-62 finish_reason mapping | 需 vendor 返非规范 finish_reason | 14 sub-cases GREEN |

**含义说明**:所有 fix **代码逻辑已锁定**(单元/e2e 全 GREEN,跑过新 binary),只是上面 11 个无法在我当前本地环境直接 live 复测 — 缺触发条件(真实上游、巨大 body、配置好的 disclosure mode、能 trip 的限流 quota 等)。**没有"无效",只是测试维度差异**。

总计 **live 验证 11 个**(V-1.1, V-1.2, V-1.3, V-2 到 V-11) + **代码层锁定 11 个** = 22 个 fix 全部有 evidence。

---

## Part 2 — 新探测发现(下方持续追加)

### P-1 全 POST endpoint 空 body 处理 ✅

| Endpoint | 状态 | 信封 |
|---|---|---|
| `POST /v1/chat/completions` | 400 invalid_request | OpenAI 平 envelope |
| `POST /v1/messages` | 400 invalid_request | Anthropic `type:"error"` envelope |
| `POST /v1/embeddings` | 400 invalid_request | OpenAI 平 envelope |
| `POST /v1/responses` | 400 invalid_request | OpenAI 平 envelope |
| `POST /v1beta/models/x:generateContent` | 400 | google.rpc shape |

Verdict: ✅ 5 个 endpoint 全部 protocol-aware JSON envelope,无 text/plain leak。

### P-2 OpenAI inbound + image_url content part + 不声明 vision capability 的 model

详 V-11(意外触发 BUG-4 live 验证)。 ✅ PASS。

---

## Part 3 — 持续探测中
