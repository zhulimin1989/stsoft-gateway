# UsageEvent Schema Refactor — Gateway 输出契约

**Date**: 2026-05-21
**Gateway commit**: `34ed943` (BUG-16 schema refactor)
**目的**: 给消费 gateway 事件的下游服务(billing / 分析 / 审计)作 schema 参考。

---

## 一句话

**Gateway 把 token 维度收口到 `UsageEvent`,vendor-specific 字段统一塞到 `token_extras: map[string]int64` 和 `vendor_extras: map[string]string` 两个 map,不再在 gateway 侧做 vendor 归一。`RequestEvent.usage` 不再带 token 字段(只留请求生命周期事实)。**

---

## 改动背景

### 之前的几个架构问题

1. **vendor 字段持续膨胀**:cache_hit / cache_write / cache_miss / audio_in / audio_out / reasoning 各自占 top-level 字段。每次 vendor 加新维度(Anthropic Claude 4 TTL 桶、OpenAI Predicted Outputs、Gemini modality)gateway 都得改 struct,schema breaking 不断。
2. **维度混淆**:RequestEvent 应该是请求生命周期事实(auth/route/disconnect),UsageEvent 应该是 token 使用事实(计数/计费维度)。但 RequestEvent.usage 之前**也带了一套 token 字段**,跟 UsageEvent 重复,口径容易漂移。
3. **gateway 归一负担**:Kimi `cached_tokens` 顶层 / Anthropic `cache_read_input_tokens` / OpenAI `prompt_tokens_details.cached_tokens` —— 同一概念多种 wire 形态。gateway 做归一容易遗漏(刚发现 Kimi 形态漏读)。

### 解决思路

1. **职责分离**:token 维度全部移到 `UsageEvent`,`RequestEvent.usage` 只留请求生命周期事实。
2. **不归一,原样透传**:vendor 报什么字段,gateway 按 vendor-raw key 放进 `token_extras` map。下游消费侧按 tariff 表自行决定怎么用。
3. **类型分离**:`token_extras: map[string]int64`(计数),`vendor_extras: map[string]string`(元数据)。
4. **canonical top-level 收紧**:只留所有 vendor 真正普适 + gateway 自己产生的字段。

---

## Gateway 字段位置变迁

下表对照 gateway emit 侧的字段位置变化。下游服务请对照各自代码,确认读取路径是否需要调整。

| 之前 gateway emit 在 | 现在 gateway emit 在 |
|---------------------|---------------------|
| `RequestEvent.usage.input_tokens` | `UsageEvent.prompt_tokens` |
| `RequestEvent.usage.output_tokens` | `UsageEvent.completion_tokens` |
| `RequestEvent.usage.total_tokens` | `UsageEvent.total_tokens` |
| `RequestEvent.usage.token_source` | `UsageEvent.token_source` |
| `RequestEvent.usage.estimated_total_tokens` | `UsageEvent.estimated_total_tokens` |
| `RequestEvent.usage.cache_hit_tokens` | `UsageEvent.token_extras["cache_hit_tokens"]` |
| `RequestEvent.usage.cache_write_tokens` | `UsageEvent.token_extras["cache_write_tokens"]` |
| `RequestEvent.usage.cache_miss_tokens` | `UsageEvent.token_extras["cache_miss_tokens"]` |
| `RequestEvent.usage.reasoning_tokens` | `UsageEvent.token_extras["reasoning_tokens"]` |
| `RequestEvent.usage.audio_input_tokens` | `UsageEvent.token_extras["audio_input_tokens"]` |
| `RequestEvent.usage.audio_output_tokens` | `UsageEvent.token_extras["audio_output_tokens"]` |
| `RequestEvent.usage.cache_write_ttl` | `UsageEvent.vendor_extras["cache_write_ttl"]` |
| `UsageEvent.{reasoning,cache_hit,cache_write,cache_miss,audio_input,audio_output}_tokens` (canonical) | `UsageEvent.token_extras["<same-key>"]`(map 化) |
| `UsageEvent.cache_write_ttl` (canonical) | `UsageEvent.vendor_extras["cache_write_ttl"]` |
| (之前不存在的字段) | `UsageEvent.token_extras["anthropic_ephemeral_5m_input_tokens"]` 等 vendor-specific(后续随 adapter 补充) |

