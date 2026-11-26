# 网关企业级能力 Gap 分析（对照 LiteLLM 与三家厂商多 endpoint 真相）

**日期**：2026-05-11
**状态**：调研 / 现状分析（非实施 spec）
**涉及仓库**：`tokenplatform-gateway`
**关联文档**：
- `docs/超越超越.md`（已删）/ `必要.md`（团队自标 roadmap）
- `tokenplatform-gateway/docs/TODO.md`
- `tokenplatform-gateway/docs/网关待办清单_LiteLLM对齐与协议兼容_2026-05-06.md`
- `tokenplatform-gateway/docs/平台海外部署...md`

---

## 0. 文档定位

本文回答两个问题：

1. **三家主流 LLM 厂商（OpenAI / Anthropic / GLM）"国内 vs 国际"双 API 的真相到底是什么**，业界开源代理 LiteLLM 怎么适配
2. **我们的网关作为"企业级 token 转发"，对照 LiteLLM 与企业级网关行业基线，应该具备但目前没有的能力是哪些**

本文不是实施 spec，**不规定怎么做、不规定排期**。它只整理事实与差距，作为后续若干 spec 的输入。

下游若要把任意一项 gap 转成实施 spec，请单独立项、走 brainstorming → writing-plans 流程。

---

## 1. 范围与不在范围

### 1.1 在范围

- 三家厂商（OpenAI / Anthropic / GLM）调用路径与能力差异的事实摘要
- LiteLLM 的 provider 抽象方式与 capability matrix 表达
- 网关本仓库（`tokenplatform-gateway`）provider 抽象层、51 项企业级能力的现状清查
- Gap 分级（P0 / P1 / P2 / 不在范围）

### 1.2 不在范围

- 任何 gap 的实施方案、设计、字段定义、排期
- 控制面 / 计费 / 支付的相关讨论（见 `2026-05-11-stripe-topup-mvp.md` 等独立文档）
- 模型路由策略本身的优化（这是另一条线）

---

## 2. 三家厂商多 endpoint 真相

### 2.1 OpenAI

| 维度 | 事实 |
|---|---|
| 官方 base URL | `https://api.openai.com/v1/` |
| 鉴权 | `Authorization: Bearer` |
| 大陆可达性 | **不在 supported countries** — 从大陆访问不在官方支持范围内，账号可能被封 |
| 中国版 API | **没有** |
| **进入中国的合法通道** | Azure OpenAI（全球）+ Azure China 21Vianet |

**Azure OpenAI（全球）与原生 OpenAI 的差异**：

- 传统部署式 endpoint：`https://{resource}.openai.azure.com/openai/deployments/{deployment-id}/chat/completions?api-version=2024-10-21`
- 2025-08 起 v1 形态：`https://{resource}.openai.azure.com/openai/v1/...`，`api-version=preview` 用于 preview
- 鉴权：`api-key` header（非 `Authorization: Bearer`），同时支持 Entra ID token
- model 字段填 **deployment ID**，不是模型名
- 响应多 `content_filter_results` / `prompt_filter_results` 字段
- **能力滞后**：Responses API、Assistants API、Realtime/Audio 在 Azure 上多以 preview 形式跟进，比原生晚数周到数月

**Azure China 21Vianet**：物理隔离实例，由世纪互联运营，`.azure.cn` 域名族，与全球 Azure **不互通**。Azure OpenAI on 21Vianet 是否 GA 文档未明确。

