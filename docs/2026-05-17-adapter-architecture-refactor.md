# Adapter 架构重构设计：能力 × 协议二维矩阵 (2026-05-17)

> **背景**：审计发现 7 个 issue（Cohere/Doubao embed/Zhipu native body/Zhipu Bearer auth/Qwen 等 OpenAI 公共子集/Responses passthrough/Anthropic batches 等端点），**根因相同**：现有 adapter 把 4 个独立维度强行揉成一个。本设计一次性解决 7 个 issue，并把架构改造成"新厂商 = 配置一行 / 新能力 = 加一个接口"。
>
> **目标读者**：实施工程师 + 后续接新厂商的开发者。
>
> **状态**：待用户拍板（见 §9 三个决策点）。

---

## 0. 当前 7 个 issue 清单（被本设计统一解决）

| # | 优先级 | 问题 | 代码位置 |
|---|---|---|---|
| 1 | **P0** | Cohere 被当成 OpenAI 兼容，新版 Cohere V2 实际是独立协议 | `providercaps/openai_compatible.go:51`；无 `adapter_cohere.go` |
| 2 | **P0** | Doubao embeddings 走错到 `/v1/embeddings`（应是 `/api/v3/embeddings`）| `adapter_embedding.go:38` 硬编码；无 `adapter_doubao_embed.go` |
| 3 | **P1** | Zhipu native chat 只对齐 URL，body 仍是 OpenAI 形态 | `adapter_zhipu.go:30-31` |
| 4 | **P1** | Zhipu 鉴权只支持 id.secret→JWT，不支持 Bearer | `adapter_zhipu.go:58-61` |
| 5 | **P1** | Qwen/Groq/Hunyuan 仍是 OpenAI 公共子集，无 native 协议支持 | 无各自专属 adapter |
| 6 | **P1** | `/v1/responses` 仅 compatible mode，无 native passthrough | `decoder_responses.go:128` 写死 `ResponsesModeCompatible` |
| 7 | **P2** | Anthropic count_tokens/batches、Gemini batch、Zhipu async/rerank 都没接 | grep 全空 |

---

## 1. 根因诊断

现有 adapter 概念**强行揉了 4 个独立维度**：

| 维度 | 例子 | 现状耦合 |
|---|---|---|
| **A. 能力** | chat / embed / rerank / image / tts / batch | chat 走 `adapter_*.go`，embed 走 `adapter_*_embed.go` —— 各自重复 URL/auth 逻辑 |
| **B. 协议** | OpenAI Chat / Anthropic Messages / Gemini / Cohere V2 / Zhipu V4 / DashScope native | 当前只承认 OpenAI/Anthropic/Gemini 3 种；其他全塞 "OpenAI 兼容" |
| **C. URL** | `/v1/chat/completions` vs `/api/v3/chat/completions` vs `/api/paas/v4/chat/completions` | Doubao/Zhipu 各自 fork 一份 adapter 改 URL，没复用 |
| **D. Auth** | Bearer / x-api-key / x-goog-api-key / JWT HS256 | 同上，各自 fork |

**Cohere V2 = (chat 能力, cohere_v2 协议, /v2/chat URL, Bearer auth)** 这个 4 维组合，**当前架构无法表达**，所以只能塞 OpenAI 通道造成 schema 不匹配。

---

## 2. 新抽象：能力 × 协议二维矩阵

把 4 维拆成清晰的 2 级：

