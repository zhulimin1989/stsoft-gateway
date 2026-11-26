#!/usr/bin/env python3
"""Generate an XLSX workbook comparing forwarding-layer capabilities."""

from __future__ import annotations

from dataclasses import dataclass
from datetime import date
from pathlib import Path
from typing import Iterable
from xml.sax.saxutils import escape
import zipfile


OUT_PATH = Path("docs") / "网关转发层对比_2026-04-27.xlsx"


@dataclass(frozen=True)
class SheetData:
    name: str
    project: str
    project_type: str
    confidence: str
    conclusion: str
    rows: list[list[str]]


HEADER = ["维度", "当前网关", "对比项目", "差距判断", "优先级", "备注"]


def build_sheets() -> list[SheetData]:
    return [
        SheetData(
            name="当前vsOneAPI",
            project="One API",
            project_type="开源",
            confidence="高",
            conclusion="当前网关在内核分层、准入、配额结算、分布式一致性上更强；One API 在纯 OpenAI 兼容中转上更轻更直接，但转发主链路深度不如当前网关。",
            rows=[
                ["请求入口与协议", "OpenAI / Anthropic / Gemini / Embeddings / Models", "以 OpenAI 兼容接口为主，覆盖 chat/completions、embeddings、audio 等", "当前网关协议更宽，但 Responses / Realtime 仍缺", "中", "One API 更偏 OpenAI 兼容聚合器"],
                ["鉴权与准入", "API key、多取值方式、IP 策略、幂等、quota admission", "TokenAuth + 渠道分发，基础鉴权有，但准入链较薄", "当前网关明显更强", "低", "当前网关 auth chain 更完整"],
                ["模型路由与候选选择", "planner + filter + key pool + health/cooling", "middleware.Distribute() + 随机满意渠道重试", "当前网关更工程化", "低", "One API 更像渠道选择，不是独立路由内核"],
                ["重试 / Fallback / 超时", "per-attempt timeout、429/5xx/timeout fallback", "失败后换渠道重试，有基础 fallback", "当前网关更强", "低", "One API 的 retry 粒度较粗"],
                ["上游适配与协议转换", "OpenAI-compatible / Azure / Anthropic / Gemini / GLM", "大量 provider adaptor，但统一深度一般", "当前网关略强", "中", "One API 厂商多，但数据面抽象不如当前网关稳定"],
                ["流式转发", "SSE transform + 首包超时 + 中断处理", "支持流式透传，但最终 usage 返回不稳定", "当前网关更强", "中", "当前网关 streaming 测试和异常处理更完整"],
                ["usage / token 返回", "内部有 input/output/total，外部主要按协议返回", "只有 prompt/completion/total，缺少更细 usage 结构", "当前网关略强", "高", "两边都不够强，但 One API 更弱"],
                ["cache token 返回", "没有统一 cacheHitTokens", "不支持 cached_tokens / prompt_cache_hit_tokens", "当前网关虽未实现，但差距方向明确", "高", "One API 不能作为 cache token 样板"],
                ["限流 / RPM / TPM / 并发", "key / tenant / model / provider 多层限流", "基础 rate limit，有但较薄", "当前网关明显更强", "低", "当前网关是经营型数据面"],
                ["预算 / 配额预占 / 扣费回滚", "reserve / settle / rollback / TPM corrector", "有计费，但主链路预占与回滚不如当前网关严谨", "当前网关明显更强", "低", "这是当前网关核心优势"],
                ["熔断 / 健康 / cooling", "health state + checker + key cooling", "以渠道错误和停用为主", "当前网关更强", "中", "当前网关具备更完整的失败治理"],
                ["热更新 / 运行时状态", "Redis config subscriber + health sync", "渠道配置和缓存为主", "当前网关更强", "中", "只看数据面，当前网关更偏生产级"],
                ["当前应补的最小闭环", "补 cache token 统一返回、Responses/Reatime、更宽 usage schema", "One API 不是该问题的最好参考", "主要不是对标 One API", "高", "只借鉴其轻量兼容，不借鉴 usage 方案"],
            ],
        ),
        SheetData(
            name="当前vsNewAPI",
            project="New API",
            project_type="开源",
            confidence="高",
            conclusion="New API 是当前最值得直接对标的项目。当前网关的内核责任边界更清楚，但 New API 在 usage/cache token、Responses/Realtime、多供应商兼容层上更完整。",
            rows=[
                ["请求入口与协议", "OpenAI / Anthropic / Gemini / Embeddings / Models", "OpenAI / Claude / Gemini / Responses / Realtime / Embeddings / Audio / Files / Batches", "当前网关明显偏窄", "高", "两天上线前至少要关注 Responses/Realtime 兼容方向"],
                ["鉴权与准入", "鉴权、幂等、quota admission 很完整", "也有鉴权和计费前置，但更偏产品路径", "当前网关略强", "中", "只看数据面，当前网关更严谨"],
                ["模型路由与候选选择", "planner + health/cooling + fallback model", "渠道获取 + 兼容层 fallback + usage 后处理", "各有优劣", "中", "当前网关结构更清晰，New API 兼容层更厚"],
                ["重试 / Fallback / 超时", "attempt timeout、retry-after、fallback key/provider/model", "重试与多渠道重选很丰富", "基本持平", "中", "当前网关更像统一执行器，New API 更像渠道兼容集合"],
                ["上游适配与协议转换", "统一 adapter registry", "OpenAI / Responses / Claude / Gemini / Realtime 多路径转换", "New API 更强", "高", "特别是 Responses->Chat 兼容链路"],
                ["流式转发", "有 SSE transform 和 usage 提取", "能在流式末尾补 final usage chunk", "New API 更强", "高", "这点很值得直接抄"],
                ["usage / token 返回", "内部提取较好，对外 schema 还偏薄", "统一 Usage 结构支持 prompt/completion/input/output", "New API 明显更强", "高", "DTO 已经把 usage 标准化成单独层"],
                ["cache token 返回", "没有 cacheHitTokens / cached_tokens", "支持 prompt_cache_hit_tokens、prompt_tokens_details.cached_tokens、Claude cache 字段", "New API 明显更强", "高", "这是当前最核心差距"],
                ["限流 / RPM / TPM / 并发", "多层 gate 比较完善", "有计费、配额和一些限制，但未必比当前网关细", "当前网关略强", "中", "当前网关 providerctl 更独立"],
                ["预算 / 配额预占 / 扣费回滚", "reserve / settle / rollback / corrector", "预扣费和回退能力成熟", "基本持平，当前网关略偏强", "中", "New API 在客户端可见 usage 回写更强"],
                ["熔断 / 健康 / cooling", "health state + distributed sync", "有渠道错误处理和重试", "当前网关更强", "中", "数据面治理还是当前网关更规范"],
                ["热更新 / 运行时状态", "Redis runtime 热更新", "更多是应用层配置和兼容逻辑", "当前网关更强", "中", "只看数据面不看控制面"],
                ["当前应补的最小闭环", "补 cache token schema、流式 final usage、Responses usage 回写", "New API 已有现成代码路径", "优先直接借鉴 New API", "高", "这是最直接的实现参考对象"],
            ],
        ),
        SheetData(
            name="当前vsLiteLLM",
            project="LiteLLM",
            project_type="开源",
            confidence="中",
            conclusion="LiteLLM 的强项是 provider 覆盖、router 策略、proxy 生态。当前网关在经营型 reserve/rollback 上更强，但在协议面和 provider 覆盖广度上仍落后。",
            rows=[
                ["请求入口与协议", "OpenAI / Anthropic / Gemini / Embeddings / Models", "Proxy 支持 chat / responses / realtime 等更宽 API 面", "当前网关偏窄", "高", "LiteLLM 更像统一 broker"],
                ["鉴权与准入", "鉴权、幂等、quota admission 完整", "virtual key / team / budget 很强", "各有优劣", "中", "LiteLLM 更偏平台代理模型"],
                ["模型路由与候选选择", "planner + filters + fallback", "Router 策略丰富：lowest cost / least busy / latency / tag routing", "LiteLLM 更强", "高", "策略广度明显更强"],
                ["重试 / Fallback / 超时", "执行器统一管理 retry/fallback", "Router + fallback chain 很成熟", "LiteLLM 略强", "中", "尤其是策略种类更多"],
                ["上游适配与协议转换", "adapter registry 覆盖十余 provider", "provider 生态明显更广", "LiteLLM 更强", "高", "这是生态差距"],
                ["流式转发", "已有 streaming 转换和 usage 捕获", "proxy 和 router 对 streaming 支持成熟", "基本持平", "中", "当前网关不明显吃亏"],
                ["usage / token 返回", "基础 usage 有", "usage 很成熟，但这轮本地证据对 cache token 不如 New API 硬", "LiteLLM 略强", "中", "至少在统一代理层更成熟"],
                ["cache token 返回", "没有 cacheHitTokens", "可确认有缓存体系，但 cache token 对外契约证据不如 New API", "当前仍需自补", "高", "LiteLLM 不是最硬样板"],
                ["限流 / RPM / TPM / 并发", "多层限流较细", "budget / rate limits / spend 管理强", "基本持平", "中", "两边侧重点不同"],
                ["预算 / 配额预占 / 扣费回滚", "当前网关更强调 admission/rollback", "LiteLLM 更强调 spend/budget 管理", "当前网关略强", "中", "经营一致性是你的优势"],
                ["熔断 / 健康 / cooling", "有 health state 与 sync", "router 健康与 fallback 强", "基本持平", "中", "实现风格不同"],
                ["热更新 / 运行时状态", "Redis runtime 订阅", "proxy 配置体系更重", "难分高下", "低", "不看控制面时差异没那么大"],
                ["当前应补的最小闭环", "补更宽 API 面和 provider 扩展效率", "LiteLLM 主要可借鉴 router/provider 框架", "重点借鉴路由与 provider 面", "高", "不是 cache token 最优样板"],
            ],
        ),
        SheetData(
            name="当前vsPortkey",
            project="Portkey Gateway",
            project_type="开源",
            confidence="中高",
            conclusion="Portkey 的核心优势是把路由、fallback、cache、guardrails 做成了明确的数据面能力。当前网关在经营型计量闭环更强，但在策略产品化前的数据面能力组合上仍有差距。",
            rows=[
                ["请求入口与协议", "文本主链路较强", "OpenAI 兼容 + 多 endpoint，覆盖更广", "当前网关偏窄", "高", "Portkey 对 unified API 更成熟"],
                ["鉴权与准入", "auth chain 很强", "请求校验与 hooks 较强", "当前网关略强", "中", "当前网关在 admission 上更严谨"],
                ["模型路由与候选选择", "planner + fallback", "conditional routing / load balance / fallback 明显更强", "Portkey 更强", "高", "Portkey 是策略样板"],
                ["重试 / Fallback / 超时", "执行器统一管理", "retry handler + cache/fallback 策略成熟", "Portkey 略强", "中", "尤其是条件路由和多 provider 切换"],
                ["上游适配与协议转换", "多 provider adapter", "provider transform 很多", "Portkey 略强", "中", "provider 面更广"],
                ["流式转发", "已有 SSE transform", "streaming 支持成熟", "基本持平", "低", "差距不大"],
                ["usage / token 返回", "基础 usage 有", "OpenAI 兼容 usage 成熟", "Portkey 略强", "中", "响应适配更成熟"],
                ["cache token 返回", "没有 cacheHitTokens", "Anthropic 路径已映射 prompt_tokens_details.cached_tokens", "Portkey 更强", "高", "可以直接借鉴其映射方式"],
                ["限流 / RPM / TPM / 并发", "providerctl 已较完整", "有 cache / guardrails / hooks，但限额设计不一定比你细", "当前网关略强", "中", "你在 provider gate 上更专注"],
                ["预算 / 配额预占 / 扣费回滚", "reserve / settle / rollback", "这块不如当前网关强调", "当前网关更强", "低", "经营型闭环仍是你的优势"],
                ["熔断 / 健康 / cooling", "有 distributed health/cooling", "circuit breaker 是明确能力", "Portkey 略强", "中", "Portkey 的 breaker 更前台化"],
                ["热更新 / 运行时状态", "Redis 驱动热更新", "更多依赖配置和运行时服务", "难分高下", "低", "只看数据面不明显"],
                ["当前应补的最小闭环", "补 cache token、一层 cache 能力、路由策略丰富度", "Portkey 是策略和 cache 的直接样板", "优先借鉴 Portkey 的 cache/fallback 组合", "高", "尤其适合转发层对比"],
            ],
        ),
        SheetData(
            name="当前vsKongAI",
            project="Kong AI Gateway",
            project_type="开源/企业网关",
            confidence="高",
            conclusion="Kong 的强项是企业网关式 AI 转发，协议和插件生态很强；当前网关在经营型 quota/rollback/corrector 上更专注，但 usage/cache token 这一层反而不如市场标准。",
            rows=[
                ["请求入口与协议", "OpenAI / Anthropic / Gemini / Embeddings", "chat / embeddings / responses / realtime / audio / image 等更宽 route type", "当前网关偏窄", "高", "Kong API 面明显更广"],
                ["鉴权与准入", "自有 auth chain", "依赖网关既有认证/ACL/插件生态", "不直接可比", "低", "只看转发层不展开控制面"],
                ["模型路由与候选选择", "planner + filter + key pool", "插件 + driver + shared filter，企业网关风格", "各有优劣", "中", "Kong 更像标准网关叠 AI 能力"],
                ["重试 / Fallback / 超时", "执行器层很明确", "有共享 filter 和 provider driver，但经营型 fallback 粒度不如你清晰", "当前网关略强", "中", "你的 dispatch/executor 更像专门网关"],
                ["上游适配与协议转换", "adapter registry", "driver/from_format 能力成熟", "Kong 略强", "中", "协议广度更好"],
                ["流式转发", "SSE transform + usage 捕获", "normalize-sse-chunk 支持流式 usage，且会估算", "基本持平", "低", "Kong 流式支持成熟"],
                ["usage / token 返回", "基础 usage 有", "统一到 prompt/completion/total", "基本持平", "中", "但都不够细"],
                ["cache token 返回", "没有 cacheHitTokens", "Kong 也没有 cache token 一等字段", "两边都弱", "高", "Kong 不能作为该问题样板"],
                ["限流 / RPM / TPM / 并发", "当前网关多层 gate 完整", "Kong 更偏网关层治理，不偏经营限额细节", "当前网关更强", "中", "数据面经营链路更贴近你的场景"],
                ["预算 / 配额预占 / 扣费回滚", "当前网关更强", "Kong 不强调经营型结算闭环", "当前网关明显更强", "低", "这是场景差异"],
                ["熔断 / 健康 / cooling", "有 health state", "网关插件生态下也可做，但经营型 key cooling 不突出", "当前网关略强", "中", "当前网关更贴近模型转售场景"],
                ["热更新 / 运行时状态", "Redis 配置热更新", "Kong 本身运行时成熟", "难分高下", "低", "不看控制面时不过度比较"],
                ["当前应补的最小闭环", "补 cache token 与更宽 API 面", "Kong 主要借鉴协议面，不借鉴 usage/cache 方案", "优先借鉴其 API 面和 driver 思路", "高", "cache token 不能向 Kong 学"],
            ],
        ),
        SheetData(
            name="当前vsOpenRouter",
            project="OpenRouter",
            project_type="商业",
            confidence="中高",
            conclusion="OpenRouter 是统一入口 + provider routing 的商业平台样板。当前网关在自建经营规则上更灵活，但在对外 usage 契约、cache token、provider 策略透明度上落后。",
            rows=[
                ["请求入口与协议", "当前偏文本主链路", "OpenAI SDK 直接接入，统一入口成熟", "当前网关略弱", "中", "商业平台接入门槛更低"],
                ["鉴权与准入", "自定义鉴权与 admission 很强", "平台 key 模型更简单", "当前网关更强", "低", "只看数据面准入"],
                ["模型路由与候选选择", "planner + fallback", "provider routing 是核心卖点", "OpenRouter 更强", "高", "对外策略表达更成熟"],
                ["重试 / Fallback / 超时", "执行器统一", "平台内部自动 routing/fallback", "OpenRouter 略强", "中", "调用方体验更好"],
                ["上游适配与协议转换", "你自己维护 adapters", "平台统一处理", "OpenRouter 更强", "中", "商业平台供给优势"],
                ["流式转发", "已有 SSE transform", "平台级流式能力成熟", "基本持平", "低", "非主要差距"],
                ["usage / token 返回", "基础 usage 有", "OpenAI 风格 usage 更标准", "OpenRouter 更强", "中", "对外契约更成熟"],
                ["cache token 返回", "没有 cacheHitTokens", "官方支持 prompt_tokens_details.cached_tokens 和 cache_write_tokens", "OpenRouter 更强", "高", "这是直接对标点"],
                ["限流 / RPM / TPM / 并发", "自建规则更细", "平台内部托管", "当前网关更灵活", "低", "但客户不一定感知得到"],
                ["预算 / 配额预占 / 扣费回滚", "当前网关更贴近经营型", "平台托管式，不对外暴露这些细节", "当前网关略强", "中", "这是你的底层优势"],
                ["熔断 / 健康 / cooling", "已有健康治理", "商业平台内部做得更隐式", "难分高下", "低", "资料更多来自文档而非代码"],
                ["热更新 / 运行时状态", "Redis 驱动热更新", "商业平台托管", "不直接可比", "低", "只看转发层不展开"],
                ["当前应补的最小闭环", "补 cache token 契约和 provider 路由表达", "OpenRouter 可作为外部 usage 契约样板", "重点借鉴对外返回字段", "高", "尤其是 cached_tokens"],
            ],
        ),
        SheetData(
            name="当前vsSiliconFlow",
            project="SiliconFlow",
            project_type="商业",
            confidence="中高",
            conclusion="SiliconFlow 更像国内模型供给平台，不是多上游经营内核。但它在 usage/cache token 对外契约上明显比当前网关成熟，尤其适合当你们两天内上线的返回字段样板。",
            rows=[
                ["请求入口与协议", "多协议入口更强", "OpenAI 兼容入口很成熟", "各有优劣", "低", "SiliconFlow 不一定比你协议更广，但兼容度高"],
                ["鉴权与准入", "当前网关更细", "平台 key 模型较简单", "当前网关更强", "低", "不是主要差距"],
                ["模型路由与候选选择", "多 provider 路由", "更像单平台供给，不强调多 provider broker", "当前网关更强", "低", "路由不是 SiliconFlow 核心"],
                ["重试 / Fallback / 超时", "你更像统一执行器", "平台内部能力，对外不可见", "当前网关略强", "低", "不作为主要比较项"],
                ["上游适配与协议转换", "多 provider 适配", "对调用方是标准 OpenAI 契约", "SiliconFlow 更强", "中", "对外兼容体验更简洁"],
                ["流式转发", "已支持", "平台级支持", "基本持平", "低", "不是主要差距"],
                ["usage / token 返回", "基础 usage 有", "官方 usage 契约成熟", "SiliconFlow 更强", "中", "对外字段更完善"],
                ["cache token 返回", "没有 cacheHitTokens", "官方支持 prompt_tokens_details.cached_tokens、prompt_cache_hit_tokens、prompt_cache_miss_tokens", "SiliconFlow 明显更强", "高", "这是国内最直接样板"],
                ["限流 / RPM / TPM / 并发", "当前网关自建更灵活", "平台侧能力", "当前网关更灵活", "低", "但不是客户可见优势"],
                ["预算 / 配额预占 / 扣费回滚", "当前网关更强", "SiliconFlow 不是经营型 broker", "当前网关明显更强", "低", "场景不同"],
                ["熔断 / 健康 / cooling", "当前网关自建更清晰", "平台内部托管", "当前网关更强", "低", "但意义有限"],
                ["热更新 / 运行时状态", "当前网关自有 runtime", "平台托管", "不直接可比", "低", "不展开"],
                ["当前应补的最小闭环", "补 cache token 返回字段即可立刻缩小差距", "SiliconFlow 可直接当字段命名样板", "应优先借鉴 SiliconFlow usage 契约", "高", "非常适合两天内落地"],
            ],
        ),
        SheetData(
            name="当前vsAzure",
            project="Azure OpenAI",
            project_type="商业",
            confidence="中高",
            conclusion="Azure OpenAI 的核心优势不在多上游路由，而在企业级 usage/quota 标准和缓存 token 契约。当前网关的经营内核更灵活，但 usage 对外标准化明显落后。",
            rows=[
                ["请求入口与协议", "多协议入口", "以 Azure OpenAI 路径和 deployment 模型为主", "各有优劣", "低", "Azure 不以多协议广度见长"],
                ["鉴权与准入", "当前网关更细", "企业级 key/资源模型强", "各有优劣", "低", "只看转发层不展开订阅治理"],
                ["模型路由与候选选择", "多 provider 路由", "更偏 deployment 选择，不是 broker", "当前网关更强", "低", "路由不是 Azure 核心"],
                ["重试 / Fallback / 超时", "统一执行器清晰", "平台内部能力", "当前网关略强", "低", "对外不明显"],
                ["上游适配与协议转换", "Azure adapter 已有", "Azure 自身就是标准源", "Azure 更像契约基准", "中", "适合作为兼容对象"],
                ["流式转发", "已支持", "官方支持", "基本持平", "低", "不是主要差距"],
                ["usage / token 返回", "基础 usage 有", "官方 usage 契约更标准", "Azure 更强", "中", "更适合作为协议对齐样板"],
                ["cache token 返回", "没有 cacheHitTokens", "官方支持 usage.prompt_tokens_details.cached_tokens", "Azure 明显更强", "高", "这是直接差距"],
                ["限流 / RPM / TPM / 并发", "当前网关自建更细", "Azure 配额模型强，但对外表达不同", "难分高下", "中", "只看数据面不深比"],
                ["预算 / 配额预占 / 扣费回滚", "当前网关经营型更强", "Azure 更偏资源/配额模型，不是 broker 结算", "当前网关更强", "低", "场景差异"],
                ["熔断 / 健康 / cooling", "当前网关自建更清晰", "Azure 平台内部", "当前网关略强", "低", "资料不在代码层"],
                ["热更新 / 运行时状态", "Redis runtime", "托管平台", "不直接可比", "低", "略过"],
                ["当前应补的最小闭环", "按 Azure usage 契约补 cached_tokens", "Azure 可作为协议字段样板", "优先对齐 usage 结构", "高", "特别适合企业客户预期"],
            ],
        ),
        SheetData(
            name="当前vsEdenAI",
            project="Eden AI",
            project_type="商业",
            confidence="中",
            conclusion="Eden AI 的优势是统一多类 AI 能力和智能选模，不是模型转发经营内核。对当前网关来说，它更多是 API 面和聚合抽象的参考，不是 usage/cache token 的最优样板。",
            rows=[
                ["请求入口与协议", "当前偏 LLM 文本与 embeddings", "Eden AI 覆盖 LLM/图像/语音/OCR 等", "当前网关能力面偏窄", "中", "但这超出纯转发层部分场景"],
                ["鉴权与准入", "当前网关更细", "平台 key 模型更简单", "当前网关更强", "低", "不是主要差距"],
                ["模型路由与候选选择", "多 provider 路由", "smart routing / BYOK 更成熟", "Eden AI 略强", "中", "偏平台聚合能力"],
                ["重试 / Fallback / 超时", "统一执行器较强", "平台级 fallback", "基本持平", "低", "文档强于代码证据"],
                ["上游适配与协议转换", "偏 LLM", "多 AI 能力统一抽象更强", "Eden AI 更强", "中", "能力面更宽"],
                ["流式转发", "已有", "支持流式路径", "基本持平", "低", "不是主要差距"],
                ["usage / token 返回", "基础 usage 有", "能确认基础 usage，cache token 公开证据弱", "难分高下", "中", "不把它当 usage 样板"],
                ["cache token 返回", "没有 cacheHitTokens", "未确认稳定 cache token 契约", "证据不足", "中", "不作为直接样板"],
                ["限流 / RPM / TPM / 并发", "当前网关更专注经营限额", "平台聚合层", "当前网关更强", "低", "场景差异"],
                ["预算 / 配额预占 / 扣费回滚", "当前网关更强", "Eden AI 不以经营型 broker 为核心", "当前网关明显更强", "低", "不是对标重点"],
                ["熔断 / 健康 / cooling", "当前网关自建更明确", "平台内部", "当前网关略强", "低", "略过"],
                ["热更新 / 运行时状态", "Redis runtime", "托管平台", "不直接可比", "低", "略过"],
                ["当前应补的最小闭环", "不用向 Eden AI 学 usage cache 字段", "更适合借鉴能力面扩展方向", "优先级较低", "中", "不是当前两天上线的关键参考"],
            ],
        ),
        SheetData(
            name="当前vsShiyunApi",
            project="ShiyunApi / 诗云 API",
            project_type="商业",
            confidence="低",
            conclusion="公开官方资料不足，不能把它当作强结论来源。只可把市场叙事中的低延迟、无感重路由当作弱参考，不能据此定义协议或数据面实现。",
            rows=[
                ["请求入口与协议", "当前已有多协议文本主链路", "公开资料不足", "无法严肃比较", "低", "缺稳定官方文档"],
                ["鉴权与准入", "当前网关明确", "公开资料不足", "无法严肃比较", "低", "不下结论"],
                ["模型路由与候选选择", "当前网关明确", "市场叙事强调无感重路由", "仅可作弱参考", "低", "不作为实现依据"],
                ["重试 / Fallback / 超时", "当前网关已有", "市场叙事强调稳定低延迟", "仅可作弱参考", "低", "无代码证据"],
                ["上游适配与协议转换", "当前网关明确", "资料不足", "无法比较", "低", "不下结论"],
                ["流式转发", "当前网关已有", "资料不足", "无法比较", "低", "不下结论"],
                ["usage / token 返回", "当前网关基础 usage 有", "资料不足", "无法比较", "低", "不下结论"],
                ["cache token 返回", "当前网关没有", "资料不足", "无法比较", "低", "不下结论"],
                ["限流 / RPM / TPM / 并发", "当前网关有", "资料不足", "无法比较", "低", "不下结论"],
                ["预算 / 配额预占 / 扣费回滚", "当前网关有", "资料不足", "无法比较", "低", "不下结论"],
                ["熔断 / 健康 / cooling", "当前网关有", "资料不足", "无法比较", "低", "不下结论"],
                ["热更新 / 运行时状态", "当前网关有", "资料不足", "无法比较", "低", "不下结论"],
                ["当前应补的最小闭环", "不要向它借鉴协议细节", "只把低 TTFT 和无感 fallback 当体验目标", "优先级低", "低", "后续如拿到试用再补实测"],
            ],
        ),
        SheetData(
            name="差距汇总",
            project="差距汇总",
            project_type="汇总",
            confidence="高",
            conclusion="只看转发层，当前网关最真实的差距不是 auth 或 fallback，而是对外 usage/cache token 契约、流式 final usage、Responses/Realtime 协议面，以及更丰富的路由策略表达。",
            rows=[
                ["差距主题", "当前网关现状", "外部最佳样板", "差距判断", "优先级", "备注"],
                ["cache token 返回", "没有 cacheHitTokens / cached_tokens", "New API / OpenRouter / Azure / SiliconFlow / Portkey(Anthropic)", "最大差距", "P0", "两天内最该补"],
                ["usage 标准化层", "只有基础 prompt/completion/total", "New API 最完整", "大差距", "P0", "应拆成 canonical usage 层"],
                ["流式 final usage", "有提取但不统一补发", "New API", "中大差距", "P0", "影响 SDK 和对账"],
                ["Responses / Realtime 协议面", "当前缺", "New API / LiteLLM / Kong", "大差距", "P1", "会影响接入广度"],
                ["provider / route 策略表达", "planner 已有，但对外表达弱", "Portkey / LiteLLM / OpenRouter", "中差距", "P1", "后续增强项"],
                ["provider 覆盖广度", "当前中等", "LiteLLM / Portkey", "中差距", "P1", "不是两天内重点"],
                ["经营型 reserve/rollback/corrector", "当前很强", "大多项目不如当前网关", "当前优势", "维持", "不要丢掉这个优势"],
                ["熔断 / health / cooling", "当前较强", "大多项目不显著领先", "当前优势", "维持", "继续测试补强即可"],
                ["上线前最小闭环", "补 cache token、补 final usage、补 _gateway.usage", "按市场标准对齐", "必须完成", "P0", "这是最短路径"],
            ],
        ),
    ]


