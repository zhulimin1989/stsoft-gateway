"""
向 gateway_comparison_2026-04-23.xlsx 追加两个新 Sheet：
  07_支持模型清单  — 各 Provider 可接入的具体模型
  08_能力缺口补充  — 模型层面的缺口（更新 P0 完成状态 + 模型能力 gap）
"""

from openpyxl import load_workbook
from openpyxl.styles import PatternFill, Font, Alignment, Border, Side
from openpyxl.utils import get_column_letter

PATH = r"D:\github\tokenplatform-gateway\docs\gateway_comparison_2026-04-23.xlsx"
wb = load_workbook(PATH)

# ─── 样式 ───────────────────────────────────────────────────────
HEADER_BG  = "1F3864"
SECTION_BG = "2E75B6"
SUB_BG     = "BDD7EE"
DONE_BG    = "E2EFDA"
PARTIAL_BG = "FFF2CC"
MISSING_BG = "FCE4D6"
NOTE_BG    = "F2F2F2"
WHITE_BG   = "FFFFFF"

thin = Side(border_style="thin", color="CCCCCC")
def bdr(cell):
    cell.border = Border(left=thin, right=thin, top=thin, bottom=thin)

def hdr(cell, txt, bg=HEADER_BG, fg="FFFFFF", sz=10, bold=True, wrap=True):
    cell.value = txt
    cell.fill = PatternFill("solid", fgColor=bg)
    cell.font = Font(bold=bold, color=fg, size=sz)
    cell.alignment = Alignment(horizontal="center", vertical="center", wrap_text=wrap)
    bdr(cell)

def sec(cell, txt, bg=SECTION_BG, fg="FFFFFF"):
    cell.value = txt
    cell.fill = PatternFill("solid", fgColor=bg)
    cell.font = Font(bold=True, color=fg, size=10)
    cell.alignment = Alignment(horizontal="left", vertical="center", wrap_text=True)
    bdr(cell)

def val(cell, txt, bg=WHITE_BG, bold=False, center=False, sz=9):
    cell.value = txt
    cell.fill = PatternFill("solid", fgColor=bg)
    cell.font = Font(bold=bold, size=sz)
    cell.alignment = Alignment(
        horizontal="center" if center else "left",
        vertical="center", wrap_text=True)
    bdr(cell)

def icon(cell, status, detail=""):
    mp = {"yes": ("✅", DONE_BG), "part": ("🟡", PARTIAL_BG),
          "no": ("❌", MISSING_BG), "na": ("—", WHITE_BG)}
    ico, bg = mp.get(status, ("?", WHITE_BG))
    txt = ico if not detail else f"{ico} {detail}"
    cell.value = txt
    cell.fill = PatternFill("solid", fgColor=bg)
    cell.font = Font(size=9)
    cell.alignment = Alignment(horizontal="center", vertical="center")
    bdr(cell)

def col_w(ws, widths):
    for i, w in enumerate(widths, 1):
        ws.column_dimensions[get_column_letter(i)].width = w

# ═══════════════════════════════════════════════════════════════
# Sheet 07 — 支持模型清单
# ═══════════════════════════════════════════════════════════════
ws = wb.create_sheet("07_支持模型清单")
col_w(ws, [22, 32, 10, 8, 8, 8, 8, 30])
ws.freeze_panes = "A3"
ws.row_dimensions[1].height = 32
ws.row_dimensions[2].height = 28

ws.merge_cells("A1:H1")
hdr(ws["A1"],
    "各 Provider 可接入模型清单（模型名 = gw:model_catalog 注册的 logical model_id，upstream_name 由控制面配置）",
    sz=11)

cols = [
    ("Provider", HEADER_BG, "FFFFFF"),
    ("模型 ID（logical name / 建议注册名）", SECTION_BG, "FFFFFF"),
    ("上下文窗口", SECTION_BG, "FFFFFF"),
    ("Chat", SECTION_BG, "FFFFFF"),
    ("Vision", SECTION_BG, "FFFFFF"),
    ("Reasoning", SECTION_BG, "FFFFFF"),
    ("Embedding", SECTION_BG, "FFFFFF"),
    ("备注", HEADER_BG, "FFFFFF"),
]
for ci, (txt, bg, fg) in enumerate(cols, 1):
    hdr(ws.cell(row=2, column=ci), txt, bg=bg, fg=fg)

