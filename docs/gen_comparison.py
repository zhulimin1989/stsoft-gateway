"""
生成 LiteLLM vs tokenplatform-gateway 转发链路全维度对比 Excel
"""

from openpyxl import Workbook
from openpyxl.styles import (
    PatternFill, Font, Alignment, Border, Side, GradientFill
)
from openpyxl.utils import get_column_letter

wb = Workbook()

# ─── 样式定义 ───────────────────────────────────────────────
HEADER_BG   = "1F3864"   # 深蓝
SECTION_BG  = "2E75B6"   # 中蓝
SUB_BG      = "BDD7EE"   # 浅蓝
DONE_BG     = "E2EFDA"   # 浅绿  ✅ 已实现
PARTIAL_BG  = "FFF2CC"   # 黄     🟡 部分实现
MISSING_BG  = "FCE4D6"   # 浅红  ❌ 未实现
WHITE_BG    = "FFFFFF"

def hdr_style(cell, txt, bg=HEADER_BG, fg="FFFFFF", bold=True, size=11, wrap=False):
    cell.value = txt
    cell.fill = PatternFill("solid", fgColor=bg)
    cell.font = Font(bold=bold, color=fg, size=size)
    cell.alignment = Alignment(horizontal="center", vertical="center", wrap_text=wrap)

def sec_style(cell, txt, bg=SECTION_BG, fg="FFFFFF"):
    cell.value = txt
    cell.fill = PatternFill("solid", fgColor=bg)
    cell.font = Font(bold=True, color=fg, size=10)
    cell.alignment = Alignment(horizontal="left", vertical="center", wrap_text=True)

def sub_style(cell, txt, bg=SUB_BG, fg="000000"):
    cell.value = txt
    cell.fill = PatternFill("solid", fgColor=bg)
    cell.font = Font(bold=True, color=fg, size=10)
    cell.alignment = Alignment(horizontal="left", vertical="center", wrap_text=True)

def val_style(cell, txt, bg=WHITE_BG, bold=False, wrap=True):
    cell.value = txt
    cell.fill = PatternFill("solid", fgColor=bg)
    cell.font = Font(bold=bold, size=9)
    cell.alignment = Alignment(horizontal="left", vertical="top", wrap_text=wrap)

def status_cell(cell, status, detail=""):
    """status: 'done'|'partial'|'no'|'na'"""
    icons = {"done": "✅", "partial": "🟡", "no": "❌", "na": "—"}
    bgs   = {"done": DONE_BG, "partial": PARTIAL_BG, "no": MISSING_BG, "na": WHITE_BG}
    txt = icons.get(status, "?")
    if detail:
        txt = txt + "  " + detail
    cell.value = txt
    cell.fill = PatternFill("solid", fgColor=bgs.get(status, WHITE_BG))
    cell.font = Font(size=9)
    cell.alignment = Alignment(horizontal="left", vertical="top", wrap_text=True)

thin = Side(border_style="thin", color="CCCCCC")
def apply_border(cell):
    cell.border = Border(left=thin, right=thin, top=thin, bottom=thin)

def setup_sheet(ws, col_widths):
    for i, w in enumerate(col_widths, 1):
        ws.column_dimensions[get_column_letter(i)].width = w
    ws.row_dimensions[1].height = 36
    ws.freeze_panes = "A3"

def write_table_header(ws, row, cols):
    """cols: list of (text, bg, fg)"""
    for ci, (txt, bg, fg) in enumerate(cols, 1):
        c = ws.cell(row=row, column=ci)
        hdr_style(c, txt, bg=bg, fg=fg, size=10, wrap=True)
        apply_border(c)

# ════════════════════════════════════════════════════════════════
# Sheet 1 — 总览
# ════════════════════════════════════════════════════════════════
ws1 = wb.active
ws1.title = "00_总览"
setup_sheet(ws1, [28, 18, 18, 50])

ws1.merge_cells("A1:D1")
hdr_style(ws1["A1"], "LiteLLM vs tokenplatform-gateway 转发链路全维度对比  |  2026-04", size=13)

hdr_row = [
    ("维度", HEADER_BG, "FFFFFF"),
    ("LiteLLM", SECTION_BG, "FFFFFF"),
    ("我们的网关", SECTION_BG, "FFFFFF"),
    ("差距说明", HEADER_BG, "FFFFFF"),
]
write_table_header(ws1, 2, hdr_row)