def col_name(idx: int) -> str:
    result = ""
    while idx > 0:
        idx, rem = divmod(idx - 1, 26)
        result = chr(65 + rem) + result
    return result


def xml_cell(ref: str, value: str, style: int = 0) -> str:
    return (
        f'<c r="{ref}" s="{style}" t="inlineStr">'
        f"<is><t>{escape(value)}</t></is></c>"
    )


def priority_style(value: str) -> int:
    normalized = value.strip().upper()
    if normalized in {"P0", "高", "必须完成"}:
        return 4
    if normalized in {"P1", "中"}:
        return 5
    if normalized in {"P2", "低"}:
        return 6
    if normalized in {"维持"}:
        return 7
    return 2


def judgment_style(value: str) -> int:
    normalized = value.strip()
    neutral_terms = (
        "各有优劣",
        "基本持平",
        "难分高下",
        "不直接可比",
        "无法严肃比较",
        "无法比较",
        "仅可作弱参考",
        "证据不足",
        "两边都弱",
        "主要不是对标",
    )
    if any(term in normalized for term in neutral_terms):
        return 10

    green_terms = (
        "当前优势",
        "当前网关明显更强",
        "当前网关更强",
        "当前网关略强",
        "当前网关更灵活",
        "当前网关更工程化",
    )
    if any(term in normalized for term in green_terms):
        return 11

    red_terms = (
        "最大差距",
        "大差距",
        "中大差距",
        "中差距",
        "明显偏窄",
        "偏窄",
        "明显示弱",
        "更弱",
        "必须完成",
    )
    if any(term in normalized for term in red_terms):
        return 8

    stronger_terms = ("明显更强", "更强", "略强", "更成熟")
    if any(term in normalized for term in stronger_terms):
        return 9 if normalized.startswith("当前网关") else 8

    return 2