rows = [
    # ─── OpenAI ───
    ["OpenAI", "（Adapter: 原生 OpenAI，Bearer Auth）", "", "", "", "", "", ""],

    ["openai", "gpt-4o",               "128K",  "yes","yes","no", "no",  ""],
    ["openai", "gpt-4o-mini",          "128K",  "yes","yes","no", "no",  ""],
    ["openai", "gpt-4.1",              "1M",    "yes","yes","no", "no",  ""],
    ["openai", "gpt-4.1-mini",         "1M",    "yes","yes","no", "no",  ""],
    ["openai", "gpt-4.1-nano",         "1M",    "yes","yes","no", "no",  ""],
    ["openai", "o1",                   "200K",  "yes","yes","yes","no",  "reasoning"],
    ["openai", "o3",                   "200K",  "yes","yes","yes","no",  "reasoning"],
    ["openai", "o3-mini",              "200K",  "yes","yes","yes","no",  "reasoning"],
    ["openai", "o4-mini",              "200K",  "yes","yes","yes","no",  "reasoning"],
    ["openai", "text-embedding-3-small","8K",   "no", "no", "no", "yes", "embedding"],
    ["openai", "text-embedding-3-large","8K",   "no", "no", "no", "yes", "embedding"],
    ["openai", "text-embedding-ada-002","8K",   "no", "no", "no", "yes", "embedding"],

    # ─── Anthropic ───
    ["Anthropic", "（Adapter: 自定义，system提取/max_tokens必填/x-api-key）", "", "", "", "", "", ""],

    ["anthropic", "claude-haiku-4-5",   "200K", "yes","yes","yes","no", ""],
    ["anthropic", "claude-sonnet-4-5",  "200K", "yes","yes","yes","no", ""],
    ["anthropic", "claude-sonnet-4-6",  "1M",   "yes","yes","yes","no", "1M上下文"],
    ["anthropic", "claude-opus-4-1",    "200K", "yes","yes","yes","no", ""],
    ["anthropic", "claude-opus-4-5",    "200K", "yes","yes","yes","no", ""],
    ["anthropic", "claude-opus-4-6",    "200K", "yes","yes","yes","no", ""],

    # ─── Gemini ───
    ["Gemini", "（Adapter: 自定义，URL含模型名/:generateContent，x-goog-api-key）", "", "", "", "", "", ""],

    ["gemini", "gemini-2.0-flash",      "1M",   "yes","yes","no", "no", ""],
    ["gemini", "gemini-2.0-flash-lite", "1M",   "yes","yes","no", "no", ""],
    ["gemini", "gemini-2.5-flash",      "1M",   "yes","yes","yes","no", "reasoning"],
    ["gemini", "gemini-2.5-flash-lite", "1M",   "yes","yes","yes","no", "reasoning"],
    ["gemini", "gemini-2.5-pro",        "1M",   "yes","yes","yes","no", "reasoning"],

    # ─── Azure OpenAI ───
    ["Azure OpenAI", "（Adapter: 自定义URL deployments/{model}，api-key头，版本2024-02-01）", "", "", "", "", "", ""],

    ["azure", "gpt-4o（azure部署名）",       "128K", "yes","yes","no", "no", "UpstreamModel=部署名"],
    ["azure", "gpt-4o-mini（azure部署名）",  "128K", "yes","yes","no", "no", ""],
    ["azure", "gpt-4.1（azure部署名）",      "1M",   "yes","yes","no", "no", ""],
    ["azure", "gpt-4-turbo（azure部署名）",  "128K", "yes","yes","no", "no", ""],

    # ─── DeepSeek ───
    ["DeepSeek", "（Adapter: 复用OpenAI，base_url=api.deepseek.com）", "", "", "", "", "", ""],

    ["deepseek", "deepseek-chat",        "128K", "yes","no", "no", "no", ""],
    ["deepseek", "deepseek-v3",          "64K",  "yes","no", "no", "no", ""],
    ["deepseek", "deepseek-reasoner",    "128K", "yes","no", "yes","no", "reasoning，不支持tool call"],
    ["deepseek", "deepseek-r1",          "64K",  "yes","no", "yes","no", "reasoning"],

    # ─── Moonshot / Kimi ───
    ["Moonshot / Kimi", "（Adapter: 复用OpenAI，base_url=api.moonshot.ai）", "", "", "", "", "", ""],

    ["kimi", "moonshot-v1-8k",           "8K",   "yes","no", "no", "no", ""],
    ["kimi", "moonshot-v1-32k",          "32K",  "yes","no", "no", "no", ""],
    ["kimi", "moonshot-v1-128k",         "128K", "yes","no", "no", "no", ""],
    ["kimi", "kimi-latest",              "128K", "yes","yes","no", "no", ""],
    ["kimi", "kimi-k2.5",                "256K", "yes","yes","no", "no", "视觉理解"],
    ["kimi", "kimi-k2-thinking",         "128K", "yes","yes","yes","no", "reasoning+vision"],
    ["kimi", "kimi-thinking-preview",    "128K", "yes","no", "yes","no", "reasoning，不支持tool call"],

    # ─── Doubao / VolcEngine ───
    ["Doubao / VolcEngine", "（Adapter: 复用OpenAI，base_url=ark.cn-beijing.volces.com）", "", "", "", "", "", ""],

    ["doubao", "doubao-seed-2-0-pro",    "256K", "yes","yes","yes","no", "flagship"],
    ["doubao", "doubao-seed-2-0-lite",   "256K", "yes","yes","yes","no", ""],
    ["doubao", "doubao-seed-2-0-mini",   "256K", "yes","yes","yes","no", ""],
    ["doubao", "doubao-embedding",       "4K",   "no", "no", "no", "part","⚠️ 未接入！需要额外注册"],
    ["doubao", "doubao-embedding-large", "4K",   "no", "no", "no", "part","⚠️ 未接入！需要额外注册"],

    # ─── HunYuan ───
    ["腾讯混元 HunYuan", "（Adapter: 复用OpenAI，base_url=api.hunyuan.cloud.tencent.com）", "", "", "", "", "", ""],

    ["hunyuan", "hunyuan-pro",           "32K",  "yes","no", "no", "no", ""],
    ["hunyuan", "hunyuan-standard-256K", "256K", "yes","no", "no", "no", ""],
    ["hunyuan", "hunyuan-turbo",         "256K", "yes","no", "no", "no", ""],
    ["hunyuan", "hunyuan-vision",        "8K",   "yes","yes","no", "no", ""],

    # ─── Qwen / DashScope ───
    ["阿里 Qwen / DashScope", "（Adapter: 复用OpenAI，base_url=dashscope.aliyuncs.com/compatible-mode/v1）", "", "", "", "", "", ""],

    ["qwen", "qwen-turbo",               "1M",   "yes","no", "yes","no", ""],
    ["qwen", "qwen-plus",                "129K", "yes","no", "yes","no", ""],
    ["qwen", "qwen-max",                 "30K",  "yes","no", "yes","no", ""],
    ["qwen", "qwen-flash",               "1M",   "yes","no", "yes","no", ""],
    ["qwen", "qwen3-max",                "258K", "yes","no", "yes","no", "reasoning"],
    ["qwen", "qwen3-coder-plus",         "—",    "yes","no", "yes","no", "code reasoning"],
    ["qwen", "qwq-plus",                 "98K",  "yes","no", "yes","no", "reasoning"],
    ["qwen", "qwen3-vl-32b-instruct",    "—",    "yes","yes","no", "no", "视觉"],
    ["qwen", "qwen3-vl-32b-thinking",    "—",    "yes","yes","yes","no", "视觉+reasoning"],

    # ─── Zhipu / GLM ───
    ["智谱 GLM / ZhipuAI", "（Adapter: 自定义JWT HS256，URL=/api/paas/v4/chat/completions）", "", "", "", "", "", ""],

    ["zhipu", "glm-4",                   "128K", "yes","no", "no", "no", "flagship"],
    ["zhipu", "glm-4-plus",              "128K", "yes","no", "no", "no", ""],
    ["zhipu", "glm-4-long",              "1M",   "yes","no", "no", "no", "1M上下文"],
    ["zhipu", "glm-4-air",               "128K", "yes","no", "no", "no", "高性价比"],
    ["zhipu", "glm-4-flash",             "128K", "yes","no", "no", "no", "免费版"],
    ["zhipu", "glm-4v",                  "2K",   "yes","yes","no", "no", "视觉"],
    ["zhipu", "glm-4v-plus",             "8K",   "yes","yes","no", "no", "视觉增强"],
    ["zhipu", "glm-zero-preview",        "16K",  "yes","no", "yes","no", "reasoning preview"],
]