overview_data = [
    # (dimension, litellm_status, our_status, gap_note, our_bg)
    # ─── 入站协议 ───
    ["【入站协议】", "", "", ""],
    ["OpenAI Chat Completions", "✅ 完整（chat/completions、text completions）", "✅ /v1/chat/completions", ""],
    ["Anthropic Messages API", "✅ /v1/messages（含 token count）", "✅ /v1/messages", ""],
    ["Google Gemini API", "✅ /v1beta/models/{m}:generateContent 等", "✅ 同路径", ""],
    ["Azure OpenAI 路径格式", "✅ /openai/deployments/{m}/chat/completions", "✅ 出站支持，入站仅OpenAI格式", "入站不支持Azure格式请求"],
    ["OpenAI Embeddings", "✅ /v1/embeddings", "✅ /v1/embeddings", ""],
    ["OpenAI Moderations", "✅ /v1/moderations", "❌", "未实现"],
    ["Images (生成/编辑)", "✅ /v1/images/generations 等", "❌", "v0.1 不含"],
    ["Audio TTS/STT", "✅ /v1/audio/speech + transcriptions", "❌", "v0.1 不含"],
    ["Rerank", "✅ /rerank, /v1/rerank, /v2/rerank", "❌", "v0.1 不含"],
    ["OCR", "✅ /v1/ocr", "❌", ""],
    ["Search", "✅ /v1/search", "❌", ""],
    ["Assistants/Threads", "✅ 完整 Assistants API", "❌", ""],
    ["Batch API", "✅ /v1/batches", "❌", "v0.1 不含"],
    ["Files API", "✅ /v1/files", "❌", ""],
    ["Fine-tuning", "✅ /v1/fine_tuning/jobs", "❌", ""],
    ["Responses API（新）", "✅ /v1/responses", "❌", ""],
    ["WebSocket Realtime", "✅ /v1/realtime", "❌", ""],
    ["MCP", "✅ /mcp, /v1/mcp/server", "❌", ""],
    ["A2A Agent", "✅ /a2a/{agent_id}", "❌", ""],
    ["Pass-through 透传", "✅ /bedrock/* /anthropic/* 等16条路径", "❌", ""],
    ["GET /v1/models", "✅", "✅ 含 AllowedModels 过滤", ""],
    # ─── 路由策略 ───
    ["【路由策略】", "", "", ""],
    ["simple-shuffle（随机/权重）", "✅ 支持 weight/rpm/tpm 加权", "❌ 无加权随机", "有 Priority 排序，无随机化"],
    ["least-busy（最少并发）", "✅ 实时 in-flight 计数选择", "❌", "数据有，无 Selector"],
    ["usage-based v1（最低 TPM/RPM 用量）", "✅ 滑动窗口，Redis 60s TTL", "❌", ""],
    ["usage-based v2（预调用检查+批量写入）", "✅ mget + pipeline + 预扣 RPM", "❌", ""],
    ["latency-based（最低延迟）", "✅ 10 样本滚动窗口，s/token", "❌", "TTFB已采集，无 Selector"],
    ["cost-based（最低成本）", "✅ 基于 model_cost 表", "❌", "无成本感知"],
    ["provider-budget-routing", "✅ 超预算后自动切换提供商", "🟡 BudgetGate 仅拦截，不切换", "只阻断，不路由"],
    ["tag routing（标签路由）", "✅ 支持 exact/regex/default/AND-OR", "❌", "Tags 字段有，路由层未读"],
    ["wildcard 模型匹配", "✅ 'databricks/*' 正则", "❌", "无通配符"],
    ["model alias（模型别名）", "✅ 含 hidden alias", "❌", "无别名机制"],
    ["fallback（同级切换）", "✅ per-model/通配符/default list，最多5层", "✅ 3次尝试+fallback_model（Level 3）", "我们更简单：固定3次+1个备用模型"],
    ["context_window fallback", "✅ 独立触发，立即切换", "❌", ""],
    ["content_policy fallback", "✅ 独立触发", "❌", ""],
    ["order-based fallback", "✅ deployment.order 字段", "🟡 priority 数字排序", "机制类似但不等价"],
    ["fixed_order（优先级排序）", "🟡 非标准，用 simple-shuffle 替代", "✅ FixedOrderSelector + FixedPrioritySelector", "我们的主策略"],
    # ─── 认证与安全 ───
    ["【认证与安全】", "", "", ""],
    ["Bearer Authorization 提取", "✅", "✅", ""],
    ["x-api-key 提取", "✅", "✅", ""],
    ["x-goog-api-key 提取", "✅", "✅", ""],
    ["?key= 查询参数", "✅ 部分路由", "✅", ""],
    ["Azure api-key 头", "✅ Ocp-Apim-Subscription-Key", "❌ 不支持该头", ""],
    ["JWT Auth（OIDC）", "✅ JWKS 验证，scope 映射 roles", "❌", ""],
    ["SSO / OAuth2", "✅ Google/企业 SSO + OAuth2 proxy", "❌", ""],
    ["Master key vs Virtual key", "✅ 分层 key 体系", "❌ 全部单层 KeyMeta", ""],
    ["Key 状态检查（active/suspended）", "✅", "✅ StatusChecker", ""],
    ["Key 过期检查", "✅ expires 字段", "✅ ExpiryChecker", ""],
    ["IP 白名单（Key 级）", "✅", "✅ IPWhitelistChecker（含CIDR）", ""],
    ["IP 黑名单（全局静态）", "✅", "✅ IPBlocklistChecker（含CIDR）", ""],
    ["IP 黑名单（动态 Redis）", "🟡 通过 DB 更新间接实现", "❌", "未实现 abuse_detector"],
    ["认证前 IP 限速（暴力扫Key）", "❌ 无专用 pre-auth IP limiter", "❌", "两者都缺，风险相同"],
    ["401/403 失败计数+自动封禁", "❌", "❌", ""],
    ["模型权限（AllowedModels）", "✅", "✅ ModelPermissionChecker", ""],
    ["Honey Key", "❌", "❌", ""],
    ["请求签名（AWS Sig V4）", "✅ 识别该格式", "❌", ""],
    # ─── 流控与限速 ───
    ["【流控与限速（用户侧）】", "", "", ""],
    ["Key 级 RPM", "✅", "✅ RPMChecker（FixedWindow）", ""],
    ["Key 级 TPM（预估）", "✅", "✅ TPMChecker（输入+估算输出）", ""],
    ["Key 级并发", "✅ max_parallel_requests", "✅ ConcurrencyChecker（INCR/DECR）", ""],
    ["Key 级 Quota（总 Token）", "✅ max_budget（USD）", "✅ QuotaAdmissionChecker（Lua原子预扣）", "我们用 Token，LiteLLM 用 USD"],
    ["Tenant/租户级 RPM/TPM", "✅ team + org 两级", "❌", "TenantID 有，但无聚合限速"],
    ["User 级限速", "✅ user tpm/rpm", "❌", ""],
    ["End-User 级限速", "✅ end_user_tpm/rpm", "❌", ""],
    ["Per-model per-key 限速", "✅ key_model_rpm_limit", "❌", ""],
    ["平台总限速（全局 RPM）", "✅ global_max_parallel_requests", "✅ PlatformLimiter（RPM+CC）", ""],
    ["动态限速（按实时用量重分配）", "✅ enterprise dynamic_rate_limiter_v3", "❌", "企业功能"],
    ["SSE 专用并发池", "❌（未专门分离）", "❌", "两者都缺"],
    ["Soft Budget（软限额告警不拦截）", "✅ soft_budget + alert", "❌", ""],
    # ─── 上游适配 ───
    ["【上游 Provider 适配（Chat）】", "", "", ""],
    ["OpenAI", "✅", "✅", ""],
    ["Anthropic", "✅", "✅", ""],
    ["Google Gemini / Vertex AI", "✅ 两者独立", "✅ Gemini（无 Vertex AI）", ""],
    ["Azure OpenAI", "✅", "✅", ""],
    ["AWS Bedrock", "✅", "❌", ""],
    ["AWS SageMaker", "✅", "❌", ""],
    ["DeepSeek", "✅", "✅", ""],
    ["Moonshot / Kimi", "✅", "✅", ""],
    ["字节跳动 Doubao / VolcEngine", "✅（含 embedding）", "✅（仅 chat）", "我们缺 Doubao embedding"],
    ["阿里 Qwen（通义千问）", "✅ dashscope（含 qwen3）", "✅", ""],
    ["腾讯混元", "❌（无专属适配）", "✅", "LiteLLM 反而没有"],
    ["智谱 GLM / ZhipuAI", "✅ zai（OpenAI兼容）", "✅ JWT HS256", ""],
    ["Cohere", "✅（含 embed/rerank）", "❌", ""],
    ["Mistral / Codestral", "✅（含 embed/audio）", "❌", ""],
    ["Groq", "✅（含 STT）", "❌", ""],
    ["Together AI", "✅（含 embed/rerank）", "❌", ""],
    ["Fireworks AI", "✅（含 embed/rerank/audio）", "❌", ""],
    ["xAI（Grok）", "✅（含 realtime）", "❌", ""],
    ["NVIDIA NIM", "✅（含 rerank）", "❌", ""],
    ["Perplexity AI", "✅", "❌", ""],
    ["OpenRouter", "✅（含 embed/image）", "❌", ""],
    ["Ollama / VLLM（本地部署）", "✅", "❌", ""],
    ["MiniMax", "✅（含 TTS）", "❌", ""],
    ["HuggingFace", "✅（含 embed/rerank）", "❌", ""],
    ["其他（Replicate、AI21、Coze…）", "✅ 100+ 个", "❌", ""],
    ["通配符 Provider（*）", "✅ pattern match", "❌", ""],
    ["自定义 OpenAI 兼容 Provider", "✅ openai_like 通用", "🟡 需手动注册 adapter", ""],
    ["Provider 总数（Chat）", "~118 个 Provider", "10 个 Provider ID", ""],
    # ─── 响应处理 ───
    ["【响应处理】", "", "", ""],
    ["非流式响应格式化（OpenAI）", "✅", "✅", ""],
    ["非流式响应格式化（Anthropic）", "✅", "✅ AnthropicFormatter", ""],
    ["非流式响应格式化（Gemini）", "✅", "✅ GeminiFormatter", ""],
    ["SSE 流式转换（跨协议）", "✅", "✅ SSETransformWriter", ""],
    ["usage._gateway 响应扩展字段", "✅ x-litellm-* headers", "❌", "计划中"],
    ["响应 Header（X-RateLimit-*）", "✅ key-remaining-requests/tokens", "✅ X-RateLimit-Limit/Remaining-RPM/TPM", ""],
    ["响应 Header（X-Model-ID/Provider）", "✅ x-litellm-model-id", "✅ X-Model-ID + X-Provider", ""],
    ["响应 Header（cache-hit）", "✅ x-litellm-cache-hit", "❌", ""],
    ["响应 Header（cost）", "✅ x-litellm-response-cost", "❌", ""],
    ["Token 计量（provider 精确值）", "✅", "✅ usage_extractor", ""],
    ["Token 计量（估算回退）", "✅", "✅ applyStreamedTokenFallback", ""],
    ["Quota 预扣+精算（Lua 原子）", "✅ 类似机制", "✅ QuotaAdmissionChecker + AtomicQuotaSettler", ""],
    ["TPM 事后修正（估算→实际）", "❌", "✅ TPMCorrector", "我们更精确"],
    # ─── 缓存 ───
    ["【缓存（Cache）】", "", "", ""],
    ["In-memory 精确匹配缓存", "✅", "❌", ""],
    ["Redis 精确匹配缓存", "✅", "❌", ""],
    ["Semantic Cache（Redis / Qdrant）", "✅ text-embedding-ada-002，可配阈值", "❌", ""],
    ["S3 / GCS / Azure Blob 缓存", "✅", "❌", ""],
    ["缓存 TTL 配置", "✅", "❌", ""],
    ["幂等性重放（Idempotency-Key）", "✅", "✅ Lua原子SET + 已有响应直接回放", ""],
    # ─── 可观测性 ───
    ["【可观测性（Observability）】", "", "", ""],
    ["结构化日志（slog）", "✅", "✅", ""],
    ["Prometheus /metrics 端点", "✅ /metrics（PrometheusLogger）", "✅ 127.0.0.1:8081/metrics", ""],
    ["核心指标（请求数/延迟/并发/SSE）", "✅ litellm_requests_metric 等", "✅ 4个指标", "LiteLLM 指标更全"],
    ["pprof 性能分析", "❌（未内置）", "✅ /debug/pprof/", "我们有优势"],
    ["OpenTelemetry Trace", "✅ OTEL exporter", "❌", ""],
    ["Langfuse 集成", "✅", "❌", ""],
    ["DataDog 集成", "✅（含 LLM Obs）", "❌", ""],
    ["S3/GCS/Azure 日志写入", "✅", "❌", ""],
    ["Kafka 事件投递（生产）", "❌（LogEmitter 当前为 v0.1）", "❌（LogEmitter 当前为 v0.1）", "两者相同：Kafka 均是 TODO"],
    ["UsageEvent（55字段）", "✅ SpendLogsPayload（字段相似）", "✅ BuildUsageEvent（55字段）", ""],
    ["ErrorEvent", "✅", "✅", ""],
    ["BufferedEmitter（背压+同步回退）", "❌", "✅（ring buffer + 80%告警 + sync fallback）", ""],
    ["30+ 外部 logging 回调集成", "✅ Langfuse/DD/MLflow 等", "❌", ""],
    ["/live /ready 健康探针", "✅ /health/readiness + /health/liveliness", "✅", ""],
    ["优雅摘流（readiness gate + SSE drain）", "❌（仅 K8s livenessProbe）", "✅ ReadinessGate + 60s SSE drain", "我们有优势"],
    # ─── 成本管理 ───
    ["【成本管理（Cost / Budget）】", "", "", ""],
    ["Provider 月度 token 预算（挡超量）", "✅ provider_budget_config", "✅ BudgetGate（token/月，手动重置）", ""],
    ["Provider 时间窗预算（自动重置）", "✅ budget_duration: 1d/7d/30d", "❌ 无 TTL，手动重置", ""],
    ["Deployment 级预算", "✅ litellm_params.max_budget", "❌", ""],
    ["Key/User/Team/Org 级 USD 预算", "✅ 四层", "🟡 仅 Key 级 Token Quota", ""],
    ["Tag 级预算（企业）", "✅", "❌", ""],
    ["实时成本计算（USD）", "✅ model_cost 表 + 自定义价格", "❌", ""],
    ["成本事件异步写入 DB（PG）", "✅ Prisma + 批量队列", "❌", "v0.1 仅 LogEmitter"],
    ["成本查询 API（/spend/*）", "✅ 30+ 查询端点", "❌", ""],
    ["预算软限额（告警不拦）", "✅ soft_budget 90%触发告警", "❌", ""],
    ["Budget 窗口自动重置 Job", "✅ reset_budget_job.py", "❌", ""],
    # ─── 高可用与容错 ───
    ["【高可用与容错（HA & Resilience）】", "", "", ""],
    ["熔断器（Circuit Breaker）状态机", "✅ 基于 TTL 过期（无 Half-Open 探针）", "✅ Closed/Open/HalfOpen 三态 + ring buffer", "我们的实现更完整"],
    ["熔断触发条件", "✅ 50%失败率（min 5次）或 429", "✅ failThreshold/window 可配置", ""],
    ["熔断恢复", "✅ TTL 过期后直接恢复", "✅ HalfOpen 探针 + recoveryCount 连续成功", "我们有渐进恢复"],
    ["Retry（重试）", "✅ 指数退避，分 exception 类型", "✅ 最多3次 plan 切换（非退避）", "LiteLLM 更细粒度"],
    ["指数退避", "✅ 0.5s起 max 8s + jitter 0.75", "❌ 直接换下一 plan，无等待", ""],
    ["Retry-After 头支持", "✅ 读取 retry-after header", "❌", ""],
    ["上游 Key 冷却（429 cooling）", "✅ TTL cache（默认5s）", "✅ Redis TTL（默认60s）+ 本地双重检查", ""],
    ["Fallback 列表深度", "✅ 最多5层，可配置", "✅ 3次+1个 fallback_model", "LiteLLM 支持更深"],
    ["Context Window Fallback", "✅", "❌", ""],
    ["Content Policy Fallback", "✅", "❌", ""],
    ["Provider 健康检查（主动）", "✅ /health 路由调用上游（5min 间隔）", "❌ 被动（调用失败才记录）", ""],
    ["Provider 级并发上限（Gate）", "❌", "✅ ProviderConcurrencyGate（pre-check）", ""],
    ["上游 Key RPM Gate", "✅（deployment rpm_limit）", "✅ UpstreamKeyRPMGate", ""],
    ["上游 Key TPM Gate", "✅", "✅ UpstreamKeyTPMGate", ""],
    # ─── 配置管理 ───
    ["【配置管理（Config）】", "", "", ""],
    ["配置热加载（Pub/Sub）", "✅ DB 变更→Redis→proxy（间接）", "✅ Redis Pub/Sub → 2个频道（config+security）", ""],
    ["Key 立即失效（Pub/Sub）", "✅ DB 更新→LRU 失效", "✅ key_revoke 消息→LRU 立即清除", ""],
    ["配置存储真值", "PostgreSQL（Prisma ORM）", "PostgreSQL（控制面），Redis 作为网关热数据", ""],
    ["定时全量刷新（防 Pub/Sub 漏消息）", "❌", "✅ 每30s 全量 LoadAll()", ""],
    ["多环境 / 多命名空间", "✅ litellm_key_header_name 可配", "❌ 单环境", ""],
    ["动态 Callback 管理 API", "✅ /callback CRUD", "❌", ""],
    ["YAML/DB 双模式配置", "✅ config.yaml OR DB", "✅ gateway.yaml + Redis", ""],
    # ─── 多租户 ───
    ["【多租户（Multi-tenancy）】", "", "", ""],
    ["多层级（Org → Team → User → Key）", "✅ 四层 + Projects 正交", "❌ 仅 Tenant + Key 两层", ""],
    ["Team 级模型访问控制", "✅", "❌", ""],
    ["Key 别名", "✅ aliases dict", "❌", ""],
    ["Virtual Key 生成 API", "✅ /key/generate + RBAC", "❌ 由控制面管理", ""],
    ["Key 轮换 API", "✅ /key/{k}/regenerate", "❌", ""],
    ["用户 SSO 绑定", "✅ OIDC + SCIM", "❌", ""],
    # ─── 管理 API ───
    ["【管理 API（Admin API）】", "", "", ""],
    ["Key CRUD API", "✅ /key/generate|update|delete|list 等", "❌（由控制面管理）", ""],
    ["Team CRUD + 成员管理", "✅ /team/*", "❌", ""],
    ["User CRUD", "✅ /user/*", "❌", ""],
    ["Organization CRUD", "✅ /organization/*", "❌", ""],
    ["Budget CRUD", "✅ /budget/*", "❌", ""],
    ["Model CRUD + 实时生效", "✅ /model/new 等", "❌ 通过 Redis Pub/Sub 控制面推送", ""],
    ["成本查询 API（30+ 端点）", "✅", "❌", ""],
    ["/routes 路由列表", "✅", "❌", ""],
    ["/utils/token_counter 工具", "✅", "❌", ""],
    ["模型成本表热重载", "✅ /reload/model_cost_map", "❌", ""],
]

