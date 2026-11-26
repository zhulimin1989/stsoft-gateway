# OpenRouter 调研

## 1. 定位

OpenRouter 是典型的商业聚合平台路线：

- 单一统一入口
- 多 provider 自动路由
- 模型目录和价格透明
- 让应用直接复用 OpenAI SDK

它不是给你自建网关内核，而是直接提供一个全球聚合服务。

## 2. 对外接入与 API

官方文档表明：

- 使用 Bearer API key
- OpenAI SDK 可直接对接
- 基础入口为 `https://openrouter.ai/api/v1`
- 支持 provider routing 配置
- 暴露 provider 列表接口

这意味着它把“接入层”和“模型路由策略层”都直接产品化给客户端了。

## 3. 从请求进入到返回的大致过程

```text
客户端/OpenAI SDK -> OpenRouter API
                   -> model/provider routing
                   -> fallback / load balancing / data policy
                   -> 选中的 provider
                   -> 统一响应返回
```

## 4. 强项

- 极低接入门槛
- provider routing 直接暴露给调用方
- 价格、provider 元数据、模型目录透明
- 自动 fallback 与高可用叙事强

## 5. 与当前网关差距

当前网关强于 OpenRouter 的地方：

- 更适合自建和深度定制，尤其是你要把经营规则、风控、结算做进自己系统里时

OpenRouter 强于当前网关的地方：

- 模型目录、价格、provider 选择已经产品化
- 客户几乎不用关心上游 provider 差异
- 全球聚合平台的供给密度和运营成熟度更强

## 6. 对当前网关的启发

- 你可以借鉴 OpenRouter 的 provider 元数据公开方式
- 让调用方可以显式表达 provider 顺序、是否允许 fallback、数据策略，这会显著增强当前网关的可用性

## 7. 资料来源

- <https://openrouter.ai/>
- <https://openrouter.ai/docs/>
- <https://openrouter.ai/docs/features/provider-routing>
- <https://openrouter.ai/docs/api/api-reference/providers/list-providers>
