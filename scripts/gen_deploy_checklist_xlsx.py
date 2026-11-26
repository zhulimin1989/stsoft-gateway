#!/usr/bin/env python3
"""Generate publisher+gateway deployment checklist as Excel workbook.

Output: docs/2026-05-22-publisher-gateway-deployment-checklist.xlsx
Source: docs/2026-05-22-publisher-gateway-deployment-checklist.md

Sheets:
  1. 上线信息卡
  2. Scope 分级判定
  3. T-7+ 前置准备
  4. T-3 staging 准备
  5. T-1 最终检查
  6. T-0 部署执行
  7. T+1 上线后验证
  8. T+1d/T+7d 长尾
  9. 异常回滚 trigger
 10. 灰度能力评估
 11. 兼容性债务
 12. 灰度工具箱
 13. Memory 原则对账
"""

from __future__ import annotations

import datetime
from pathlib import Path

from openpyxl import Workbook
from openpyxl.styles import Alignment, Border, Font, PatternFill, Side
from openpyxl.utils import get_column_letter
from openpyxl.worksheet.datavalidation import DataValidation
from openpyxl.worksheet.worksheet import Worksheet

REPO_ROOT = Path(__file__).resolve().parent.parent
OUTPUT = REPO_ROOT / "docs" / "2026-05-22-publisher-gateway-deployment-checklist.xlsx"

# ── styles ─────────────────────────────────────────────────────────────

THIN = Side(border_style="thin", color="CCCCCC")
BORDER = Border(left=THIN, right=THIN, top=THIN, bottom=THIN)

HEADER_FILL = PatternFill("solid", fgColor="1F4E78")
HEADER_FONT = Font(name="Microsoft YaHei", bold=True, color="FFFFFF", size=11)

SECTION_FILL = PatternFill("solid", fgColor="305496")
SECTION_FONT = Font(name="Microsoft YaHei", bold=True, color="FFFFFF", size=12)

P0_FILL = PatternFill("solid", fgColor="F8CBAD")
P1_FILL = PatternFill("solid", fgColor="FFE699")
P2_FILL = PatternFill("solid", fgColor="C6E0B4")
P3_FILL = PatternFill("solid", fgColor="DDEBF7")
NA_FILL = PatternFill("solid", fgColor="F2F2F2")

BODY_FONT = Font(name="Microsoft YaHei", size=10)
BOLD_FONT = Font(name="Microsoft YaHei", bold=True, size=10)
WRAP = Alignment(wrap_text=True, vertical="top")
CENTER = Alignment(horizontal="center", vertical="center")

PRIORITY_FILL = {
    "P0": P0_FILL,
    "P1": P1_FILL,
    "P2": P2_FILL,
    "P3": P3_FILL,
    "-": NA_FILL,
    "": NA_FILL,
}

STATUS_OPTIONS = '"待办,进行中,完成,N/A,阻塞"'

# ── helpers ────────────────────────────────────────────────────────────


def style_header(ws: Worksheet, row: int, col_count: int) -> None:
    for col_idx in range(1, col_count + 1):
        cell = ws.cell(row=row, column=col_idx)
        cell.fill = HEADER_FILL
        cell.font = HEADER_FONT
        cell.alignment = Alignment(horizontal="center", vertical="center", wrap_text=True)
        cell.border = BORDER


def style_section(ws: Worksheet, row: int, col_count: int) -> None:
    ws.merge_cells(start_row=row, start_column=1, end_row=row, end_column=col_count)
    cell = ws.cell(row=row, column=1)
    cell.fill = SECTION_FILL
    cell.font = SECTION_FONT
    cell.alignment = Alignment(horizontal="left", vertical="center", wrap_text=True)
    cell.border = BORDER