ROW_OFFSET = 3
for i, row in enumerate(overview_data, ROW_OFFSET):
    ws1.row_dimensions[i].height = 30
    is_section = row[0].startswith("【")
    c_dim  = ws1.cell(row=i, column=1)
    c_llm  = ws1.cell(row=i, column=2)
    c_ours = ws1.cell(row=i, column=3)
    c_gap  = ws1.cell(row=i, column=4)

    if is_section:
        ws1.merge_cells(f"A{i}:D{i}")
        sec_style(c_dim, row[0])
        for col in range(1, 5):
            apply_border(ws1.cell(row=i, column=col))
        continue

    val_style(c_dim, row[0], bold=True)
    val_style(c_llm, row[1])
    val_style(c_ours, row[2])
    val_style(c_gap, row[3])

    # 着色
    ours_txt = row[2]
    if ours_txt.startswith("✅"):
        c_ours.fill = PatternFill("solid", fgColor=DONE_BG)
    elif ours_txt.startswith("🟡"):
        c_ours.fill = PatternFill("solid", fgColor=PARTIAL_BG)
    elif ours_txt.startswith("❌"):
        c_ours.fill = PatternFill("solid", fgColor=MISSING_BG)

    for col in range(1, 5):
        apply_border(ws1.cell(row=i, column=col))