CAPABILITY_COLS = {3, 4, 5, 6}  # Chat/Vision/Reasoning/Embedding → icon status

r = 3
for row_data in rows:
    is_sep = row_data[0] != row_data[0].lower() and row_data[1].startswith("（")
    ws.row_dimensions[r].height = 22 if not is_sep else 20
    for ci, val_txt in enumerate(row_data, 1):
        c = ws.cell(row=r, column=ci)
        if is_sep:
            # section header spanning all columns
            if ci == 1:
                ws.merge_cells(f"A{r}:H{r}")
                sec(c, f"  {row_data[0]}  {row_data[1]}")
            else:
                pass  # merged cells — skip
        elif ci in CAPABILITY_COLS:
            icon(c, val_txt)
        else:
            bg = WHITE_BG
            if ci == 1:
                bg = NOTE_BG
            if ci == 2 and "未接入" in str(row_data[7]):
                bg = MISSING_BG
            val(c, val_txt, bg=bg, bold=(ci == 1))
    r += 1

# ═══════════════════════════════════════════════════════════════
# Sheet 08 — 模型能力缺口 & 行动项（补充到 06 行动清单）
# ═══════════════════════════════════════════════════════════════
ws2 = wb.create_sheet("08_模型能力缺口")
col_w(ws2, [8, 28, 18, 46, 14, 14])
ws2.freeze_panes = "A3"
ws2.row_dimensions[1].height = 32
ws2.row_dimensions[2].height = 28