def confidence_style(value: str) -> int:
    normalized = value.strip()
    if normalized == "高":
        return 13
    if normalized in {"中", "中高"}:
        return 14
    if normalized == "低":
        return 15
    return 2


def metadata_value_style(key: str, value: str) -> int:
    if key == "可信度":
        return confidence_style(value)
    if key == "结论":
        return 12
    return 2


def sheet_xml(sheet: SheetData) -> str:
    rows: list[str] = []
    widths = [20, 48, 48, 18, 10, 44]
    metadata = [
        ["项目", sheet.project],
        ["类型", sheet.project_type],
        ["可信度", sheet.confidence],
        ["结论", sheet.conclusion],
        ["日期", str(date(2026, 4, 27))],
        ["范围", "只包含转发主链路，不含控制面/后台/UI"],
    ]

    r = 1
    for key, value in metadata:
        cells = [
            xml_cell(f"A{r}", key, 1),
            xml_cell(f"B{r}", value, metadata_value_style(key, value)),
        ]
        rows.append(f'<row r="{r}" ht="24" customHeight="1">{"".join(cells)}</row>')
        r += 1

    r += 1
    header_cells = [xml_cell(f"{col_name(i+1)}{r}", v, 3) for i, v in enumerate(HEADER)]
    rows.append(f'<row r="{r}" ht="26" customHeight="1">{"".join(header_cells)}</row>')
    r += 1

    for record in sheet.rows:
        cells = []
        for i, value in enumerate(record):
            style = 2
            if i == 0:
                style = 1
            elif i == 3:
                style = judgment_style(value)
            elif i == 4:
                style = priority_style(value)
            cells.append(xml_cell(f"{col_name(i+1)}{r}", value, style))
        rows.append(f'<row r="{r}" ht="48" customHeight="1">{"".join(cells)}</row>')
        r += 1

    cols = "".join(
        f'<col min="{i}" max="{i}" width="{w}" customWidth="1"/>'
        for i, w in enumerate(widths, start=1)
    )
    last_row = r - 1
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">'
        f'<dimension ref="A1:F{last_row}"/>'
        '<sheetViews><sheetView workbookViewId="0"><pane ySplit="7" topLeftCell="A8" activePane="bottomLeft" state="frozen"/>'
        '<selection pane="bottomLeft" activeCell="A8" sqref="A8"/></sheetView></sheetViews>'
        '<sheetFormatPr defaultRowHeight="15"/>'
        f"<cols>{cols}</cols>"
        f'<sheetData>{"".join(rows)}</sheetData>'
        '<pageMargins left="0.4" right="0.4" top="0.6" bottom="0.6" header="0.3" footer="0.3"/>'
        "</worksheet>"
    )