```
                     Capability（能力，6+ 个）
                ┌────────────────────────────────────────────────────────┐
                │ chat   │ embed  │ rerank │ image  │ tts    │ stt    │
─ Protocol ─────┼────────┼────────┼────────┼────────┼────────┼────────┤
openai_chat     │ ✓      │        │        │        │        │        │
openai_embed    │        │ ✓      │        │        │        │        │
openai_responses│ ✓ (P)  │        │        │        │        │        │ ← P1-6 native
openai_tts      │        │        │        │        │ ✓      │        │
anthropic_msgs  │ ✓      │        │        │        │        │        │
anthropic_batch │ ✓ (B)  │        │        │        │        │        │ ← P2
gemini_gen      │ ✓      │        │        │        │        │        │
gemini_embed    │        │ ✓      │        │        │        │        │
gemini_batch    │ ✓ (B)  │        │        │        │        │        │ ← P2
cohere_v2_chat  │ ✓      │        │        │        │        │        │ ← P0-1
cohere_v2_embed │        │ ✓      │        │        │        │        │
cohere_v2_rerank│        │        │ ✓      │        │        │        │
zhipu_v4_chat   │ ✓      │        │        │        │        │        │ ← P1-3/4
zhipu_v4_embed  │        │ ✓      │        │        │        │        │
zhipu_v4_async  │ ✓ (A)  │        │        │        │        │        │ ← P2
zhipu_v4_rerank │        │        │ ✓      │        │        │        │
doubao_ark_chat │ ✓      │        │        │        │        │        │
doubao_ark_embed│        │ ✓      │        │        │        │        │ ← P0-2
dashscope_chat  │ ✓      │        │        │        │        │        │ ← P1-5
dashscope_embed │        │ ✓      │        │        │        │        │
dashscope_rerank│        │        │ ✓      │        │        │        │
hunyuan_chat    │ ✓      │        │        │        │        │        │ ← P1-5
groq_chat       │ ✓      │        │        │        │        │        │ ← P1-5
xai_chat        │ ✓      │        │        │        │        │        │ (extensible)
mistral_chat    │ ✓      │        │        │        │        │        │
jina_rerank     │        │        │ ✓      │        │        │        │ (future #82)
voyage_rerank   │        │        │ ✓      │        │        │        │ (future)
```

**每个 ✓ 对应一个 Adapter 实现**。Protocol = wire-level 完整契约（URL + Auth + Body + Response + SSE 事件流），不再有"OpenAI 兼容"这种模糊声明。

约定标记：(P) passthrough / (B) batch / (A) async。

---

## 3. Provider 变成纯映射表

```yaml
providers:
  doubao:
    name: 豆包
    base_url: https://ark.cn-beijing.volces.com
    capabilities:
      chat:  doubao_ark_chat
      embed: doubao_ark_embed             # ← 修 P0-2

  cohere:
    name: Cohere
    base_url: https://api.cohere.com
    capabilities:
      chat:   cohere_v2_chat              # ← 修 P0-1
      embed:  cohere_v2_embed
      rerank: cohere_v2_rerank            # ← 修 P2 一部分

  zhipu:
    name: 智谱 GLM
    base_url: https://open.bigmodel.cn
    auth_modes: [jwt_hs256, bearer]       # ← 修 P1-4
    capabilities:
      chat:  zhipu_v4_chat                # ← 修 P1-3
      embed: zhipu_v4_embed

  qwen:
    name: 通义千问
    base_url: https://dashscope.aliyuncs.com
    capabilities:
      chat:   dashscope_chat              # ← 修 P1-5
      embed:  dashscope_embed
      rerank: dashscope_rerank
```

Provider **不再有任何 adapter 代码**，只是配置 + 一个 capability → protocol 的映射。新增厂商 = 写配置，复用已有 protocol。

---

## 4. Adapter 接口（按能力分）

```go
// internal/upstream/protocol/

// ChatAdapter — 所有 chat 类协议实现这个接口
type ChatAdapter interface {
    Name() string                                              // "cohere_v2_chat"
    BuildRequest(plan AttemptPlan, req *ChatRequest) (*http.Request, error)
    ParseResponse(body []byte) (*ChatResponse, error)
    ParseSSEEvent(line []byte) (*ChatStreamEvent, error)
    Capabilities() ChatCapabilities                            // 该协议支持的特性
}

type EmbeddingAdapter interface {
    Name() string
    BuildRequest(plan AttemptPlan, req *EmbedRequest) (*http.Request, error)
    ParseResponse(body []byte) (*EmbedResponse, error)
}

type RerankAdapter interface {
    Name() string
    BuildRequest(plan AttemptPlan, req *RerankRequest) (*http.Request, error)
    ParseResponse(body []byte) (*RerankResponse, error)
}

// 未来加 ImageAdapter / TTSAdapter / STTAdapter / BatchAdapter
// 加新接口不影响已有
```