# ════════════════════════════════════════════════════════════════
# Sheet 2 — 路由策略详细对比
# ════════════════════════════════════════════════════════════════
ws2 = wb.create_sheet("01_路由策略")
setup_sheet(ws2, [26, 38, 38, 38, 30])
ws2.merge_cells("A1:E1")
hdr_style(ws2["A1"], "路由策略详细对比", size=12)

cols2 = [
    ("策略名", HEADER_BG, "FFFFFF"),
    ("LiteLLM 算法细节", SECTION_BG, "FFFFFF"),
    ("我们的实现", SECTION_BG, "FFFFFF"),
    ("关键差距", "C00000", "FFFFFF"),
    ("实现优先级", HEADER_BG, "FFFFFF"),
]
write_table_header(ws2, 2, cols2)

routing_data = [
    ["simple-shuffle\n（随机/权重）",
     "random.choices() 按 weight/rpm/tpm 加权\n无状态，静态配置权重",
     "❌ 无加权随机\n只有 FixedOrderSelector：按 Priority 排序取第一",
     "无法实现流量分摊；单个 Key 将承担全部流量",
     "⭐⭐⭐ P1 — weighted selector"],

    ["least-busy\n（最少在途）",
     "实时追踪 in-flight requests per deployment\n选最低值，无 TTL，内存缓存",
     "❌ 没有 least-busy selector\n并发数据通过 ConcurrencyLimiter 可拿到，但未接入路由",
     "高并发时负载不均，依然走固定 Priority Key",
     "⭐⭐⭐ P1 — 数据已有，只需新 Selector"],

    ["usage-based v1\n（最低 TPM/RPM 用量）",
     "每分钟窗口，Redis TTL=60s\n选当前 TPM 最低的 deployment\n同分钟累加，按分钟重置",
     "❌ 无此 selector\n用量数据在 engine.FixedWindowLimiter 中有，\n但未接入路由选择",
     "无法在多 Key 间按实际用量均衡；\n429 之前无法提前规避",
     "⭐⭐⭐ P1 — 已有数据层，补 Selector 约1天"],

    ["usage-based v2\n（预调用RPM+批量写入）",
     "pre-call atomic 预扣 RPM\nbatch mget 读取所有 deployment 状态\nRedis pipeline 批量写回（1s 周期）\n解决并发竞争问题",
     "❌ 无此 selector",
     "高并发下 RPM 超发；\nv2 的预扣+批量写比 v1 精确很多",
     "⭐⭐ P2 — 在 v1 基础上升级"],

    ["latency-based\n（最低延迟）",
     "追踪 s/output_token（非流式）\n或 TTFT/output_token（流式）\n10 样本滚动窗口，简单均值\nlowest_latency_buffer: 允许在 buffer 范围内随机选",
     "❌ 无此 selector\nTTFBMs 字段已在 rc 中记录，\nKeyPoolState 有 TotalCount/ErrorCount，\n但无延迟字段",
     "无法将流量导向响应最快的上游；\n需先在 KeyPoolState 加 latency EWMA",
     "⭐⭐ P2 — 需先扩展 KeyPoolState"],

    ["cost-based\n（最低成本）",
     "查 model_cost 表得 input/output cost per token\n选 cost 最低的 deployment\n过滤 TPM/RPM 超限的 deployment",
     "❌ 无成本感知\n没有 model_cost 表",
     "无法自动选择性价比最高的 Provider",
     "⭐ P3 — 需引入价格表"],

    ["tag routing\n（标签路由）",
     "request.metadata.tags 匹配 deployment.tags\n支持 exact / regex / AND-OR / default\n无匹配时报错（或用 default 兜底）",
     "❌ 无此 filter\nStandardRequest.Tags 和 rc.Tags 字段已有，\n但路由 Filter 不读这些字段",
     "无法按业务标签（环境/租户/功能）隔离上游资源",
     "⭐⭐⭐ P1 — 字段已有，补 Filter 约1天"],

    ["wildcard model\n（通配符路由）",
     "'databricks/*' → 正则匹配，任意 deployment\n同 provider 下任意模型自动路由",
     "❌ 无通配符\n必须在 gw:routes 中精确注册每个 model_id",
     "每个新模型都需手动配置路由；\n新 provider 接入成本高",
     "⭐⭐ P2"],

    ["model alias\n（模型别名）",
     "ModelGroupAlias: 'gpt-4' → 'gpt-3.5-turbo'\n支持 hidden=true（对客户端不可见）",
     "❌ 无别名机制\nFallbackModels 仅用于降级，不能平级别名",
     "客户端必须使用精确模型名；\n无法做无感知的模型升级",
     "⭐⭐ P2"],

    ["fallback list\n（失败后备列表）",
     "per-model fallback list + wildcard '*'\n最多 max_fallbacks=5 层\n支持 context_window / content_policy 独立触发",
     "🟡 3次 plan 尝试 + 1个 fallback_model（Level 3）\n仅支持1个备用模型，无列表\n无 context_window/content_policy 分类",
     "复杂降级场景（多备选/条件触发）不支持",
     "⭐⭐ P2"],

    ["circuit breaker\n（熔断器）",
     "纯 TTL-based：cooldown_time=5s 默认\n无 HalfOpen 探针，过期即直接恢复\n触发条件：429 OR 50%失败率（min 5次）",
     "✅ 更完整：Closed/Open/HalfOpen 三态\nring buffer(10) + failThreshold(5) + recoveryCount(3)\n30s Open 后进 HalfOpen，连续3次成功才 Closed",
     "我们的熔断实现比 LiteLLM 更完整",
     "✅ 已实现"],

    ["retry with backoff\n（指数退避重试）",
     "指数退避：0.5s起，max 8s，jitter 0.75\n分异常类型设置 RetryPolicy\n支持读 Retry-After 响应头",
     "❌ 直接切换下一个 plan，无等待\n不读 Retry-After",
     "高峰期对同一 Provider 高频重试，\n可能加剧 429 压力",
     "⭐⭐ P2"],
]

for i, row in enumerate(routing_data, 3):
    ws2.row_dimensions[i].height = 60
    for j, txt in enumerate(row, 1):
        c = ws2.cell(row=i, column=j)
        if j == 3 and txt.startswith("❌"):
            val_style(c, txt, bg=MISSING_BG)
        elif j == 3 and txt.startswith("🟡"):
            val_style(c, txt, bg=PARTIAL_BG)
        elif j == 3 and txt.startswith("✅"):
            val_style(c, txt, bg=DONE_BG)
        else:
            val_style(c, txt)
        apply_border(c)

