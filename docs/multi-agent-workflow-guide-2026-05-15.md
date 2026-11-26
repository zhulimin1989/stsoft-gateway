# 多 Claude Session 并发 Git 协调协议（v1） (2026-05-15)

> **范围诚实声明**：本协议是 **Claude Code 侧**的协调约定。Codex 当前**不参
> 与**（v0 标题写的"Claude + Codex 共用"是初版过度承诺，v1 已修正）。如果
> 同时跑 Codex 在 WSL 改同一个项目，它不读 `.claude/agent-locks/`，互相不识别。
>
> **可靠级别**：互信单工具（Claude）+ 用户配合提示 → 实质改善；
> 跨工具自动协调 / 强一致并发安全 → 当前未达到。
>
> v0 → v1 改动：见 §9。

---

## 0. 一句话总结

每个 Claude session 启动时 `safe-start.sh` 写一份 **per-session JSON 锁**到
`.claude/agent-locks/<session-id>.json`，session 结束时 `safe-session-end.sh`
hook 自动清理。配 `/safe-status` `/safe-ship` slash command 手动触发。**90%
时间零打字，结束时建议 `/safe-ship` 收尾**（但即使忘了，SessionEnd hook 也
会兜底释放锁）。

---

## 1. 为什么需要

### 1.1 本轮（2026-05-15）暴露的真实问题

| 问题 | 表现 | 根因 |
|---|---|---|
| CRLF 噪声爆发 | 117 / 82 / 10 个文件反复 dirty，0 真改动 | 多 client 间 `core.autocrlf` 不一致 |
| 父仓库卡 mid-rebase | session 启动时已经在 rebase 中途，12 dirty | 上一个 session 没收尾 |
| 父 main vs origin/main 分叉 | 16 文件 merge 真冲突 | 父和 worktree 各自 push origin/main |
| `wire_infra.go` 鬼改 | 不是当前 agent 改的，但已 dirty | 别的 agent / IDE 同时编辑 |
| push 被 reject 非 FF | 我推到一半远端被改动 | 多 agent 同时推 main |
| schema drift 测试失败 | UsageEvent struct 改了 contract 没改 | 跨 commit 的部分提交 |
| 6 条老 stash 堆积 | 历次 session 没人收尾 | 切换 agent 时没清理 |

### 1.2 协议想做什么

- 启动时让 Claude **知道**：有没有其他 Claude session 在改这个项目，有几个，pwd 在哪
- 启动时**自动修复**已知的 CRLF / autocrlf 设置
- **检测**危险 git 状态（mid-rebase 等）并拒绝继续
- **兜底清理**锁文件（不依赖用户记得跑 ship）
- **fail-closed**：任何关键 git 操作失败立即退出，不假装成功

---

## 2. 系统组成

```
~/.claude/                                # 全局，所有项目共用
├── settings.json                         # 加 SessionStart + SessionEnd hook
├── scripts/
│   ├── safe-start.sh                     # SessionStart 触发；filter source=startup
│   ├── safe-ship.sh                      # /safe-ship 触发；fail-closed
│   └── safe-session-end.sh               # SessionEnd 触发；兜底删 lock
├── commands/
│   ├── safe-status.md                    # /safe-status
│   └── safe-ship.md                      # /safe-ship
└── skills/
    └── multi-agent-safety/SKILL.md       # 行为约束

<repo>/                                   # 每个仓库
├── .gitignore                            # 加 .claude/agent-locks/
└── .claude/agent-locks/                  # 每 session 一个 JSON
    ├── cc-abc.json
    ├── cc-def.json
    └── ...
```

| 组件 | 谁触发 | 做什么 |
|---|---|---|
| `safe-start.sh` | SessionStart hook（`source=startup` only）| 预检、改 git config、写自己的 lock 文件、列出 live siblings |
| `safe-session-end.sh` | SessionEnd hook | 删自己的 lock 文件，兜底 |
| `safe-ship.sh` | `/safe-ship` 命令 | dirty 校验 + push + 锁释放（best-effort）|
| `/safe-status` | 用户输入 | 跑 safe-start.sh + 加打 status/stash/log/worktree list |
| `/safe-ship` | 用户输入 | 跑 safe-ship.sh + 智能报告 |
| skill | 自动加载 | 给 Claude 5 条铁律行为约束 |