ws2.merge_cells("A1:F1")
hdr(ws2["A1"], "模型层面能力缺口 & 行动项（补充 06_差距行动清单）", sz=11)

cols2 = [
    ("优先级", HEADER_BG, "FFFFFF"),
    ("缺口项", HEADER_BG, "FFFFFF"),
    ("涉及 Provider", SECTION_BG, "FFFFFF"),
    ("实现要点", SECTION_BG, "FFFFFF"),
    ("预估工期", HEADER_BG, "FFFFFF"),
    ("当前状态", HEADER_BG, "FFFFFF"),
]
for ci, (txt, bg, fg) in enumerate(cols2, 1):
    hdr(ws2.cell(row=2, column=ci), txt, bg=bg, fg=fg)

gaps = [
    # ─── 已完成（P0）───
    ("P0✅", "认证前 IP 限速（PreAuthIPLimiter）",
     "全部", "gw:abuse:ip_rpm:{ip}:{min}，60次/min默认", "1天", "✅ 已完成"),
    ("P0✅", "爆破检测 + 动态封禁（AbuseDetector）",
     "全部", "401/403计数→阈值20次→SET gw:block:ip:{ip} EX 3600", "1.5天", "✅ 已完成"),
    ("P0✅", "租户级 RPM/TPM 聚合限速（TenantRPMChecker）",
     "全部", "gw:rpm:tenant:{tid}:{min}，KeyMeta.TenantRPMLimit", "1天", "✅ 已完成"),
    ("P0✅", "SSE 独立并发池（StreamConcurrencyChecker）",
     "全部", "gw:cc:sse:key:{kid}，rc.Stream==true时独立限制", "0.5天", "✅ 已完成"),

    # ─── 模型层面缺口 ───
    ("", "─── 以下为模型层面新增缺口 ───", "", "", "", ""),

    ("P1", "Doubao Embedding 接入",
     "doubao/volcengine",
     "volcengine 有 doubao-embedding/doubao-embedding-large\n"
     "当前出站无此 Provider 的 embedding 路由\n"
     "在 AdapterRegistry 为 doubao 注册 OpenAI embedding adapter\n"
     "控制面写入 gw:routes 的 embedding capability 路由",
     "0.5天", "❌ 未接入"),

    ("P1", "Gemini Embedding 接入（gemini-embedding-001）",
     "gemini",
     "Gemini 有原生 embedding API：POST /v1beta/models/{m}:embedContent\n"
     "格式与 /v1/embeddings 完全不同（content 字段而非 input）\n"
     "需要新建 adapter_gemini_embed.go",
     "1天", "❌ 未接入"),

    ("P2", "Reasoning 参数透传（thinking_budget / reasoning_effort）",
     "anthropic / gemini / openai o-series",
     "各厂商 reasoning 参数：\n"
     "  - Anthropic: thinking.budget_tokens\n"
     "  - Gemini 2.5: thinkingConfig.thinkingBudget\n"
     "  - OpenAI o-series: reasoning_effort (low/medium/high)\n"
     "当前 StandardRequest 没有这些字段，适配器也不透传\n"
     "需要加 ModelParameters 透传或专门字段",
     "1.5天", "❌ 未支持"),

    ("P2", "Azure API 版本可配置化",
     "azure",
     "当前硬编码 api-version=2024-02-01\n"
     "Azure GPT-4.1 需要更新的 api-version (2025-xx)\n"
     "在 PoolKey 或 RouteEntry 加 api_version 字段\n"
     "adapter_azure.go 从 plan 读取而非硬编码",
     "0.5天", "❌ 硬编码"),

    ("P2", "Gemini InlineData / 文件上传（视觉）",
     "gemini",
     "decoder_gemini.go 注释：InlineData and FileData omitted for v0.1\n"
     "Gemini 视觉请求中图片通过 inlineData.data（base64）传递\n"
     "需要在 DecodeGeminiRequest 解析 inlineData parts\n"
     "并在 adapter_gemini.go BuildRequest 中组装",
     "1天", "❌ v0.1 未做"),

    ("P2", "Doubao 端点 ID 模式支持",
     "doubao/volcengine",
     "Doubao 生产环境 model 字段是端点 ID：ep-xxxxxxxx\n"
     "通过 RouteEntry.UpstreamModel 配置为实际端点 ID 即可\n"
     "无需代码改动，只需控制面正确配置 upstream_name",
     "0天（配置）", "✅ 配置可解"),

    ("P3", "Kimi / Moonshot reasoning_content 注入",
     "kimi",
     "kimi-k2-thinking 多轮 tool_call 时需要在 assistant message 中\n"
     "注入 reasoning_content 字段（上一轮的思考过程）\n"
     "否则会报参数错误\n"
     "当前 OpenAI adapter 不处理此字段",
     "1天", "❌ 未支持"),

    ("P3", "qwen3 / deepseek-r1 streaming thinking 块",
     "qwen / deepseek",
     "推理模型 SSE 流中有 <think>...</think> 思考块\n"
     "需要决策：透传给客户端 or 过滤掉\n"
     "当前 SSE 解析器作为纯文本透传，不过滤\n"
     "可在 SSETransformWriter 按需过滤 reasoning_content delta",
     "0.5天", "🟡 透传但未处理"),

    ("P3", "模型能力元数据完善（context_window / max_output）",
     "全部",
     "当前 ModelCatalogEntry.capabilities 只有字符串 tag\n"
     "建议控制面为每个注册模型填写：\n"
     "  context_window, max_output, capabilities[]\n"
     "用于 /v1/models 返回准确的模型信息给客户端",
     "配置工作", "🟡 结构有，数据待填"),
]