**关联方式**:`UsageEvent.request_id == RequestEvent.request_id`,下游按 request_id join 两边。

---

## UsageEvent 字段定义

### Universal canonical(top-level,vendor 普适)

| 字段 | 类型 | 语义 |
|------|------|------|
| `prompt_tokens` | int | 总输入 token(包含 cache、audio、modality 等所有子集) |
| `completion_tokens` | int | 总输出 token(包含 reasoning、audio_out 等所有子集) |
| `total_tokens` | int | upstream-reported 总和(可能略不等于 prompt + completion,以 vendor 为准) |
| `token_source` | string | `"provider"`(vendor 真返)/ `"estimated"`(byte/4)/ `"estimated_tokenizer"`(tiktoken) |
| `estimated_total_tokens` | int | 准入时估算,stream 中断时 fallback 用 |

### Vendor-specific(map,gateway 不归一)

| 字段 | 类型 | 语义 |
|------|------|------|
| `token_extras` | `map[string]int64` | 所有 vendor-specific token 计数。**只在 value > 0 时出现**(omitempty)。空 map 不出现在 JSON。|
| `vendor_extras` | `map[string]string` | vendor-specific 字符串元数据(service_tier / system_fingerprint / cache_write_ttl 等)。空 string 不出现。空 map 不出现在 JSON。|

### 其它已有字段(不变)

`event_id` / `request_id` / `key_id` / `model` / `actual_model` / `resolved_model` / `upstream_model` / `provider` / `upstream_key_id` / `upstream_key_alias` / `resolved_api_type` / `inbound_protocol` / `api_path` / `call_type` / `routing_strategy` / `routing_reason` / `fallback_chain` / `status` / `status_code` / `finish_reason` / `exit_point` / `response_size_bytes` / `start_time` / `end_time` / `ttfb_ms` / `auth_us` / `dispatch_us` / `labels` / `metadata` / `tags` / `quota_settlement` / `policy_bindings` / `upstream_request_id` / `requester_ip` / `user_agent` / `is_stream` 等。

---

## `token_extras` Key 索引表(按 vendor)

下游服务按 `resolved_api_type` 决定查哪些 key。Gateway 不归一,所以同一概念在不同 vendor 下 key 名不同。

### 跨 vendor 通用(只要 vendor 报就会出现)

| Key | 来源 wire 字段 | 语义 | 计费角色提示 |
|-----|--------------|------|-------------|
| `cache_hit_tokens` | OpenAI `prompt_tokens_details.cached_tokens` / Anthropic `cache_read_input_tokens` / DeepSeek `prompt_cache_hit_tokens` / Kimi 顶层 `cached_tokens` / Gemini `cachedContentTokenCount` / Zhipu / Qwen | cache 命中数 | input × cache_read_ratio |
| `cache_write_tokens` | Anthropic `cache_creation_input_tokens` / Qwen 显式 cache | cache 写入总数 | input × cache_write_ratio(Anthropic 1.25×) |
| `cache_miss_tokens` | DeepSeek `prompt_cache_miss_tokens` | 显式 cache miss | input × full_price(或就是 fresh) |
| `reasoning_tokens` | OpenAI `completion_tokens_details.reasoning_tokens` / Gemini `thoughtsTokenCount` | thinking token | output 同价,但分析维度独立 |
| `audio_input_tokens` | OpenAI `prompt_tokens_details.audio_tokens` / Gemini modality=AUDIO | 输入音频 token | audio_in 单价 |
| `audio_output_tokens` | OpenAI `completion_tokens_details.audio_tokens` / Gemini | 输出音频 | audio_out 单价 |

### Anthropic 专有(Claude 4)

> 状态:Gateway 暂未抓取,P0 #86 跟进。补充后会自动出现在 token_extras 中。