def content_types(sheet_count: int) -> str:
    overrides = "".join(
        f'<Override PartName="/xl/worksheets/sheet{i}.xml" '
        'ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>'
        for i in range(1, sheet_count + 1)
    )
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
        '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>'
        '<Default Extension="xml" ContentType="application/xml"/>'
        '<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>'
        '<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>'
        '<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>'
        '<Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/>'
        f"{overrides}</Types>"
    )


def root_rels() -> str:
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
        '<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>'
        '<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>'
        '<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/extended-properties" Target="docProps/app.xml"/>'
        "</Relationships>"
    )


def workbook_xml(sheets: Iterable[SheetData]) -> str:
    sheet_xml_parts = []
    for idx, sheet in enumerate(sheets, start=1):
        sheet_xml_parts.append(
            f'<sheet name="{escape(sheet.name)}" sheetId="{idx}" r:id="rId{idx}"/>'
        )
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" '
        'xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">'
        '<workbookPr defaultThemeVersion="166925"/>'
        '<bookViews><workbookView xWindow="240" yWindow="15" windowWidth="16095" windowHeight="9660"/></bookViews>'
        f'<sheets>{"".join(sheet_xml_parts)}</sheets>'
        "</workbook>"
    )


def workbook_rels(sheet_count: int) -> str:
    rels = "".join(
        f'<Relationship Id="rId{i}" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet{i}.xml"/>'
        for i in range(1, sheet_count + 1)
    )
    rels += '<Relationship Id="rId99" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>'
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">'
        f"{rels}</Relationships>"
    )