---

## 3. 自动行为

### 3.1 SessionStart hook (`source=startup` 过滤)

读 stdin JSON，**只在真正 startup 时跑**（不在 resume / clear / compact 时重跑）。
执行 8 步预检：

| 步 | 动作 | 失败行为 |
|---|---|---|
| 1 | 非 git 目录检查 → 友好提示后退出（§3.4）| 静默退出 0 |
| 2 | **危险 git 状态拒绝继续**：`rebase-merge` / `rebase-apply` / `MERGE_HEAD` / `CHERRY_PICK_HEAD` 任一存在 → exit 1 | **fail-closed exit 1**，要求用户先手动解决；设 `SAFE_START_BYPASS_GIT_STATE=1` 可绕过 |
| 3 | 安全配置 fail-closed：`core.autocrlf=false` / `pull.ff=only` | 设不上 exit 1 |
| 4 | 锁注册表扫描：读 `.claude/agent-locks/*.json`，过滤 live pid，清 stale | — |
| 5 | worktree 决策：主 checkout 且有 sibling → 建议 `claude --worktree` 重启（不自动 `git worktree add`，避免与官方 EnterWorktree 冲突）| — |
| 6 | 写自己的 lock 文件（atomic mv，不覆盖其他 session 的）| 写失败 exit 1 |
| 7 | **崩溃恢复助手**：列本项目最近 3 个 session（§3.5）| — |
| 8 | 最终报告 + sibling 列表 | — |

### 3.2 SessionEnd hook（首选清理路径）

session 结束时触发，删除本 session 的 lock 文件。**首选**清理路径，**不**保证
100% 触发（如进程被 SIGKILL 或宿主机硬关机时可能跳过）。

**兜底**：下次 `safe-start.sh` 启动时会扫描 `.claude/agent-locks/`，对锁里
pid 已不存活的 (`kill -0` 失败) 自动清理。所以即使 SessionEnd 没触发，最坏
情况是 stale lock 残留到下一次启动被自动清掉。

不依赖用户跑 `/safe-ship`。

### 3.3 skill 行为约束（提醒/约束，不是硬拦截）

**重要诚实声明**：skill 本身只是给 Claude 读的文本指南。Claude 会**主动遵守**，
但 Claude Code 当前配置**没有 PreToolUse hook**，没有任何机制能在 Claude
想 Edit/Write 时**硬阻止**。所以这些是**自律 + 提醒**，不是**互斥锁**。

如果要硬拦截（例如：检测到自己在主 checkout 且有 sibling 时 PreToolUse 强制
拒绝 Edit/Write），需要在 `~/.claude/settings.json` 加 PreToolUse hook +
状态判断脚本。当前 §11 标为 TODO。

约束内容（详见 `~/.claude/skills/multi-agent-safety/SKILL.md`）：

1. 主 checkout 优先只读（提醒 + Claude 自律）
2. 危险操作前打 backup tag
3. commit 频繁化
4. push 默认 `git push`（fast-forward），强推 `--force-with-lease` 需 opt-in
5. 可疑状态先警告

### 3.4 非 git 目录的处理

claude 启动目录不在 git 仓库里时（如 `~/Downloads` / `~/tmp/` 等）：

- 锁基础设施不工作（没有合适的边界放锁文件）
- sibling 检测也不工作（没有 `.claude/agent-locks/` 目录可扫）
- safe-start.sh 输出一行友好提示后退出 0：

```
ℹ️  safe-start: 当前目录不在 git 仓库里 (/tmp/foo)
    → 多窗口编辑无锁保护、无 sibling 检测；自行避免并发改同一文件。
```

之后 Claude 正常启动，**完全没有 multi-agent 保护**。建议：非 git 项目里只跑
一个 claude，或者明确分文件区域工作。