# ════════════════════════════════════════════════════════════════
# Sheet 3 — Provider 覆盖矩阵
# ════════════════════════════════════════════════════════════════
ws3 = wb.create_sheet("02_Provider覆盖")
setup_sheet(ws3, [22, 10, 10, 10, 10, 10, 10, 10, 30])

ws3.merge_cells("A1:I1")
hdr_style(ws3["A1"], "Provider 覆盖矩阵（✅=支持 / ❌=不支持 / 🟡=部分）", size=12)

cols3 = [
    ("Provider / 厂商", HEADER_BG, "FFFFFF"),
    ("Chat", SECTION_BG, "FFFFFF"),
    ("Embedding", SECTION_BG, "FFFFFF"),
    ("Image Gen", SECTION_BG, "FFFFFF"),
    ("Audio TTS/STT", SECTION_BG, "FFFFFF"),
    ("Rerank", SECTION_BG, "FFFFFF"),
    ("LiteLLM有", "1F3864", "FFFFFF"),
    ("我们有", "1F3864", "FFFFFF"),
    ("备注", HEADER_BG, "FFFFFF"),
]
write_table_header(ws3, 2, cols3)

provider_matrix = [
    # provider, chat, embed, image, audio, rerank, litellm, ours, note
    ["─── 主流中国 Provider ───", "", "", "", "", "", "", "", ""],
    ["DeepSeek", "✅", "❌", "❌", "❌", "❌", "✅", "✅", ""],
    ["Moonshot / Kimi", "✅", "❌", "❌", "❌", "❌", "✅", "✅", ""],
    ["阿里 Qwen（DashScope）", "✅", "❌", "❌", "❌", "❌", "✅", "✅", "含 qwen3 / qwq"],
    ["字节跳动 Doubao（VolcEngine）", "✅", "✅", "❌", "❌", "❌", "✅", "🟡 仅Chat", "我们缺 Embedding"],
    ["腾讯混元 HunYuan", "✅", "❌", "❌", "❌", "❌", "❌", "✅", "LiteLLM 反而没有"],
    ["智谱 GLM / ZhipuAI", "✅", "❌", "❌", "❌", "❌", "✅(zai)", "✅ JWT HS256", ""],
    ["MiniMax", "✅", "❌", "❌", "✅ TTS", "❌", "✅", "❌", ""],
    ["百度文心 ERNIE", "❌（排除）", "", "", "", "", "❌", "❌", "用户明确排除"],
    ["零一万物 Yi", "✅", "❌", "❌", "❌", "❌", "✅(openai_like)", "❌", ""],
    ["百川 Baichuan", "✅", "❌", "❌", "❌", "❌", "✅(openai_like)", "❌", ""],
    ["讯飞星火", "✅", "❌", "❌", "❌", "❌", "✅(openai_like)", "❌", ""],
    ["阶跃星辰 StepFun", "✅", "❌", "❌", "❌", "❌", "✅(openai_like)", "❌", ""],
    ["─── 全球主流 Provider ───", "", "", "", "", "", "", "", ""],
    ["OpenAI", "✅", "✅", "✅", "✅", "❌", "✅", "🟡 Chat+Embed", "我们缺 Image/Audio"],
    ["Anthropic", "✅", "❌", "❌", "❌", "❌", "✅", "✅", ""],
    ["Google Gemini（AI Studio）", "✅", "❌", "✅", "❌", "❌", "✅", "✅", "我们缺 Image Gen"],
    ["Google Vertex AI", "✅", "✅", "✅", "✅", "✅", "✅", "❌", ""],
    ["Azure OpenAI", "✅", "✅", "✅", "✅", "❌", "✅", "🟡 Chat only", "我们缺 Embed/Image/Audio"],
    ["AWS Bedrock", "✅", "✅", "✅", "❌", "✅", "✅", "❌", "企业级需求"],
    ["AWS SageMaker", "✅", "✅", "❌", "❌", "❌", "✅", "❌", ""],
    ["Cohere", "✅", "✅", "❌", "❌", "✅", "✅", "❌", ""],
    ["Mistral / Codestral", "✅", "✅", "❌", "✅", "❌", "✅", "❌", ""],
    ["Groq", "✅", "❌", "❌", "✅ STT", "❌", "✅", "❌", "低延迟推理"],
    ["Together AI", "✅", "✅", "❌", "❌", "✅", "✅", "❌", ""],
    ["Fireworks AI", "✅", "✅", "❌", "✅", "✅", "✅", "❌", ""],
    ["xAI（Grok）", "✅", "❌", "❌", "❌", "❌", "✅", "❌", "含 Realtime"],
    ["Meta Llama API", "✅", "❌", "❌", "❌", "❌", "✅", "❌", ""],
    ["NVIDIA NIM", "✅", "✅", "❌", "❌", "✅", "✅", "❌", ""],
    ["Perplexity AI", "✅", "✅", "❌", "❌", "❌", "✅", "❌", ""],
    ["OpenRouter", "✅", "✅", "✅", "❌", "❌", "✅", "❌", ""],
    ["IBM WatsonX", "✅", "✅", "❌", "✅", "✅", "✅", "❌", ""],
    ["HuggingFace", "✅", "✅", "❌", "❌", "✅", "✅", "❌", ""],
    ["─── 本地部署 ───", "", "", "", "", "", "", "", ""],
    ["Ollama", "✅", "✅", "❌", "❌", "❌", "✅", "❌", "私有部署"],
    ["VLLM / hosted_vllm", "✅", "✅", "❌", "✅", "✅", "✅", "❌", "私有部署"],
    ["LM Studio / llamafile", "✅", "✅", "❌", "❌", "❌", "✅", "❌", ""],
    ["─── 向量/Rerank 专用 ───", "", "", "", "", "", "", "", ""],
    ["Voyage AI", "❌", "✅", "❌", "❌", "✅", "✅", "❌", "高质量 embedding+rerank"],
    ["Jina AI", "❌", "✅", "❌", "❌", "✅", "✅", "❌", ""],
    ["Infinity（本地rerank）", "❌", "✅", "❌", "❌", "✅", "✅", "❌", ""],
    ["─── 汇总 ───", "", "", "", "", "", "", "", ""],
    ["总计", "Chat: ~118", "Embed: ~33", "Image: ~15", "Audio: ~10", "Rerank: ~14", "113+ Provider目录", "10 Provider ID", "差距 10x+"],
]

for i, row in enumerate(provider_matrix, 3):
    ws3.row_dimensions[i].height = 22
    is_sep = row[0].startswith("─")
    for j, txt in enumerate(row, 1):
        c = ws3.cell(row=i, column=j)
        if is_sep:
            c.value = txt
            c.fill = PatternFill("solid", fgColor=SUB_BG)
            c.font = Font(bold=True, size=9)
            c.alignment = Alignment(horizontal="left", vertical="center")
        else:
            if txt == "✅":
                val_style(c, txt, bg=DONE_BG)
            elif txt in ("❌", "❌（排除）"):
                val_style(c, txt, bg=MISSING_BG)
            elif txt.startswith("🟡"):
                val_style(c, txt, bg=PARTIAL_BG)
            else:
                val_style(c, txt, bold=(j==1))
        apply_border(c)

# ════════════════════════════════════════════════════════════════
# Sheet 4 — 认证与安全详细
# ════════════════════════════════════════════════════════════════
ws4 = wb.create_sheet("03_认证与安全")
setup_sheet(ws4, [26, 40, 40, 28, 16])

ws4.merge_cells("A1:E1")
hdr_style(ws4["A1"], "认证与安全详细对比", size=12)

cols4 = [("特性", HEADER_BG, "FFFFFF"), ("LiteLLM 实现", SECTION_BG, "FFFFFF"),
         ("我们的实现", SECTION_BG, "FFFFFF"), ("差距分析", "C00000", "FFFFFF"),
         ("优先级", HEADER_BG, "FFFFFF")]
write_table_header(ws4, 2, cols4)

