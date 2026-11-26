# Responses API 支持评估 — 网关能力现状与差距分析

> 范围:网关对 OpenAI Responses API 的兼容性,以 Codex CLI 等 Responses-only 客户端为代表场景。

## 1. 这两个项目解决什么问题

OpenAI 推出 Responses API 之后,Codex CLI 等新客户端只支持这个新协议,但用户想接非 OpenAI 后端就跑不通,**需要中间层做 Responses 协议兼容**。

| 项目 | 实现 | 定位 |
|---|---|---|
| open-responses-main(Julep AI)| 闭源 docker 镜像 + CLI 编排器 + PG+TimescaleDB 服务端 retain 对话历史 + 内置工具 | 商业闭源产品 |
| open-responses-server-main(Python OSS)| 全开源 Python,服务端 in-memory dict POC 级存对话 + MCP | dev / 个人工具 |
| sub2api/apicompat | sub2api 内部的纯协议翻译库,不存对话历史 | 中转层定位 |

## 2. 我们网关现在是否解决了 — 分场景

| 场景 | 状态 |
|---|---|
| 上游 OpenAI 真身(Native passthrough) | ✓ Codex CLI 冒烟通过,可上线 |
| 上游 Chat 兼容 / Anthropic / Gemini + 客户端每次自传完整历史 | ✓ |
| 上游 Chat 兼容 / Anthropic / Gemini + 客户端依赖 `previous_response_id` 服务端 retain | ✗ |

### 为什么"依赖 previous_response_id + 上游 Chat 兼容"必然丢上下文

Chat 协议本身没有"根据 ID 查历史"能力 → 翻译时该字段无意义 → 给 Chat 上游的 messages[] 历史需要来源 → 客户端没传 + 上游不存 + 我们(按设计)不存 → 三家都没存 → 必然丢。**没有第三种可能**。

### 网关能力清单

| 能力 | 状态 |
|---|---|
| 9 个数据面入口 | ✓ |
| Responses ↔ Chat / Anthropic / Gemini 协议翻译 | ✓ |
| Native passthrough | ✓ |
| session affinity(`previous_response_id` 粘 key) | ✓ |
| SSE event-name 双行格式 | ✓ |
| Responses 9-event envelope(`created` / `in_progress` / `output_item.added` / `content_part.added` / `output_text.delta`×N / `output_text.done` / `content_part.done` / `output_item.done` / `completed`) | ✓ |
| Raw body capture 4 种字节流出口 | ✓(默认 OFF) |
| `X-Gateway-Dropped-Tools` header(流式 + 非流式) | ✓ |
| Anthropic SSE:`thinking_delta` / `tool_use input:{}` 占位 / `partial_json` 累加 / `signature_delta` 跨协议 roundtrip | ✓ |
| 输入验证(`response_format` / `tools` / `tool_choice` / `messages` / `type-mismatch` / `stream_options` / `StopSequences` 多态等精确错误) | ✓ |
| SSE header 延迟到首字节 + 504 surface | ✓ |
| 跨 scheme 双重 auth 拒绝(防 4 scheme + `?key=` query 混用)| ✓ |
| 多 provider 路由 + fallback + 熔断 + auth health | ✓ |
| 多租户 + 配额 + 限流 + 计费 | ✓ |
| Codex CLI 真实冒烟测试 | ✓ 通过(文本可见 + tokens 计数对;残留 2 个 SDK 内部 timing 警告不影响功能) |

### sub2api/apicompat 跟我们网关对比

`apicompat` 8 个文件对应我们 `internal/convert` + `internal/response/formatter_responses.go` + `internal/response/sse_converter.go` + `internal/upstream/protocol/chat/anthropic.go` 的合集。

| 维度 | sub2api/apicompat | 我们 |
|---|---|---|
| Responses ↔ Chat / Anthropic 协议翻译 | ✓ | ✓ |
| 流式 state machine | ✓ | ✓ |
| Anthropic SSE `thinking_delta` | ✓ | ✓ |
| Anthropic `tool_use` 占位 `input:{}` 修复 | ✓ | ✓ |
| Anthropic `partial_json` 累加 | ✓ | ✓ |
| `signature_delta` 跨协议 roundtrip | ✗ | ✓ |
| Responses 9-event envelope | 未知 | ✓ |
| Codex CLI 真实冒烟测试 | 未知 | ✓ |
| 存对话历史 | ✗ | ✗ |
| 多 provider 路由 | ✗ | ✓ |
| 多租户 / 配额 / 计费 | ✗ | ✓ |

