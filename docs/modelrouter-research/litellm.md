# LiteLLM 调研

## 1. 定位

LiteLLM 的核心是“统一 provider 适配层 + 路由与预算能力 + Proxy/Gateway 形态”。

它和 One API / New API 的差异在于：

- 更像工程平台团队会选的统一接入层
- provider 覆盖非常广
- SDK 和 Proxy 双形态并存
- 路由、预算、虚拟 key、观测等能力相对完整

## 2. 对外接入与 API

官方资料显示，LiteLLM 重点提供：

- OpenAI 风格统一输入输出
- Proxy Server 作为集中式网关
- 多 provider 统一访问
- auth、logging、cost tracking、rate limiting

从 API 角度，它不只是在做简单转发，而是在做统一 OpenAI contract 的 provider broker。

## 3. 从请求进入到返回的大致过程

```text
客户端/OpenAI SDK -> LiteLLM Proxy
                   -> auth / virtual key / project 规则
                   -> model router / retry / fallback / load balancing
                   -> provider-specific 调用
                   -> 成本统计 / 日志 / 预算更新
                   -> OpenAI 风格响应返回
```

## 4. 强项

- provider 覆盖面很广
- 路由、fallback、load balancing、budget 等能力较成熟
- 既适合嵌入式 SDK，也适合团队集中式网关
- 观测和 spend 管理成熟度高

## 5. 与当前网关差距

当前网关强于 LiteLLM 的地方：

- 当前代码更强调经营型 quota reserve/settle/corrector 的一致性设计
- 对 Anthropic/Gemini 入站兼容是内核一部分，不只是 provider 适配层

LiteLLM 强于当前网关的地方：

- provider 数量与生态覆盖明显更强
- 虚拟 key、项目、预算、仪表盘这类平台特性更完整
- 统一扩展框架已经形成事实生态

## 6. 对当前网关的启发

- 应该把 provider 扩展层做成更低成本的插拔结构
- 预算、花费、虚拟 key、项目维度观测，应从“内部能力”升级成“产品能力”

## 7. 资料来源

- <https://docs.litellm.ai/>
- <https://github.com/BerriAI/litellm>