| Key | 来源 wire 字段 | 语义 | 计费角色提示 |
|-----|--------------|------|-------------|
| `anthropic_ephemeral_5m_input_tokens` | `usage.cache_creation.ephemeral_5m_input_tokens` | 5min TTL 桶 cache write | 1.25× input 价 |
| `anthropic_ephemeral_1h_input_tokens` | `usage.cache_creation.ephemeral_1h_input_tokens` | 1h TTL 桶 cache write | 2× input 价 |
| `anthropic_web_search_requests` | `usage.server_tool_use.web_search_requests` | 内置 web 搜索次数 | $10/1000 次 |
| `anthropic_container_use_input_tokens` | `usage.container_use_input_tokens` | code execution input | 按 input 价计 |

### OpenAI 专有

> 状态:Gateway 暂未抓取,P0 #86 跟进。

| Key | 来源 wire 字段 | 语义 | 计费角色提示 |
|-----|--------------|------|-------------|
| `openai_accepted_prediction_tokens` | `completion_tokens_details.accepted_prediction_tokens` | Predicted Outputs 命中 | 计 input 价(已含在 prompt_tokens 内) |
| `openai_rejected_prediction_tokens` | `completion_tokens_details.rejected_prediction_tokens` | Predicted Outputs 浪费 | 仍按价收(漏算就是漏帐) |

### Gemini 专有

> 状态:Gateway 暂未抓取(thoughtsTokenCount 已抓),P0 #86 跟进。

| Key | 来源 wire 字段 | 语义 | 计费角色提示 |
|-----|--------------|------|-------------|
| `gemini_modality_text_tokens` | `promptTokensDetails[modality=TEXT].tokenCount` | 输入文本部分 | text 单价 |
| `gemini_modality_image_tokens` | `promptTokensDetails[modality=IMAGE].tokenCount` | 输入图片部分 | image 单价(高 2-5×) |
| `gemini_modality_video_tokens` | `promptTokensDetails[modality=VIDEO].tokenCount` | 输入视频部分 | video 单价 |
| `gemini_tool_use_prompt_token_count` | `usageMetadata.toolUsePromptTokenCount` | tool input | tool 单价 |

---

## `vendor_extras` Key 索引表

| Key | 来源 wire 字段 | 语义 | 用途提示 |
|-----|--------------|------|---------|
| `service_tier` | OpenAI `usage.service_tier` / Anthropic `usage.service_tier` | 价格层 ("default"/"scale"/"flex"/"priority"/"standard"/"batch") | 决定整单价乘数。**Gateway 暂未抓取**,P0 #86 跟进 |
| `cache_write_ttl` | 请求 body `cache_control.ttl` 透传(或 OpenAI `prompt_cache_retention`) | TTL 桶 ("5m"/"1h"/"24h") | OpenAI 24h cache 关键;Anthropic 已在 token_extras 分桶 |
| `system_fingerprint` | OpenAI `system_fingerprint` | 模型实例指纹 | observability,不计费。**Gateway 暂未抓取** |
| `model_version` | Gemini `modelVersion` | 实际模型版本 | observability。**Gateway 暂未抓取** |
| `stop_sequence` | Anthropic `stop_sequence` | 触发 stop 的字符串 | observability。**Gateway 暂未抓取** |

---

## 推荐的计费计算公式(供下游参考)

> 这是建议性参考,具体计费规则以下游服务自己的 tariff 表为准。

