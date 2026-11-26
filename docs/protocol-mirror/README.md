# Protocol Mirror

本目录用于沉淀协议镜像资料，目标不是全文备份第三方官网，而是保留一份可审计、可回查、可对照网关代码和测试的本地索引。

每份资料建议包含：

- 官方文档链接
- 核对日期
- 关键请求参数
- 关键响应字段
- 流式事件或结束语义
- 网关入口与对应代码位置
- 已有测试覆盖
- 覆盖缺口和建议补测点

当前文件：

- `2026-05-20-protocol-contract-matrix.md`：首版协议合同矩阵，覆盖 OpenAI Chat/Responses、Anthropic Messages/Count Tokens、Gemini generateContent、Zhipu GLM、Embeddings、Rerank。
- `2026-05-20-endpoint-contract-checklist.md`：按路径、Header、请求体、响应体、流式事件 5 个维度汇总每个公开入口的合同状态与测试证据。
- `2026-05-21-external-smoke-runbook.md`：`test/` 目录脚本的统一跑法、参数、环境变量、skip 语义。
- `2026-05-21-field-level-mapping-notes.md`：按字段整理官网协议、网关代码锚点、测试证据和当前合同状态。
- `2026-05-21-gemini-tool-call-contract.md`：Gemini function call/tool call 官方合同、网关内部映射规则、以及本次修正锚点。

维护约定：

- 外部资料优先引用厂商官方文档页面，不使用二手博客作为协议依据。
- 若官方文档与实测行为不一致，需要在文档中显式标注，而不是混写。
- 若某项测试验证的是"模型当前能力"而不是"协议合同"，必须单独标识，避免和协议适配测试混淆。