def styles_xml() -> str:
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">'
        '<fonts count="3">'
        '<font><sz val="11"/><color theme="1"/><name val="Calibri"/><family val="2"/></font>'
        '<font><b/><sz val="11"/><color rgb="FFFFFFFF"/><name val="Calibri"/><family val="2"/></font>'
        '<font><b/><sz val="11"/><color rgb="FF1F2937"/><name val="Calibri"/><family val="2"/></font>'
        '</fonts>'
        '<fills count="10">'
        '<fill><patternFill patternType="none"/></fill>'
        '<fill><patternFill patternType="gray125"/></fill>'
        '<fill><patternFill patternType="solid"><fgColor rgb="FF1F4E78"/><bgColor indexed="64"/></patternFill></fill>'
        '<fill><patternFill patternType="solid"><fgColor rgb="FFE5E7EB"/><bgColor indexed="64"/></patternFill></fill>'
        '<fill><patternFill patternType="solid"><fgColor rgb="FFFEE2E2"/><bgColor indexed="64"/></patternFill></fill>'
        '<fill><patternFill patternType="solid"><fgColor rgb="FFFEF3C7"/><bgColor indexed="64"/></patternFill></fill>'
        '<fill><patternFill patternType="solid"><fgColor rgb="FFE0E7FF"/><bgColor indexed="64"/></patternFill></fill>'
        '<fill><patternFill patternType="solid"><fgColor rgb="FFDCFCE7"/><bgColor indexed="64"/></patternFill></fill>'
        '<fill><patternFill patternType="solid"><fgColor rgb="FFFFFBEB"/><bgColor indexed="64"/></patternFill></fill>'
        '<fill><patternFill patternType="solid"><fgColor rgb="FFE0F2FE"/><bgColor indexed="64"/></patternFill></fill>'
        '</fills>'
        '<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>'
        '<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>'
        '<cellXfs count="16">'
        '<xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/>'
        '<xf numFmtId="0" fontId="2" fillId="3" borderId="0" xfId="0" applyFill="1" applyFont="1" applyAlignment="1"><alignment vertical="top" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0" applyAlignment="1"><alignment vertical="top" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="1" fillId="2" borderId="0" xfId="0" applyFill="1" applyFont="1" applyAlignment="1"><alignment horizontal="center" vertical="center" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="2" fillId="4" borderId="0" xfId="0" applyFill="1" applyFont="1" applyAlignment="1"><alignment horizontal="center" vertical="center" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="2" fillId="5" borderId="0" xfId="0" applyFill="1" applyFont="1" applyAlignment="1"><alignment horizontal="center" vertical="center" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="2" fillId="6" borderId="0" xfId="0" applyFill="1" applyFont="1" applyAlignment="1"><alignment horizontal="center" vertical="center" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="2" fillId="7" borderId="0" xfId="0" applyFill="1" applyFont="1" applyAlignment="1"><alignment horizontal="center" vertical="center" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="2" fillId="4" borderId="0" xfId="0" applyFill="1" applyFont="1" applyAlignment="1"><alignment vertical="top" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="2" fillId="5" borderId="0" xfId="0" applyFill="1" applyFont="1" applyAlignment="1"><alignment vertical="top" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="2" fillId="8" borderId="0" xfId="0" applyFill="1" applyFont="1" applyAlignment="1"><alignment vertical="top" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="2" fillId="7" borderId="0" xfId="0" applyFill="1" applyFont="1" applyAlignment="1"><alignment vertical="top" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="0" fillId="9" borderId="0" xfId="0" applyFill="1" applyAlignment="1"><alignment vertical="top" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="2" fillId="7" borderId="0" xfId="0" applyFill="1" applyFont="1" applyAlignment="1"><alignment horizontal="center" vertical="center" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="2" fillId="5" borderId="0" xfId="0" applyFill="1" applyFont="1" applyAlignment="1"><alignment horizontal="center" vertical="center" wrapText="1"/></xf>'
        '<xf numFmtId="0" fontId="2" fillId="4" borderId="0" xfId="0" applyFill="1" applyFont="1" applyAlignment="1"><alignment horizontal="center" vertical="center" wrapText="1"/></xf>'
        '</cellXfs>'
        '<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>'
        '</styleSheet>'
    )


