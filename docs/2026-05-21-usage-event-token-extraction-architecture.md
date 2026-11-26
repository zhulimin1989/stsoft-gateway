# UsageEvent Token 数据提取架构

**Date**: 2026-05-21
**Status**: 现状描述 + Phase B 进行中 + Phase C 设计草案

---

## 背景

UsageEvent 是 gateway 出给下游(billing / analytics)的核心计费事件。它的 token 维度字段来源于多家 vendor 的 HTTP 响应,每家 wire shape 不同。本文档:

1. 描述当前的提取链路
2. 列出每个文件的职责
3. 指出现有 monolithic extractor 的问题
4. 提出 "per-vendor 一个文件" 的 Phase C 重构设计

读完后,新加 vendor / 排查 token 计数 bug / 设计 cache 字段映射时,能直接对照本文档。

---

## 数据流总图

```
┌──────────────────────────────────────────────────────────────┐
│ Upstream HTTP response                                       │
│ (Anthropic / OpenAI / Gemini / DeepSeek / Kimi / Zhipu / ...)│
└────────────────────────┬─────────────────────────────────────┘
                         │
              ┌──────────┴──────────┐
              │ 流式? Content-Type  │
              │ text/event-stream?  │
              └──┬───────────────┬──┘
                 │ no            │ yes
                 ↓               ↓
        ┌────────────────┐  ┌─────────────────────────────────┐
        │ 完整 body      │  │ SSE chunk-by-chunk              │
        └────────┬───────┘  └──────────┬──────────────────────┘
                 │                     │
       ┌─────────┴─────────┐  ┌────────┴────────────────────┐
       │ Adapter path?     │  │ 转协议? (cross-wire)        │
       │ (跨 wire 转协议)  │  └──┬───────────────────────┬──┘
       └─┬───────────────┬─┘     │ no                    │ yes
         │ yes           │ no    ↓                       ↓
         ↓               ↓  ┌──────────────────┐  ┌──────────────────┐
   ┌──────────┐  ┌──────────┐│ sse_transport.go│  │ sse_parsers.go   │
   │ adapter  │  │ fast     ││ extractStream- │  │ parseAnthropic-  │
   │ .Parse-  │  │ path     ││ Usage(data,rc)  │  │ StreamChunk +    │
   │ Response │  │ passthr- ││ —— 三家 wire    │  │ parseOpenAI-     │
   │ →        │  │ ough     ││ shape 顺序试解  │  │ StreamChunk      │
   │ Standard │  │          ││ + 直接写 rc     │  │ —— 转协议路径    │
   │ Usage    │  │          │└────────┬────────┘  └────────┬─────────┘
   └────┬─────┘  └────┬─────┘         │                    │
        │             │               └────────────┬───────┘
        │             ↓                            │
        │  ┌─────────────────────┐                 │
        │  │ usage_extractor.go  │      (累加器直接写 rc map)
        │  │ ExtractUsage(body,  │                 │
        │  │ rc) → usageData     │                 │
        │  │ .apply(rc) — 四家   │                 │
        │  │ wire shape 并联     │                 │
        │  └─────────┬───────────┘                 │
        │            │                             │
        ↓            ↓                             ↓
┌──────────────────────────────────────────────────────────────┐
│ responder.applyUsageToRequestContext(rc, std.Usage)          │
│ —— StandardUsage canonical 字段 + adapter pushed TokenExtras │
│    一起 copy 到 rc.TokenExtras / rc.VendorExtras map         │
└─────────────────────────┬────────────────────────────────────┘
                          │
                          ↓
              ┌───────────────────────┐
              │  rc.TokenExtras map   │
              │  rc.VendorExtras map  │
              └───────────┬───────────┘
                          │
                          ↓
              ┌────────────────────────┐
              │ BuildUsageEvent(rc)    │
              │ 直接读 rc.TokenExtras  │
              │ + rc.VendorExtras      │
              │ → UsageEvent.token_    │
              │   extras / vendor_     │
              │   extras               │
              └────────────────────────┘
```

---

## 文件 / 函数职责

### Adapter 层 (one-file-per-wire-shape,已是 per-vendor)

| 文件 | 函数 | 覆盖 vendor |
|------|------|------------|
| `internal/upstream/protocol/chat/openai.go` | `ParseResponse` | OpenAI + DeepSeek + Kimi + Hunyuan + Qwen + Zhipu (embed) + Doubao (embed) + Azure (embed) — **8 家共用同一份 wire shape parser** |
| `internal/upstream/protocol/chat/anthropic.go` | `ParseResponse` | Anthropic 一家 |
| `internal/upstream/protocol/chat/gemini.go` | `ParseResponse` | Gemini 一家 |
| `internal/upstream/protocol/chat/openai_responses.go` | `ParseResponse` | OpenAI Responses API(不同 wire,独立 parser) |
| `internal/upstream/protocol/chat/cohere_v2.go` | (非 chat usage) | Cohere V2(主要 rerank) |