def write_checklist_sheet(
    wb: Workbook,
    title: str,
    sections: list[tuple[str, list[tuple[str, str, str]]]],
) -> Worksheet:
    """Sheet for time-phase checklists.

    sections: list of (section_title, items) where each item is
    (维度, 检查项, 优先级).
    """
    ws = wb.create_sheet(title)
    headers = ["维度", "检查项", "优先级", "Owner", "状态", "完成时间", "备注"]

    # header row
    for col_idx, h in enumerate(headers, start=1):
        ws.cell(row=1, column=col_idx, value=h)
    style_header(ws, 1, len(headers))

    ws.column_dimensions["A"].width = 18
    ws.column_dimensions["B"].width = 70
    ws.column_dimensions["C"].width = 10
    ws.column_dimensions["D"].width = 14
    ws.column_dimensions["E"].width = 12
    ws.column_dimensions["F"].width = 22
    ws.column_dimensions["G"].width = 35

    ws.freeze_panes = "A2"

    status_dv = DataValidation(type="list", formula1=STATUS_OPTIONS, allow_blank=True)
    status_dv.add(f"E2:E1000")
    ws.add_data_validation(status_dv)

    row = 2
    for section_title, items in sections:
        # section header row
        ws.cell(row=row, column=1, value=section_title)
        style_section(ws, row, len(headers))
        row += 1
        for dim, item, pri in items:
            ws.cell(row=row, column=1, value=dim).font = BODY_FONT
            ws.cell(row=row, column=2, value=item).font = BODY_FONT
            ws.cell(row=row, column=3, value=pri).font = BOLD_FONT
            ws.cell(row=row, column=4, value="").font = BODY_FONT
            ws.cell(row=row, column=5, value="待办").font = BODY_FONT
            ws.cell(row=row, column=6, value="").font = BODY_FONT
            ws.cell(row=row, column=7, value="").font = BODY_FONT
            for col_idx in range(1, len(headers) + 1):
                c = ws.cell(row=row, column=col_idx)
                c.alignment = WRAP
                c.border = BORDER
            # color priority cell
            pri_cell = ws.cell(row=row, column=3)
            pri_cell.fill = PRIORITY_FILL.get(pri, NA_FILL)
            pri_cell.alignment = CENTER
            row += 1

    return ws


def write_keyvalue_sheet(
    wb: Workbook,
    title: str,
    rows: list[tuple[str, str]],
    intro: str = "",
) -> Worksheet:
    ws = wb.create_sheet(title)
    ws.column_dimensions["A"].width = 32
    ws.column_dimensions["B"].width = 80

    cursor = 1
    if intro:
        ws.cell(row=cursor, column=1, value=intro)
        ws.merge_cells(start_row=cursor, start_column=1, end_row=cursor, end_column=2)
        cell = ws.cell(row=cursor, column=1)
        cell.font = BODY_FONT
        cell.alignment = WRAP
        cursor += 1

    ws.cell(row=cursor, column=1, value="字段")
    ws.cell(row=cursor, column=2, value="值")
    style_header(ws, cursor, 2)
    cursor += 1

    for key, val in rows:
        ws.cell(row=cursor, column=1, value=key).font = BOLD_FONT
        ws.cell(row=cursor, column=2, value=val).font = BODY_FONT
        for col_idx in range(1, 3):
            c = ws.cell(row=cursor, column=col_idx)
            c.alignment = WRAP
            c.border = BORDER
        cursor += 1

    ws.freeze_panes = f"A{2 + (1 if intro else 0)}"
    return ws


def write_table_sheet(
    wb: Workbook,
    title: str,
    headers: list[str],
    rows: list[list[str]],
    col_widths: list[int] | None = None,
) -> Worksheet:
    ws = wb.create_sheet(title)
    for col_idx, h in enumerate(headers, start=1):
        ws.cell(row=1, column=col_idx, value=h)
    style_header(ws, 1, len(headers))

    if col_widths is None:
        col_widths = [20] * len(headers)
    for idx, w in enumerate(col_widths, start=1):
        ws.column_dimensions[get_column_letter(idx)].width = w

    ws.freeze_panes = "A2"

    for row_idx, row_vals in enumerate(rows, start=2):
        for col_idx, val in enumerate(row_vals, start=1):
            c = ws.cell(row=row_idx, column=col_idx, value=val)
            c.font = BODY_FONT
            c.alignment = WRAP
            c.border = BORDER

    return ws


# ── content ────────────────────────────────────────────────────────────


