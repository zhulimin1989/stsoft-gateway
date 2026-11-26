# Kong AI Gateway 调研

## 1. 定位

Kong AI Gateway 不是单独一套“AI 创业项目式网关”，而是建立在成熟 API Gateway 生态之上的 AI 流量治理层。

它的关键特征是：

- 依赖 Kong Gateway 和插件体系
- 把 AI 请求纳入已有 API Gateway、认证、观测、流量治理体系
- 既支持 OpenAI 风格标准化，也支持部分 provider 原生透传

## 2. 对外接入与 API

Kong 官方资料显示：

- AI Proxy / AI Proxy Advanced 接受标准化 OpenAI 格式请求
- 能转换成目标 provider 格式，再把响应转回标准格式
- 新版本同时支持更多 route type：chat、embeddings、files、batches、responses、realtime、audio、image、video
- 也支持某些 provider 的 native format passthrough

这是它相对当前网关最突出的地方：API 面非常宽，而且能和既有 API Gateway 功能叠加。

## 3. 从请求进入到返回的大致过程

```text
客户端 -> Kong Route / Service
       -> AI Proxy / AI Proxy Advanced 插件
       -> AI provider 目标选择、负载、转换
       -> 上游调用
       -> 统一响应/原生响应返回
       -> 指标、日志、OTel、Konnect 分析
```

## 4. 强项

- 企业级网关基础设施成熟
- 插件体系强，适合把认证、ACL、日志、观测、AI 代理能力统一
- API 面覆盖很宽
- 适合已经在 Kong 生态内的团队

## 5. 与当前网关差距

当前网关强于 Kong AI Gateway 的地方：

- 当前实现更聚焦“大模型经营型中转”的 quota / settle / rollback / corrector 链路
- 内部逻辑更直接围绕模型转售场景设计

Kong AI Gateway 强于当前网关的地方：

- API Gateway 生态成熟度极高
- 支持的 AI route type 更全
- 企业接入、治理、观测、插件扩展能力更强

## 6. 对当前网关的启发

- 如果你想做企业级平台，单靠“模型转发能力”不够，还要把认证、治理、策略、观测、接入生态一起做起来
- `responses`、`realtime`、`audio`、`image` 这些 API 面应该纳入下一阶段规划

## 7. 资料来源

- <https://github.com/Kong/kong>
- <https://developer.konghq.com/ai-gateway/>
- <https://developer.konghq.com/plugins/ai-proxy/>
- <https://developer.konghq.com/plugins/ai-proxy-advanced/>