**重要**:OpenAI shape 兼容族(DeepSeek / Kimi / Zhipu / Doubao / Azure 等)通过 Go embed `*OpenAI` 复用 `ParseResponse`。这是合理的 —— 这些 vendor wire 真的就是 OpenAI Chat Completions 同形态,品牌不同但协议相同。

### Fast-path / SSE 累加器层 (当前 monolithic)

| 文件 | 函数 | 现状 |
|------|------|------|
| `internal/response/usage_extractor.go` | `apply()` + `ExtractUsage()` | **monolithic**:同一个函数 sequentially 试解 OpenAI / Anthropic / DeepSeek / Kimi / Gemini 五种 wire shape |
| `internal/upstream/sse_transport.go` | `extractStreamUsage()` | **monolithic**:try Anthropic message_start → try message_delta → try Gemini usageMetadata → try OpenAI usage |
| `internal/upstream/sse_parsers.go` | `parseAnthropicStreamChunk` / `parseOpenAIStreamChunk` | **半 monolithic**:两个独立函数但都还覆盖各自 vendor 的多种 chunk 形态 |

### 落地层

| 文件 | 函数 | 职责 |
|------|------|------|
| `internal/response/responder.go` | `applyUsageToRequestContext()` | adapter path 的 StandardUsage → rc 落地 |
| `internal/observe/event_builders.go` | `BuildUsageEvent()` + `buildTokenExtras()` + `buildVendorExtras()` | rc → UsageEvent JSON 输出 |

---

## 关键不变式

billing / 下游消费方必读:

1. **`UsageEvent.prompt_tokens` ⊇ `token_extras["cache_hit_tokens"]` + `token_extras["cache_write_tokens"]` + `token_extras["audio_input_tokens"]`**(子集关系,不是相加)
2. **`UsageEvent.completion_tokens` ⊇ `token_extras["reasoning_tokens"]` + `token_extras["audio_output_tokens"]`**
3. **Anthropic Claude 4** 时:`cache_write_tokens == token_extras["anthropic_ephemeral_5m_input_tokens"] + ["anthropic_ephemeral_1h_input_tokens"]`(分桶和等于总额)
4. **Gemini multimodal** 时:`prompt_tokens == sum(modality_*_tokens) + cached_content_token_count`
5. **`token_extras` 0 值不出现**(omitempty),消费侧用 `?? 0` 安全 fallback
6. **`total_tokens` 是 upstream 报告值**,不要用 `prompt + completion` 重算

---

## 当前 monolithic 提取的问题(已 audit)

`usage_extractor.go apply()` 内同时处理 4 家 cache wire shape,优先级 if-else 链:

```go
if u.PromptTokensDetails != nil && u.PromptTokensDetails.CachedTokens > 0 {
    // OpenAI nested
} else if u.CacheReadInputTokens > 0 {
    // Anthropic
} else if u.PromptCacheHitTokens > 0 {
    // DeepSeek
} else if u.CachedTokens > 0 {
    // Kimi 顶层
}
```

### 已发现问题