Registry：

```go
type Registry struct {
    chat   map[string]ChatAdapter      // proto_name → adapter
    embed  map[string]EmbeddingAdapter
    rerank map[string]RerankAdapter
    providers map[string]*ProviderInfo // provider_id → info（含 capabilities map）
}

func (r *Registry) ResolveChat(providerID string) (ChatAdapter, error) {
    info := r.providers[providerID]
    if info == nil { return nil, ErrProviderNotFound }
    protoName := info.Capabilities[Chat]
    if protoName == "" { return nil, ErrCapabilityNotDeclared }
    adapter := r.chat[protoName]
    if adapter == nil { return nil, ErrProtocolNotImplemented }
    return adapter, nil
}
```

---

## 5. 目录结构（重组后）

```
internal/
├── upstream/
│   ├── protocol/                       ← 全部 wire-level 实现
│   │   ├── chat/
│   │   │   ├── openai.go               ← 现 adapter_openai.go 搬入
│   │   │   ├── anthropic.go
│   │   │   ├── gemini.go
│   │   │   ├── cohere_v2.go            ← P0-1 新增
│   │   │   ├── zhipu_v4.go             ← P1-3 新增（真 native body）
│   │   │   ├── doubao_ark.go           ← openai 复用 + URL/auth 注入
│   │   │   ├── dashscope.go            ← P1-5 新增
│   │   │   ├── hunyuan.go              ← P1-5 新增
│   │   │   ├── azure_openai.go
│   │   │   └── openai_responses.go     ← P1-6 native passthrough
│   │   ├── embed/
│   │   │   ├── openai.go
│   │   │   ├── cohere_v2.go            ← P0-1 配套
│   │   │   ├── doubao_ark.go           ← P0-2 修 URL
│   │   │   ├── zhipu_v4.go
│   │   │   ├── gemini.go
│   │   │   ├── dashscope.go            ← P1-5 配套
│   │   │   └── azure_openai.go
│   │   ├── rerank/                     ← 新 capability
│   │   │   ├── cohere_v2.go            ← Phase 2
│   │   │   ├── jina.go                 ← #82 task
│   │   │   ├── voyage.go               ← #82 task
│   │   │   └── dashscope.go            ← Qwen rerank
│   │   ├── batch/                      ← P2 新 capability
│   │   │   ├── anthropic.go
│   │   │   └── gemini.go
│   │   ├── count_tokens/               ← P2
│   │   │   └── anthropic.go
│   │   └── registry.go                 ← Registry 实现 + 启动注册
│   ├── auth/                           ← 鉴权方法独立模块
│   │   ├── bearer.go
│   │   ├── x_api_key.go
│   │   ├── x_goog_api_key.go
│   │   ├── zhipu_jwt.go                ← Zhipu JWT 抽出可复用
│   │   └── azure_api_key.go
│   └── transport/                      ← HTTP 客户端层（不变）
│
├── convert/                            ← StandardRequest ↔ protocol body
│   ├── chat/
│   │   ├── openai.go
│   │   ├── anthropic.go
│   │   ├── gemini.go
│   │   ├── cohere_v2.go                ← P0-1
│   │   ├── zhipu_v4.go                 ← P1-3
│   │   ├── doubao_ark.go               ← openai 复用 + 个别字段
│   │   └── dashscope.go                ← P1-5
│   ├── embed/
│   │   ├── openai.go
│   │   ├── cohere_v2.go                ← P0-1
│   │   └── ...
│   └── rerank/
│       └── cohere_v2.go                ← P2
│
└── ingress/
    └── decoder_registry.go             ← 入站协议注册（不变）
```

---

## 6. /v1/responses native passthrough（P1-6）实现