```typescript
// 1. 基础 token 量
const inputTokens  = event.prompt_tokens;      // 含 cache、audio 等子集
const outputTokens = event.completion_tokens;  // 含 reasoning、audio_out 等子集
const totalTokens  = event.total_tokens;       // upstream 报告值(以 vendor 为准)

// 2. token_extras 子集拆分
const tx = event.token_extras ?? {};
const cacheHit   = tx.cache_hit_tokens   ?? 0;
const cacheWrite = tx.cache_write_tokens ?? 0;
const reasoning  = tx.reasoning_tokens   ?? 0;
const audioIn    = tx.audio_input_tokens ?? 0;
const audioOut   = tx.audio_output_tokens ?? 0;

// 3. fresh 部分计算(所有 cache 字段都是 inputTokens 的子集)
const freshInput = inputTokens - cacheHit - cacheWrite;

// 4. visible output 计算(reasoning / audio_out 都是 outputTokens 子集)
const visibleOutput = outputTokens - reasoning - audioOut;

// 5. 按 resolved_api_type 决定 vendor-specific 处理
const apiType = event.resolved_api_type;  // openai / anthropic / gemini / deepseek / glm / ...
const tariff  = tariffTable[apiType];
const ve      = event.vendor_extras ?? {};
const tier    = ve.service_tier ?? "default";
const tierMul = tariff.tier_multiplier[tier] ?? 1;

// 6. Anthropic Claude 4 cache TTL 桶(覆盖 cache_write_tokens 总额)
let cacheWriteCost = 0;
if (apiType === "anthropic") {
    const t5m = tx.anthropic_ephemeral_5m_input_tokens ?? 0;
    const t1h = tx.anthropic_ephemeral_1h_input_tokens ?? 0;
    cacheWriteCost = t5m * tariff.input_price * 1.25
                   + t1h * tariff.input_price * 2.0;
    // Fallback: 5m + 1h == 0 但 cache_write > 0 (gateway 未抓 TTL 桶),按 5m 默认估
    if (t5m + t1h === 0 && cacheWrite > 0) {
        cacheWriteCost = cacheWrite * tariff.input_price * 1.25;
    }
} else {
    cacheWriteCost = cacheWrite * (tariff.cache_write_ratio ?? 1.25) * tariff.input_price;
}

// 7. Anthropic 内置工具
let toolCost = 0;
if (apiType === "anthropic") {
    toolCost += (tx.anthropic_web_search_requests ?? 0) * tariff.web_search_unit_price;
    toolCost += (tx.anthropic_container_use_input_tokens ?? 0) * tariff.input_price;
}

// 8. OpenAI Predicted Outputs
let predictionCost = 0;
if (apiType === "openai") {
    predictionCost = (tx.openai_rejected_prediction_tokens ?? 0) * tariff.input_price;
    // accepted 已含在 prompt_tokens 内,不重复算
}

// 9. Gemini modality 拆分
let inputCost;
if (apiType === "gemini") {
    const textIn = tx.gemini_modality_text_tokens  ?? 0;
    const imgIn  = tx.gemini_modality_image_tokens ?? 0;
    const vidIn  = tx.gemini_modality_video_tokens ?? 0;
    inputCost = textIn * tariff.text_price
              + imgIn  * tariff.image_price
              + vidIn  * tariff.video_price;
    if (textIn + imgIn + vidIn === 0) {
        // gateway 未抓 modality,fallback 按 text 价
        inputCost = freshInput * tariff.text_price;
    }
} else {
    inputCost = freshInput * tariff.input_price;
}

// 10. 汇总
const totalCost = (
    inputCost
    + cacheHit  * tariff.input_price * (tariff.cache_read_ratio ?? 0.1)
    + cacheWriteCost
    + visibleOutput * tariff.output_price
    + reasoning * tariff.output_price
    + audioIn   * tariff.audio_in_price
    + audioOut  * tariff.audio_out_price
    + toolCost
    + predictionCost
) * tierMul;
```

**核心不变式**(集成方必读):

1. `inputTokens` ⊇ `cache_hit_tokens + cache_write_tokens + audio_input_tokens`(subset 关系,不是相加)
2. `outputTokens` ⊇ `reasoning_tokens + audio_output_tokens`
3. Anthropic Claude 4 时:`cache_write_tokens == anthropic_ephemeral_5m + anthropic_ephemeral_1h`(总数 = 分桶和,当 gateway 抓到 TTL 桶后)
4. Gemini modality 时:`promptTokenCount == sum(modality_*_tokens) + cached_content_token_count`(子集累加)
5. `token_extras` 0 值不出现(omitempty),用 `?? 0` 安全 fallback
6. `total_tokens` 是 upstream 报告值,**不要**用 `prompt_tokens + completion_tokens` 重算(口径可能略漂)

---

## JSON 样例

