# 模型路由项目调研

本文档目录用于承接 [模型api转发项目调研.txt](/mnt/d/github/tokenplatform-gateway/docs/模型api转发项目调研.txt) 的落地产物，目标不是做泛泛产品介绍，而是回答一个更工程化的问题：

- 当前网关从接入层到返回用户整条链路，和外部成熟项目相比还差什么
- 哪些能力是开源项目普遍具备、而当前网关还没做深
- 哪些能力已经在当前网关里做得比通用开源项目更贴近“经营型网关”

## 目录

- [总览对比.md](/mnt/d/github/tokenplatform-gateway/docs/modelrouter-research/总览对比.md)
- [one-api.md](/mnt/d/github/tokenplatform-gateway/docs/modelrouter-research/one-api.md)
- [new-api.md](/mnt/d/github/tokenplatform-gateway/docs/modelrouter-research/new-api.md)
- [litellm.md](/mnt/d/github/tokenplatform-gateway/docs/modelrouter-research/litellm.md)
- [portkey.md](/mnt/d/github/tokenplatform-gateway/docs/modelrouter-research/portkey.md)
- [kong-ai-gateway.md](/mnt/d/github/tokenplatform-gateway/docs/modelrouter-research/kong-ai-gateway.md)
- [openrouter.md](/mnt/d/github/tokenplatform-gateway/docs/modelrouter-research/openrouter.md)
- [siliconflow.md](/mnt/d/github/tokenplatform-gateway/docs/modelrouter-research/siliconflow.md)
- [azure-openai.md](/mnt/d/github/tokenplatform-gateway/docs/modelrouter-research/azure-openai.md)
- [eden-ai.md](/mnt/d/github/tokenplatform-gateway/docs/modelrouter-research/eden-ai.md)
- [shiyunapi.md](/mnt/d/github/tokenplatform-gateway/docs/modelrouter-research/shiyunapi.md)

## 开源项目同步脚本

- 元数据：[scripts/modelrouter_projects.json](/mnt/d/github/tokenplatform-gateway/scripts/modelrouter_projects.json)
- 同步脚本：[scripts/modelrouter_sync.py](/mnt/d/github/tokenplatform-gateway/scripts/modelrouter_sync.py)

默认会把开源项目 clone/update 到：

```text
/mnt/d/github/modelrouter
```

示例：

```bash
python3 scripts/modelrouter_sync.py --list
python3 scripts/modelrouter_sync.py
python3 scripts/modelrouter_sync.py --project litellm --project portkey-gateway
```