### 3.5 崩溃恢复助手（cmd 窗口崩了 / 系统崩了怎么办）

**问题**：cmd 窗口或系统崩溃后，重开 claude 拿到的是**全新空白 session**，
对话历史看似丢了。

**实际状态**：对话历史**没丢**，全部记录在 `~/.claude/projects/<encoded>/
<session_id>.jsonl`。但 session_id 是 UUID，没人记得住，所以找不到。

**hook 自动帮你**：每次 `safe-start.sh` 启动会扫主仓库对应的 projects 目录，
列出最近 3 个 session（按 mtime 倒序，排除当前 session）：

```
🕘 本项目最近 3 个 session（崩溃恢复用 claude --resume <id>）：

   eb498ada... 1m前 32M: 我重启前保存或一次会话你能找回么
   27a44284... 7h前 3M: 看下当前项目下待办任务有哪些
   170f2bb0... 7h前 223K: resume
```

每条显示 4 个字段：
- `<short-id>...` — session_id 前 8 位（够区分，恢复时用全 id 或前缀）
- 距今时间（`Xm 前` / `Xh 前` / `Xd 前`）
- 文件大小（粗略反映对话长度）
- 第一句用户消息的前 80 字符（最强的语义锚点）

**用法**：识别出哪个是崩溃前那次，运行：

```
$ claude --resume eb498ada-58e9-49fd-864a-e9c2279d9916
# 或简写（claude 会模糊匹配）
$ claude --resume eb498ada
```

会进入那个 session 的完整上下文，可以接着干活。

**为什么解码 main repo 路径而不是 cwd**：worktree 启动的 session 实际存到主
仓库的 projects 目录（worktree 不分 jsonl）。用 `git rev-parse
--git-common-dir` 拿到主仓库路径，再做编码替换才能找对位置。

**预览失败的情况**：少数 session 第一条用户消息是多模态（数组结构），
preview 会显示 `(无预览)`。仍能用前 8 位 id 配合大小 / 时间识别。

---

## 4. 手动命令（你打字的两次）

### 4.1 `/safe-status`（中途看状态，**真只读**）

执行独立的 `safe-status.sh` 脚本（**不**复用 safe-start.sh 那条路径，所以
不会重写 lock、不会改 git config）。输出：

- git branch / HEAD / dirty 计数 / stash 计数
- 危险 git 状态告警（rebase / merge / cherry-pick 中途）
- `core.autocrlf` / `pull.ff` 当前值
- agent 锁注册表（含 live / stale 状态）
- `git worktree list`
- 最近 5 个 commit
- stash list（最多 5 条）

**保证零状态改动**：实测 `git status` / `.claude/agent-locks/` / `git config`
跑前后 diff 全为空。

### 4.2 `/safe-ship`（任务结束）

**真实行为**：
- 仅在工作树**已经干净**时执行 push + 释放 lock
- **不替你 commit**（机器不知道改动语义）
- 工作树脏 → 退出码 1，列出 dirty 文件，要求你先 commit/stash
- push 策略：**默认 `git push`（fast-forward）**，远端被改时直接退出报错
- 强推（重写远端历史）：`SAFE_SHIP_FORCE=1 bash ~/.claude/scripts/safe-ship.sh`
  → 改用 `--force-with-lease`（仍不用裸 `--force`）

退出码：
- `0`：工作树干净 + push 成功（或无需 push）+ lock 释放
- `1`：dirty / push 非 FF / push 网络失败 — 状态原样保留，需要人工处理

---

## 5. 多窗口使用场景

### 5.1 单窗口单项目

```
$ cd /project/foo
$ claude              # SessionStart hook 自动跑，写自己的锁
> ...干活...
> /safe-ship          # 收尾（若 dirty 会拒绝）
> exit                # SessionEnd hook 兜底删锁
```

### 5.2 多窗口同项目（v1：advisory only，**不自动创建 worktree**）

**窗口 1**：
```
$ cd /project/foo
$ claude
✅ 当前在主 checkout（无并发 agent，可继续）
> ...干活...
```