### 样例 1:简单调用(无 cache/reasoning/audio)

```json
{
  "event_id": "0213b351-5fa5-428d-a4f6-26edfd44ff2c",
  "event_type": "usage",
  "version": "v2",
  "ts": 1779347516542360000,
  "request_id": "50c91ae6-9895-497f-8289-b1502482c4bb",
  "key_id": "5676d28e-a255-491f-944d-1967fcba7362",

  "model": "claude-haiku-4-5-20251001",
  "actual_model": "claude-haiku-4-5-20251001",
  "resolved_model": "claude-haiku-4-5-20251001",
  "upstream_model": "claude-haiku-4-5-20251001",
  "provider": "other-7a3f91048791",
  "upstream_key_id": "73bc31f4-a3e8-4aff-9555-a7a6859bcbf6",
  "upstream_key_alias": "Sub2api-claude",
  "resolved_api_type": "openai",
  "inbound_protocol": "openai",
  "api_path": "/v1/chat/completions",
  "call_type": "chat",

  "routing_strategy": "weight",
  "routing_reason": "model_default",
  "model_resolution": "direct",
  "fallback_chain": ["claude-haiku-4-5-20251001"],
  "fallback_policy_source": "default_deny",

  "is_stream": false,
  "message_count": 2,
  "model_parameters": {"max_tokens": 200},

  "prompt_tokens": 19,
  "completion_tokens": 135,
  "total_tokens": 154,
  "token_source": "provider",

  "status": "success",
  "status_code": 200,
  "finish_reason": "stop",
  "exit_point": "upstream.success",
  "response_size_bytes": 623,

  "upstream_request_id": "7c5b5ff0-1b5d-4fdd-8b3e-483fd338aa09",
  "quota_settlement": "settled",

  "start_time": 1779347514332982300,
  "end_time": 1779347516542360000,
  "auth_us": 775,
  "dispatch_us": 2206682,

  "requester_ip": "10.0.10.68",
  "user_agent": "python-requests/2.32.4",
  "labels": {
    "tenant_id": "e18198d3-8431-4ee4-8179-673d8dbeb29d",
    "user_id": "fb65c14c-b68d-4cdb-9e68-cd84d104f1d8",
    "usr.product_id": "799a4d5f-2b8e-4a4e-889b-26ca83383176",
    "usr.product_slug": "PAYG"
  }
}
```

注意:`token_extras` 和 `vendor_extras` 都不出现(omitempty),因为没有 vendor-specific 字段非零。

### 样例 2:Claude 4 + cache + tools + priority tier(P0 #86 完成后的形态)

```json
{
  "event_id": "f4a2b1c3-8d5e-4f7a-9c1b-2e8d4f6a3b9c",
  "event_type": "usage",
  "version": "v2",
  "ts": 1779348000000000000,
  "request_id": "7b3c8d2a-4e5f-1a2b-9c8d-3e4f5a6b7c8d",
  "key_id": "5676d28e-a255-491f-944d-1967fcba7362",

  "model": "claude-sonnet-4-5",
  "actual_model": "claude-sonnet-4-5",
  "upstream_model": "claude-sonnet-4-5-20250101",
  "provider": "anthropic-direct-1",
  "upstream_key_id": "abc-def-123",
  "resolved_api_type": "anthropic",
  "inbound_protocol": "anthropic",

  "prompt_tokens": 5350,
  "completion_tokens": 420,
  "total_tokens": 5770,
  "token_source": "provider",

  "token_extras": {
    "cache_hit_tokens":                     4000,
    "cache_write_tokens":                    248,
    "anthropic_ephemeral_5m_input_tokens":   148,
    "anthropic_ephemeral_1h_input_tokens":   100,
    "reasoning_tokens":                       80,
    "anthropic_web_search_requests":           2,
    "anthropic_container_use_input_tokens":  300
  },
  "vendor_extras": {
    "service_tier":    "priority",
    "cache_write_ttl": "1h",
    "stop_sequence":   "</answer>"
  },

  "status": "success",
  "status_code": 200,
  "finish_reason": "stop",
  "exit_point": "upstream.success",
  "response_size_bytes": 2415,

  "upstream_request_id": "req_anthropic_xyz",
  "start_time": 1779347998000000000,
  "end_time":   1779348000000000000
}
```

