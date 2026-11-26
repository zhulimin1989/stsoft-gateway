# 网关能力盘点 + 未对接能力接入路径 (2026-05-15)

> 目的：盘点 tokenplatform-gateway 当前支持的 LLM 能力，识别业界主流但未对接的能力，
> 并给出"如果将来要接，从代码骨架看接入路径是什么"。
>
> 作用：未来扩品时不用重新摸索，直接查表评估难度 / 改动面 / 计费影响。

---

## A. 已对接能力（5 入站协议 / 2 模态 / 13 provider）

### A.1 对外 5 类 HTTP 端点

文件：`internal/ingress/decoder_registry.go`

| 端点 | 协议 | 注册行号 |
|---|---|---|
| `POST /v1/chat/completions` | OpenAI Chat | 96 |
| `POST /v1/responses` | OpenAI Responses（compatible 内部转 StandardRequest）| 105 |
| `POST /v1/messages` | Anthropic Messages | 114 |
| `POST /v1beta/models/{model}:generateContent` | Google Gemini | 125 |
| `POST /api/paas/v4/chat/completions` | Zhipu GLM 原生 | 169 |
| `POST /v1/embeddings` | OpenAI Embeddings（通用）| 191 |
| `POST /api/paas/v4/embeddings` | Zhipu 原生 embeddings | 193 |
| `GET /v1/models` | 模型列表 | `server.go:196` |
| `GET /health` | 健康检查 | server.go |

### A.2 模态：仅 chat + embedding 跑通

`CallType` 常量定义在 `internal/model/request_context.go:41` 注释：
```
chat / embedding / image / tts / stt / rerank
```

**实际有 decoder + adapter 链路的**：
- `"chat"` — 全部 chat 类端点
- `"embedding"` — `/v1/embeddings` 和 Zhipu embeddings

**常量已定义但无实现的**（壳）：
- `image` / `tts` / `stt` / `rerank`

### A.3 13 个 provider（`internal/providercaps/`）

`openai / anthropic / gemini / deepseek / kimi / hunyuan / qwen / cohere / mistral / groq / doubao / zhipu / azure`

全部走 chat 或 embedding 通道。Anthropic / Gemini 走原生协议；其余 OpenAI 兼容族都通过 `adapter_openai.go` 共享路径。

### A.4 协议转换矩阵（`internal/convert/`）

| 函数 | 输入 | 输出 | 流式 |
|---|---|---|---|
| `StandardToOpenAI()` | StandardRequest | OpenAI JSON | ✓ |
| `StandardToAnthropic()` | StandardRequest | Anthropic JSON | ✓ |
| `StandardToGemini()` | StandardRequest | Gemini JSON | ✓ |

任意 inbound 协议 → StandardRequest →任意上游协议。

### A.5 高级特性

| 特性 | 状态 | 证据 |
|---|---|---|
| Streaming (SSE) | ✅ | `upstream/sse_transport.go` 完整链路 |
| Vision 输入（图像 base64 / URL）| ✅ | `ContentPart` 支持 image_url；convert 层全部翻译 |
| Tool / Function Calling | ✅ | `StandardTool / ToolCall / ToolCallDelta` 三协议双向 |
| Thinking / Reasoning | ✅ | OpenAI effort / Anthropic thinking / Gemini thinkingBudget 三向统一（`ResolveReasoning()` in standard.go:230）|
| JSON Mode / structured output | ✅ 透传 | gateway 不验证，仅传递 `ResponseFormat` |
| Prompt Cache（Anthropic）| ✅ | `CacheWriteTTL` 透传 + 响应侧 cache token 区分 |
| Reasoning Tokens 计量 | ✅ | StandardUsage 含 `ReasoningTokens` |
| Responses API previous_response_id | ✅ 单层 | 多层 chain 尚未支持 |

---

## B. 未对接的常见 LLM 能力