**窗口 2**（同时）：
```
$ cd /project/foo
$ claude
🚨 检测到 1 个并发 agent 在跑（session=cc-xxx pid=12345 wt=...）
   你在主 checkout — 建议退出后用 'claude --worktree' 重启
   或仅做只读浏览（不要 Edit / Write）
```

用户决策：
- 选 `claude --worktree` 重启 → 官方机制自动建 worktree
- 选只读模式 → **skill 会提醒** Claude 不主动 Edit/Write（自律，不是硬拦截 —
  当前没 PreToolUse hook 真正强制；用户和 Claude 共同执行约定）

### 5.3 跨工具（Claude + Codex）— **v1 不保证**

Codex 不读 `.claude/agent-locks/`，所以互相不识别。当前真正的安全做法是：
**同一项目只用一边**（Claude OR Codex，不交替）。

### 5.4 紧急放弃 session

直接关窗口。SessionEnd hook 触发删自己的锁；如果没触发到，下次 claude 启动
时 stale pid 检测会清理。

### 5.5 系统崩溃 / cmd 窗口意外关闭后恢复

崩溃后**不要慌**，对话历史保留在 jsonl 里，只是 session_id 一时找不到。

```
$ cd /project/foo                # 回到之前的项目目录
$ claude
═══════════════════════════════════════════════
  safe-start preflight  (session: cc-新session)
═══════════════════════════════════════════════
...
🕘 本项目最近 3 个 session（崩溃恢复用 claude --resume <id>）：

   eb498ada... 5m前 32M: 我在做 P1.2 错误 taxonomy 数据模型...    ← 这是崩溃前那个
   27a44284... 7h前 3M:  ...
   170f2bb0... 7h前 223K: ...
═══════════════════════════════════════════════

> /exit                           # 退出当前空白 session
$ claude --resume eb498ada        # 恢复崩溃前那个
═══════════════════════════════════════════════
... (完整恢复 P1.2 错误 taxonomy 的对话上下文)
> 我们继续把 ShouldFallback 改成 ClassifyError 的薄包装
```

如果崩溃时有**未 commit 的代码**：仍在硬盘上（Edit/Write 立即落盘）。
`git status` 看 dirty 文件就是崩溃前的状态。<br>
如果崩溃时正好在跑 `git rebase` 或类似命令：会卡在 mid-state，新 session 的
safe-start hook 会警告你先 abort。

---

## 6. 锁文件格式

`<repo>/.claude/agent-locks/<session-id>.json`（gitignored）：

```json
{
  "agent": "claude-code",
  "session_id": "cc-1778854520-2467",
  "pid": 2462,
  "started_at": "2026-05-15T14:15:20Z",
  "worktree": "/d/github/foo/.claude/worktrees/abc",
  "host": "MINGW64_NT-10.0-26100",
  "in_worktree": 1
}
```

---

## 7. 维护与排错

### 7.1 临时禁用

注释 `~/.claude/settings.json` 里的 SessionStart / SessionEnd hook。
skill 重命名目录禁用。

### 7.2 手动跑脚本调试

```bash
# 模拟 SessionStart input
echo '{"hook_event_name":"SessionStart","session_id":"test","source":"startup","cwd":"'$(pwd)'"}' \
  | bash ~/.claude/scripts/safe-start.sh

# 模拟 resume — 应该静默
echo '{"hook_event_name":"SessionStart","session_id":"test","source":"resume","cwd":"'$(pwd)'"}' \
  | bash ~/.claude/scripts/safe-start.sh

# 模拟 SessionEnd
echo '{"hook_event_name":"SessionEnd","session_id":"test"}' \
  | bash ~/.claude/scripts/safe-session-end.sh
```

### 7.3 stale lock 残留

每次 SessionStart 扫描时 `kill -0` 检查 pid，死的自动清理。如果还残留，
手动 `rm -rf .claude/agent-locks/<session-id>.json` 即可。

### 7.4 fail-closed 校验