### 样例 3:OpenAI o-series + Predicted Outputs(P0 #86 完成后)

```json
{
  "request_id": "req_openai_123",
  "resolved_api_type": "openai",
  "model": "gpt-o3",
  "upstream_model": "gpt-o3-2026-04-15",

  "prompt_tokens": 1200,
  "completion_tokens": 850,
  "total_tokens": 2050,
  "token_source": "provider",

  "token_extras": {
    "cache_hit_tokens":                  400,
    "reasoning_tokens":                   300,
    "openai_accepted_prediction_tokens":  120,
    "openai_rejected_prediction_tokens":   45
  },
  "vendor_extras": {
    "service_tier":       "scale",
    "system_fingerprint": "fp_abc123",
    "cache_write_ttl":    "24h"
  },

  "status": "success",
  "status_code": 200
}
```

### 样例 4:Gemini multimodal(P0 #86 完成后)

```json
{
  "request_id": "req_gemini_456",
  "resolved_api_type": "gemini",
  "model": "gemini-2.5-pro",
  "upstream_model": "gemini-2.5-pro-001",

  "prompt_tokens": 2152,
  "completion_tokens": 710,
  "total_tokens": 2862,
  "token_source": "provider",

  "token_extras": {
    "cache_hit_tokens":                  800,
    "reasoning_tokens":                  200,
    "gemini_modality_text_tokens":      1200,
    "gemini_modality_image_tokens":      472,
    "gemini_tool_use_prompt_token_count": 280
  },
  "vendor_extras": {
    "model_version": "gemini-2.5-pro-001"
  },

  "status": "success",
  "status_code": 200
}
```

---

## RequestEventUsage 当前内容

`RequestEvent.usage` 现在只承载请求生命周期事实,**不含任何 token 字段**:

```typescript
interface RequestEventUsage {
  status:            string;   // "success" | "failure" | "blocked" | ...
  status_code:       number;
  finish_reason?:    string;   // stop | length | tool_calls | content_filter | error
  disconnect_stage?: string;   // before_upstream | stream_start | stream_mid
  response_size_bytes?: number;
  quota_settlement?: string;   // settled | rollback | pending | skipped
  policy_bindings?:  PolicyBindingFact[];
  ttfb_ms?:          number;
  started_at?:       number;   // Unix nanoseconds
  ended_at?:         number;
  auth_cache_hit?:   string;
  upstream_retry_after_ms?: number;
}
```

如需 token 维度,请从 `UsageEvent` 取;两个事件通过 `request_id` 关联。

---

## 字段添加规则(gateway 侧维护准则)

将来加新 vendor 字段时,**99% 直接进 map**,无需 schema 修改:

- 是 token 计数? → `rc.TokenExtras["<vendor-raw-key>"] = value`,emit 自动透出
- 是 string 元信息? → `rc.VendorExtras["<key>"] = value`
- 不是 token / 不是 string?(bool / nested) → **单独讨论**,要么新增 top-level canonical 字段(很高门槛),要么走另一个事件(ContentAudit / ErrorEvent)

Top-level canonical 准入门槛(三条必须同时满足):
1. 所有 vendor 普适(字段名或语义等价)
2. 下游计费 / 关键观测 100% 必读
3. 类型简单(int / string)

`cache_hit_tokens` 之所以不是 canonical 是因为不同 vendor key 名各异(`cached_tokens` / `cache_read_input_tokens` / `prompt_cache_hit_tokens`)—— 不满足"vendor 字段名普适"。

---

## 联系

- Gateway 代码:`internal/model/events.go` (UsageEvent struct) / `internal/observe/event_builders.go` (BuildUsageEvent / buildTokenExtras / buildVendorExtras)
- JSON Schema:`internal/observe/contracts/usage_event.schema.json` + `request_event.schema.json`
- 下游集成方请对照各自代码确认是否需调整读取路径,有疑问通过 issue / RFC 反馈