auth_data = [
    ["API Key 提取（来源）",
     "6种来源：Bearer / x-api-key / api-key /\nx-goog-api-key / Ocp-Apim-Subscription-Key /\n?key= / 自定义 header / WebSocket sub-protocol",
     "✅ 4种：Bearer / x-api-key /\nx-goog-api-key / ?key=",
     "缺 Azure APIM 头，缺 WebSocket key",
     "P3"],
    ["Key 哈希存储",
     "SHA256(raw_key) → DB 存储",
     "✅ HMAC-SHA256(key, hmacSecret) → Redis Hash",
     "我们用 HMAC，LiteLLM 用 SHA256；\n我们的更安全（有 secret）",
     "✅"],
    ["Key 存储后端",
     "PostgreSQL (Prisma) + DualCache(内存+Redis)\nLRU TTL = 60s（可配）",
     "✅ Redis Hash + LRU 内存缓存\n容量 10000，TTL 5min",
     "我们无 DB 存储，控制面管理",
     "✅（架构决策）"],
    ["Key 状态机",
     "active / disabled / expired（DB字段）",
     "✅ active / suspended / revoked\nStatusChecker + ExpiryChecker",
     "基本等价",
     "✅"],
    ["IP 白名单（Key 级）",
     "allowed_model_region（区域粒度）\n无精确 IP 白名单",
     "✅ 精确 IP + CIDR 白名单\nIPWhitelistChecker",
     "我们更细粒度",
     "✅"],
    ["IP 黑名单（全局静态）",
     "通过 DB + Pub/Sub 动态更新",
     "✅ Redis Pub/Sub + 本地 sync.RWMutex\n支持 IP 和 CIDR",
     "基本等价",
     "✅"],
    ["IP 黑名单（动态封禁）",
     "DB 更新 → LRU 失效，无专门计数器",
     "❌ 未实现 abuse_detector\n无 401/403 自动计数+封禁",
     "攻击者可以慢速扫 Key，无自动防护",
     "⭐⭐⭐ P0"],
    ["认证前 IP 限速",
     "❌ 无 pre-auth IP limiter",
     "❌ PlatformLimiter 是全局的，非 IP 粒度",
     "两者都缺，未认证攻击流量不受 IP 级限制",
     "⭐⭐⭐ P0"],
    ["爆破防护（Honey Key）",
     "❌",
     "❌",
     "—",
     "P1"],
    ["JWT Auth（OIDC）",
     "✅ JWKS 验证，scope → roles\n支持 virtual_key_claim_field",
     "❌",
     "企业客户需要 SSO 场景缺失",
     "P2"],
    ["OAuth2 / SSO",
     "✅ Google/企业 SSO + SCIM 用户同步",
     "❌",
     "SaaS 场景缺失",
     "P2"],
    ["多层 Key 体系",
     "✅ Master key > Service Account > Virtual key\nPROXY_ADMIN / TEAM / INTERNAL_USER 等角色",
     "❌ 单层 KeyMeta\n无 RBAC 角色",
     "无法区分管理员与普通用户",
     "P2（SaaS 时需要）"],
    ["模型权限（AllowedModels）",
     "✅ team.models + key.models\n两层校验",
     "✅ KeyMeta.AllowedModels\nModelPermissionChecker",
     "我们单层，LiteLLM 双层",
     "✅（够用）"],
    ["Key 过期时间",
     "✅ expires 字段（DB 存储）",
     "✅ ExpiresAt int64 Unix timestamp",
     "基本等价",
     "✅"],
    ["幂等性（Idempotency-Key）",
     "❌ 无内置",
     "✅ Lua 原子 SET + 响应缓存\n支持同 body hash 冲突检测",
     "我们有，LiteLLM 没有",
     "✅"],
    ["请求签名验证",
     "✅ 识别 AWS Sig V4 格式",
     "❌",
     "不影响 v0.1",
     "P3"],
]

for i, row in enumerate(auth_data, 3):
    ws4.row_dimensions[i].height = 50
    for j, txt in enumerate(row, 1):
        c = ws4.cell(row=i, column=j)
        bg = WHITE_BG
        if j == 3:
            if txt.startswith("✅"): bg = DONE_BG
            elif txt.startswith("❌"): bg = MISSING_BG
            elif txt.startswith("🟡"): bg = PARTIAL_BG
        val_style(c, txt, bg=bg, bold=(j==1))
        apply_border(c)

# ════════════════════════════════════════════════════════════════
# Sheet 5 — 流控限速
# ════════════════════════════════════════════════════════════════
ws5 = wb.create_sheet("04_流控限速")
setup_sheet(ws5, [26, 38, 38, 28, 16])
ws5.merge_cells("A1:E1")
hdr_style(ws5["A1"], "流控限速详细对比", size=12)
cols5 = [("限速类型", HEADER_BG, "FFFFFF"), ("LiteLLM", SECTION_BG, "FFFFFF"),
         ("我们", SECTION_BG, "FFFFFF"), ("差距", "C00000", "FFFFFF"),
         ("优先级", HEADER_BG, "FFFFFF")]
write_table_header(ws5, 2, cols5)

ratelimit_data = [
    ["Key 级 RPM",
     "✅ rpm_limit per key\nRedis FixedWindow TTL=60s\n所有策略统一走 parallel_request_limiter hook",
     "✅ RPMChecker\nRedis key: gw:rpm:key:{kid}:{min_window}\nFixedWindowLimiter Lua 原子操作",
     "基本等价",
     "✅"],
    ["Key 级 TPM（估算）",
     "✅ tpm_limit per key\n预扣逻辑在 v2 策略中",
     "✅ TPMChecker\n估算：BodySize/4 + MaxTokens/2\n实际值由 TPMCorrector 事后修正",
     "我们的 TPM 修正机制更精确",
     "✅"],
    ["Key 级并发",
     "✅ max_parallel_requests\ncurrent_requests 原子计数",
     "✅ ConcurrencyChecker\nSimpleConcurrencyLimiter（INCR/DECR）\n也有更完整的 LeaseConcurrencyLimiter（Lua+TTL）",
     "基本等价，我们多了 Lease 机制",
     "✅"],
    ["Key 级 Quota（总量）",
     "✅ max_budget（USD）+ budget_duration\n按时间窗重置",
     "✅ QuotaAdmissionChecker + QuotaSettler\nLua 原子预扣，Token 计量（非USD）\n无时间窗，手动重置",
     "我们用 Token 计量；缺 USD 转换和时间窗重置",
     "🟡 需要加时间窗自动重置"],
    ["Tenant/租户级 RPM",
     "✅ team.tpm_limit + team.rpm_limit\n两层（team + org）",
     "❌ TenantID 有但无聚合限速\ngw:rpm:tenant:{id}:{min} key 设计好了但未实现",
     "单租户多 Key 可合力超量",
     "⭐⭐⭐ P0 — 约1天实现"],
    ["User 级 RPM/TPM",
     "✅ user tpm/rpm（LiteLLM_UserTable）",
     "❌",
     "—",
     "P2"],
    ["End-User 级限速",
     "✅ end_user_tpm/rpm（per-request 设置）",
     "❌",
     "—",
     "P2"],
    ["Per-model per-key 限速",
     "✅ key_model_rpm_limit: {model: limit}",
     "❌",
     "—",
     "P2"],
    ["平台总并发",
     "✅ global_max_parallel_requests（全局）",
     "✅ PlatformLimiter（RPM+CC）\ngw:platform:rpm:global + gw:platform:cc",
     "基本等价",
     "✅"],
    ["SSE 独立并发池",
     "❌ 所有请求共享",
     "❌ 所有请求共享\nrc.Stream 有区分但未独立限制",
     "SSE 长连接会挤占普通请求并发额度",
     "⭐⭐⭐ P0 — 约0.5天"],
    ["Provider 级 RPM（上游 Key）",
     "✅ deployment.rpm_limit\nUpstreamKeyRPMGate via v2 strategy",
     "✅ UpstreamKeyRPMGate\ngw:rpm:upstream_key:{kid}:{min_window}",
     "基本等价",
     "✅"],
    ["Provider 级 TPM（上游 Key）",
     "✅ deployment.tpm_limit",
     "✅ UpstreamKeyTPMGate（读写分离：Gate读，TPMCorrector写）",
     "基本等价",
     "✅"],
    ["Model 全局 RPM",
     "🟡 通过 usage-based 策略间接",
     "✅ ModelRPMGate\ngw:rpm:model:{model}:{min_window}",
     "我们更直接",
     "✅"],
    ["Model 全局 TPM",
     "🟡 通过 usage-based 策略间接",
     "✅ ModelTPMGate\ngw:tpm:model:{model}:{min_window}",
     "我们更直接",
     "✅"],
    ["Provider 级并发上限",
     "❌",
     "✅ ProviderConcurrencyGate（pre-check）\n+ Executor 真实 Acquire/Release",
     "我们有，LiteLLM 没有",
     "✅"],
    ["动态限速重分配",
     "✅ enterprise dynamic_rate_limiter_v3\n按实时用量给各 Key 重新分配",
     "❌",
     "—",
     "P3（企业功能）"],
    ["Soft Budget（软限额）",
     "✅ soft_budget + 90%告警 + Slack/email 通知",
     "❌",
     "无法在接近超量前预警",
     "P2"],
    ["Redis 分布式一致性",
     "✅ DualCache + pipeline 批量写（1s 周期）\nv2 策略有预调用原子检查",
     "✅ Lua 原子脚本（Quota/Idempotency）\n+ FixedWindowLimiter Lua\nTPM 是 GET-only gate（无竞争写）",
     "我们 Quota/幂等等核心操作都是原子的",
     "✅"],
]

