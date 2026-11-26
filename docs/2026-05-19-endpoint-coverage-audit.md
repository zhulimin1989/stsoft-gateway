# 已对接厂商 Endpoint 覆盖审计(2026-05-19)

源于 Zhipu Coding endpoint 排查中发现的设计漏洞:**"网关替代上游"对外承诺的前提是入站(inbound)+出站(outbound)路径双端对齐**。漏掉任意一侧,客户端 SDK 直接接入就会 404。

本文盘点所有已宣传支持的厂商完整 endpoint vs 网关现状,作为 PR-22R.4(协议合同清单)的第一阶段交付物。

## SDK 接入约定(基础概念)

绝大多数官方 SDK 拼接逻辑:
```
最终 URL = base_url + endpoint_suffix
```

`base_url` **必须保留厂商版本/路径前缀**,SDK 不会自动补。运维对外指引必须明确:

| 厂商 | SDK 期望 base_url | 错误示范 |
|---|---|---|
| OpenAI | `https://my.gateway.com/v1` | `https://my.gateway.com` |
| Anthropic | `https://my.gateway.com`(版本前缀在内部 path)| - |
| Gemini | `https://my.gateway.com/v1beta` | `https://my.gateway.com` |
| Zhipu(GLM 标准)| `https://my.gateway.com/api/paas/v4` | `https://my.gateway.com` |
| Zhipu(Coding)| `https://my.gateway.com/api/coding/paas/v4` | `https://my.gateway.com` |
| Zhipu(Anthropic 兼容)| `https://my.gateway.com/api/anthropic` | - |

## OpenAI 接口矩阵

| Endpoint | Path | inbound | outbound | Tier |
|---|---|---|---|---|
| Chat completions | `POST /v1/chat/completions` | ✅ | ✅ | — |
| Responses API | `POST /v1/responses` | ✅ | ✅ | — |
| Embeddings | `POST /v1/embeddings` | ✅ | ✅ | — |
| Models list | `GET /v1/models` | ✅ | catalog | — |
| Models retrieve | `GET /v1/models/{id}` | ❌ | ❌ | T2 |
| Images generate | `POST /v1/images/generations` | ❌ | ❌ | T3 |
| Images edits | `POST /v1/images/edits` | ❌ | ❌ | T3 |
| Images variations | `POST /v1/images/variations` | ❌ | ❌ | T3 |
| Audio TTS | `POST /v1/audio/speech` | ❌ | ❌ | T3 |
| Audio STT | `POST /v1/audio/transcriptions` | ❌ | ❌ | T3 |
| Audio translations | `POST /v1/audio/translations` | ❌ | ❌ | T3 |
| Moderations | `POST /v1/moderations` | ❌ | ❌ | T2 |
| Files | `POST /v1/files` 等 | ❌ | ❌ | T4 |
| Batches | `POST /v1/batches` 等 | ❌ | ❌ | T3(async) |
| Fine-tuning | `POST /v1/fine_tuning/...` | ❌ | ❌ | T4 |
| Assistants | `POST /v1/assistants/...` | ❌ | ❌ | T4(stateful) |
| Threads | `POST /v1/threads/...` | ❌ | ❌ | T4 |
| Vector stores | `POST /v1/vector_stores/...` | ❌ | ❌ | T4 |
| Legacy completions | `POST /v1/completions` | ❌ | ❌ | T4(EOL) |

## Anthropic 接口矩阵

| Endpoint | Path | inbound | outbound | Tier |
|---|---|---|---|---|
| Messages | `POST /v1/messages` | ✅ | ✅ | — |
| Count tokens | `POST /v1/messages/count_tokens` | ✅ | ✅ | — |
| Message Batches | `POST /v1/messages/batches` | ❌ | ❌ | T3(async, # 81)|
| Files | `POST /v1/files` 等 | ❌ | ❌ | T4 |

## Gemini 接口矩阵

| Endpoint | Path | inbound | outbound | Tier |
|---|---|---|---|---|
| GenerateContent | `POST /v1beta/models/{m}:generateContent` | ✅ | ✅ | — |
| StreamGenerate | `POST /v1beta/models/{m}:streamGenerateContent` | ✅(同 pattern) | ✅ | — |
| **EmbedContent** | `POST /v1beta/models/{m}:embedContent` | ❌ | ❌ | **T1**(PR-22AL)|
| BatchEmbed | `POST /v1beta/models/{m}:batchEmbedContents` | ❌ | ❌ | T2 |
| CountTokens | `POST /v1beta/models/{m}:countTokens` | ❌ | ❌ | T2 |
| Cached content | `POST /v1beta/cachedContents` | ❌ | ❌ | T4(stateful) |
| Files | `POST /v1beta/files` | ❌ | ❌ | T4 |

## Zhipu(GLM)接口矩阵

| Endpoint | Path | inbound | outbound | Tier |
|---|---|---|---|---|
| Chat(标准)| `POST /api/paas/v4/chat/completions` | ✅ | ✅ | — |
| Embeddings(标准)| `POST /api/paas/v4/embeddings` | ✅ | ✅ | — |
| **Coding chat** | `POST /api/coding/paas/v4/chat/completions` | ❌ | ❌(硬编码标准后缀)| **T1**(PR-22AG)|
| **Anthropic 兼容** | `POST /api/anthropic/v1/messages` | ❌(inbound 别名缺)| ✅(走 anthropic bundle 独立 provider)| **T1**(PR-22AL)|
| Images(CogView)| `POST /api/paas/v4/images/generations` | ❌ | ❌ | T3 |
| Videos(CogVideoX)| `POST /api/paas/v4/videos/...` | ❌ | ❌ | T3(async) |
| Rerank | `POST /api/paas/v4/rerank` | ❌(/v1/rerank 只接 Cohere)| ❌ | T2 |

## Tier 分类原则

- **Tier 1** 必须立刻补:对外宣传"已支持"但漏 mount 入站路径,导致客户端 SDK 直接接入会 404。
- **Tier 2** 应补:同类能力的完整矩阵覆盖(EmbedContent / CountTokens / Models retrieve),用户期望"既然支持 chat 应该也支持这些"。
- **Tier 3** 单独排:新能力维度(Images / Audio / Batches),每个都是新 protocol bundle,按业务优先级排队。
- **Tier 4** 暂不做:Stateful API(Files / Threads / Assistants / Vector stores / Cached content),网关业务模型不适合做状态后端;客户要用就让他们直接打厂商。

## 行动项

| PR | Tier | 内容 | 预估 |
|---|---|---|---|
| **PR-22AG** | T1 | Zhipu Coding inbound + outbound 双端对齐 | 半天 |
| **PR-22AK** | T1 | catch-all 404 + 友好引导 | 1 小时 |
| **PR-22AL** | T1 | Zhipu Anthropic-compat 别名 + Gemini EmbedContent | 半天 |
| (后续 R.4)| T2 | Tier 2 完整矩阵 + corpus 回放测试 | 5-8 天 |

## 后续维护原则

新厂商接入 / 厂商新增 endpoint 时:
1. **入站 path 必须 mount**(decoder_registry.go 注册)
2. **出站 adapter** 走 api_type → bundle 派生(PR-22AE 之后的统一模型)
3. **更新本文档**矩阵 + 路径前缀对照表
4. **加 corpus 测试**(R.4 后续)
