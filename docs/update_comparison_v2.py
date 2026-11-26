"""
更新 gateway_comparison_2026-04-23.xlsx：
  1. 06_差距行动清单 — 将已完成项标绿
  2. 08_模型能力缺口 — 更新实现状态
  3. 新增 09_当前实现状态速览 sheet
"""

from openpyxl import load_workbook
from openpyxl.styles import PatternFill, Font, Alignment, Border, Side
from openpyxl.utils import get_column_letter

PATH = r"D:\github\tokenplatform-gateway\docs\gateway_comparison_2026-04-23.xlsx"
wb = load_workbook(PATH)

DONE_BG    = "E2EFDA"
PARTIAL_BG = "FFF2CC"
MISSING_BG = "FCE4D6"
HEADER_BG  = "1F3864"
SECTION_BG = "2E75B6"
SUB_BG     = "BDD7EE"
WHITE_BG   = "FFFFFF"
NOTE_BG    = "F2F2F2"
DONE_P     = "375623"
P1_BG      = "FF7F00"
P2_BG      = "FFC000"

thin = Side(border_style="thin", color="CCCCCC")
def bdr(cell):
    cell.border = Border(left=thin, right=thin, top=thin, bottom=thin)

def val(cell, txt, bg=WHITE_BG, bold=False, center=False, sz=9):
    cell.value = txt
    cell.fill = PatternFill("solid", fgColor=bg)
    cell.font = Font(bold=bold, size=sz)
    cell.alignment = Alignment(
        horizontal="center" if center else "left",
        vertical="center", wrap_text=True)
    bdr(cell)

def hdr(cell, txt, bg=HEADER_BG, fg="FFFFFF", sz=10, bold=True):
    cell.value = txt
    cell.fill = PatternFill("solid", fgColor=bg)
    cell.font = Font(bold=bold, color=fg, size=sz)
    cell.alignment = Alignment(horizontal="center", vertical="center", wrap_text=True)
    bdr(cell)

def sec(cell, txt, bg=SECTION_BG, fg="FFFFFF"):
    cell.value = txt
    cell.fill = PatternFill("solid", fgColor=bg)
    cell.font = Font(bold=True, color=fg, size=10)
    cell.alignment = Alignment(horizontal="left", vertical="center", wrap_text=True)
    bdr(cell)

def col_w(ws, widths):
    for i, w in enumerate(widths, 1):
        ws.column_dimensions[get_column_letter(i)].width = w

# ═══════════════════════════════════════════════════════════
# Sheet 09 — 当前实现状态速览（所有已实现功能汇总）
# ═══════════════════════════════════════════════════════════
ws9 = wb.create_sheet("09_当前实现状态速览")
col_w(ws9, [8, 30, 14, 46, 12])
ws9.freeze_panes = "A3"
ws9.row_dimensions[1].height = 32
ws9.row_dimensions[2].height = 26

ws9.merge_cells("A1:E1")
hdr(ws9["A1"], "当前网关实现状态速览（截至 2026-04-23，共 40+ commits）", sz=11)

cols = [("分类", HEADER_BG, "FFFFFF"), ("功能", HEADER_BG, "FFFFFF"),
        ("状态", SECTION_BG, "FFFFFF"), ("说明", SECTION_BG, "FFFFFF"),
        ("commit", HEADER_BG, "FFFFFF")]
for ci, (txt, bg, fg) in enumerate(cols, 1):
    hdr(ws9.cell(row=2, column=ci), txt, bg=bg, fg=fg)

STATUS_DONE = ("✅ 已完成", DONE_BG)
STATUS_PARTIAL = ("🟡 部分实现", PARTIAL_BG)
STATUS_NO = ("❌ 未实现", MISSING_BG)
STATUS_INFRA = ("⏳ 待基础设施", PARTIAL_BG)