for i, row in enumerate(ratelimit_data, 3):
    ws5.row_dimensions[i].height = 52
    for j, txt in enumerate(row, 1):
        c = ws5.cell(row=i, column=j)
        bg = WHITE_BG
        if j == 3:
            if txt.startswith("✅"): bg = DONE_BG
            elif txt.startswith("❌"): bg = MISSING_BG
            elif txt.startswith("🟡"): bg = PARTIAL_BG
        val_style(c, txt, bg=bg, bold=(j==1))
        apply_border(c)

# ════════════════════════════════════════════════════════════════
# Sheet 6 — 可观测性
# ════════════════════════════════════════════════════════════════
ws6 = wb.create_sheet("05_可观测性")
setup_sheet(ws6, [26, 38, 38, 28, 16])
ws6.merge_cells("A1:E1")
hdr_style(ws6["A1"], "可观测性详细对比", size=12)
cols6 = [("特性", HEADER_BG, "FFFFFF"), ("LiteLLM", SECTION_BG, "FFFFFF"),
         ("我们", SECTION_BG, "FFFFFF"), ("差距", "C00000", "FFFFFF"),
         ("优先级", HEADER_BG, "FFFFFF")]
write_table_header(ws6, 2, cols6)

obs_data = [
    ["结构化日志（访问日志）",
     "✅ 每请求 request/response 日志\n含 model/team/user/spend 等字段",
     "✅ AccessLogMiddleware\nrequest_in + request_out + request_id + latency_ms",
     "基本等价，但我们缺 model/cost 字段",
     "🟡"],
    ["Prometheus /metrics",
     "✅ PrometheusLogger → /metrics\nlitellm_requests_metric / spend / tokens 等 10+ 指标",
     "✅ 127.0.0.1:8081/metrics\n4个指标：requests_total/duration/inflight/sse_active",
     "LiteLLM 指标维度更多（模型/team/cost）",
     "🟡 补充 provider/model 标签"],
    ["pprof 性能分析",
     "❌ 未内置 pprof",
     "✅ 127.0.0.1:8081/debug/pprof/\nCPU/heap/goroutine/mutex profile",
     "我们有优势",
     "✅"],
    ["OpenTelemetry Trace",
     "✅ OTEL exporter\n每请求创建 parent span\n支持多种后端（Jaeger/Zipkin等）",
     "❌",
     "分布式追踪缺失",
     "P1（上线后补）"],
    ["外部 logging 回调",
     "✅ 30+ 回调：Langfuse/DataDog/MLflow/\nS3/GCS/Azure/Kafka/SQS 等",
     "❌ 当前仅 LogEmitter（stdout）\nKafka 为 v0.1 TODO",
     "生产缺乏数据管道",
     "⭐⭐ P1 接 Kafka"],
    ["UsageEvent（事件结构）",
     "✅ SpendLogsPayload\n~40字段（含 USD spend / team / user）",
     "✅ UsageEvent 55字段\n含 TTFBMs / DisconnectStage / TokenSource 等",
     "我们字段更多，但缺 USD cost 字段",
     "✅"],
    ["ErrorEvent",
     "✅ 错误上报到 callback 链",
     "✅ ErrorEvent 15字段\n含 FailStage / ErrorCode",
     "基本等价",
     "✅"],
    ["BufferedEmitter（背压保护）",
     "❌ 无 buffer，callback 同步调用",
     "✅ ring buffer(10000) + 80%告警\n满时同步 fallback，不丢数据\nDroppedCount() 监控",
     "我们有优势",
     "✅"],
    ["健康探针（/live /ready）",
     "✅ /health/readiness + /health/liveliness",
     "✅ /live + /ready + ReadinessGate",
     "基本等价",
     "✅"],
    ["/health 综合状态",
     "✅ 调用每个上游 Provider 测连通性\nShared health status（跨实例）",
     "✅ 返回 active_connections 计数\n无主动探测上游",
     "我们缺主动上游健康检查",
     "P2"],
    ["优雅摘流（SSE-aware）",
     "❌ 仅 K8s readiness probe 协议",
     "✅ ReadinessGate(false) → SSE drain(60s)\n→ httpServer.Shutdown(30s) → admin shutdown",
     "我们有优势",
     "✅"],
    ["模块级耗时追踪",
     "🟡 基于 OTEL span 计时",
     "✅ rc.Trace（8个模块 microseconds）\nIngress/Auth/Routing/FlowCtrl/Adapt/Forward/Response/Dispatch",
     "我们精度更高（μs），但无可视化",
     "✅"],
    ["服务端指标：P95/P99 延迟",
     "✅ Histogram（来自 OTEL 或 Prometheus）",
     "✅ gw_request_duration_seconds Histogram\nbuckets: 1ms～60s（14档）",
     "基本等价",
     "✅"],
    ["上游健康 UpstreamHealthEvent",
     "❌（通过熔断器间接体现）",
     "✅ 熔断器状态变化发出 ErrorEvent\nFailStage=circuit_breaker",
     "我们有，LiteLLM 没有专门事件",
     "✅"],
]

for i, row in enumerate(obs_data, 3):
    ws6.row_dimensions[i].height = 50
    for j, txt in enumerate(row, 1):
        c = ws6.cell(row=i, column=j)
        bg = WHITE_BG
        if j == 3:
            if txt.startswith("✅"): bg = DONE_BG
            elif txt.startswith("❌"): bg = MISSING_BG
            elif txt.startswith("🟡"): bg = PARTIAL_BG
        val_style(c, txt, bg=bg, bold=(j==1))
        apply_border(c)

# ════════════════════════════════════════════════════════════════
# Sheet 7 — 能力差距 & 优先级行动清单
# ════════════════════════════════════════════════════════════════
ws7 = wb.create_sheet("06_差距行动清单")
setup_sheet(ws7, [8, 26, 12, 50, 16, 16])
ws7.merge_cells("A1:F1")
hdr_style(ws7["A1"], "差距行动清单（按优先级排序）", size=12)

cols7 = [
    ("序号", HEADER_BG, "FFFFFF"),
    ("功能项", HEADER_BG, "FFFFFF"),
    ("分类", SECTION_BG, "FFFFFF"),
    ("实现要点（有哪些数据/接口已有）", SECTION_BG, "FFFFFF"),
    ("预估工期", HEADER_BG, "FFFFFF"),
    ("优先级", HEADER_BG, "FFFFFF"),
]
write_table_header(ws7, 2, cols7)