`safe-start.sh` 和 `safe-ship.sh` 都 `set -euo pipefail`，任何 git 操作
返回非 0 都立刻 exit 1。`safe-ship.sh` 的 push 还会 fetch 验证 local 真
追上 upstream，否则即使 push 退出 0 也判失败。

### 7.5 跨平台

| 环境 | 状态 |
|---|---|
| Git Bash (Windows cmd 用) | ✅ 已测 |
| WSL bash | ✅ 同 bash 语法应可 |
| macOS / Linux bash | ✅ 同上 |
| Windows PowerShell 原生 | ❌ 脚本是 bash，PS 不能直接跑 |

---

## 8. 已知限制 / 不保证的事

| 限制 | 原因 | 缓解 |
|---|---|---|
| **Codex 不参与** | v1 阶段 Codex AGENTS.md 未接入 | 同一项目单工具栈；TODO 列在 §10 |
| **lock 是 advisory，不是真互斥** | 不是分布式 lock，敌对 agent 无视它仍能撞车 | 互信工具内使用 |
| **跨 WSL/Windows 边界不可靠** | pid 不互通、CRLF 边界、I/O 慢 10-100x | 同一项目选一边 |
| **WorktreeCreate / WorktreeRemove hooks 未接入** | v1 仅用 SessionStart/End | TODO 列在 §10 |
| **lock 不是分布式锁，pid 复用风险** | Linux/Win pid 都会复用 | 实际碰到的概率低，可加 lease TTL（TODO）|

---

## 9. v0 → v1 改动

| # | 问题（v0）| 修复（v1）|
|---|---|---|
| 1 | 单文件 `.agent-lock` 在 repo root，会被 git status 看到 | 移到 `.claude/agent-locks/<session>.json`，目录加 gitignore |
| 2 | 锁"最后一个覆盖前一个"，不是 multi-agent registry | 每 session 一个文件，启动时扫描全部 |
| 3 | `set -uo pipefail` 但单条 git 错误被吞 / `|| true` 显式吞错 | `set -euo pipefail` + 显式检查每个关键 git 操作返回码 |
| 4 | SessionStart 在 resume 时也重跑（重写 lock、重设 config）| filter `source=startup`，resume/clear/compact 静默退出 |
| 5 | 没有 SessionEnd → 锁清理依赖用户跑 /safe-ship | 加 SessionEnd hook + safe-session-end.sh 兜底 |
| 6 | hook 里偷偷 `git worktree add`，绕过官方 EnterWorktree | hook 仅 advisory，建议用户 `claude --worktree` 重启 |
| 7 | `/safe-ship` 文档说"commit + push + release"，实际 dirty 时直接退出 | 文档诚实化："仅在已干净时 push" |
| 8 | 文档标题"Claude + Codex 共用"过度承诺 | 改成"Claude Code 侧协议"，明确 Codex 未接入 |
| 9 | safe-ship push 后没真验证 local 是否追上 upstream | push 后 fetch + rev-list 校验，对不上判失败 |
| 10 | 非 git 目录静默退出，用户不知道无保护 | 输出一行"无锁保护"提示，明确告诉用户当前状态 |
| 11 | 崩溃后 session_id 找不回，对话历史等同丢失 | hook 自动列最近 3 个 session（短 id + 时间 + 大小 + 第一句用户消息预览），`claude --resume` 即可找回 |
| 12 | 危险 git 状态只警告不阻断（文档说"拒绝继续"但脚本只 print 警告）| safe-start.sh 检测到 rebase / merge / cherry-pick 中途直接 exit 1；`SAFE_START_BYPASS_GIT_STATE=1` 可绕过 |
| 13 | 文档把 skill 描述成能"拦截 Edit/Write"，实际 skill 是文本提醒 | 文档诚实化："提醒/约束"；硬拦截需 PreToolUse hook，列入 §11 TODO |
| 14 | `/safe-status` 实际会改 git config / 重写 lock，与"不改动任何状态"矛盾 | 拆出独立 `safe-status.sh`，承诺零状态改动；`/safe-status` 命令改成调用它 |
| 15 | SessionEnd 描述自相矛盾（"无论怎么结束都触发" vs "没触发到 stale scan 兜底"）| 改成"首选清理路径 + stale scan 兜底"两层一致表述 |
| 16 | `--force-with-lease` 是默认 push，并发场景偏激进 | 默认 `git push`（fast-forward）；强推 `SAFE_SHIP_FORCE=1` opt-in 才用 `--force-with-lease` |