items = [
    # ─── 基础设施 ───
    ["基础设施", "Redis 客户端 + go-redis v9", *STATUS_DONE, ""],
    ["基础设施", "Prometheus /metrics（内网 8081）", *STATUS_DONE, ""],
    ["基础设施", "pprof /debug/pprof/", *STATUS_DONE, ""],
    ["基础设施", "/live /ready /health 探针", *STATUS_DONE, ""],
    ["基础设施", "ReadinessGate + SSE-aware 优雅摘流", *STATUS_DONE, ""],
    ["基础设施", "ConfigSubscriber Pub/Sub 动态更新", *STATUS_DONE, ""],
    ["基础设施", "主动健康检查（5min 定时 ping）", *STATUS_DONE, "75e7a53"],
    ["基础设施", "Kafka EventEmitter", *STATUS_INFRA, "仅 LogEmitter，待 Kafka broker"],

    # ─── 入站协议 ───
    ["入站协议", "OpenAI /v1/chat/completions", *STATUS_DONE, ""],
    ["入站协议", "Anthropic /v1/messages", *STATUS_DONE, ""],
    ["入站协议", "Gemini /v1beta/models/:generateContent", *STATUS_DONE, ""],
    ["入站协议", "OpenAI /v1/embeddings", *STATUS_DONE, "fix: 810afd6"],
    ["入站协议", "GET /v1/models（含 AllowedModels 过滤）", *STATUS_DONE, ""],

    # ─── 认证与安全 ───
    ["认证安全", "HMAC-SHA256 Key 验证（4种 Auth 头）", *STATUS_DONE, ""],
    ["认证安全", "Status/Expiry/IP 白名单/模型权限 Checker", *STATUS_DONE, ""],
    ["认证安全", "认证前 IP 限速（preauth_limiter）", *STATUS_DONE, "P0"],
    ["认证安全", "爆破检测 + 动态封禁（abuse_detector）", *STATUS_DONE, "P0"],
    ["认证安全", "Honey Key / mTLS / JWT Auth", *STATUS_NO, "P3"],

    # ─── 流控限速 ───
    ["流控限速", "Key 级 RPM / TPM / 并发 / Quota", *STATUS_DONE, ""],
    ["流控限速", "租户级 RPM / TPM 聚合（tenant_limiter）", *STATUS_DONE, "P0"],
    ["流控限速", "SSE 独立并发池（stream_concurrency）", *STATUS_DONE, "P0"],
    ["流控限速", "平台总限速（PlatformLimiter）", *STATUS_DONE, ""],
    ["流控限速", "Soft Budget 告警（80% 阈值）", *STATUS_DONE, "d44b15b"],
    ["流控限速", "Quota 时间窗自动重置", *STATUS_INFRA, "需控制面 Job"],

    # ─── 路由 ───
    ["路由", "FixedOrderSelector（Priority 排序）", *STATUS_DONE, ""],
    ["路由", "WeightedModelSelector + WeightedKeySelector", *STATUS_DONE, "b5ca974"],
    ["路由", "TagFilter（OR 匹配 + default 兜底）", *STATUS_DONE, "4c99c33"],
    ["路由", "LeastBusyKeySelector + LeastBusyModelSelector", *STATUS_DONE, "25eff14"],
    ["路由", "HealthFilter（熔断剔除）", *STATUS_DONE, ""],
    ["路由", "CoolingFilter（429 冷却跳过）", *STATUS_DONE, ""],
    ["路由", "fallback_model（Level-3 降级）", *STATUS_DONE, ""],
    ["路由", "Context Window Fallback（触发降级）", *STATUS_DONE, "a348697"],
    ["路由", "Latency-Based Selector", *STATUS_NO, "P2，需延迟样本积累"],
    ["路由", "Cost-Based Selector", *STATUS_NO, "P3，需价格表"],
    ["路由", "Wildcard Model 路由", *STATUS_NO, "P3"],

    # ─── 上游 Provider ───
    ["Provider", "OpenAI（Chat + Embedding）", *STATUS_DONE, ""],
    ["Provider", "Anthropic（Chat）", *STATUS_DONE, ""],
    ["Provider", "Google Gemini（Chat + Embedding + Vision）", *STATUS_DONE, "91ea153"],
    ["Provider", "Azure OpenAI（api-version 可配置）", *STATUS_DONE, "4f971f4"],
    ["Provider", "DeepSeek / Kimi / Doubao / HunYuan / Qwen", *STATUS_DONE, ""],
    ["Provider", "Zhipu GLM（JWT HS256）", *STATUS_DONE, ""],
    ["Provider", "Cohere / Mistral / Groq（OpenAI-compat）", *STATUS_DONE, "c757a53"],
    ["Provider", "AWS Bedrock", *STATUS_NO, "P3，高复杂度"],

    # ─── 响应处理 ───
    ["响应处理", "OpenAI / Anthropic / Gemini 格式化", *STATUS_DONE, ""],
    ["响应处理", "SSE 跨协议转换（SSETransformWriter）", *STATUS_DONE, ""],
    ["响应处理", "Token 计量（provider精确 + 估算回退）", *STATUS_DONE, ""],
    ["响应处理", "TPM 事后修正（估算→实际）", *STATUS_DONE, ""],
    ["响应处理", "usage._gateway 响应扩展", *STATUS_DONE, "d44b15b"],
    ["响应处理", "X-Model-ID / X-Provider / X-RateLimit 头", *STATUS_DONE, ""],

    # ─── 推理参数 ───
    ["推理能力", "Reasoning 参数透传（3个 Provider）", *STATUS_DONE, "1bdff4c"],
    ["推理能力", "Gemini InlineData 视觉（图片输入）", *STATUS_DONE, "c8cebdc"],
    ["推理能力", "Kimi reasoning_content 多轮注入", *STATUS_NO, "P3"],

    # ─── 可观测性 ───
    ["可观测性", "UsageEvent 55字段（BufferedEmitter）", *STATUS_DONE, ""],
    ["可观测性", "ErrorEvent / UpstreamHealthEvent", *STATUS_DONE, ""],
    ["可观测性", "Prometheus 4 核心指标", *STATUS_DONE, ""],
    ["可观测性", "OpenTelemetry Trace", *STATUS_NO, "P1，待 OTEL Collector"],

    # ─── 容错 ───
    ["容错", "熔断器 Closed/Open/HalfOpen 三态", *STATUS_DONE, ""],
    ["容错", "上游 Key 429 冷却（Redis TTL）", *STATUS_DONE, ""],
    ["容错", "Retry 指数退避（0.5s-8s, Retry-After）", *STATUS_DONE, "29e902b"],
    ["容错", "BudgetGate + UpstreamKey RPM/TPM Gate", *STATUS_DONE, ""],

    # ─── 配置 ───
    ["配置", "Redis Pub/Sub 动态更新（2个频道）", *STATUS_DONE, ""],
    ["配置", "30s 定时全量刷新（防漏消息）", *STATUS_DONE, ""],
    ["配置", "KMS 解密上游 API Key", *STATUS_DONE, ""],
    ["配置", "Quota 时间窗 budget_duration", *STATUS_NO, "P2，需 KeyMeta 字段 + 控制面 Job"],
]

