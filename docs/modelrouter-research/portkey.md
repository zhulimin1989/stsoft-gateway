# Portkey 调研

## 1. 定位

Portkey 的公开定位非常清晰：AI Gateway，强调可靠性、路由策略、Guardrails、缓存和观测。

它是少数把“网关策略产品化”做得很明确的项目：

- Unified API
- Fallbacks
- Conditional Routing
- Automatic Retries
- Circuit Breaker
- Load Balancing
- Cache
- Budget / Rate Limits

## 2. 对外接入与 API

官方文档显示：

- 兼容 OpenAI client 使用方式
- 既可用 Portkey Cloud，也可本地开源网关
- 通过额外 header 或配置描述 provider、策略和网关行为

因此它的“入口层”核心不是支持多少种原生协议，而是把统一入口加上足够强的策略面。

## 3. 从请求进入到返回的大致过程

```text
客户端/OpenAI SDK -> Portkey Gateway
                   -> provider/virtual key/header 解析
                   -> routing policy / retries / circuit breaker / cache
                   -> provider 调用
                   -> guardrails / logs / usage 统计
                   -> 统一响应返回
```

## 4. 强项

- 路由能力产品化程度高
- cache、fallback、guardrails、circuit breaker 一体化
- 对平台团队和企业团队很友好
- 开源网关和云控制面配合紧密

## 5. 与当前网关差距

当前网关强于 Portkey 的地方：

- 当前数据面准入和计量链路拆得更细，便于做严格测试与经营一致性

Portkey 强于当前网关的地方：

- 路由策略表达能力更成熟
- cache、guardrails、canary、策略配置这些能力更完整
- 从“可运行网关”到“可运营平台”的产品过渡更顺

## 6. 对当前网关的启发

- 你现在最该借鉴 Portkey 的不是“再加一个 provider”，而是把 routing / fallback / breaker / budget 变成控制面可配置策略
- 其次是缓存与护栏，这是商业网关和“纯转发器”的明显分水岭

## 7. 资料来源

- <https://github.com/Portkey-AI/gateway>
- <https://portkey.ai/docs/product/ai-gateway>
- <https://portkey.ai/docs/guides/getting-started/getting-started-with-ai-gateway>
