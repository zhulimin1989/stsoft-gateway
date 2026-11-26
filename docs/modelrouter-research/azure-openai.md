# Azure OpenAI 调研

## 1. 定位

Azure OpenAI 的核心不是“聚合很多模型供应商”，而是：

- 企业合规托管 OpenAI 能力
- 通过 Azure resource / deployment / region / quota 管理容量
- 强调订阅级、区域级、部署级治理

## 2. 对外接入与 API

官方 REST 参考显示：

- 路径是 `.../openai/deployments/{deployment-id}/chat/completions`
- 需要 `api-version`
- 用 `api-key` 鉴权
- quota/limit 以 subscription、region、model/deployment type 维度管理

这和一般聚合网关不同。它不是“统一 provider broker”，而是“企业托管推理入口”。

## 3. 从请求进入到返回的大致过程

```text
客户端 -> Azure 资源 endpoint
       -> deployment 绑定的模型
       -> Azure 区域/订阅配额体系
       -> 模型调用
       -> Azure 响应返回
```

## 4. 强项

- 企业合规与治理成熟
- quota 模型清晰严谨
- region / subscription / deployment 维度清楚
- 对大企业是标准基础设施

## 5. 与当前网关差距

当前网关强于 Azure OpenAI 的地方：

- 当前网关本身就是多 provider 聚合层，适合同时管理 Azure、OpenAI、GLM、Gemini 等多上游

Azure OpenAI 强于当前网关的地方：

- 企业治理与合规体系成熟
- deployment / region / quota 设计非常清楚
- 资源和容量模型对大客户更稳定

## 6. 对当前网关的启发

- 配额不只是 key 级别，还应有更清晰的区域、集群、部署、租户层级概念
- 企业客户会非常看重配额模型和责任边界是否可解释

## 7. 资料来源

- <https://learn.microsoft.com/en-us/azure/cognitive-services/openai/reference>
- <https://learn.microsoft.com/en-us/azure/ai-services/openai/quotas-limits>