for i, row in enumerate(items, 3):
    ws9.row_dimensions[i].height = 22
    cat = row[0]; feat = row[1]; status_txt = row[2]; status_bg = row[3]
    note = row[4] if len(row) > 4 else ""
    commit = row[5] if len(row) > 5 else ""
    # col1: category
    c1 = ws9.cell(row=i, column=1)
    val(c1, cat, bg=NOTE_BG, bold=True, center=True)
    # col2: feature
    c2 = ws9.cell(row=i, column=2)
    val(c2, feat, bold=True)
    # col3: status
    c3 = ws9.cell(row=i, column=3)
    val(c3, status_txt, bg=status_bg, center=True)
    # col4: note
    c4 = ws9.cell(row=i, column=4)
    val(c4, note)
    # col5: commit
    c5 = ws9.cell(row=i, column=5)
    val(c5, commit, center=True, sz=8)

# ═══════════════════════════════════════════════════════════
# 更新 06_差距行动清单 — 标记已完成项
# ═══════════════════════════════════════════════════════════
# Find the sheet with Chinese name containing '06'
ws6 = None
for name in wb.sheetnames:
    if name.startswith("06"):
        ws6 = wb[name]
        break

if ws6:
    # Map of item keywords → new status
    DONE_ITEMS = {
        "认证前 IP 限速": "✅ 已完成",
        "401/403 爆破检测": "✅ 已完成",
        "租户级 RPM/TPM": "✅ 已完成",
        "SSE 独立并发池": "✅ 已完成",
        "Weighted Selector": "✅ 已完成",
        "Tag Routing Filter": "✅ 已完成",
        "Least-Busy Selector": "✅ 已完成",
        "usage._gateway": "✅ 已完成",
        "Soft Budget": "✅ 已完成",
        "Context Window Fallback": "✅ 已完成",
        "Retry 指数退避": "✅ 已完成",
        "主动健康检查": "✅ 已完成",
        "Doubao Embedding": "✅ 已完成（修复了 embedding 路径根本问题）",
        "Cohere / Mistral / Groq": "✅ 已完成",
    }

    for row in ws6.iter_rows(min_row=3):
        if not row[1] or not row[1].value:
            continue
        item_name = str(row[1].value)
        for keyword, new_status in DONE_ITEMS.items():
            if keyword in item_name:
                # Update col 6 (index 5) — 优先级列 or status
                # Actually update the last meaningful column
                # Find "优先级" column — it's col 6
                status_cell = row[5] if len(row) > 5 else None
                if status_cell:
                    status_cell.value = new_status
                    status_cell.fill = PatternFill("solid", fgColor=DONE_BG)
                    status_cell.font = Font(bold=True, size=9)
                    status_cell.alignment = Alignment(horizontal="center", vertical="center")
                break

