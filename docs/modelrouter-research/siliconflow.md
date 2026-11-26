# SiliconFlow 调研

## 1. 定位

SiliconFlow 更像“国内高可用推理平台 + OpenAI 兼容入口”，重点价值在：

- 国内访问链路更友好
- 开源模型供给丰富
- OpenAI 风格接入成本低
- 对 DeepSeek、GLM、Qwen 等国产/开源模型支持强

## 2. 对外接入与 API

公开 API 文档显示：

- `POST /v1/chat/completions`
- Bearer API key
- OpenAI 风格 `messages`
- 支持 `stream`
- 返回 usage
- 响应头提供 trace id

这说明 SiliconFlow 的主策略不是做极复杂的路由产品，而是提供稳定、快、兼容的模型供给。

## 3. 从请求进入到返回的大致过程

```text
客户端/OpenAI SDK -> SiliconFlow OpenAI 兼容入口
                   -> 指定模型或平台内部模型供给
                   -> 推理执行
                   -> usage/trace id 返回
                   -> 客户端收到标准响应
```

## 4. 强项

- 国内模型供给与低门槛接入
- OpenAI 兼容度高
- usage、stream、tool 等主链路支持较完整
- 对 GLM/DeepSeek 等模型更贴近国内开发者场景

## 5. 与当前网关差距

当前网关强于 SiliconFlow 的地方：

- 你是自建路由内核，可以同时管理多 supplier、多 key、多治理策略
- 更适合把统一经营规则加在多上游之上

SiliconFlow 强于当前网关的地方：

- 上游供给本身就是平台能力
- 国内直连和模型覆盖对业务交付更直接
- 对调用方来说不用自己管理 provider 复杂度

## 6. 对当前网关的启发

- 如果你的客户主要在国内，必须重视国产模型供给和低延迟线路
- GLM 支持已经是刚需，不应再视为边缘 provider

## 7. 资料来源

- <https://docs.siliconflow.cn/en/api-reference/chat-completions/chat-completions>