```go
// dispatch 入口判断
if rc.ResponsesMode == ResponsesModeNativePassthrough &&
   providerSupportsNativeResponses(plan.ProviderID) {
    // 直接 raw body passthrough，不走 StandardRequest 转换
    adapter := registry.chat["openai_responses"]  // 仅 OpenAI/Azure 支持
    return adapter.PassThrough(plan, rawBody)
}
// 否则走 compatible 模式（StandardRequest 转换）
```

Protocol 新增 `openai_responses`；只对 OpenAI / Azure 这两家声明 `capabilities.responses = openai_responses`。其他厂商保持 compatible 模式。

---

## 7. 7 个 issue 在新架构下的映射表

| # | issue | 修复方式 | 工作量 | 风险 |
|---|---|---|---|---|
| **P0-1** | Cohere V2 | 新增 `protocol/chat/cohere_v2.go` + `embed/cohere_v2.go`；`convert/chat/cohere_v2.go`；provider 配置改 `cohere.capabilities.chat = cohere_v2_chat` | ~1 天 | 中（新协议，SSE 事件序列差异大） |
| **P0-2** | Doubao embed | 新增 `protocol/embed/doubao_ark.go` 改 URL `/api/v3/embeddings`；provider 改 `capabilities.embed = doubao_ark_embed` | ~2h | 低（仅 URL 差异） |
| **P1-3** | Zhipu native chat | 新增 `convert/chat/zhipu_v4.go` 真 native body；`protocol/chat/zhipu_v4.go` 配套 | ~1 天 | 中 |
| **P1-4** | Zhipu Bearer | provider 加 `auth_modes: [jwt_hs256, bearer]`；adapter 检测 key 格式自动选（含 `.` 就 JWT，否则 Bearer） | ~2h | 低 |
| **P1-5** | Qwen/Groq/Hunyuan native | 写 `protocol/chat/dashscope.go` / `hunyuan.go`；provider 配置切换；Groq 仍走 openai_chat 即可（它确实是 100% OpenAI 兼容） | 每家 ~半天 | 低-中 |
| **P1-6** | Responses passthrough | 加 `protocol/chat/openai_responses.go`；dispatch 分支判断；provider 加 `capabilities.responses` 字段 | ~半天 | 中 |
| **P2** | 各端点 | 每个新 capability 加目录 + 接口；具体 protocol 实现按需 | 每个 ~半天 | 低（独立加，互不影响） |

---

## 8. 实施分阶段

| Milestone | 内容 | 行为变更 | 工时 |
|---|---|---|---|
| **M1 — 接口骨架** | 抽 `ChatAdapter` / `EmbeddingAdapter` 接口；写 Registry；把现有 3+5 个 adapter 平移进 `protocol/chat/` `protocol/embed/`；启动注册全部 protocol；provider 配置加 `capabilities` map（先用默认值映射现有行为）| ❌ 无（纯文件搬家 + 接口规范化）| 1-2 天 |
| **M2 — P0 修复** | 加 `cohere_v2_chat/embed/rerank` + `doubao_ark_embed`；改 provider 配置；新 e2e 测试覆盖 | ✓ Cohere 新模型可跑 / Doubao embed 不再 404 | 2 天 |
| **M3 — P1 修复** | Zhipu native body + Bearer auth；DashScope / Hunyuan native；Responses passthrough | ✓ 各家 native 字段支持；Responses chain 多轮 | 3-4 天 |
| **M4 — P2 端点** | Anthropic batches / count_tokens；Gemini batch；Cohere/Qwen rerank（兼 task #82） | ✓ 新端点可用 | 各 ~半天 |

**M1 最关键**：纯重构 + e2e 不变则证明 OK。完成后 M2/M3/M4 可以并行/分批做。

---

## 9. 待用户拍板的 3 件事

### 决策 1: 总体方向

二维矩阵（capability × protocol）+ per-cell adapter + 配置式 provider —— **认这个方向吗？**

### 决策 2: M1 重构窗口