# ═══════════════════════════════════════════════════════════
# 更新 08_模型能力缺口
# ═══════════════════════════════════════════════════════════
ws8 = None
for name in wb.sheetnames:
    if name.startswith("08"):
        ws8 = wb[name]
        break

if ws8:
    DONE_GAPS = {
        "Doubao Embedding": "✅ 已完成（修复了全局 embedding 路径 bug）",
        "Gemini Embedding": "✅ 已完成（新建 adapter_gemini_embed.go）",
        "Reasoning 参数透传": "✅ 已完成（reasoning_effort/thinking/thinkingBudget）",
        "Azure api-version": "✅ 已完成（RouteEntry.APIVersion 可配置）",
        "Gemini InlineData": "✅ 已完成（inlineData → ContentPart 双向转换）",
        "P0✅": "✅ 全部已完成",
    }
    for row in ws8.iter_rows(min_row=3):
        if not row[1] or not row[1].value:
            continue
        item = str(row[1].value)
        pri = str(row[0].value) if row[0].value else ""
        for keyword, new_status in DONE_GAPS.items():
            if keyword in item or (keyword == "P0✅" and pri.startswith("P0")):
                # Update col 6 (status)
                if len(row) >= 6 and row[5]:
                    row[5].value = new_status
                    row[5].fill = PatternFill("solid", fgColor=DONE_BG)
                    row[5].font = Font(bold=True, size=9)
                    row[5].alignment = Alignment(horizontal="center", vertical="center")
                break

# ═══════════════════════════════════════════════════════════
# 保存
# ═══════════════════════════════════════════════════════════
wb.save(PATH)
print("Done: " + PATH)