P0_BG  = "C00000"
P1_BG  = "FF7F00"
P2_BG  = "FFC000"
P3_BG  = "D9D9D9"
DONE_P = "375623"

priority_colors = {
    "P0✅": (DONE_P, "FFFFFF"),
    "P1":   (P1_BG,  "FFFFFF"),
    "P2":   (P2_BG,  "000000"),
    "P3":   (P3_BG,  "000000"),
    "":     (SUB_BG, "000000"),
}

for i, row in enumerate(gaps, 3):
    ws2.row_dimensions[i].height = 52 if row[0] else 18
    is_sep = row[1].startswith("─")
    for ci, txt in enumerate(row, 1):
        c = ws2.cell(row=i, column=ci)
        if is_sep:
            if ci == 1:
                ws2.merge_cells(f"A{i}:F{i}")
                sec(c, f"  {row[1]}")
            else:
                c.fill = PatternFill("solid", fgColor=SECTION_BG)
                bdr(c)
            continue
        if ci == 1:
            pri = row[0]
            bg_c, fg_c = priority_colors.get(pri, (WHITE_BG, "000000"))
            c.value = pri
            c.fill = PatternFill("solid", fgColor=bg_c)
            c.font = Font(bold=True, color=fg_c, size=9)
            c.alignment = Alignment(horizontal="center", vertical="center")
        elif ci == 6:
            txt_l = txt
            if txt_l.startswith("✅"):
                bg_v = DONE_BG
            elif txt_l.startswith("❌"):
                bg_v = MISSING_BG
            elif txt_l.startswith("🟡"):
                bg_v = PARTIAL_BG
            else:
                bg_v = WHITE_BG
            val(c, txt, bg=bg_v, center=True)
        else:
            val(c, txt, bold=(ci == 2))
        bdr(c)