| 类别 | 主流端点 / 提供商 |
|---|---|
| **Rerank** | Cohere `/v1/rerank` / Jina / Voyage |
| **TTS** | OpenAI `/v1/audio/speech` / ElevenLabs / Google |
| **STT** | OpenAI `/v1/audio/transcriptions` (Whisper) / Deepgram |
| **Realtime 音频**（双向 WS）| OpenAI `wss://.../v1/realtime` |
| **图像生成** | OpenAI DALL-E / SD / Midjourney |
| **图像编辑 / 变体** | OpenAI `/v1/images/edits` / Stability |
| **视频理解**（input 视频帧）| Gemini Pro Vision |
| **视频生成** | Sora / Runway / Kling |
| **多模态 Embedding** | Voyage / Cohere multimodal |
| **Moderation** | OpenAI `/v1/moderations` |
| **Files API**（multipart 上传）| OpenAI / Anthropic |
| **Assistants / Threads / Runs** | OpenAI |
| **Batch API** | OpenAI / Anthropic |
| **Fine-tuning** | OpenAI 多家 |

---

## C. 未对接能力的接入路径（接入 5 槽位查表）

任何新能力接入需要决定的 **5 个代码槽位**：

1. **Inbound Decoder**：新 HTTP 端点的请求解析
2. **Convert**：StandardRequest ↔ provider-specific 序列化
3. **Adapter**：upstream HTTP 调用装配（URL/Header/Auth）
4. **CallType**：模态标识 + 计费分组
5. **StandardRequest 字段**：新模态参数

加上**计费维度**和**难度评级**。

| 能力 | Decoder | Convert | Adapter | CallType | StandardRequest 新字段 | 计费维度 | 难度 |
|---|:---:|:---:|:---:|:---:|---|---|:---:|
| **Rerank** | ✓ `/v1/rerank` | ✓ | ✓ per-provider | ✓ `rerank` | `+Query/Documents/TopK` | passage 数 | **L** |
| **Moderation** | ✓ `/v1/moderations` | ✓ | ✓ | ✓ `moderation` | `+TextToModerate` | 请求数 | **L** |
| **Image Gen** | ✓ `/v1/images/generations` | ✓ | ✓ | ✓ `image_gen` | `+Prompt/Size/Quality/N` | 张数 × 分辨率 | **M** |
| **Image Edit/Variation** | ✓ multipart `/v1/images/edits` | ✓ | ✓ | ✓ `image_edit` | `+Image/Mask` | 张数 | **M** |
| **多模态 Embedding** | 现有 `/v1/embeddings` 扩展 | ✓ | ✓ new adapters | ✓ `embedding_mm` | ContentPart 已有，需开 embedding 入口 | 文本/图像分别计 | **M** |
| **Video Understanding** | 现有 `/v1/chat/completions` 扩展 | ✓ video part | 现有 adapter 扩展 | ✗（仍 `chat`）| `ContentPart.Type="video_url"` | 时长/帧 | **M** |
| **TTS** | ✓ `/v1/audio/speech`（binary resp）| ✓ | ✓ | ✓ `tts` | `+Text/Voice/Format/Speed` | 字符数 | **H** |
| **STT** | ✓ multipart audio | ✓ | ✓ | ✓ `stt` | `+AudioData/Language` | 分钟数 | **H** |
| **Realtime 音频** | ✗ 全新 WebSocket ingress | — | 全新 ws adapter | ✓ `realtime` | 全新 session 模型 | 分钟 + token | **HH** |
| **Video Gen** | ✓ `/v1/videos/generations` | ✓ | ✓ | ✓ `video_gen` | `+Prompt/Duration/Resolution` | 秒数 × 分辨率 | **H** |
| **Files API** | ✓ multipart + `/v1/files/{id}` | ✗ 元操作 | ✓ + 状态存储 | ✓ `file_ops` | 新 FileContext + DB 表 | 存储 + 调用 | **H** |
| **Assistants** | ✓ 多端点 | ✗ 有状态 | ✓ + Threads | ✓ `assistant` | 全新 ThreadContext | 交互次数 | **HH** |
| **Batch API** | ✓ `/v1/batch` | ✗ 异步 | ✓ + 队列 | ✓ `batch` | 全新 BatchContext + 异步回调 | 等同 chat | **H** |
| **Fine-tuning** | ✓ jobs API | ✗ 元操作 | ✓ + 训练状态 | ✓ `finetune` | 全新 TrainingContext | 训练 token | **H** |