1. **零值穿透歧义**:OpenAI 明确返回 `cached_tokens: 0`(语义=cache miss,definitive)时,`> 0` guard 跳过,fall through 到 Anthropic 分支。如果跨 shape 杂质存在(relay 转发上游残留),拿到错误值。
2. **SSE chunk 间零值覆盖**:`apply()` 对 InputTokens / OutputTokens / TotalTokens 无 guard 直赋值,字段省略时 json.Unmarshal 给 0,清空之前累积。**已在 Phase B 加 guard 修了**。
3. **Anthropic 求和重复累积**:apply() 调用两次时若 InputTokens 已含 cache,二次求和 = double count。**已在 Phase B 加条件修了**。
4. **vendor extras 不对称**:adapter 路径推 vendor-specific 字段进 maps(P0 #86 加的),fast-path / SSE 路径**没做**。fast-path 当前不触发 Anthropic 等 vendor(只对 same-wire OpenAI),但设计上不对称。

### 根因

`apply()` 假设"多 vendor wire 混进同一个 fast-path 入口,顺序试解",但实际触发条件是 "same-wire-protocol",调用方**已经知道**当前 vendor (`rc.InboundProtocol` / `plan.ResolvedApiType`)。**共享的 4-way 优先级链就是为了应付"vendor 不可知"的伪需求**,反而引入歧义。

---

## Phase B 进行中(canonical 字段清理)

任务 #90。当前提交进度:

| 子项 | 状态 |
|------|------|
| `rc` helper 方法 (`TokenExtra` / `SetTokenExtra` / `AddTokenExtra` / `SetVendorExtra`) | ✅ |
| `responder.applyUsageToRequestContext` 切到 map | ✅ |
| `usage_extractor.apply()` 切到 map + 修 4 个 audit bug | ✅ |
| `ExtractUsage` Gemini 分支切 map | ✅ |
| `ExtractUsageFromSSELine` 切 map | ✅ |
| `sse_transport.go` 3 处累加器 | ✅ |
| `sse_parsers.go` 2 处累加器 | ✅ |
| `decoder.go` / `decoder_anthropic.go` / `decoder_responses.go` (CacheWriteTTL) | ✅ |
| `sse_transform.go` 2 处 reader | ⏳ 进行中 |
| `event_builders.go buildTokenExtras` drop projection | ❌ |
| `process_event_builder.go` | ❌ |
| 移除 rc 的 7 个 canonical 字段 | ❌ |
| 测试更新 (~6 测试文件) | ❌ |

**Phase B 目标**:`rc / StandardUsage` 不再有 `CacheHitTokens` 等 canonical int 字段,所有 token 维度走 map。BuildUsageEvent 直接转发 map,无 canonical-to-map projection 中间逻辑。

---

## Phase C 设计草案(per-vendor extractor 文件)

**Phase B 完成后**再开 Phase C。目标:解决 monolithic 提取的歧义 + 把"加 vendor"从"改老函数"变成"加新文件"。

### 目标目录结构

```
internal/response/extractors/
  registry.go             // 按 resolved_api_type 分派
  openai_compat.go        // OpenAI + DeepSeek + Kimi + Zhipu + Doubao + Hunyuan + Qwen 共用 OpenAI shape
  anthropic.go            // Anthropic 单家
  gemini.go               // Gemini 单家
  openai_responses.go     // OpenAI Responses API
  shared.go               // 共享 helpers (TokenSource 设置 / fallback 启动等)
```

### 接口

```go
type Extractor interface {
    // Apply parses body and writes into rc.TokenExtras / rc.VendorExtras /
    // canonical InputTokens etc. Returns true if at least one count was applied.
    Apply(body []byte, rc *model.RequestContext) bool
    
    // ApplySSEChunk handles a single SSE chunk for this vendor wire. Returns
    // true if a usage chunk was consumed (signal to stop processing).
    ApplySSEChunk(data []byte, rc *model.RequestContext) bool
}
```

### 调用方分派

```go
// usage_extractor.go ExtractUsage / sse_transport.go extractStreamUsage 改为:
func ExtractUsage(body []byte, rc *model.RequestContext) {
    extractor := extractors.For(rc.ResolvedApiType)
    if !extractor.Apply(body, rc) {
        // fallback to tokenizer / byte estimate
    }
}
```

### 同样拆 SSE 累加器

```
internal/upstream/sse_extractors/
  registry.go
  anthropic.go     // message_start / message_delta 累加器
  openai.go        // OpenAI usage chunk
  gemini.go        // usageMetadata
```

`sse_transport.go` + `sse_parsers.go` 改为只做事件 dispatch,具体解析交给 extractor。

### 拆 vs 不拆 trade-off 复述

| 维度 | monolithic(现状) | per-vendor(Phase C) |
|------|----------------|--------------------|
| 加 vendor 新字段 | 改老函数,担心 else-if 优先级 | 改自己文件,无歧义 |
| code review | 看一个大函数兼顾多家 | per-vendor 独立 review |
| 测试 | 边界 case 容易漏 | per-vendor 精准测试集 |
| vendor 字段歧义 | 共享代码暴露 vendor 混 shape | 各家独立 → 歧义结构性消失 |
| vendor 检测 | body 字段 try-order | 调用方按 `resolved_api_type` 分派 |
| 代码量 | 较少 | 略多(每家一份 unmarshaler) |

### 兼容性约束

- Phase C 不改 UsageEvent 输出 schema(billing 不动)
- Phase C 不改 adapter 层(`protocol/chat/*.go` 已经 per-vendor 了,不动)
- 只重组 fast-path / SSE 累加器层

---

## 推进计划

| 阶段 | 范围 | 预估 | 状态 |
|------|------|------|------|
| BUG-11/12 | fast-path 字段提取漏 cache/audio | ✅ | ship |
| BUG-16 schema refactor | UsageEvent 收口到 map | ✅ | ship |
| #86 P0 vendor 字段 | adapter 推 vendor-raw key | ✅ | ship |
| **#90 Phase B** | **rc/StandardUsage canonical 字段清理** | **~2-3h** | **进行中** |
| Phase C | extractor 按 vendor 拆文件 | ~1-1.5d | 待开 task |

---

## 决策点

1. 当前 Phase B 推完所有 writer + reader 切到 map + remove canonical fields + 测试更新,**估计还要 2-3h**。
2. Phase B ship 后单独开 Phase C 任务做 per-vendor 拆文件。
3. **不在同一会话里**做 Phase B + Phase C 混合,避免单次 commit 跨度太大无法 review。
