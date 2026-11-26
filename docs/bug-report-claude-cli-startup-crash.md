# Bug Report：Claude Code CLI 启动崩溃

- **报告日期**：2026-05-24
- **严重程度**：P1（阻塞使用）
- **影响范围**：使用自定义 `ANTHROPIC_BASE_URL` 指向 tokenplatform-gateway 时，CLI 无法启动
- **可复现**：必现

---

## 一、问题描述

配置 `ANTHROPIC_BASE_URL` 指向网关地址后，执行 `claude` 命令立即崩溃，无法进入交互界面。

使用官方 Anthropic API 地址时正常，仅使用网关地址时报错。

**复现环境**

```bash
export ANTHROPIC_BASE_URL=http://token-gateway-prod-alb-1634602642.us-east-1.elb.amazonaws.com/
claude
```

**正常环境**（官方 API 可用，仅 URL 和 key 不同）

```bash
export ANTHROPIC_BASE_URL=https://api.anthropic.com
claude  # 正常启动
```

---

## 二、错误日志（原始）

```
(base) gaoxue@s-MacBook-Pro Documents % echo $ANTHROPIC_BASE_URL
http://token-gateway-prod-alb-1634602642.us-east-1.elb.amazonaws.com/
(base) gaoxue@s-MacBook-Pro Documents % claude

  ERROR  undefined is not an object (evaluating 'H.slice')

 /$bunfs/root/src/entrypoints/cli.js:5148:1277
```

**完整调用栈**

```
- uD_        (/$bunfs/root/src/entrypoints/cli.js:5148:1277)
- <anonymous> (/$bunfs/root/src/entrypoints/cli.js:6519:14473)
- <anonymous> (/$bunfs/root/src/entrypoints/cli.js:6519:14408)
- L$          (/$bunfs/root/src/entrypoints/cli.js:497:30321)
- <anonymous> (/$bunfs/root/src/entrypoints/cli.js:485:9137)
- B63         (/$bunfs/root/src/entrypoints/cli.js:6519:14393)
- tA          (/$bunfs/root/src/entrypoints/cli.js:497:21131)
- Mz          (/$bunfs/root/src/entrypoints/cli.js:497:39898)
- F4          (/$bunfs/root/src/entrypoints/cli.js:497:50707)
- c7H         (/$bunfs/root/src/entrypoints/cli.js:497:87769)
```

---

## 三、分析过程

### 3.1 排除客户端历史数据问题