### 难度分级

| 等级 | 工时估算 | 特征 | 代表能力 |
|---|---|---|---|
| **L** | 2-3 天 | 单次同步请求，1 decoder + 1 convert + N adapter | Rerank / Moderation |
| **M** | 1-2 周 | 参数复杂或二进制 IO，扩 StandardRequest 模态 + 新计费维度 | Image Gen / 多模态 Embedding / Video Understanding |
| **H** | 2-4 周 | multipart 上传 / binary 响应 / 有状态资源 | TTS / STT / Files / Batch / Fine-tuning |
| **HH** | 1-2 月+ | 全新通信模型（WebSocket）/ 状态机持久化 | Realtime / Assistants |

---

## D. 接入优先级建议（商业价值 / 实施成本）

### 推荐顺序（如果要扩品）

1. **Rerank** ⭐ — RAG 场景刚需；Cohere/Jina 现成；2-3 天可上线；差价空间清晰（rerank 不是高度差异化的能力，谁便宜走谁）
2. **Image Generation** — 用户看得见的能力扩展；DALL-E vs SD vs Midjourney 三家有显著价格差，差价空间大；1-2 周
3. **多模态 Embedding** — 现有 `/v1/embeddings` 端点扩展 + ContentPart 已有；向量库一旦切换成本高就锁住客户；1-2 周
4. **Video Understanding** — Gemini Pro Vision 已有；可复用 chat 端点；增量小

### 暂不推荐（除非有具体客户要求）

| 能力 | 不推荐理由 |
|---|---|
| **Assistants / Threads / Runs** | OpenAI 平台战略产品，复刻成本高，差价空间几乎为零（用户认 OpenAI 品牌）|
| **Batch API** | 异步队列架构改造大，但差价空间约 50% off 已是 OpenAI 自己的，再差价空间小 |
| **Fine-tuning** | 训练流程复杂、合规要求高（数据所有权 / 模型导出）|
| **Realtime 音频** | WebSocket 全新架构，需要重新设计连接管理、计费、监控 |
| **TTS / STT** | 价值可观但开发成本高（multipart / binary IO），先看是否有刚需客户 |

---

## E. 已识别的相关技术债

接入新能力前最好先处理：

1. **#82 跨仓 Schema 对齐（待立）**：当前 publisher 写的 KeyMeta 字段和 gateway 读的不一致，新增模态前要先把约定对齐
2. **#77 / #75 / #78 设计文档的实施**：错误 taxonomy / fallback 矩阵 / HealthMirror 落地后，新模态能立即复用，否则要为每种模态重新搞观测/熔断
3. **Decoder Registry 抽象**：目前 5 个 decoder 注册是手写的，多模态接入需要 plugin-style 注册（看 `internal/ingress/decoder_registry.go`）

---

## F. 参考文件清单

- `internal/ingress/decoder_registry.go` — 入站端点注册
- `internal/ingress/decoder*.go` — 各协议 decoder
- `internal/model/standard.go` — StandardRequest / StandardMessage / ContentPart / StandardTool 定义
- `internal/model/request_context.go:41` — CallType 注释
- `internal/convert/{openai,anthropic,gemini}.go` — 协议转换
- `internal/upstream/adapter_*.go` — provider adapter
- `internal/providercaps/` — provider 能力声明
- `docs/2026-05-12-gateway-control-plane-contract.md` — 当前数据契约 canonical