**来源**：
- [OpenAI supported countries](https://developers.openai.com/api/docs/supported-countries)
- [Azure OpenAI REST reference](https://learn.microsoft.com/en-us/azure/ai-services/openai/reference)
- [Azure OpenAI v1 lifecycle](https://learn.microsoft.com/en-us/azure/foundry/openai/api-version-lifecycle)
- [Azure China availability](https://learn.microsoft.com/en-us/azure/china/concepts-service-availability)

### 2.2 Anthropic

| 维度 | 事实 |
|---|---|
| 官方 base URL | `https://api.anthropic.com/v1/messages` |
| 鉴权 | `x-api-key` + `anthropic-version` header |
| 大陆可达性 | **不在 supported regions** — 返回 400 "Access to Anthropic models is not allowed from unsupported countries" |
| 中国版 API | **没有** |
| **三套合法调用路径** | 原生 / AWS Bedrock / GCP Vertex |

**三套路径的 schema 差异**：

| 维度 | 原生 Messages | AWS Bedrock | GCP Vertex |
|---|---|---|---|
| Endpoint | `api.anthropic.com/v1/messages` | `bedrock-runtime.{region}.amazonaws.com` 上的 `InvokeModel` / `Converse`；4.5 起也有 `bedrock-mantle...../anthropic/v1/messages` | `{LOC}-aiplatform.googleapis.com/v1/projects/{PROJ}/locations/{LOC}/publishers/anthropic/models/{MODEL}:rawPredict` |
| **model 位置** | body | body（modelId 形如 `anthropic.claude-sonnet-4-6`，跨区推理加 `us.` 前缀） | **URL（不在 body）** |
| `anthropic_version` | header | body | body，**必填 `vertex-2023-10-16`** |
| 鉴权 | `x-api-key` | SigV4 / `AWS_BEARER_TOKEN_BEDROCK` | GCP ADC |
| Payload 上限 | 默认 | 默认 | **30 MB** |
| 区域加价 | — | — | global/多区 +10% |

**能力差异（原生 ≫ Bedrock ≈ Vertex）**：

- **Files API**：仅原生（beta header `files-api-2025-04-14`）
- **Managed Agents**（Sessions / Agents / Environments）：仅原生
- **MCP Connector**（`mcp_servers` 参数）：仅原生
- **Memory Tool**：仅原生
- **自动 prompt caching**：原生 + Azure AI Foundry preview 有；Bedrock / Vertex 还要手动 `cache_control`
- **1-hour TTL cache**：Bedrock 限 4.5/4.6 系列；原生全模型
- **Extended thinking / computer use / tool use**：三套都有但 Bedrock / Vertex 滞后数周

**来源**：
- [Anthropic supported countries](https://www.anthropic.com/supported-countries)
- [Claude on Bedrock](https://docs.aws.amazon.com/bedrock/latest/userguide/model-parameters-claude.html)
- [Claude on Vertex AI](https://docs.cloud.google.com/vertex-ai/generative-ai/docs/partner-models/claude)
- [Vertex prompt caching](https://docs.cloud.google.com/vertex-ai/generative-ai/docs/partner-models/claude/prompt-caching)
- [Prompt caching docs](https://docs.anthropic.com/en/docs/build-with-claude/prompt-caching)

### 2.3 GLM / 智谱 AI

| 维度 | 事实 |
|---|---|
| 国内 base URL | `https://open.bigmodel.cn/api/paas/v4/` |
| 海外 base URL | `https://api.z.ai/api/paas/v4/` |
| 协议 | OpenAI 兼容（路径形状） |
| 官方 SDK | `ZhipuAiClient`（国内）/ `ZaiClient`（海外），方法相同、URL 不同 |
| 鉴权双轨 | 简单 API Key（`Bearer YOUR_KEY`）/ JWT 自签（HS256，`{api_key, exp, timestamp}`，`sign_type: SIGN`）—— **共用同一 endpoint** |
| Coding 专用 endpoint（订阅制） | OpenAI 兼容：`/api/coding/paas/v4`；Anthropic Messages 兼容：`/api/anthropic`（给 Claude Code 类工具用） |
| 能力端点分裂 | chat `/chat/completions`；视频 `/videos/generations` + 异步轮询 `/videos/{id}`；图片、embedding、ASR 各自路径 |
| 海外云通道 | **AWS Bedrock 上线 GLM 4.7**（与 Kimi K2.5、DeepSeek、Qwen3 一同发布），走 Bedrock Converse，modelId 形如 `zai.glm-...` |

**来源**：
- [BigModel API 概览](https://docs.bigmodel.cn/cn/guide/develop/http/introduction)
- [BigModel OpenAI 兼容](https://docs.bigmodel.cn/cn/guide/develop/openai/introduction)
- [Z.ai Python SDK](https://github.com/zai-org/z-ai-sdk-python)
- [GLM-4.5 docs](https://docs.bigmodel.cn/cn/guide/models/text/glm-4.5)
- [AWS Bedrock GLM/Kimi 上架](https://dev.to/aws-builders/aws-silently-releases-kimi-k25-and-glm-47-models-to-bedrock-1514)

### 2.4 综合观察

- "**国内 vs 海外**"在不同厂商里是**不同性质**的事：
  - OpenAI：没"国内 API"概念，只有 Azure 全球 / Azure China / 第三方代理
  - Anthropic：没"国内 API"概念，只有官方 + AWS + GCP 三条路
  - GLM：官方就分国内 / 海外两个站 + AWS Bedrock 第四条路
  - 国内其他厂（DeepSeek / Qwen / Kimi / Doubao）：基本"国内一个域名 + 海外通过 SiliconFlow / OpenRouter / Together 等转售"
- 强行在数据模型里抽一个 `region: cn|global` 字段会把这四种情况硬塞进一个模型，最后还是 if-else
- "**同 provider 两套 API**"这个抽象本身可能是个伪命题——schema 差异（model 字段位置、鉴权、能力子集）大到不值得做共同抽象层

---

## 3. LiteLLM 的适配方式

### 3.1 核心策略

把"同一家厂商的不同 endpoint"当**平级独立 provider id**，而不是"一个 Anthropic 接口下挂三个 endpoint"。

| 实体 | 平级独立 provider id |
|---|---|
| OpenAI 家族 | `openai` / `azure` / `azure_ai`（Foundry） |
| Anthropic 家族 | `anthropic` / `bedrock` / `vertex_ai` |
| 模型名前缀决定走哪条路 | `bedrock/anthropic.claude-...` / `vertex_ai/claude-...` / `anthropic/claude-...` |

### 3.2 代码结构

- `litellm/llms/<provider>/` 各自一套 `chat/transformation.py`、`chat/handler.py`、`common_utils.py`
- **Bedrock 上的 Claude** 走 `litellm/llms/bedrock/chat/invoke_transformations/anthropic_claude3_transformation.py`
- 与 `litellm/llms/anthropic/chat/transformation.py` 是**两份独立代码、有意复制**
- 理由：Bedrock 的 InvokeModel / Converse payload 与原生 Messages 差异够大，不值得抽公共层

### 3.3 endpoint 覆盖机制

- **不同 provider id 是一等机制**：`openai` vs `azure` vs `bedrock` vs `vertex_ai` 平级
- **`api_base` 覆盖是二等机制**：同 provider 内换区域
- **OpenAI 兼容捷径**：`model="openai/xxx"` + `api_base=...` 直通任意 OpenAI 兼容后端
- **四套参数空间不统一**：
  - Azure 走 `api_base`
  - Bedrock 走 `aws_bedrock_runtime_endpoint` + `aws_region_name`
  - Vertex 走 `vertex_location` + `vertex_project`
  - OpenAI 兼容走 `api_base`

### 3.4 Capability Matrix

- 单一中央文件：[`model_prices_and_context_window.json`](https://github.com/BerriAI/litellm/blob/main/model_prices_and_context_window.json)
- 索引：`(model, litellm_provider) → metadata`
- 字段：`litellm_provider`、`mode`、`max_input_tokens`、定价 + `supports_function_calling` / `supports_vision` / `supports_prompt_caching` / `supports_reasoning` / `supports_response_schema` / `supports_audio_input` / `supports_web_search` / `supports_pdf_input` 等 boolean
- 在线 catalog：`https://api.litellm.ai/model_catalog`

### 3.5 国内厂商支持

- **DeepSeek**：native provider（`deepseek/` 前缀），支持 reasoning 模式
- **Qwen / Moonshot / Zhipu / MiniMax / Baichuan / Doubao**：多数走"OpenAI 兼容 + 自定义 `base_url`"路线
- **GLM / Kimi**：同时可经 Bedrock 走（Bedrock Converse）
- **z.ai vs open.bigmodel.cn 双 base URL**：没看到 LiteLLM 内置默认值；使用方自己设 `api_base`

### 3.6 已知坑

- **Issue #10868**：Azure response/transformation 只认 api key，Azure AD token 路径缺失，区域 endpoint 凭据切换不顺
- **Issue #19510**：Azure AI Foundry 部署的 Responses 模型，LiteLLM 仍硬走 `/chat/completions`，路径未自动切换
- 未查到针对"AWS 中国区 cn-north / Azure China .azure.cn"的明确支持 issue
- **Unmapped model 问题**：模型不在 JSON 里 `get_model_info` / `supports_vision` 直接抛 ValueError，影响 Router 预检；自定义/私有 deployment 必须先把条目加进 JSON
- **Capability matrix 粒度不到 endpoint 层**：同一模型在 Bedrock vs Vertex vs Anthropic 的 Files API / auto caching / 1-hour TTL / MCP connector 能力差异，靠单层 boolean 表达不出
- **Provider 间代码复用低**：`anthropic/` 和 `bedrock/chat/invoke_transformations/anthropic_*` 是两份独立 transformation，schema 演进时容易漂移

**来源**：
- [LiteLLM Providers](https://docs.litellm.ai/docs/providers)
- [LiteLLM Bedrock](https://docs.litellm.ai/docs/providers/bedrock)
- [LiteLLM Azure](https://docs.litellm.ai/docs/providers/azure/)
- [Adding OpenAI-Compatible Providers](https://docs.litellm.ai/docs/contributing/adding_openai_compatible_providers)
- [model_prices JSON](https://github.com/BerriAI/litellm/blob/main/model_prices_and_context_window.json)
- [Issue #10868](https://github.com/BerriAI/litellm/issues/10868)
- [Issue #19510](https://github.com/BerriAI/litellm/issues/19510)
- [DeepWiki Anthropic+Bedrock](https://deepwiki.com/BerriAI/litellm/2.4.3-anthropic-and-aws-bedrock-integration)

---

## 4. 网关 Provider 抽象现状

### 4.1 五个核心目录的分工

| 目录 | 角色 | 关键文件 |
|---|---|---|
| `internal/providercaps/` | Provider 能力声明（参数支持矩阵） | `registry.go`、`types.go`、`openai.go`、`openai_compatible.go`、`anthropic.go`、`gemini.go` |
| `internal/providerprofile/` | Provider 配置档案与路由绑定 | `profile.go`、`registry.go`、`builtin_*.go` |
| `internal/upstream/` | 请求/响应适配器（HTTP 组装 + 格式转换） | `adapter.go`、`adapter_openai.go`、`adapter_anthropic.go`、`adapter_gemini.go`、`adapter_azure.go`、`adapter_zhipu.go`、`bundle_templates.go` |
| `internal/convert/` | 协议体转换（StandardRequest ↔ Provider 格式） | `openai.go`、`anthropic.go`、`gemini.go` |
| `internal/model/` | 内部统一格式定义 | `provider.go`、`standard.go` |

### 4.2 当前支持的 13 个 provider

| Provider ID | 协议类型 | 关键文件 | 备注 |
|---|---|---|---|
| `openai` | OpenAI 兼容 | `providercaps/openai.go` | 基准协议 |
| `deepseek` | OpenAI 兼容 | `providercaps/openai_compatible.go:9–17` | 共享 OpenAI adapter |
| `kimi` | OpenAI 兼容 | `providercaps/openai_compatible.go:19–27` | 共享 OpenAI adapter |
| `hunyuan` | OpenAI 兼容 | `providercaps/openai_compatible.go:29–37` | 共享 OpenAI adapter |
| `qwen` | OpenAI 兼容 | `providercaps/openai_compatible.go:39–47` | 共享 OpenAI adapter |
| `cohere` | OpenAI 兼容 | `providercaps/openai_compatible.go:49–57` | 共享 OpenAI adapter |
| `mistral` | OpenAI 兼容 | `providercaps/openai_compatible.go:59–67` | 共享 OpenAI adapter |
| `groq` | OpenAI 兼容 | `providercaps/openai_compatible.go:69–77` | 共享 OpenAI adapter |
| `doubao` | OpenAI 兼容 + 特殊 URL | `providercaps/openai_compatible.go:82–89` / `upstream/adapter_doubao.go` | 独立 bundle（URL `/api/v3/`） |
| `azure` | Azure OpenAI 特殊 | `providercaps/openai_compatible.go:103–112` / `upstream/adapter_azure.go` | 独立 bundle（URL 含 deployment、`api-key` header） |
| `zhipu` | GLM + JWT Auth | `providercaps/openai_compatible.go:94–101` / `upstream/adapter_zhipu.go` | 独立 bundle（协议 ProtocolGLM、JWT 签名） |
| `anthropic` | Anthropic Messages | `providercaps/anthropic.go` / `upstream/adapter_anthropic.go` | 独立 bundle |
| `gemini` | Gemini generateContent | `providercaps/gemini.go` / `upstream/adapter_gemini.go` | 独立 bundle |

**未实现**：Bedrock、Vertex、Wenxin（`docs/TODO.md` 明确"v0.1 不做"）。

### 4.3 Provider 接口

`internal/upstream/adapter.go:20–51`：

```
RequestAdapter:    BuildRequest(plan model.AttemptPlan, std *model.StandardRequest) (*http.Request, error)
RawRequestAdapter: BuildRequestRaw(plan model.AttemptPlan, body []byte) (*http.Request, error)  // 可选快路径
ResponseAdapter:   ParseResponse / ParseEvent → *model.StandardResponse / *model.StandardStreamEvent
```

### 4.4 同 provider 两套 API 的现状处理

- `openai` vs `azure`：**已分离为两个 provider id + 独立 AdapterBundle**
- `openai` vs `doubao`：**已分离**（URL `/api/v3/` 差异）
- `openai` vs `zhipu`：**已分离**（JWT 鉴权）
- `anthropic` vs Bedrock-Anthropic / Vertex-Anthropic：**未实现**
- 国内 vs 海外双站（GLM 国内/z.ai、DeepSeek 国内/海外转售等）：**没有 region/variant 字段机制**，仅靠 `Provider.BaseURL` 配置切换

### 4.5 团队自标 gap（来自 `docs/TODO.md` / `docs/网关待办清单_LiteLLM对齐与协议兼容_2026-05-06.md` / `docs/平台海外部署...md`）

| Gap | 文件 | 状态 |
|---|---|---|
| Bedrock / Vertex 适配 | docs/TODO.md:349–363 | v0.1 不做 |
| 国内/海外双 API 端点管理 | docs/平台海外部署...md | Phase 2 |
| Capability matrix / 硬约束 | 无显式矩阵，仅 `ParamRenames` | Phase 2 |
| Azure `api-version` 配置化 | docs/网关待办清单...md:44 (#101) | 待启动 |
| Zhipu JWT 缓存 | docs/网关待办清单...md:44 (#100) | 待启动 |
| Anthropic `service_tier` 透传 | docs/网关待办清单...md:45 (#104) | 待启动 |

---

## 5. 网关 51 项企业级能力清查

### 5.1 划清楚——已经赢的强项

下面这些是 LiteLLM / Portkey 等开源方案要么没有要么做得不如我们的，**不是 gap，但容易被低估**：

| 能力 | 我们 | LiteLLM |
|---|---|---|
| **三维限流**（RPM × TPM × 并发，原子 Lua 实现） | ✅ 三维 + 三层（pre-auth / 鉴权 / provider-model） | 🟡 RPM/TPM 二维，无并发硬限 |
| **熔断多层 scoped CB** | ✅ key-route / account-model / provider-model / provider-endpoint 四层 + Prometheus 暴露 | ❌ 无 |
| **token 计费精算** | ✅ fresh input / cache hit / cache write / reasoning 四档 | 🟡 input/output 二档 |
| **多租户层级** | ✅ workspace → tenant → key 四级 + 每级独立 budget/quota/whitelist | ❌ key-only |
| **跨协议入站** | ✅ OpenAI SDK 调 Anthropic 模型自动翻译 | ❌ 入站只认 OpenAI |
| **金额预扣 + 结算两阶段** | ✅ `amount_reserve_evaluator` → `finalizer_amount` | ❌ 事后扣 |

**认知校准**：核心数据面（鉴权→限流→路由→成本结算）比开源 LLM 网关成熟得多。差距不在"基本能力"，在企业级特性的边缘和广度。

### 5.2 51 项分类清单

**A. 路由与可靠性**

| # | 项 | 状态 | 备注 |
|---|---|---|---|
| 1 | Fallback chain | 🟡 部分 | `internal/dispatch/executor.go`；跨 provider fallback 受 `crossProviderFallbackAllowed` 限制；无显式优先级配置 |
| 2 | Load balancing | ✅ | 加权随机 + 延迟感知；`internal/routing/weighted_selector.go`、`latency_selector.go` |
| 3 | Retry policy | ✅ | 指数退避（500ms-8s + 750ms 抖动）；`internal/dispatch/executor.go:25–29` |
| 4 | Circuit breaker | ✅ | 四层 scoped CB；`internal/runtime/scoped_cb.go:14–31`；Prometheus `gw_circuit_breaker_state{scope}` |
| 5 | Latency-aware routing | ✅ | EWMA + TTL；`internal/routing/latency_tracker.go` |

**B. 限流与配额**

| # | 项 | 状态 | 备注 |
|---|---|---|---|
| 6 | Per-key/user/tenant 限流 | ✅ | RPM/TPM/并发三维 + 三层（pre-auth + 鉴权 + provider-model）；`internal/auth/quota_policy_evaluator.go` 用 Redis Lua 原子 check+reserve |
| 7 | Token budget | ❌ | 2026-05-14 B8 重构后 `amount_reserve_evaluator.go` + `finalizer_amount.go` 全删,网关不再做两阶段预扣 + 精算;成本结算改由控制面负责 |
| 8 | Spend cap | ❌ | 2026-05-14 删除 `balance_guardrails.go` 后无门槛告警 + 无网关侧花费上限;同上交由控制面 |
| 9 | Per-model 配额 | ✅ | `internal/providerctl/model_rpm_gate.go` / `model_tpm_gate.go` |

**C. 计费与成本**

| # | 项 | 状态 | 备注 |
|---|---|---|---|
| 10 | 实时 token cost calculation | ✅ | `internal/cost/cost.go` 四档计价（fresh input / cache hit / cache write / reasoning） |
| 11 | Pricing table | ✅ | KeyMeta.ModelPrices；Redis Pub/Sub 热同步 |
| 12 | Cost attribution | ✅ | 维度：workspace / key / provider / model / account；`internal/observe/request_event_builder.go` |
| 13 | Budget alerts | 🟡 | 计算存在（`balance_guardrails.go:34–36`），**无告警渠道**（邮件/webhook/Slack） |

**D. 多租户**

| # | 项 | 状态 | 备注 |
|---|---|---|---|
| 14 | Team/org/user 模型 | ✅ | 2026-05-13 B 方案 Phase 3 重构后 KeyMeta 用 `ScopeAttrs map[string]string` 承载维度,典型键 `tenant_id` / `workspace_id` / `app_id` 由控制面下发,gateway 内部不再有 typed 字段 |
| 15 | **Virtual key** | ❌ | Key 直接映射厂商真 Key |
| 16 | Per-team budget / rate limit / model whitelist | ❌ | `tenant_bucket_checker.go` 已改名 `tenant_limiter.go` 且改为 no-op(等 tenant 运行时策略回归);model whitelist 仍生效,budget/rate limit 等待重新接入 |
| 17 | Per-user analytics | ✅ | RequestEvent 含 user / workspace / key 维度；Kafka / Redis Streams 异步发送 |

**E. 安全与合规**

| # | 项 | 状态 | 备注 |
|---|---|---|---|
| 18 | API key 加密存储 | ✅ | `internal/infra/kms.go` 支持 AWS KMS + `enc:{base64}` 前缀；开发环境明文 fallback |
| 19 | PII 脱敏 | 🟡 | 只做 provider 名脱敏（`internal/response/sse_disclosure_writer.go` + `internal/configsync/disclosure.go`）；**请求/响应正文未脱敏** |
| 20 | Prompt injection detection | ❌ | |
| 21 | Content moderation | ❌ | |
| 22 | **审计日志** | ❌ | `docs/TODO.md` 明确"v0.1 不含" |
| 23 | Data residency | ❌ | |

**F. 可观测**

| # | 项 | 状态 | 备注 |
|---|---|---|---|
| 24 | Request/response logging | ✅ | 选择性开启；`internal/observe/emitter.go`、`kafka_emitter.go`、`redis_stream_emitter.go` |
| 25 | Token usage metrics | ✅ | input/output 分开，cache 三档独立计数 |
| 26 | Cache hit ratio | ✅ | RequestEvent 含 `cache_hit_tokens / cache_write_tokens / input_tokens` |
| 27 | Latency percentiles | ✅ | Prometheus Histogram `gw_request_duration_seconds`、`gw_provider_latency_seconds` |
| 28 | **OpenTelemetry tracing** | ❌ | `docs/TODO.md` Phase 2 |
| 29 | Error rate by provider | ✅ | Prometheus `gw_provider_requests_total{provider, status_class}` |
| 30 | Built-in dashboards | ❌ | 仅 Prometheus 暴露，无 Grafana template |

**G. Prompt 工程**

| # | 项 | 状态 | 备注 |
|---|---|---|---|
| 31 | Prompt template management | ❌ | |
| 32 | Prompt caching | 🟡 | Anthropic `cache_control` / Gemini `caching` **原样透传**；网关层面无主动缓存 |
| 33 | Semantic caching | ❌ | |
| 34 | Embedding caching | ❌ | |
| 35 | Conversation state | 🟡 | 仅支持 OpenAI Responses stateful API；`internal/model/standard.go:105–119` |

**H. 模型能力**

| # | 项 | 状态 | 备注 |
|---|---|---|---|
| 36 | Function calling / tool use | ✅ | 跨协议工具调用标准化；`internal/model/standard.go:38–39` |
| 37 | Vision / multimodal | ✅ | `image_url` 标准化；Base64 inlineData 自动转换 |
| 38 | Streaming | ✅ | SSE 标准化；`internal/upstream/sse_transport.go` |
| 39 | Embeddings | ✅ | `internal/ingress/decoder_embedding.go`、`internal/upstream/adapter_*_embed.go` |
| 40 | Image generation | ❌ | `docs/TODO.md` Phase 1 不做 |
| 41 | Audio (TTS/ASR) | ❌ | `docs/TODO.md` Phase 2 不做 |
| 42 | Files API | ❌ | |
| 43 | Batch API | ❌ | |

**I. 部署与运维**

| # | 项 | 状态 | 备注 |
|---|---|---|---|
| 44 | 私有化部署 | ✅ | 独立二进制 + 仅依赖 Redis（可选 KMS）+ Docker |
| 45 | HA / multi-region | 🟡 | 单实例 HA OK；多区域部署套件没有 |
| 46 | Config hot reload | ✅ | Redis Pub/Sub 订阅；`internal/runtime/config_subscriber.go` |
| 47 | A/B testing / canary | ❌ | |
| 48 | Multi-cluster | ❌ | |

**J. 开发者体验**

| # | 项 | 状态 | 备注 |
|---|---|---|---|
| 49 | OpenAI SDK 入站兼容 | ✅ | `POST /v1/chat/completions` + `/v1/embeddings`；4 种 Auth 格式 |
| 50 | Anthropic SDK 入站兼容 | ✅ | `POST /v1/messages` 原生支持；T13 已完成 |
| 51 | 跨协议路由 | ✅ | 用 OpenAI SDK 调 Anthropic / Gemini 模型；`internal/routing/normalizer.go` |

---

## 6. Gap 分级

### 6.1 🔴 P0 · 企业级硬要求，缺了过不了 procurement

| Gap | 现状 | 影响 |
|---|---|---|
| **审计日志** | ❌（`docs/TODO.md` 明确"v0.1 不做"） | SOC 2 / ISO 27001 / 等保都要求"who-did-what-when"溯源。卖给金融、医疗、央国企卡死。 |
| **PII 脱敏（请求体内容级）** | 🟡 只做 provider 名脱敏 | GDPR / 个保法要求。Prompt 含身份证、手机号、病历时网关要能掩码或拒绝。 |
| **Virtual Key**（密钥代理） | ❌ Key 直接映射厂商真 Key | 企业级 LLM 网关标志特性。租户用 `vk_xxx` 调网关，网关再用真 key 调上游——租户不接触上游 key。LiteLLM / Portkey / Helicone 都有。 |
| **BYOK**（自带 API Key） | ❌（`docs/TODO.md` 标 Phase 1 不做） | 大客户要求"上游账单走我自己的 Anthropic/OpenAI 合同"。Virtual Key 的反向能力。 |
| **同 provider 多 endpoint** | 🟡 Azure/Doubao/Zhipu 做了，**Anthropic-Bedrock / Anthropic-Vertex / GLM-海外站 / 国内通用厂商海外通道全缺** | 跨国部署必然撞——Anthropic 在大陆要走 Bedrock，OpenAI 要走 Azure，GLM 海外要走 z.ai。没有这层抽象，每加一条通道改一堆代码。 |
| **Capability Matrix** | ❌ 只有参数级 `ParamRenames`，没有 `(provider, model, endpoint) → capability` 三维表 | 客户端打 vision/tool/audio/cache_control 调用前要能预检。LiteLLM 的 `model_prices_and_context_window.json` 是行业事实标准，我们没对应物。 |

### 6.2 🟡 P1 · 企业级标配，缺了被竞品 demo 压一头

| Gap | 现状 | 影响 |
|---|---|---|
| **OpenTelemetry tracing** | ❌（`docs/TODO.md` Phase 2） | 大客户 APM 栈（Datadog / Honeycomb / New Relic）都吃 OTEL。只有 Prometheus metric 看不到单条请求 trace。 |
| **Budget alerts** | 🟡 有计算，**无告警渠道** | 余额跌破阈值要主动通知。 |
| **跨 provider Fallback Chain** | 🟡 受限制，无显式优先级配置 | LiteLLM Router 的招牌特性。多模型企业客户必问。 |
| **Multi-region HA** | 🟡 单实例 HA OK，**多地域部署套件没有** | 跨国客户要数据驻留 + 区域故障切换。 |
| **Prompt Template 管理** | ❌ | 企业要管"prompt 资产"——版本、审批、A/B。Helicone / Langfuse 都做了。 |
| **A/B testing / Canary** | ❌ | 新模型灰度上线、prompt 改版灰度。 |

### 6.3 🟢 P2 · 锦上添花 / 业务驱动

| Gap | 现状 | 业务条件 |
|---|---|---|
| **Semantic Caching** | ❌ | 流量大、问题重复率高的客户才有 ROI |
| **Files API / Batch API** | ❌ | 客户用 OpenAI Assistants / Batch 流量时才需要 |
| **Content Moderation**（接入 OpenAI Moderation / Azure Content Safety） | ❌ | 面向 C 端开发者的 SaaS 客户才有强需求 |
| **Prompt Injection Detection** | ❌ | 同上 |
| **Image / TTS / ASR** | ❌（`docs/TODO.md` Phase 1/2 不做） | 多模态客户驱动 |
| **Embedding caching** | ❌ | 向量库重复构建场景 |
| **Built-in Grafana dashboards** | ❌ | 工具型产物，可以最后补 |

### 6.4 不在 gap 里——明确 punt 掉的

| 项 | 为什么不算 gap |
|---|---|
| 百度 Wenxin / Bedrock / Vertex 适配 | `docs/TODO.md` 写"v0.1 不做"，是路径选择不是能力缺失 |
| Image / Audio 生成 | 同上，且需求未到 |

> **更正(2026-05-17)**:Idempotency-Key 早期标"v0.1 不做",但实际已实装 —
> `internal/auth/idempotency_checker.go` + `IdempotencyReplayError` 在 dispatch
> 主链路生效,不再是 punt 项。

---

## 7. Provider 多 endpoint 单独展开

### 7.1 业界主流模式

LiteLLM / OpenRouter / Portkey 一致：把"同厂商不同 endpoint"当**平级独立 provider id**。不是"一个 Anthropic 接口下挂三个 endpoint"。

### 7.2 三家厂商的路径数对照

| 厂商 | 路径数 | 我们现状 | LiteLLM 现状 |
|---|---|---|---|
| Anthropic | 3（native / Bedrock / Vertex） | 1（仅 native） | 3 个独立 provider id |
| OpenAI | 3（OpenAI / Azure 全球 / Azure 21Vianet） | 2（OpenAI + Azure 全球） | 3 个独立 provider id |
| GLM | 3（bigmodel.cn / z.ai 海外 / AWS Bedrock GLM 4.7） | 1（zhipu，BaseURL 切换） | OpenAI 兼容路径 + 自定义 base_url |
| DeepSeek / Qwen / Kimi 等 | 1-2（国内 + 海外转售） | 1 | native 或 OpenAI 兼容 |

### 7.3 Capability Matrix 维度

LiteLLM 都没做好的：同一个 model（如 `claude-sonnet-4-6`），在 native 上有 Files API、自动 prompt caching、MCP connector，在 Bedrock 上没有 Files API、需要手动 `cache_control`，在 Vertex 上 model 在 URL 里、payload 上限 30MB。这种 endpoint-level 差异需要：

```
(provider, model, endpoint) → capability_set
```

而不是 LiteLLM 那个：

```
(provider, model) → boolean
```

二维。

### 7.4 给咱们的技术形态参考（非实施 spec）

- `providerprofile` 把 `endpoint variant` 显式建模——`anthropic.native` / `anthropic.bedrock.us-east-1` / `anthropic.vertex.us-central1` 平级 ID
- `providercaps` 升级一维（参数 rename）→ 多维（参数 × 工具 × 缓存 × 流式 × 多模态）
- `routing/planner.go` 选 endpoint 时考虑 capability 约束（请求带 `tools` 时排除不支持 tool 的 endpoint）

---

## 8. 最终硬 Gap 清单

按企业级 LLM 网关的"硬门槛"，**必须补齐才能称"企业级"**的 7 项：

1. **审计日志** — 合规必备
2. **Virtual Key** — 企业级 LLM 网关标志特性
3. **BYOK** — 大客户合同要求
4. **PII 脱敏（内容级）** — 合规必备
5. **同 provider 多 endpoint + Capability Matrix** — 跨国部署必备
6. **OpenTelemetry tracing** — 企业可观测标配
7. **跨 provider Fallback Chain** — 多模型客户必问

**有则加分**的 5 项：

8. Budget alerts 告警渠道
9. Multi-region HA
10. Prompt template 管理
11. A/B / Canary
12. Semantic caching

**目前不必焦虑**（PMF 没到 / 业务未驱动）的 4 项：

13. Files / Batch API
14. Content moderation / Injection detection
15. Image / Audio
16. Embedding caching

---

## 9. 一句话总结

**核心数据面比开源方案成熟，但企业级特性的"边缘和广度"全面落后**——审计 / Virtual Key / BYOK / PII / 多 endpoint / OTEL 这六项是真正的硬 gap。先补这六个，"企业级 token 转发"的标签才立得住；再往上是 Prompt 工程和多区域，那是销售驱动的 v2 议题。

---

## 10. 调研可信度声明

- **网关现状**（§4、§5）：基于本地代码逐文件 grep / 读，可信
- **三家厂商事实**（§2）：基于 WebSearch 抓官方文档摘要，未逐字核对原文；具体 API 版本号、字段名细节可能有 1-2 处偏差
- **LiteLLM 适配**（§3）：基于 docs.litellm.ai、GitHub repo 与 issue 列表摘要，未本地 clone 验证

任何一项 gap 要进入实施 spec 前，建议本地 clone 对应仓库或访问对应官方文档逐条复核。

---

## 11. 修订记录

| 日期 | 版本 | 变更 | 作者 |
|---|---|---|---|
| 2026-05-11 | v1.0 | 初版:三家厂商多 endpoint 调研 + LiteLLM 适配方式 + 网关 51 项能力清查 + 三级 gap 分析 | session-2026-05-11 |
| 2026-05-17 | v1.1 | 6 处失效引用更正 + 演进备注(见 §12) | session-2026-05-17 |

---

## 12. 2026-05-17 演进备注(6 天后)

v1.0 后 gateway 主线发生了 3 件影响本 gap 分析的事:

### 12.1 B 方案 Phase 3:KeyMeta typed 字段 → ScopeAttrs(2026-05-13)

`TenantID` / `WorkspaceID` / `AppID` 等 typed 字段从 KeyMeta 全删,改成
`ScopeAttrs map[string]string` 透明承载。Gateway 内部不再耦合具体业务维度
名,任意 scope 维度(`tenant_id` / `cost_center` / `env` ...)由控制面下发,
观测事件透传,policy/限流的 scope 匹配按 key 名查表执行。

**对 gap 分析的影响**:§5 #14 "Team/org/user 模型" 已更新引用。Per-team
逻辑暂时退化 — #16 状态从 ✅ 改 ❌(`tenant_limiter.go` 改成 no-op,等
"tenant 运行时策略"回归后再实装)。

### 12.2 B8 重构:网关侧成本结算下线(2026-05-14)

`internal/auth/amount_reserve_evaluator.go` + `internal/dispatch/finalizer_amount.go`
+ `internal/auth/balance_guardrails.go` 三处全删。**Token budget 预扣 / 精算 +
低水位告警**改由控制面 publisher → balance worker 链路负责。Gateway 仅出原始
UsageEvent,不再参与"花了多少钱"的逻辑决策。

**对 gap 分析的影响**:§5 #7 Token budget 从 ✅ 改 ❌;§5 #8 Spend cap
从 ✅ 改 ❌。注意:**这不代表平台没这两个能力**,只代表"网关不再做这件事";
完整平台视角看仍 ✅。

### 12.3 Provider Profile Builder 框架(2026-05-16)

`internal/providerprofile/builders.go` 引入 ProfileBuilder 数据驱动注册表,
替代旧 init() 硬编码列表。接新 OpenAI-compat vendor 现在 = 写配置;接新
协议族 = 加 1 个 builder。**对 gap 分析的 §4 provider 抽象描述无影响**(接口
和 provider 个数都没变,只是注册方式从代码改成数据)。

### 12.4 2026-05-17 当日 adapter 架构 M1 落地

`internal/upstream/protocol/` 包正式启用 — `ChatAdapter` / `EmbeddingAdapter`
接口 + Registry 二维矩阵 + OpenAI / Anthropic chat 平移到 `protocol/chat/`。
M2 P0-2 Doubao embed URL 修复;M3 P1-4 Zhipu Bearer auth 双轨已 ship。

**对 §6 P0/P1 gap 的影响**:
- P0 "同 provider 多 endpoint" 进度推进了一格(architecture 就位,M2/M3 后续
  PR 补 protocol),但仍 🟡。
- 其余 P0 / P1 / P2 状态均无变化。

### 12.5 仍 准确 的内容

- §2 三家厂商多 endpoint 真相事实
- §3 LiteLLM 适配方式
- §4.1 五个核心目录 + §4.3 Provider 接口签名
- §4.4 同 provider 两套 API 处理现状(Bedrock / Vertex / GLM 海外仍未实现)
- §4.5 团队自标 gap 表里的 Zhipu JWT 缓存 / Azure api-version / Anthropic
  service_tier 全部仍 pending
- §6 P0/P1 大部分 gap 分类(只有 punt 段 Idempotency 一条已修正)
- §7 / §8 / §9 完整有效