def main() -> None:
    wb = Workbook()
    wb.remove(wb.active)  # drop default sheet

    # ── Sheet 1: 上线信息卡 ──
    write_keyvalue_sheet(
        wb,
        "1.上线信息卡",
        rows=[
            ("上线日期 / 时间窗", "YYYY-MM-DD HH:MM - HH:MM (UTC+8)"),
            ("Gateway commit SHA", ""),
            ("Publisher commit SHA", ""),
            ("涉及 Redis schema 变更", "yes / no"),
            ("涉及 PG 迁移", "yes / no"),
            ("涉及 wire schema breaking", "yes / no"),
            ("涉及 KMS / Key pool 数据", "yes / no"),
            ("涉及 catalog model 变更", "yes / no"),
            ("上线 owner", ""),
            ("二审 owner(必须不同人)", ""),
            ("Oncall 覆盖", ""),
            ("回滚指挥", ""),
            ("变更通告群 / 工单 URL", ""),
            ("Scope 等级评估", "L0 / L1 / L2 / L3 — 参 sheet 2"),
        ],
        intro="每次发布必填。完整文档参见 docs/2026-05-22-publisher-gateway-deployment-checklist.md",
    )

    # ── Sheet 2: scope 分级判定 ──
    write_table_sheet(
        wb,
        "2.Scope 分级",
        headers=["等级", "触发条件", "后续要求"],
        rows=[
            ["L0 hotfix", "单 commit bug fix,无 schema 变更,无配置变更", "简化版 — 跳过 T-3/T-1 大部分,直接 staging smoke 后上"],
            ["L1 minor", "多 commit 功能改进,配置 yaml 变更,无 schema 变更", "走全 checklist,可压缩到 1 天"],
            ["L2 major", "Wire schema 变化(如 UsageEvent v1→v2)或跨仓数据格式联合升级(如 api_type→api_types)", "全 checklist 必走,3-7 天"],
            ["L3 infra", "KMS key rotation / Kafka topic 重建 / PG migration / Region failover", "单独走特殊场景手册,绝不能塞进常规上线窗"],
        ],
        col_widths=[14, 50, 60],
    )

    # ── Sheet 3: T-7+ 前置准备 ──
    write_checklist_sheet(
        wb,
        "3.T-7+ 前置准备",
        sections=[
            ("代码评审", [
                ("代码评审", "所有变更走过 PR review,至少 1 reviewer approve", "P0"),
                ("代码评审", "每个 PR 关联 task / issue / 设计 doc,讲清楚\"为什么改\"", "P0"),
                ("代码评审", "Breaking change PR 在 PR description 显式标 BREAKING: 前缀", "P0"),
                ("代码评审", "[gateway 不造业务子系统] 遵守 — 不引入 tenant/RBAC/审计面", "P1"),
                ("代码评审", "[event 只放事实不放派生字段]", "P1"),
                ("代码评审", "[字段正交先经验验证] 无投机字段", "P1"),
                ("代码评审", "[写 Redis 必须带 TTL] 任一 SET/HSET/ZADD 无 TTL 视 bug", "P0"),
                ("代码评审", "[日志禁打 API key] Authorization/Bearer/raw key 全部 redacted", "P0"),
                ("代码评审", "[TDD 严格先后] 测试先红 → 实现 → 跑绿", "P1"),
                ("代码评审", "golangci-lint 0 warning(make lint)", "P1"),
                ("代码评审", "govet 0 warning", "P1"),
            ]),
            ("测试覆盖", [
                ("测试覆盖", "单测全过:make test (GOARCH=amd64 兼容 32-bit 工具链)", "P0"),
                ("测试覆盖", "e2e 测试全过:go test ./internal/e2e/...", "P0"),
                ("测试覆盖", "上游协议适配改动有 per_vendor_realistic_test_bodies 真实 wire shape fixture", "P0"),
                ("测试覆盖", "新 endpoint / 新 emit point 有 endpoint test(不允许只 build pass + 包级测试 pass 就推)", "P0"),
                ("测试覆盖", "e2e 覆盖 UsageEvent 真实带 token info(参 responses_streaming_usage_e2e_test.go 模式)", "P1"),
                ("测试覆盖", "race 检测在 Linux CI 跑通(Windows 32-bit 工具链 cgo 不可用是已知限制)", "P1"),
            ]),
            ("跨仓 schema 一致性", [
                ("跨仓 schema", "gateway / publisher / billing 对 wire schema 版本一致", "P0"),
                ("跨仓 schema", "UsageEvent v2 / ErrorEvent v1 / RequestEvent v1 / ProcessEvent v1 / OpsEvent v1 — 当前 prod 版本", "P0"),
                ("跨仓 schema", "如涉及 schema bump:消费方先升级一轮 双读 → gateway 切 → 消费方下旧版,不允许并行硬切", "P0"),
                ("跨仓 schema", "publisher schema migration + gateway schema 读改动必须配对,不允许 gateway 先发", "P0"),
            ]),
            ("设计 doc 落盘", [
                ("设计 doc", "非平凡功能:有设计 doc 进 docs/YYYY-MM-DD-*.md", "P1"),
                ("设计 doc", "明确\"不做的事\"清单(防 scope creep)", "P2"),
                ("设计 doc", "跟 memory 原则对账段", "P2"),
                ("设计 doc", "决策点全收口,不留 ack", "P2"),
            ]),
        ],
    )

    # ── Sheet 4: T-3 staging 准备 ──
    write_checklist_sheet(
        wb,
        "4.T-3 staging 准备",
        sections=[
            ("Staging 环境", [
                ("Staging 环境", "Staging gateway 已部署最新代码 SHA", "P1"),
                ("Staging 环境", "Staging publisher 已部署最新代码 SHA", "P1"),
                ("Staging 环境", "Staging Redis 数据状态跟 prod 同 schema", "P1"),
                ("Staging 环境", "Staging Kafka topic 已建,partition 数 ≥ prod", "P1"),
                ("Staging 环境", "Staging PG migration 已跑通(如有)", "P0"),
            ]),
            ("Staging 验证", [
                ("Staging 验证", "Smoke test 全过(test/connectivity_test.py)", "P0"),
                ("Staging 验证", "至少 5 个 provider 的 chat 跑通(OpenAI/Anthropic/Gemini/Zhipu/DeepSeek 各一)", "P0"),
                ("Staging 验证", "SSE 流式至少跑一次,captured UsageEvent 含 token info(参 connectivity_result_*.json 形态)", "P0"),
                ("Staging 验证", "失败路径跑通:model_not_found / upstream_unavailable / 上游 4xx — 验 ErrorEvent fail_stage 标对", "P0"),
                ("Staging 验证", "配置 hot reload 验证(改 Redis hash → Pub/Sub 触发 gateway 重新加载)", "P1"),
                ("Staging 验证", "灰度跑 24 小时后无异常告警", "P1"),
            ]),
            ("Redis schema 变更(如有)", [
                ("Redis schema", "Redis schema 变更走过 dry-run", "P0"),
                ("Redis schema", "旧 schema 数据兼容性:UnmarshalJSON 等 promote 逻辑覆盖", "P0"),
                ("Redis schema", "Redis Pub/Sub channel 变更同步切", "P0"),
                ("Redis schema", "涉及 TTL 变更?永远不允许永久 key", "P0"),
                ("Redis schema", "旧字段下架时间表(单向 ratchet)", "P1"),
            ]),
            ("PG migration(如有)", [
                ("PG migration", "Migration 跑 backup 后 dry-run", "P0"),
                ("PG migration", "Migration 可逆(down migration 存在)", "P0"),
                ("PG migration", "50M+ 行表的 NOT NULL/列改动有 backfill 计划 + 锁分析", "P0"),
                ("PG migration", "Migration 不触发长时间锁(EXPLAIN/pg_locks 验)", "P0"),
                ("PG migration", "灰度 staging 先跑 + 监控 PG 性能 24h", "P1"),
                ("PG migration", "Migration 跟 gateway/publisher 代码 SHA 关联", "P1"),
            ]),
            ("Wire schema breaking(如有)", [
                ("Wire breaking", "所有消费方收到通告 + 阅读 schema diff", "P0"),
                ("Wire breaking", "双读期 dual-write 实现:gateway 同时发新旧两种 wire 至少 1 周", "P0"),
                ("Wire breaking", "消费方升级 → gateway 停发旧版 → 消费方下旧版 三步 lockstep,禁止并行硬切", "P0"),
                ("Wire breaking", "schema 版本字段顶层 Version 必须 bump", "P0"),
                ("Wire breaking", "文档更新:docs/event-schema-evolution.md 或类似落新版规约", "P1"),
            ]),
            ("KMS / Key pool 变更(如有)", [
                ("KMS / Key", "新 KMS key id 跟 gateway 进程身份(IRSA/Workload Identity)绑定", "P0"),
                ("KMS / Key", "旧 key 在新 key 部署生效前禁止 disable(双 key 并行至少 24h)", "P0"),
                ("KMS / Key", "vendor API key 加密用新 KMS key 后,publisher 同步把存量 key 重新加密一遍存 Redis", "P0"),
                ("KMS / Key", "gateway 启动时 vendor key 解密成功率 100%(admindebug /state/keypool decrypt_failed 为 0)", "P1"),
            ]),
            ("Catalog model 变更(如有)", [
                ("Catalog", "新增 model alias 不带 /(feedback_model_name_bare_only)", "P0"),
                ("Catalog", "新增 model 有 routes 配置(0 routes 视为 bug,参 glm-4.7 案例)", "P0"),
                ("Catalog", "capabilities 字段如实声明 — chat/vision/tools/reasoning/caching,不允许虚标", "P0"),
                ("Catalog", "新 provider 的 api_types 数组非空", "P0"),
                ("Catalog", "多 binding 不要有 InboundPathPrefix 冲突", "P0"),
            ]),
        ],
    )

    # ── Sheet 5: T-1 最终检查 ──
    write_checklist_sheet(
        wb,
        "5.T-1 最终检查",
        sections=[
            ("配置 / 环境变量", [
                ("Config", "GATEWAY_HMAC_SECRET 生产值已落 K8s Secret,gateway 拉到", "P0"),
                ("Config", "KMS_KEY_ID / KMS_REGION 正确", "P0"),
                ("Config", "GATEWAY_CONFIG 指向正确 yaml(prod/staging 不混)", "P0"),
                ("Config", "Kafka brokers / SASL credentials 正确", "P0"),
                ("Config", "Redis 连接串正确", "P0"),
                ("Config", "S3 bucket + IRSA(如启用 raw body capture)", "P0"),
                ("Config", "GATEWAY_DISPATCH_FAST_PATH 状态明确(默认开,如关需写明)", "P1"),
                ("Config", "GATEWAY_RESPONSES_COMPATIBLE_STRICT 状态明确", "P1"),
                ("Config", "GATEWAY_RESPONSES_MODE_HEADER_STRICT 状态明确", "P1"),
                ("Config", "strict 模式相关 env 全部清单核对", "P1"),
            ]),
            ("基础设施容量", [
                ("容量", "Kafka 单 topic 容量按 sample_rate × QPS × avg_event_size 估算,有 50% headroom", "P0"),
                ("容量", "PG 容量估算覆盖未来 30 天数据增长", "P0"),
                ("容量", "Redis 内存使用 < 70% 容量", "P0"),
                ("容量", "Gateway pod CPU/内存 limit 跟基线对比无显著退化", "P0"),
                ("容量", "L2 outbox PG 容量评估(异常时短时存事件)", "P1"),
            ]),
            ("监控 / 告警", [
                ("监控", "Grafana 看板已就绪 — gateway 健康/事件率/上游成功率/p99 延迟", "P0"),
                ("监控", "告警阈值已 review(本次变更可能改动哪些 metric)", "P0"),
                ("监控", "Alertmanager 路由正确,oncall 能收到 P2 告警", "P0"),
                ("监控", "新加 metric 已注册(Prometheus 注册码 review)", "P1"),
                ("监控", "日志 schema 兼容现有 ELK/Datadog query", "P1"),
            ]),
            ("团队就绪", [
                ("团队", "上线 owner 当天在线", "P0"),
                ("团队", "Oncall 当天覆盖", "P0"),
                ("团队", "回滚指挥已确认 SHA / 步骤", "P0"),
                ("团队", "客户支持知晓上线时间窗", "P0"),
                ("团队", "跨仓团队(publisher / billing)知晓", "P0"),
                ("团队", "上下游消费方(billing pipeline / 推荐分析)知晓", "P1"),
            ]),
            ("回滚预案", [
                ("回滚", "回滚 commit SHA 明确(通常是上线前 prod 跑的 SHA)", "P0"),
                ("回滚", "如有 schema 变更:回滚是否破坏 schema 兼容性已评估", "P0"),
                ("回滚", "PG migration 有 down migration 可跑", "P0"),
                ("回滚", "Redis 数据回滚策略(快照?重写?)", "P0"),
                ("回滚", "回滚演练:staging 跑过一次完整 deploy → rollback 流程", "P1"),
            ]),
        ],
    )

    # ── Sheet 6: T-0 部署执行 ──
    write_checklist_sheet(
        wb,
        "6.T-0 部署执行",
        sections=[
            ("部署前 5 分钟", [
                ("Pre-deploy", "跑一次 git diff prod-current..deploy-sha 复核(防误推)", "P0"),
                ("Pre-deploy", "本仓没有未提交的别 session 修改(参 save-codex-* 分支管理实践)", "P0"),
                ("Pre-deploy", "git log origin/main..HEAD 空(本地全推)", "P0"),
                ("Pre-deploy", "跑最后一次 make build 确认能编译", "P0"),
                ("Pre-deploy", "publisher 已部署到生产(如 schema 联合升级,publisher 必须先 ready)", "P0"),
                ("Pre-deploy", "通告群里发\"上线开始\"消息", "P1"),
            ]),
            ("数据/配置先行", [
                ("Data-first", "如有 PG migration:跑 + 验证 + 切回滚预案", "P0"),
                ("Data-first", "如有 Redis 数据更新(publisher 写新 schema):publisher 跑数据写,gateway 暂不重启", "P0"),
                ("Data-first", "验证 Redis 数据形态(admindebug /state/providers, /state/profiles 跟期望一致)", "P0"),
            ]),
            ("灰度策略", [
                ("灰度", "金丝雀:1 pod / 1 region / 1% 流量,观察 30 分钟无异常再扩", "P1"),
                ("灰度", "滚动:K8s rolling update,每 1 pod 间隔 60s,新 pod readiness OK 才下一个", "P1"),
                ("灰度", "蓝绿:新版本起一套并行,ALB 切流(适合 schema 不兼容场景)", "P1"),
                ("灰度", "本次选择哪种:在 备注 列写明", "P0"),
            ]),
            ("部署执行", [
                ("Deploy", "CI/CD 部署任务启动,记录开始时间戳", "P0"),
                ("Deploy", "新 pod readiness probe 通过(/health 200)", "P0"),
                ("Deploy", "日志 grep \"provider profiles registered\" — 验证 catalog 加载成功", "P0"),
                ("Deploy", "新 pod 日志验证关键 env 都被读到(GATEWAY_HMAC_SECRET 等不能是 empty fallback)", "P0"),
                ("Deploy", "startup decryption 全过(decrypt_failed_keys: 0)", "P0"),
                ("Deploy", "Gateway 与 publisher 间 Pub/Sub 订阅链路验通(观察一次 gw:providers 更新被接到)", "P1"),
            ]),
        ],
    )

    # ── Sheet 7: T+1 验证 ──
    write_checklist_sheet(
        wb,
        "7.T+1 30分钟验证",
        sections=[
            ("实时 metric 监控(0-10 分钟)", [
                ("Metric", "5xx 率没飙升(对比上一小时基线)", "P0"),
                ("Metric", "p99 latency 没退化超过 20%", "P0"),
                ("Metric", "upstream 成功率 > 95%", "P0"),
                ("Metric", "Kafka emit 速率正常,outbox 没堆积", "P0"),
                ("Metric", "没出现新 oncall 告警", "P0"),
            ]),
            ("真实流量验证(10-30 分钟)", [
                ("流量", "跑一次完整 connectivity probe:test/connectivity_test.py 主要 model 全过", "P0"),
                ("流量", "抓一条线上真实请求的 UsageEvent,验证字段完整 + token info 正确", "P0"),
                ("流量", "抓一条失败请求的 ErrorEvent,验证 fail_stage 跟实际 stage 一致(参 panic→routing→upstream→response 修复)", "P0"),
                ("流量", "验证 X-Request-Id 在 client/gateway/upstream 三段链路里能 join", "P0"),
                ("流量", "验证 Content-Type 在非流响应是 application/json(今天修过 Zhipu/代理上游错误标的 bug)", "P1"),
                ("流量", "验证 disclosure mode 设置生效(anonymized 模式不漏 system_fingerprint)", "P1"),
            ]),
            ("事件链路验证(30+ 分钟)", [
                ("Event", "消费方(billing pipeline)收到的 UsageEvent 字段完整", "P0"),
                ("Event", "计费数据按 request_id join UsageEvent / RequestEvent 不丢", "P0"),
                ("Event", "L2 outbox 没异常增长(说明 Kafka 写得动)", "P0"),
                ("Event", "推荐分析消费方收到 raw_body_refs(如启用了 raw body capture)", "P1"),
                ("Event", "admindebug /state/summary 数据正常", "P1"),
            ]),
        ],
    )

    # ── Sheet 8: T+1d / T+7d 长尾 ──
    write_checklist_sheet(
        wb,
        "8.T+1d T+7d 长尾",
        sections=[
            ("24 小时后", [
                ("24h", "每个 provider 的请求成功率不低于上线前基线", "P1"),
                ("24h", "每个 model 至少跑过一次,无 model_not_found 异常增长", "P1"),
                ("24h", "没有新 panic 或异常的 fail_stage 分布", "P1"),
                ("24h", "Redis 内存增长正常,无 unbounded 增长 key", "P1"),
                ("24h", "PG 表增长正常,outbox 表 < 1MB", "P1"),
            ]),
            ("7 天后", [
                ("7d", "关闭灰度,全量切新版本", "P2"),
                ("7d", "关闭 dual-write(如有 schema breaking)", "P2"),
                ("7d", "删除 deprecated 代码路径", "P2"),
                ("7d", "旧版本 image 从 registry 清退(留 2-3 个版本 buffer)", "P2"),
                ("7d", "文档更新:CLAUDE.md / docs/* 反映新行为", "P2"),
                ("7d", "memory 更新:新原则 / 学到的教训进 memory", "P2"),
            ]),
        ],
    )

    # ── Sheet 9: 异常回滚 trigger ──
    write_table_sheet(
        wb,
        "9.异常回滚",
        headers=["类型", "触发条件 / 步骤", "备注"],
        rows=[
            ["立即回滚 trigger", "5xx 率超过基线 3 倍持续 5 分钟", "P0 自动回滚条件"],
            ["立即回滚 trigger", "p99 latency 退化超过 100% 持续 5 分钟", ""],
            ["立即回滚 trigger", "panic 数量 > 5 / 分钟(参今天修过的 panic fail_stage 标错 bug — 现在容易识别)", ""],
            ["立即回滚 trigger", "Kafka write 持续失败 + outbox 堆积 > 1万条", ""],
            ["立即回滚 trigger", "PG migration 失败且不可向前修", ""],
            ["立即回滚 trigger", "客户大规模报错(收到 SDK 报错工单 > 3)", ""],
            ["回滚步骤 1", "在 oncall 群里先广播\"准备回滚\",拿一审 ack", ""],
            ["回滚步骤 2", "CI/CD 切回上一稳定 SHA", ""],
            ["回滚步骤 3", "如有 PG migration:跑 down migration OR 接受 schema 不一致先回 gateway 再修", ""],
            ["回滚步骤 4", "如有 Redis schema 变更:publisher 也回退,两边一起回", ""],
            ["回滚步骤 5", "回滚后再跑 T+1 验证清单", ""],
            ["回滚步骤 6", "写 incident report", ""],
            ["不可逆 - Gateway 代码 SHA", "✅ 可回 — image 还在 registry", ""],
            ["不可逆 - Publisher 代码 SHA", "✅ 可回 — 同上", ""],
            ["不可逆 - Redis 数据(publisher 写)", "⚠️ 部分 — 旧 schema 兼容期内可回", ""],
            ["不可逆 - PG add column / new index", "✅ 可回 — down migration 删掉就行", ""],
            ["不可逆 - PG drop column", "❌ 不可回 — 数据已丢,只能向前修复", "必须慎之又慎"],
            ["不可逆 - Kafka topic 删除", "❌ 不可回 — 消息已丢", "必须慎之又慎"],
            ["不可逆 - Wire schema breaking", "⚠️ 看消费方 — dual-write 期内可回", ""],
            ["不可逆 - KMS key disable", "⚠️ 24h 内可重 enable", ""],
        ],
        col_widths=[30, 65, 30],
    )

    # ── Sheet 10: 灰度能力评估 ──
    write_table_sheet(
        wb,
        "10.灰度能力评估",
        headers=["维度", "支持", "实现方式", "评估"],
        rows=[
            ["Pod 级渐进", "✓ 完整", "K8s rolling + readiness + 优雅关闭 + L2 outbox 兜底", "免费能力,无代码改动需求"],
            ["流量 % 级渐进", "△ 需 infra 配合", "ALB weighted target group 或 service mesh", "改动在 infra/部署 yaml,不在 gateway 代码"],
            ["模型级渐进", "✓ 通过 catalog", "改 gw:model_catalog 某 model 的 routes 优先级/权重/启用状态", "现成,新 model 上线常用法"],
            ["Provider/Key 级", "✓ 通过 KeyMeta", "KeyMeta.AllowedModels / PoolKey priority+status / DisclosurePolicy", "现成,粒度够"],
            ["Tenant 级", "✗ 不支持,故意不做", "符合 [gateway 不造业务子系统]", "真要 tenant 灰度走 KeyMeta 加单 *bool 字段,不引入 AuditMode 体系"],
            ["Region 级", "✓ 各 region 独立", "Redis+Kafka+PG 各 region 独立,跨 region skew OK", "免费(假设 region 已多套)"],
            ["Strict 模式开关", "✓ env-level", "GATEWAY_DISPATCH_FAST_PATH / GATEWAY_RESPONSES_COMPATIBLE_STRICT / GATEWAY_RESPONSES_MODE_HEADER_STRICT", "K8s 改 deployment env 即可切,~5 分钟"],
        ],
        col_widths=[18, 16, 55, 40],
    )

    # ── Sheet 11: 兼容性债务 ──
    write_table_sheet(
        wb,
        "11.兼容性债务",
        headers=["编号", "标题", "位置", "现状", "数据清洗需求", "删除时机", "后续上线影响"],
        rows=[
            [
                "A.2.1", "Zhipu api_type 别名",
                "internal/providerprofile/builtin_glm.go:16-22",
                "publisher 仍推 api_type:\"zhipu\",gateway 兜住",
                "publisher migrate 所有 zhipu provider → api_types:[\"glm\",\"glm_coding\",\"anthropic\"]",
                "publisher 完成 + 验证 Redis 无 api_type 单值后,gateway 端 alias builder 保留 1 个上线周期才能删",
                "不能贸然删 alias 行,必须跨仓确认数据迁移完毕",
            ],
            [
                "A.2.2", "api_type → api_types 自动 promote",
                "internal/configsync/provider_info_unmarshal.go",
                "auto-promote 旧字段 api_type 为 ApiTypes=[api_type] 单元素数组",
                "publisher 重新推所有 ProviderInfo 用 api_types 数组",
                "跟 A.2.1 同时,跨仓 lockstep",
                "gateway 永远不回写 api_type 单值,单向 ratchet",
            ],
            [
                "A.2.3", "PolicyBindings 永远 nil",
                "internal/observe/event_builders.go:39-41",
                "token-quota policy_type 已 retire,字段保留兼容 publisher wire",
                "消费方确认不再解析此字段后可 schema bump 删",
                "UsageEvent v3 或 RequestEvent v2 wire breaking 时一起",
                "UsageEvent v3 之前不能删,会破坏 publisher / billing 期望",
            ],
            [
                "A.2.4", "UsageEvent v1 → v2 token 迁移",
                "BUG-16(2026-05-21 已完成)",
                "UsageEvent v2 token 集中,RequestEvent.Usage 无 token",
                "消费方代码确认全切到 UsageEvent",
                "N/A — 已经一次性 ratchet",
                "未来加新 token 字段不要回写 RequestEvent.Usage",
            ],
            [
                "A.2.5", "vestigial account 维度",
                "model.PoolKey.AccountID / UsageEvent.AccountID",
                "per memory: AccountID 早是空串,CB 桶 vestigial",
                "无 — 字段保留是 wire 兼容性",
                "永久 — 不再扩展",
                "禁止补 account RPM/TPM 这类回头扩展",
            ],
            [
                "A.2.6", "HasLoggedContent / Attributes 顶层 map",
                "internal/model/events.go",
                "没写者,空字段",
                "无",
                "HasLoggedContent 计划被 raw body capture 激活;Attributes 保留扩展槽位",
                "不要再加同类空 slot",
            ],
            [
                "A.2.7", "fail_stage 历史误标",
                "commit 65eea19 之前的 prod ErrorEvent",
                "大量 fail_stage=\"response\" 实际是 routing/upstream/panic 阶段",
                "历史数据不回填,文档化 cutover 时点",
                "N/A",
                "消费方按 fail_stage 分析要看 cutover 后数据(2026-05-22 部署时间之后)",
            ],
            [
                "A.2.8", "Content-Type 历史误标 text/event-stream",
                "commit 16b08f8 之前 Zhipu / 代理上游非流响应",
                "Content-Type 标错 SSE",
                "无(响应已发出,过去式)",
                "N/A",
                "升级后客户端会看到正确 application/json,无 regression",
            ],
            [
                "A.2.9", "gpt-5.4 路由到 mockllm 的 catalog 配置异常",
                "prod gw:model_catalog",
                "gpt-5.4 实际命中 mockllm provider 但 X-Token-Source: provider 误导",
                "publisher 检查 catalog,删除/纠正 gpt-5.4 的 mockllm provider route",
                "admin/publisher 侧修复",
                "不要在 gateway 代码层加 mockllm provider 自动标 estimated 这种 hack",
            ],
        ],
        col_widths=[8, 28, 38, 38, 38, 38, 38],
    )

    # ── Sheet 12: 灰度工具箱 ──
    write_table_sheet(
        wb,
        "12.灰度工具箱",
        headers=["想做的事", "工具", "工时"],
        rows=[
            ["单 pod 渐进", "K8s rolling + readiness", "免费"],
            ["流量 % 切", "ALB weighted target group", "改 infra,~半天"],
            ["单 model 灰度", "改 catalog routes", "改 publisher 数据,~10 分钟"],
            ["单 key 灰度", "KeyMeta AllowedModels", "改 publisher 数据,~10 分钟"],
            ["多 region 错峰", "各 region 独立部署", "免费(假设 region 已多套)"],
            ["紧急功能开关", "env var strict 模式", "K8s 改 deployment env,~5 分钟"],
            ["单 provider 灰度", "改 ProviderInfo Status 字段", "改 publisher 数据"],
            ["单 binding 灰度", "改 ApiTypes 数组 + InboundPathPrefixes", "改 publisher 数据"],
            ["per-tenant 灰度", "✗ 不支持,且不打算支持", "—"],
        ],
        col_widths=[25, 50, 28],
    )

    # ── Sheet 13: Memory 原则对账 ──
    write_table_sheet(
        wb,
        "13.Memory 对账",
        headers=["原则", "本次发布是否符合", "备注"],
        rows=[
            ["[gateway 不造业务子系统]", "", ""],
            ["[event 只放事实不放派生字段]", "", ""],
            ["[写 Redis 必须带 TTL]", "", ""],
            ["[日志禁打 API key]", "", ""],
            ["[删除文件必须二次确认]", "", ""],
            ["[model 参数只接受 bare 名]", "", ""],
            ["[新 endpoint push 前必须 endpoint test]", "", ""],
            ["[TDD 流程严格先后]", "", ""],
            ["[测出 bug 必须汇报]", "", ""],
            ["[设计阶段不加 scope]", "", ""],
            ["[聚合表 YAGNI]", "", ""],
            ["[字段正交需经验验证]", "", ""],
            ["[独立任务用 subagent]", "", ""],
            ["[授权边界]", "", ""],
            ["[account 维度遗弃]", "", ""],
            ["[gpt-5.4 路由 mockllm 的产品异常]", "", "本次上线是否避免/修复?"],
        ],
        col_widths=[36, 22, 50],
    )

    OUTPUT.parent.mkdir(parents=True, exist_ok=True)
    wb.save(OUTPUT)
    print(f"Wrote {OUTPUT} ({OUTPUT.stat().st_size:,} bytes)")
    print(f"  Sheets: {len(wb.sheetnames)}")
    for name in wb.sheetnames:
        print(f"    - {name}")


if __name__ == "__main__":
    main()