M1 是纯文件搬家 + 接口拆分，**触及面广（~30 文件）但行为不变**。
- **A**：给 1-2 天连续时间窗，一次性 ship 整个 M1
- **B**：拆 4-5 个小 PR 分次 ship（每个 PR 平移 1-2 类 adapter）

### 决策 3: M2/M3 优先级

- **顺序做**：M1 完 → M2（P0）→ M3（P1）→ M4（P2）
- **并行做**：M1 完后 M2 + M3 并行，每个工程师承包一个 protocol

---

## 10. 三个长期收益

1. **加新厂商** = 写配置 + 复用已有 protocol（如果协议已实现），不动 dispatch/auth/routing 代码
2. **加新能力**（如 image gen）= 新 capability 接口 + N 个 protocol 实现，已有协议不动
3. **测试矩阵清晰**：`(capability, protocol)` 二维表，每个 cell 一份 unit test，跨协议回归隔离

---

## 11. 不在本设计范围

- 不改 PG / Redis / 配置存储层
- 不动 control-server 下发的 publisher schema（仅 gateway 内部架构）
- 不做协议自动协商 / runtime 切换（M4 之后再看）
- 不实施速率限制 / 熔断 / 路由 / 计费等横切关注点（与本设计正交，继续沿用）

---

## 12. 风险与回滚

| 风险 | 缓解 |
|---|---|
| M1 行为变了没察觉 | M1 e2e 全过才 merge；保留旧 adapter 文件作为对照（git diff 可查）|
| 新 protocol 与厂商实际行为不符（如 Cohere V2 SSE 事件序列细节） | M2/M3 每个 protocol 上线前先 staging 灰度，UsageEvent 对比观察 1 周 |
| Registry 启动注册顺序错 | 写启动期 sanity check：所有 provider 声明的 protocol 在 Registry 里必须找得到，缺一个就 fail-fast |
| 跨 protocol e2e 矩阵爆炸 | 测试拆两层：unit per protocol + 选 N 个 representative protocol 跑 e2e |
| 切换期间客户实际有用旧路径的 | M1 完成后立刻 M2 修 P0；P0 在公开承诺文档 `docs/2026-05-16-supported-vendors-and-models.md §5.2` 已标⚠️，先收紧承诺 |

---

## 13. 与现有 docs 的衔接

| 文档 | 与本设计的关系 |
|---|---|
| `docs/2026-05-16-supported-vendors-and-models.md` | §5.2 ⚠️ 标 Cohere V2 / Doubao Embed 当前不可用，等 M2 完成后改 ✅ |
| `docs/2026-05-14-control-server-integration-guide.md` | §5 模型/路由/Key 池 — provider 字段 schema 演化需同步：新增 `capabilities` map 字段，是向后兼容的（旧 publisher 不写也能跑，dispatch 用默认映射） |
| `docs/2026-05-15-fallback-strategy-matrix-design.md` | 不受影响。fallback 是 dispatch 层的事，protocol 层重构与它正交 |
| `docs/2026-05-15-stream-lifecycle-and-exit-reason-design.md` | 不受影响。stream lifecycle 在 SSE 解析之上，protocol 内部细节透明 |
| `task #82` 接入 Rerank | M2/M3 阶段自然顺路实现（cohere_v2_rerank + jina_rerank + voyage_rerank） |
| `task #83` 接入 Image Gen | M4 之后新增 `image` capability 类 + N 个 protocol（openai_image / qwen_image 等） |

---

## 14. 参考代码骨架（M1 PR 第一个文件）

`internal/upstream/protocol/registry.go`：