---

## 10. 落地完成度 (v1)

| 项 | 状态 |
|---|---|
| `safe-start.sh` v1.1（filter source + 多锁文件 + fail-closed + **危险状态 exit 1**）| ✅ |
| `safe-ship.sh` v1.1（fail-closed + push 后验证 + **默认 git push 不强推**）| ✅ |
| `safe-session-end.sh`（v0 没有，v1 加）| ✅ |
| **`safe-status.sh` 真只读独立脚本**（v0/v1 都是复用 safe-start，本轮拆分）| ✅ |
| SessionStart hook 接入 settings.json | ✅ |
| SessionEnd hook 接入 settings.json | ✅ |
| `/safe-status` 命令改指向 safe-status.sh | ✅（本轮）|
| `/safe-ship` 命令文档诚实化 | ✅ |
| `multi-agent-safety` skill v1.1（"提醒/约束" 而非"拦截"）| ✅（本轮）|
| `.gitignore` 加 `.claude/agent-locks/` | ✅ |
| 非 git 目录友好提示 | ✅ |
| 崩溃恢复助手：列最近 session + claude --resume | ✅ |
| **PreToolUse hook（硬拦截 Edit/Write）** | ⏳ TODO |
| Codex AGENTS.md 兼容 | ⏳ TODO |
| WorktreeCreate / WorktreeRemove hook 接入 | ⏳ TODO |
| 锁文件加 lease TTL（防 pid 复用）| ⏳ TODO |

---

## 11. 后续可演进

| 想法 | 价值 | 工时 |
|---|---|---|
| **PreToolUse hook 硬拦截 Edit/Write**（主 checkout + sibling 存在时）| 把 skill 从"自律"升级为"互斥锁" | ~1h |
| Codex AGENTS.md 接入 | 跨工具协调 | ~30 min |
| WorktreeCreate hook 接入 | 与官方 worktree 工作流融合 | ~30 min |
| 锁加 8h lease TTL | 防 pid 复用罕见 case | ~20 min |
| `/safe-status` 颜色化输出 | 体验 | ~30 min |
| CI 防误提交锁文件（即使 .gitignore 漏）| 额外保险 | ~10 min |
| pre-commit hook 拦 CRLF | 防 CRLF 再进 blob | ~30 min |

---

## 12. 关键认识

**Git 不解决多 agent 协调**。lock 文件是协调标记不是真互斥锁，**互信工具
之间有效，敌对工具无视它**。同一开发者控制下的多 agent 是互信的，所以足够。

**主 checkout 当只读用**是消灭 90% 状态污染的根本办法。本协议把这个约束
自动化、可见化，但没解除——用户 / Claude 仍需配合执行。

**v0 的失败在于**：实现细节不够稳（单锁覆盖 / 没 fail-closed / 没 SessionEnd），
文档过度承诺（Codex 共用 / commit+push+release 一站式）。v1 主要做的事就是
**实现追上文档，文档诚实化**。

---

## 13. 参考

- 脚本源码：`~/.claude/scripts/safe-start.sh` / `safe-ship.sh` / `safe-session-end.sh`
- skill：`~/.claude/skills/multi-agent-safety/SKILL.md`
- settings：`~/.claude/settings.json` 的 SessionStart + SessionEnd hook
- 本仓库 commit history：搜索 "agent-lock" / "multi-agent-workflow"
- Claude Code hooks 官方文档：https://docs.claude.com/en/docs/claude-code/hooks
- Claude Code worktrees 官方文档：https://docs.claude.com/en/docs/claude-code/worktrees
- Claude Code skills 官方文档：https://docs.claude.com/en/docs/claude-code/skills