# ═══════════════════════════════════════════════════════════════
# 更新 00_总览：在模型相关行追加说明
# ═══════════════════════════════════════════════════════════════
ws0 = wb["00_总览"]

# 找到最后一行，追加分隔 + 模型支持说明
last_row = ws0.max_row + 2
ws0.merge_cells(f"A{last_row}:D{last_row}")
sec(ws0.cell(row=last_row, column=1),
    "【模型覆盖补充（2026-04-23 新增 Sheet 07/08）】")
for c in range(1, 5):
    bdr(ws0.cell(row=last_row, column=c))

model_notes = [
    ["模型名称注册方式",
     "动态配置（Redis gw:model_catalog），网关代码无硬编码模型名",
     "同样动态，DB+YAML 两种方式",
     "两者都是纯配置驱动，无代码硬编码模型列表"],
    ["可接入 Chat 模型总量",
     "10 个 Provider，每 Provider 少则 4 个多则 20+ 个模型",
     "~118 个 Provider，每 Provider 数十个模型",
     "Provider 数差距 10x，单 Provider 内模型数量相近"],
    ["中国 Provider 模型覆盖",
     "✅ 深度支持：DeepSeek/Kimi/Doubao/HunYuan/Qwen/GLM 主要模型",
     "覆盖 DeepSeek/Kimi/Qwen/GLM，缺腾讯混元",
     "我们反而比 LiteLLM 多支持腾讯混元"],
    ["Reasoning 模型支持",
     "✅ 适配器可透传（无额外处理）",
     "✅ 有 thinking_budget 等专门处理",
     "我们缺 reasoning 参数透传（P2）"],
    ["Embedding Provider 覆盖",
     "✅ 仅 OpenAI（text-embedding-3-*）",
     "33 个 Provider 的 embedding",
     "Doubao/Gemini embedding 未接入（P1）"],
    ["Vision 模型支持",
     "✅ 支持（decoder 检测 image_url），但 Gemini InlineData 未做",
     "✅ 完整",
     "Gemini 视觉完整支持需要补 InlineData 解析（P2）"],
]

for j, row in enumerate(model_notes, last_row + 1):
    ws0.row_dimensions[j].height = 28
    for ci, txt in enumerate(row, 1):
        c = ws0.cell(row=j, column=ci)
        bg = WHITE_BG
        if ci == 2:
            if "✅" in txt: bg = DONE_BG
            elif "❌" in txt: bg = MISSING_BG
        val(c, txt, bg=bg, bold=(ci == 1))
        bdr(c)

# ═══════════════════════════════════════════════════════════════
# 保存
# ═══════════════════════════════════════════════════════════════
wb.save(PATH)
print("Done: " + PATH)