```go
package protocol

import (
    "fmt"

    "github.com/tokenplatform/gateway/internal/upstream/protocol/chat"
    "github.com/tokenplatform/gateway/internal/upstream/protocol/embed"
)

type Capability string

const (
    Chat   Capability = "chat"
    Embed  Capability = "embed"
    Rerank Capability = "rerank"
    // ... 加新 capability 在此
)

type ProviderInfo struct {
    ID           string
    Name         string
    BaseURL      string
    Capabilities map[Capability]string  // capability → protocol name
    AuthModes    []string               // 可选鉴权方式列表
}

type Registry struct {
    chat      map[string]chat.Adapter
    embed     map[string]embed.Adapter
    rerank    map[string]rerank.Adapter
    providers map[string]*ProviderInfo
}

func NewRegistry() *Registry {
    r := &Registry{
        chat:      map[string]chat.Adapter{},
        embed:     map[string]embed.Adapter{},
        rerank:    map[string]rerank.Adapter{},
        providers: map[string]*ProviderInfo{},
    }
    // 自注册各 protocol（init 函数风格 OR 集中注册）
    r.RegisterChat(chat.NewOpenAI())
    r.RegisterChat(chat.NewAnthropic())
    r.RegisterChat(chat.NewGemini())
    r.RegisterChat(chat.NewCohereV2())   // M2 新加
    r.RegisterChat(chat.NewZhipuV4())    // M3 新加
    r.RegisterChat(chat.NewDoubaoArk())
    // ...
    r.RegisterEmbed(embed.NewOpenAI())
    r.RegisterEmbed(embed.NewDoubaoArk())   // M2 新加，修 P0-2
    r.RegisterEmbed(embed.NewCohereV2())    // M2 新加
    r.RegisterEmbed(embed.NewZhipuV4())
    // ...
    return r
}

func (r *Registry) RegisterChat(a chat.Adapter)   { r.chat[a.Name()] = a }
func (r *Registry) RegisterEmbed(a embed.Adapter) { r.embed[a.Name()] = a }

func (r *Registry) ResolveChat(providerID string) (chat.Adapter, error) {
    info := r.providers[providerID]
    if info == nil {
        return nil, fmt.Errorf("provider not found: %s", providerID)
    }
    proto := info.Capabilities[Chat]
    if proto == "" {
        return nil, fmt.Errorf("provider %s does not declare chat capability", providerID)
    }
    a := r.chat[proto]
    if a == nil {
        return nil, fmt.Errorf("protocol %s not registered", proto)
    }
    return a, nil
}

// 启动期 sanity：所有 provider 声明的 protocol 都得有对应 adapter
func (r *Registry) Validate() error {
    for pid, info := range r.providers {
        for cap, proto := range info.Capabilities {
            switch cap {
            case Chat:
                if r.chat[proto] == nil {
                    return fmt.Errorf("provider %s declares chat=%s but no such adapter registered", pid, proto)
                }
            case Embed:
                if r.embed[proto] == nil {
                    return fmt.Errorf("provider %s declares embed=%s but no such adapter registered", pid, proto)
                }
            // ...
            }
        }
    }
    return nil
}
```

`internal/upstream/protocol/chat/adapter.go`：

```go
package chat

import (
    "net/http"

    "github.com/tokenplatform/gateway/internal/model"
)

type Adapter interface {
    Name() string
    BuildRequest(plan model.AttemptPlan, req *Request) (*http.Request, error)
    BuildRequestRaw(plan model.AttemptPlan, body []byte) (*http.Request, error)  // fast path
    ParseResponse(body []byte) (*Response, error)
    ParseSSEEvent(line []byte) (*StreamEvent, error)
    Capabilities() Capabilities
}

type Capabilities struct {
    SupportsVision        bool
    SupportsTools         bool
    SupportsReasoning     bool
    SupportsPromptCache   bool
    SupportsStructuredOut bool
    SupportsStreaming     bool
}
```

---

## 15. 关键设计原则

1. **Protocol 是 wire-level 完整契约**，不是 "差不多兼容"
2. **Provider 是纯配置**，不持有协议逻辑
3. **Capability 是接口边界**，加新接口不影响已有协议
4. **认证独立成模块**，可以多协议复用
5. **Registry 启动期 sanity check**，配置错就 fail-fast，不进生产
6. **e2e 测试矩阵**：(protocol, capability) 二维表，每个 cell 至少 1 个用例

---

要继续，等用户对 §9 三个决策点回复。
