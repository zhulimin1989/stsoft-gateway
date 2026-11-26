# PreToolUse 互斥锁的副作用与取舍 (2026-05-16)

> 关联：`~/.claude/scripts/safe-pre-tool-use.sh`、`docs/multi-agent-workflow-guide-2026-05-15.md`
> 状态：已实装，但保留可回退选项；本文档给"是不是要继续用"的决策依据。

---

## 0. 一句话

互斥锁不是免费的。装上之后**会主动挡 Claude 的 Edit/Write**，所以"误挡"和
"挡了不该挡的"也会发生。下面列出已识别的 8 个副作用 + 取舍建议。

---

## 1. 8 个副作用（按严重度排序）

### 1.1 误拦：stale lock 没清掉，挡正常工作（中高）
- SessionEnd hook 没触发（崩溃 / 强杀 / 宿主关机）
- 又赶上 pid 被无关进程复用 → `kill -0` 误判为 live → hook 拒绝你的 Edit
- 用户一头雾水
- **缓解**：`/safe-status` 时主动报 stale；重启时自动扫清

### 1.2 跨工具盲点：Codex 不读锁（高）
- claude（cmd）锁住主 checkout
- codex（WSL）不读 `.claude/agent-locks/`，照样改文件
- **互斥只对 claude-vs-claude 有效**，对 Codex / IDE / 手工编辑无效
- 给用户一种"已经保护好了"的假象

### 1.3 太路径无视，过度严格（中）
- 你想改 `README.md`，另一个 claude 改 `internal/routing/`
- 不会撞车，但 hook **照样拦**（只看主 checkout 标志，不看具体文件）
- 简单场景被当成危险场景

### 1.4 学习成本 + 摩擦（中）
- 报错"PreToolUse 拦截"，用户得理解机制
- 绕过得记住 `SAFE_PRETOOLUSE_BYPASS=1 claude`
- 或关 claude → `claude --worktree` 重启 → 重建上下文

### 1.5 子 agent 也被拦（低-中）
- Claude 内部 Agent 工具子 agent 的 tool 调用也走 PreToolUse
- 如果子 agent cwd 是主 checkout，它的 Edit/Write 也被拦
- 设计上 isolation=worktree 应规避，但 edge case 存在

### 1.6 hook 自身故障 = 全局生产力下降（中）
- 这个 hook 是全局的，所有项目所有 session 都过它
- 任何 bug / corner case 都可能挡所有 Edit
- 已加 `trap 'exit 0' ERR` 兜底失败时放行，但不保证 100%

### 1.7 与内置 permission 系统概念重叠（低）
- Claude Code 本身有 permission 询问机制
- 又加一层 hook → 用户看到 deny 可能不知道是 hook 还是 settings

### 1.8 push 路径未覆盖（低）
- hook 只拦写工具，不拦 Bash + git push
- 用户照样能 Bash 命令 push → 互斥只保护本地文件，不保护 git 历史

---

## 2. 收益 vs 副作用

| 维度 | 评估 |
|---|---|
| 真实安全收益 | 中 — 解决主 checkout 误编辑这一个具体场景 |
| 副作用风险 | 中 — stale lock / 跨工具盲区 / 误拦 |
| 回收成本 | 极低 — 删 settings.json 一段 hook 配置即可 |
| 用户体验冲击 | 中 — 第一次撞到会困惑 |

---

## 3. 三个处置选项

| 选项 | 描述 | 何时选 |
|---|---|---|
| **A** | 保留当前实装（最严）| 你确实经常同时开多窗口同项目，且只用 claude（不用 codex） |
| **B** | 装但加 per-project 放行开关（仓库根放 `.no-pre-tool-use` 文件即放行）| 平时用，特殊项目（个人小项目）放行 |
| **C** | 撤掉 PreToolUse hook，回到 v1.1 纯自律 | 还没真撞过车，副作用 > 收益时 |

---

## 4. 验证步骤（如果选 A 保留）

| 测试 | 期望 |
|---|---|
| 在 worktree 里 Edit | 放行 ✓ |
| 主 checkout 但无 sibling Edit | 放行 ✓ |
| 主 checkout + sibling alive Edit | 拒绝 ✓ |
| `SAFE_PRETOOLUSE_BYPASS=1 claude` 后 Edit | 放行 ✓ |
| stale lock（pid 死了）+ 主 checkout Edit | 放行（stale 检测有效） |

前 4 项今天已验证通过（详见 commit 历史）。第 5 项需要等下次崩溃自然触发。

---

## 5. 如果决定撤掉

```bash
# 编辑 ~/.claude/settings.json，删除 PreToolUse 整个块
# 或者临时禁用：
# 1) 设环境变量重启（仅当前 session 生效）：
SAFE_PRETOOLUSE_BYPASS=1 claude
# 2) 永久禁用：注释掉 settings.json 的 PreToolUse 段
```

脚本本身留着不删（`~/.claude/scripts/safe-pre-tool-use.sh`），下次需要再启动。

---

## 6. 待决策

你看过这份文档后告诉我选 A / B / C，我落地对应改动。**默认是 A**（已实装）。