actions = [
    # P0 — 首发前必须
    ["P0", "认证前 IP 限速", "安全",
     "新建 preauth_limiter.go\n复用 engine.FixedWindowLimiter\nRedis key: gw:abuse:ip_rpm:{ip}:{min}\n在 Chain 最前面注册，KeyValidator 之前执行",
     "1天", "🔴 P0 首发"],
    ["P0", "401/403 爆破检测 + 动态封禁", "安全",
     "新建 abuse_detector.go\n每次 401/403 时：INCR gw:abuse:auth_fail:{ip}:{5min}\n超阈值（如20次）→ SET gw:block:ip:{ip} EX 3600\nIPBlocklistChecker 扩展：同时查 Redis 动态 key",
     "1.5天", "🔴 P0 首发"],
    ["P0", "租户级 RPM/TPM 聚合限速", "流控",
     "新建 tenant_limiter.go\nrc.TenantID 已有\nRedis key: gw:rpm:tenant:{id}:{min}\n复用 FixedWindowLimiter\n限额从 KeyMeta 或 PlatformConfig 读",
     "1天", "🔴 P0 首发"],
    ["P0", "SSE 独立并发池", "流控",
     "新建 stream_concurrency_checker.go\nrc.Stream==true 时走独立 Redis key gw:cc:sse:key:{kid}\n与普通 ConcurrencyChecker 共存\n可独立设置 SSE 并发上限",
     "0.5天", "🔴 P0 首发"],
    # P1 — 上线后尽快
    ["P1", "Weighted Selector（加权随机路由）", "路由",
     "在 routing/interfaces.go 新增 WeightedSelector\n读取 RouteEntry.Weight 和 PoolKey.Weight 字段\n已在 configsync/types.go 定义\n使用 rand.Intn 加权选择",
     "1天", "🟡 P1 首周"],
    ["P1", "Tag Routing Filter", "路由",
     "在 routing/ 新增 TagFilter\n读取 rc.Tags 和 RouteEntry.Tags 字段\n支持 exact match；默认 tag 兜底\nTags 字段在 StandardRequest 已有",
     "1天", "🟡 P1 首周"],
    ["P1", "Least-Busy Selector", "路由",
     "在 KeyPoolState 增加 InFlight 计数\n新建 LeastBusySelector，读 InFlight 最低 Key\n与 FixedPrioritySelector 可配置切换",
     "1.5天", "🟡 P1 首周"],
    ["P1", "Kafka EventEmitter 接入", "可观测性",
     "observe/ 新建 KafkaEmitter 实现 EventEmitter\n替换 LogEmitter 作为 BufferedEmitter.inner\n配置：broker addrs / topic / partition key\n控制面消费 UsageEvent 做对账",
     "2天", "🟡 P1 首周"],
    ["P1", "OpenTelemetry Trace", "可观测性",
     "在 main.go 初始化 OTEL tracer\n在 authAndDispatch 创建 span\n子 span：auth / routing / dispatch / upstream\n配置 OTLP exporter",
     "2天", "🟡 P1 首月"],
    ["P1", "usage._gateway 响应体扩展", "响应",
     "在 formatter_openai.go 注入 _gateway 对象\n字段：provider/model_id/latency_ms/ttfb_ms\n从 rc 读取后序列化到 response.usage 下",
     "0.5天", "🟡 P1"],
    # P2 — 提升竞争力
    ["P2", "Doubao Embedding 适配", "Provider",
     "volcengine 有 embedding API\n在 adapter_openai.go 补充 embedding URL pattern\n或新建 adapter_doubao_embed.go\n注册到 AdapterRegistry",
     "0.5天", "🟠 P2"],
    ["P2", "Latency-Based Selector", "路由",
     "在 KeyPoolState 增加 LatencySamples []float64（最多10个）\n新建 LatencySelector：算 avg(s/token)\n写入路径：sse_transport 记录 ttfb/output_tokens\n类似 LiteLLM 10样本滚动窗口",
     "2天", "🟠 P2"],
    ["P2", "Retry 指数退避", "容错",
     "在 executor.TryPlans 增加等待逻辑\n指数退避：0.5s 起，max 8s，jitter\n读取 Retry-After 响应头\n可配置：跳过（当有其他 plan）or 等待重试",
     "1天", "🟠 P2"],
    ["P2", "Context Window Fallback", "容错",
     "在 dispatcher.Dispatch 识别 context_length_exceeded 错误\n触发 fallback_model 路由\n或引入 context_window_fallbacks 配置",
     "1天", "🟠 P2"],
    ["P2", "Quota 时间窗自动重置", "流控",
     "在 quota_admission 加 budget_duration 配置\n类似 Redis key TTL 或定时 Job 重置\n支持 daily/weekly/monthly",
     "1.5天", "🟠 P2"],
    ["P2", "Soft Budget 告警", "流控",
     "在 QuotaAdmissionChecker 加 soft 阈值\n达到 80% 触发 emitter.EmitError（ErrorType: budget_alert）\n不拦截请求",
     "0.5天", "🟠 P2"],
    ["P2", "Cohere / Mistral / Groq 适配", "Provider",
     "三者均为 OpenAI 兼容格式\n仅需在 main.go 注册新的 provider ID\n配置不同 base_url\n各约0.5天",
     "1.5天总计", "🟠 P2"],
    ["P2", "主动健康检查（/health 上游）", "容错",
     "在 runtime 新增 HealthProber goroutine\n定期 ping 每个上游 provider\n记录结果到 HealthState\n类似 LiteLLM 5min 间隔",
     "1天", "🟠 P2"],
    # P3 — 长期演进
    ["P3", "Cost-Based Routing", "路由",
     "引入 model_cost 表（JSON/Redis存储）\n新建 CostSelector\n按 input/output_cost_per_token 排序\n支持自定义定价覆盖",
     "2天", "⚪ P3"],
    ["P3", "USD 成本追踪", "成本",
     "在 UsageEvent 增加 Spend/InputCost/OutputCost\n引入 model_cost 查表计算\n当前 Spend 字段已有（omitempty）",
     "2天", "⚪ P3"],
    ["P3", "JWT Auth（OIDC）", "安全",
     "新增 JWT validator\n验证 JWKS endpoint\n映射 claims → KeyMeta（模型权限等）",
     "3天", "⚪ P3"],
    ["P3", "Wildcard Model 路由", "路由",
     "在 routing/normalizer 增加 prefix 匹配\n允许 gw:routes 中注册 'openai/*' 通配路由",
     "2天", "⚪ P3"],
    ["P3", "AWS Bedrock 适配", "Provider",
     "需要 AWS SigV4 签名\n请求格式不同（InvokeModel / Converse API）\n响应格式需独立解析\n复杂度最高",
     "5天", "⚪ P3"],
    ["P3", "响应缓存（精确+语义）", "缓存",
     "新建 cache/ 包\n精确缓存：Redis SETNX + hash(model+messages+params)\n语义缓存：embedding 相似度匹配\nIdempotency 已覆盖等价情况",
     "3-5天", "⚪ P3"],
]

for i, row in enumerate(actions, 3):
    ws7.row_dimensions[i].height = 55
    for j, txt in enumerate(row, 1):
        c = ws7.cell(row=i, column=j)
        p = row[0]
        bg = WHITE_BG
        if j == 1:  # 优先级标记
            bg_map = {"P0": "C00000", "P1": "FF7F00", "P2": "FFC000", "P3": "D9D9D9"}
            c.fill = PatternFill("solid", fgColor=bg_map.get(p, WHITE_BG))
            c.font = Font(bold=True, color="FFFFFF" if p in ("P0","P1") else "000000", size=10)
            c.alignment = Alignment(horizontal="center", vertical="center")
            c.value = txt
        else:
            val_style(c, txt, bg=bg, bold=(j==2))
        apply_border(c)

# ════════════════════════════════════════════════════════════════
# 保存
# ════════════════════════════════════════════════════════════════
OUT = r"D:\github\tokenplatform-gateway\docs\gateway_comparison_2026-04-23.xlsx"
wb.save(OUT)
print("Done: " + OUT)
