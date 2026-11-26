# tokenplatform-gateway

token平台的网关服务


## 开发阅读入口

如果你是第一次进入这个仓库，建议先看这些文档：

- `docs/文档索引_2026-05-08.md`
- `docs/网关开发入口README_2026-05-08.md`
- `docs/协议_Provider_Adapter_对照表_2026-05-08.md`
- `docs/新增Provider接入模板_2026-05-08.md`
- `docs/首发排障日志Checklist_2026-05-08.md`
- `docs/故障类型排障手册_2026-05-08.md`
- `docs/核心日志字段字典_2026-05-08.md`
- `docs/核心步骤码字典_2026-05-08.md`
- `docs/日志与事件字段对照表_2026-05-08.md`

## Docker 离线包

常用基础镜像可以提前缓存成离线包，避免 WSL 或新 daemon 每次都走公网拉取。

默认缓存目录：

- 如果已存在 `/mnt/d/cache`：`/mnt/d/cache/tokenplatform-gateway/docker-images`
- 否则自动回落到仓库内：`.cache/docker-images`

导出常用镜像：

```bash
make cache-docker-images
```

导出指定镜像：

```bash
make cache-docker-images IMAGES="redis:7-alpine postgres:15-alpine token-gateway:d4b8e28"
```

从离线包回灌：

```bash
make load-docker-images
```

从指定 tar 回灌：

```bash
make load-docker-images TARS="/mnt/d/cache/tokenplatform-gateway/docker-images/redis_7-alpine.tar"
```

## 提交流程与 AI 协作

团队通用流程与 AI 协作约定见：

- `CONTRIBUTING.md`
- `D:\github\tokenplatform-control-server\docs\superpowers\conventions\finish-task-dod.md`
- `D:\github\tokenplatform-control-server\docs\superpowers\conventions\ai-interaction-tiers.md`
- `D:\github\tokenplatform-control-server\docs\superpowers\conventions\ai-memory-layering.md`