扫描本项目所有会话历史文件（`~/.claude/projects/*/），检查是否存在 `uuid` 字段缺失的消息：

```bash
for f in ~/.claude/projects/-Users-gaoxue-Documents---------token-platform-Documents/*.jsonl; do
  python3 -c "
import json
bad = 0
with open('$f') as fp:
  for line in fp:
    try:
      obj = json.loads(line)
      if obj.get('type') in ('assistant','user') and 'uuid' not in obj:
        bad += 1
    except: pass
print(bad)
"
done
```

**结论：所有历史文件 uuid 字段均正常，排除历史数据损坏。**

### 3.2 崩溃点定位

崩溃发生在 Claude Code CLI 内部函数 `uD_`：

```javascript
// cli.js:5148
function uD_(H, _) {
    let q = _.toString(16).padStart(12, "0");
    return `${H.slice(0, 24)}${q}`;  // ← H 为 undefined 时崩溃
}
```

调用方（消息规范化函数 `IU5`）：

```javascript
case "assistant": {
    let q = _ || pD_(H);
    return H.message.content.map((K, O) => {
        let T = q ? uD_(H.uuid, O) : H.uuid;  // H.uuid 为 undefined
        ...
    });
}
```

**结论：某个 assistant 消息对象的 `uuid` 字段是 `undefined`。**

### 3.3 调用栈分析

```
c7H → F4 → Mz → tA   (React 渲染调度器)
  → B63                (消息列表渲染组件)
    → L$ → anonymous  (消息规范化)
      → uD_            (UUID 派生工具函数)
```

崩溃发生在 **React 渲染阶段**，说明 Claude Code 在启动时向网关发起了初始化 API 调用，得到响应后尝试渲染，在渲染过程中因消息对象的 `uuid` 为 `undefined` 而崩溃。

### 3.4 追踪网关 SSE 响应链路

**数据流向**

```
Claude Code (Anthropic SDK)
    ↓ POST /v1/messages (Anthropic 协议)
tokenplatform-gateway
    ↓ 转换为 OpenAI 协议
upstream provider (OpenAI-compatible)
    ↑ SSE 流返回 OpenAI 格式
tokenplatform-gateway
    ↑ 转换为 Anthropic SSE 格式返回
Claude Code
```

**关键代码：`internal/response/sse_converter.go`**

```go
// ensureAnthropicMessageStart — 构造 message_start 事件
func ensureAnthropicMessageStart(...) {
    *out = append(*out, cloneStreamEvent(src, func(dst *model.StandardStreamEvent) {
        dst.NativeEventType = "message_start"
        // dst.ID 直接从 src（第一个 OpenAI SSE chunk）复制
        // 若 upstream 的第一个 chunk 没有 id 字段，src.ID == ""（Go string 零值）
    }))
}
```

**关键代码：`internal/response/formatter_anthropic.go`**

```go
// formatNativeEvent — 将 message_start 序列化为 Anthropic SSE wire 格式
case "message_start":
    payload := map[string]any{
        "type": "message_start",
        "message": map[string]any{
            "id":    event.ID,   // ← 若 event.ID == ""，发出 "id": ""
            "type":  "message",
            "role":  defaultAssistantRole(event.Role),
            "model": event.Model,
        },
    }
```

**问题触发条件**

当 upstream provider 的 SSE 流中**第一个 chunk 没有携带 `id` 字段**时（部分 OpenAI-compatible 服务不返回 `id`），链路如下：

1. `event.ID = ""`（Go string 零值）
2. 网关向 Claude Code 发出：`"message": {"id": "", ...}`
3. Claude Code 的 Anthropic SDK 收到 `message.id = ""`
4. 内部处理中 `""` 被当作 falsy，某条代码路径导致 `uuid = undefined`
5. React 渲染时调用 `uD_(undefined, O)` → 崩溃

---

## 四、根本原因

**网关在将 OpenAI-format SSE 流转换为 Anthropic-format SSE 时，未保证 `message_start` 事件中 `message.id` 字段的有效性。**

当 upstream 的 SSE 响应中没有携带 `id` 字段时，网关合成的 `message_start` 事件的 `message.id` 为空字符串 `""`，导致 Claude Code 内部构建消息对象时 `uuid` 字段异常，最终在 React 渲染阶段崩溃。

---

## 五、修复方案

### 方案 A：在 sse_converter.go 源头修复（推荐）

**文件**：`internal/response/sse_converter.go`

**修改函数**：`ensureAnthropicMessageStart`

```go
func ensureAnthropicMessageStart(out *[]*model.StandardStreamEvent, src *model.StandardStreamEvent, state *AnthropicSSEState) {
    if state.MessageStarted {
        return
    }
    state.MessageStarted = true
    *out = append(*out, cloneStreamEvent(src, func(dst *model.StandardStreamEvent) {
        dst.NativeEventType = "message_start"
        dst.ContentBlockType = ""
        dst.TextDelta = ""
        dst.ReasoningDelta = ""
        dst.ToolCallDeltas = nil
        dst.Done = false
        if dst.Role == "" {
            dst.Role = "assistant"
        }
        // ↓ 新增：确保 id 非空，Claude Code 依赖此字段构建内部 UUID
        if dst.ID == "" {
            dst.ID = "msg_gw_" + generateRequestScopedID() // 见下方说明
        }
    }))
}
```

`generateRequestScopedID()` 可使用请求上下文中已有的 `RequestID`，或直接生成一个短 UUID：

```go
import "github.com/google/uuid"

if dst.ID == "" {
    dst.ID = "msg_" + uuid.NewString()
}
```

### 方案 B：在 formatter_anthropic.go 防御性修复

**文件**：`internal/response/formatter_anthropic.go`

**修改函数**：`formatNativeEvent`

```go
case "message_start":
    msgID := event.ID
    if msgID == "" {
        msgID = "msg_" + uuid.NewString() // 保证非空
    }
    payload := map[string]any{
        "type": "message_start",
        "message": map[string]any{
            "id":    msgID,   // ← 使用保证非空的 id
            "type":  "message",
            "role":  defaultAssistantRole(event.Role),
            "model": event.Model,
        },
    }
    return f.encodeEvent("message_start", payload)
```

**建议同时做两处修复**，方案 A 保证数据干净，方案 B 作为最后一道防线。

---

## 六、验证步骤

### 修复前验证（确认问题）

```bash
# 直接 curl 观察 message_start 的 id 字段
curl -N \
  -H "x-api-key: <test-key>" \
  -H "Content-Type: application/json" \
  -H "anthropic-version: 2023-06-01" \
  -d '{
    "model": "claude-3-5-sonnet-20241022",
    "max_tokens": 10,
    "messages": [{"role": "user", "content": "hi"}],
    "stream": true
  }' \
  http://token-gateway-prod-alb-1634602642.us-east-1.elb.amazonaws.com/v1/messages
```

预期看到（有问题时）：
```
event: message_start
data: {"type":"message_start","message":{"id":"","type":"message","role":"assistant","model":"..."}}
```

### 修复后验证

1. 重新部署网关
2. 执行同样的 curl，确认 `message.id` 非空
3. 执行 `claude` 命令，确认正常启动

---

## 七、涉及文件清单

| 文件 | 修改类型 |
|------|---------|
| `internal/response/sse_converter.go` | 核心修复，`ensureAnthropicMessageStart` 函数 |
| `internal/response/formatter_anthropic.go` | 防御修复，`formatNativeEvent` case `"message_start"` |
| `internal/response/sse_converter_test.go` | 新增测试：upstream 无 id 时 message_start 应有非空 id |

---

## 八、附：Anthropic 官方 message_start 格式参考

Claude Code 期望收到的标准 SSE 事件：

```
event: message_start
data: {
  "type": "message_start",
  "message": {
    "id": "msg_01XFDUDYJgAACzvnptvVoYEL",   ← 必须为非空字符串
    "type": "message",
    "role": "assistant",
    "model": "claude-3-5-sonnet-20241022",
    "content": [],
    "stop_reason": null,
    "usage": {
      "input_tokens": 25,
      "output_tokens": 1
    }
  }
}
```

---

*报告人：gaoxue | 2026-05-24*