def core_xml() -> str:
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" '
        'xmlns:dc="http://purl.org/dc/elements/1.1/" '
        'xmlns:dcterms="http://purl.org/dc/terms/" '
        'xmlns:dcmitype="http://purl.org/dc/dcmitype/" '
        'xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">'
        '<dc:title>网关转发层对比</dc:title>'
        '<dc:creator>OpenAI Codex</dc:creator>'
        '<cp:lastModifiedBy>OpenAI Codex</cp:lastModifiedBy>'
        '<dcterms:created xsi:type="dcterms:W3CDTF">2026-04-27T00:00:00Z</dcterms:created>'
        '<dcterms:modified xsi:type="dcterms:W3CDTF">2026-04-27T00:00:00Z</dcterms:modified>'
        "</cp:coreProperties>"
    )


def app_xml(sheet_count: int) -> str:
    titles = "".join(f"<vt:lpstr>Sheet{i}</vt:lpstr>" for i in range(1, sheet_count + 1))
    return (
        '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>'
        '<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties" '
        'xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes">'
        '<Application>OpenAI Codex</Application>'
        f"<TitlesOfParts><vt:vector size=\"{sheet_count}\" baseType=\"lpstr\">{titles}</vt:vector></TitlesOfParts>"
        f"<HeadingPairs><vt:vector size=\"2\" baseType=\"variant\"><vt:variant><vt:lpstr>Worksheets</vt:lpstr></vt:variant><vt:variant><vt:i4>{sheet_count}</vt:i4></vt:variant></vt:vector></HeadingPairs>"
        "</Properties>"
    )


def write_workbook(path: Path, sheets: list[SheetData]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    with zipfile.ZipFile(path, "w", compression=zipfile.ZIP_DEFLATED) as zf:
        zf.writestr("[Content_Types].xml", content_types(len(sheets)))
        zf.writestr("_rels/.rels", root_rels())
        zf.writestr("xl/workbook.xml", workbook_xml(sheets))
        zf.writestr("xl/_rels/workbook.xml.rels", workbook_rels(len(sheets)))
        zf.writestr("xl/styles.xml", styles_xml())
        zf.writestr("docProps/core.xml", core_xml())
        zf.writestr("docProps/app.xml", app_xml(len(sheets)))
        for idx, sheet in enumerate(sheets, start=1):
            zf.writestr(f"xl/worksheets/sheet{idx}.xml", sheet_xml(sheet))


def main() -> None:
    sheets = build_sheets()
    write_workbook(OUT_PATH, sheets)
    print(OUT_PATH)


if __name__ == "__main__":
    main()
