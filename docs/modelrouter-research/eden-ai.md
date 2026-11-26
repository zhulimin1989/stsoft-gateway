# Eden AI 调研

## 1. 定位

Eden AI 的差异点在于，它不是只做 LLM 聚合，而是想做“多类 AI 能力统一入口”：

- LLM
- OCR
- 图像
- 音频
- 文本分析
- Universal AI

V3 文档同时提供 OpenAI-compatible LLM 入口和更通用的 `universal-ai` 路径。

## 2. 对外接入与 API

官方资料显示：

- V3 基础 URL 为 `https://api.edenai.run/v3`
- OpenAI-compatible LLM 支持 streaming
- 有 `@edenai` 这种智能选模入口
- 支持 BYOK
- 响应里会返回 cost

它比普通网关更像“AI capability broker”。

## 3. 从请求进入到返回的大致过程

```text
客户端 -> Eden AI V3
       -> 选择 OpenAI-compatible LLM 或 Universal AI
       -> smart routing / candidate selection / fallback
       -> provider 调用或 BYOK provider 调用
       -> cost/response 返回
```

## 4. 强项

- 多类 AI 能力统一抽象
- 智能路由直接作为产品能力暴露
- BYOK 让客户保留原厂合同和密钥
- cost 在响应层就能直接回传

## 5. 与当前网关差距

当前网关强于 Eden AI 的地方：

- 当前链路更聚焦“大模型转售网关”的精细准入、计量和结算一致性

Eden AI 强于当前网关的地方：

- 能力面远超单纯 LLM 网关
- 智能路由和 BYOK 已产品化
- 成本、平台费、统一 AI 能力抽象更完整

## 6. 对当前网关的启发

- 如果你未来不只卖 LLM，Eden AI 路线说明抽象层需要往“统一 AI 能力平台”扩展
- 即便暂时只做 LLM，也应把 BYOK 和成本可见性补起来

## 7. 资料来源

- <https://docs.edenai.co/>
- <https://docs.edenai.co/v3/get-started/introduction>
- <https://docs.edenai.co/v3/get-started/smart-routing>
- <https://docs.edenai.co/v3/general/byok>
- <https://docs.edenai.co/v3/overview/plans-prices>
