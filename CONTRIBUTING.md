# Contributing

## 开发流程入口

团队通用开发流程与 AI 协作约定，请优先查看：

- `scripts/finish-task.sh`
- `docs/网关开发入口README_2026-05-08.md`
- `D:\github\tokenplatform-control-server\docs\superpowers\conventions\finish-task-dod.md`
- `D:\github\tokenplatform-control-server\docs\superpowers\conventions\ai-interaction-tiers.md`

### 日常执行

- 默认提交流程：`bash scripts/finish-task.sh "<type(scope): summary>"`
- 本仓 `finish-task.sh` 强制 **L1 commit-safe**（`go vet` + `go test -race -count=1 ./internal/...`）
- 是否能 merge `main`，按共享 `finish-task-dod.md` 的 **L2 merge-safe** 判断

### AI 协作

- 默认遵循共享 `ai-interaction-tiers.md` 的 `auto` 模式
- repo 特有纠正记到本项目的 **project memory**
- 跨项目稳定偏好记到 **user preference memory**