**架构定位相同**(都不存对话历史 + 纯协议翻译),**实现细节我们已平齐或超过**;**不能也不该直接复用代码**,借鉴价值低。

## 3. 差距(范围和工作量评估)

### 差距清单

| # | 差距 | 影响 | 严重度 |
|---|---|---|---|
| G1 | Chat 兼容上游 + 客户端依赖 stateful 续轮 → 上下文丢失 | Codex CLI 新版默认用法 + 上游非 OpenAI 真身 | ★ 阻塞(架构选择) |
| G2 | Raw body capture 生产默认 OFF | 下游消费方目前收不到任何 raw body event | 配置改动 |

### G1 解决路径 — 行业里两条路径

| 路径 | 谁存历史 | 谁选 |
|---|---|---|
| 路径 1:中间层真存 | LiteLLM(可选 S3)/ Julep(PG+TimescaleDB)/ Python OSS(in-memory) | 数据持有责任在自己 |
| 路径 2:不存,客户端自传 | OpenRouter / sub2api / 我们当前 | 跨厂商聚合 / 中转层定位 |

要切到路径 1 有三个版本:

| 版本 | 实现 | 工作量 | 推荐 |
|---|---|---|---|
| A. 维持现状 | 客户端每次自传完整 input | 0 / 每客户 1-3 天 | 客户量少时可行 |
| B. 下游消费方建对话历史 retrieval API + 网关续轮回填 | ① raw body event 出口 ✓<br>② 配置打开 raw body capture<br>③ 下游消费方订阅 Kafka 重组对话历史,暴露 retrieval API<br>④ 网关续轮时调下游 API 拉历史 → 塞回 messages | 网关侧 ①0 改动 + ②③ 配置 + ④ 新增 1-2 周 + 下游 1-2 个月(关键路径)| 推荐 |
| C. 网关本体存对话历史 | 网关 PG/S3 retain + 续轮回填 | 4-5 个月 + 破业务边界 | 不推荐 |

### 两个目标的具体含义

#### 目标 1:OpenAI 真身上游下完美

**场景**:客户在我们网关后面挂的是真 OpenAI(`api.openai.com` 或 OpenAI 企业 API)。

**谁会用**:客户有 OpenAI 企业 key,想经过我们网关代理享受多租户 / 配额 / 计费 / 可观测。

**当前状态**:**✓ 已完成,可上线**。Native passthrough 代码就绪 + Codex CLI 冒烟通过。

#### 目标 2:任意上游 + Codex CLI 默认 stateful 用法

**场景**:客户在我们网关后面挂的不是 OpenAI 真身(sub2api 中转 / 本地 Ollama / vLLM / Anthropic / Gemini 等),客户端按 Codex CLI 默认方式发请求。

**谁会用**:没 OpenAI 账号但想用 Codex CLI 接国内 / 自建 / 中转上游的开发者(市场上 80% 的 Codex CLI 用户场景)。

**工作量**:**总 1-2 个月**(关键路径在下游)

- 网关侧 raw body event 出口 = 0 改动 ✓
- 网关侧续轮时调下游 retrieval API 拉历史回填 messages = **1-2 周新增代码**
- 配置打开生产默认 OFF 的 raw body capture + 灰度 = 1-3 天
- 下游消费方订阅 Kafka,重组对话历史,暴露 retrieval API = **1-2 个月(关键路径,跨仓)**

### 综合工作量

| 目标 | 工作量 |
|---|---|
| 目标 1:OpenAI 真身上游下完美 | **0 — 已可上线** |
| 目标 2:任意上游 + Codex CLI 默认 stateful 用法 | **1-2 个月**(网关侧 1-2 周新增 + 下游 1-2 月关键路径) |
