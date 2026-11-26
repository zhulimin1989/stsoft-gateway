# Gateway UsageEvent token_extras / vendor_extras 缺失 — 根因分析与修复方案

> **状态**:Ready to implement
> **范围**:gateway data plane(P1) + catalog 控制面(P2)+ 消费方文档(P3)
> **工时**:总 ~5 天(P1: 1-2 天,P2: 3 天跨仓,P3: 0.5 天)
> **触发事件**:线上 claude-opus-4-6 via Sub2api-claude 代理的 UsageEvent 无任何 vendor extras

---

## 1. 现状分析

### 1.1 代码事实

**`UsageEvent` schema**(`internal/model/events.go`):
- 基础三字段 `prompt_tokens / completion_tokens / total_tokens` 是顶层 canonical
- `TokenExtras map[string]int64 \`json:"token_extras,omitempty"\`` — 装 vendor extras
- `VendorExtras map[string]string \`json:"vendor_extras,omitempty"\`` — 装 vendor 字符串元数据

**非流式提取逻辑**(`internal/response/usage_extractor.go::apply()`):
- 解析 OpenAI-compat usage 块 → 写 rc.InputTokens / OutputTokens / TotalTokens
- 然后白名单式遍历已知字段(prompt_tokens_details.{cached_tokens,audio_tokens} / completion_tokens_details.{reasoning_tokens,audio_tokens,accepted_prediction_tokens,rejected_prediction_tokens} / 顶层 prompt_cache_hit_tokens / prompt_cache_miss_tokens / cached_tokens / Anthropic cache_creation_input_tokens / cache_read_input_tokens / cache_creation.ephemeral_5m/1h / server_tool_use.web_search_requests / container_use_input_tokens / service_tier)
- 每条都 `if > 0` 才 SetTokenExtra/SetVendorExtra

**流式提取逻辑**(`internal/upstream/sse_parsers.go`):跟非流式字段集对齐,但流式是显式 struct 字段而非 raw map

**事件组装**(`internal/observe/event_builders.go::buildTokenExtras/buildVendorExtras`):空 map / nil → 返回 nil → JSON omitempty 省略字段

### 1.2 4 个问题分层

| # | 现象 | 性质 | 谁能解 |
|---|---|---|---|
| 1 | 上游代理剥掉 Anthropic vendor extras | 代理层产品决策 | 不是 gateway,是上游代理选择 |
| 2 | `apply()` 用 `if > 0` 守门 | 正确行为 + 一个真 gap(白名单不识别新字段)| gateway 代码可补 |
| 3 | `rc.TokenExtras` 空 | 问题 1+2 的果 | – |
| 4 | omitempty 省略字段 | 正确 schema 设计 | – |

### 1.3 关键澄清:基础三字段 vs TokenExtras

`prompt_tokens / completion_tokens / total_tokens` 已经是 UsageEvent 顶层 canonical 字段,**不放进 TokenExtras**。理由:
- 每个 LLM API 通用契约 — 字段名通用,值类型通用
- 计费下游 99% 只看这三个,顶层取直接
- TokenExtras 设计目的是装 vendor-specific 字段 + 不让 gateway 解释 vendor 等价性(原样 wire key 直通)
- 把基础三字段也塞进 map = wire breaking + 无任何收益

---

## 2. 修复方案(三层 P1 / P2 / P3)

### P1 — Gateway 加 unknown-key passthrough(1-2 天,纯单仓)

**目标**:`apply()` 处理完白名单字段后,把 usage 块里**所有未识别的数字字段**以 vendor-original key 推到 TokenExtras,**所有未识别的字符串字段**推到 VendorExtras。这样新 vendor 字段(Anthropic 下个版本加 `new_cache_layer_input_tokens` 之类)不用等 gateway 升级就能捕获。

#### 设计

**位置**:`internal/response/usage_extractor.go::apply()` 函数尾部,`rc.TokenSource = "provider"` 之前。

**算法**:
```
1. 在 apply() 入口把原始 usage 块 raw bytes 也传入(签名加一个参数,或者把 raw JSON map 传入)
2. 显式处理已知字段(现状不变)
3. 末尾用一个 "已处理 key set" 过滤,剩余的 key 走通用类型识别:
   - JSON number → 解码成 int64,若 > 0 调 rc.SetTokenExtra(k, v)
   - JSON string → 若非空调 rc.SetVendorExtra(k, v)
   - JSON object / array / bool / null → 跳过(不进 map)
4. 嵌套字段处理:仅顶层 + 已知一级嵌套(如 prompt_tokens_details / completion_tokens_details)
   未知一级嵌套整体跳过(不展平,避免名字冲突)
```

**已知字段名清单**:在 apply() 顶部硬编码一个 `var knownUsageKeys = map[string]struct{}{...}`,列出所有已显式处理的 key(prompt_tokens / completion_tokens / total_tokens / prompt_cache_hit_tokens / prompt_cache_miss_tokens / cached_tokens / prompt_tokens_details / completion_tokens_details / input_tokens / output_tokens / cache_creation_input_tokens / cache_read_input_tokens / cache_creation / server_tool_use / container_use_input_tokens / service_tier)。

**类型识别策略**:
- 用 `json.RawMessage` 二次解码:先 `int64` 试,失败再 `string` 试,都失败跳过
- 不对负值 / 0 做 push(同既有约定)
- 浮点数:若能整数化(小数位 = 0)按 int64 push;否则跳过 + log warn(便于发现新 vendor 用了非整数 token count)

**实施**:
- usage_extractor.go:`apply()` 加参数 `rawUsage map[string]json.RawMessage`
- ExtractUsage / ExtractUsageFromSSELine 调用方:先解码顶层 + 把 usage 子 map 抽出来传进去
- SSE 路径(sse_parsers.go)同步加 unknown-key passthrough — 用相同 helper

**测试用例清单(at least 5,先写测试)**:
1. 假 OpenAI 响应只含基础三字段 → token_extras 空(behavior preserved)
2. 假 OpenAI 响应加一个未知字段 `mystery_field: 42`(int)→ token_extras["mystery_field"]=42
3. 假 OpenAI 响应加一个未知字段 `experiment_id: "exp-42"`(string)→ vendor_extras["experiment_id"]="exp-42"
4. 假响应未知字段值是 0 / -5 / null → token_extras 不含该 key
5. 假响应未知字段是 nested object → 不解包,token_extras 不含该 key
6. 已知字段(如 cached_tokens)即使 unknown pass 也不双 push(用 known set 过滤)
7. SSE 路径同样适用 — 一条 stream final chunk 带未知字段也能捕获

**代码 diff 草图**:
```go
// usage_extractor.go
var knownUsageKeys = map[string]struct{}{
    "prompt_tokens": {}, "completion_tokens": {}, "total_tokens": {},
    "input_tokens": {}, "output_tokens": {},
    "prompt_cache_hit_tokens": {}, "prompt_cache_miss_tokens": {},
    "cached_tokens": {},
    "prompt_tokens_details": {}, "completion_tokens_details": {},
    "cache_creation_input_tokens": {}, "cache_read_input_tokens": {},
    "cache_creation": {}, "server_tool_use": {},
    "container_use_input_tokens": {}, "service_tier": {},
}

func (u *usageData) apply(rc *model.RequestContext, raw map[string]json.RawMessage) bool {
    // ... 现有 if > 0 链不变 ...

    // 末尾追加 unknown-key passthrough
    for k, v := range raw {
        if _, known := knownUsageKeys[k]; known {
            continue
        }
        var n int64
        if err := json.Unmarshal(v, &n); err == nil {
            if n > 0 {
                rc.SetTokenExtra(k, n)
            }
            continue
        }
        var s string
        if err := json.Unmarshal(v, &s); err == nil {
            if s != "" {
                rc.SetVendorExtra(k, s)
            }
            continue
        }
        // object/array/bool/null/float — 跳过
    }
    // ...
}
```

**风险**:
- 已有 G1/G2/G3/G6 测试用例都要重跑,保证 unknown pass 不抢已知字段
- 上游意外返回 ridiculously long key name(>256 字符)会污染 TokenExtras → 加 50 字符长度上限保护
- 上游返回 numeric overflow(JSON 数字 > int64 max)→ 解码失败自然跳过,不 panic

### P2 — Catalog 标注 vendor_extras_supported(3 天跨仓)

**目标**:每个 catalog model 加 `vendor_extras_supported: bool` 字段,标明该路由是否预期能拿到 vendor extras。消费方读 catalog metadata 时一眼知道哪些 model 即使返了 prompt/completion/total 也不会有 cache_hit / reasoning 等数据。

#### 跨仓拆解

| 仓 | 改动 |
|---|---|
| **publisher 控制面** | 数据库 `model_route` 表加列 `vendor_extras_supported BOOLEAN DEFAULT true`;admin API PUT /admin/api/v1/model-routes 增加该字段;UI 加 toggle |
| **gateway** | `internal/configsync/model_catalog.go` ModelRoute struct 加字段;`internal/model/model_catalog.go` 同步;`/v1/models` 响应里 routes 字段下携带 |
| **下游消费方** | billing / 推荐分析读 catalog,根据该 flag 决定是否对该 model 期待 vendor extras 数据 |

#### 默认值策略

- 已有 model **默认 true**(乐观假设)— admin 在 UI 上看到具体 model 实际不返时手动切 false
- 未标的视为 true(向后兼容)

#### 迁移路径

- publisher schema migration 加 default true 列(没有 backfill 负担)
- gateway 收到没该字段的旧 catalog 数据 → fallback true
- consumer guide 告知:该字段缺失或 true → 期待 vendor extras;false → 明确不期待

### P3 — 消费方文档段落(0.5 天)

直接复制到 consumer guide:

> ### UsageEvent token 字段语义
>
> **基础三字段**(顶层 canonical,**永远存在**):
> - `prompt_tokens` — 输入 token 总数
> - `completion_tokens` — 输出 token 总数
> - `total_tokens` — 总计 token
>
> **token_source 取值**:
> - `provider` — 来自上游真实 usage 数据
> - `estimated` — gateway 端 chars/4 或 BodySize/4 估算(stream 中断 / 上游未返 usage)
> - `estimated_tokenizer` — gateway 端 tiktoken 估算
>
> **token_extras / vendor_extras 缺失语义**:
> 当某条 UsageEvent **没有** `token_extras` / `vendor_extras` 字段时:
> - 不是 bug
> - 含义:**上游本次响应未返回任何 vendor 扩展字段**(如 cache_hit / reasoning / audio / Anthropic ephemeral 桶等)
> - 常见原因:
>   1. 上游是 OpenAI-compat 代理,只透传基础三字段
>   2. 该 model 未启用 cache / reasoning 等高级特性
>   3. 该 model 协议本身不支持扩展字段(查 catalog `vendor_extras_supported` 字段)
> - 消费方处理:**只依赖基础三字段 + token_source 计费**,extras 字段缺失不当异常

---

## 3. 验收标准

### P1

- 新加 7 条单测全过
- 现有 usage_extractor / sse_parsers 测试全过(无 regression)
- 生产灰度:在 staging 跑 1 天,观察 `token_extras` 字段出现率提升(预期对 Anthropic native 入站路径有显著提升)

### P2

- 控制面 migration 跑通,旧数据默认 true 兼容
- gateway 加载 catalog 时识别新字段
- `/v1/models` 响应含 `vendor_extras_supported`
- admindebug UI 可视编辑该字段

### P3

- 消费方 guide 更新发布
- 平台支持工单出现"为什么没有 cache_hit_tokens"类问题时,直接指向该段

---

## 4. 风险登记

| 风险 | 缓解 | 接受 |
|---|---|---|
| P1 unknown-key passthrough 把上游临时调试字段(internal_debug_id 等)也带进 token_extras | 加 50 字符 key 长度上限 + warn-log 提示新字段出现 | OK |
| P1 上游一次返回大量未识别字段(攻击/异常)→ TokenExtras 体积膨胀 | 单 UsageEvent token_extras 最多 32 个 key,超过截断 + counter | OK |
| P1 上游字段名跟已有 token_extras key 冲突(如新增 cached_tokens 二次源)| known set 优先,unknown 不抢 | OK |
| P2 admin 没及时维护 vendor_extras_supported,消费方误期待 | 默认乐观 true,有问题时 admin 手动切 | OK |
| P3 文档没被消费方真的读 | 工单中反复引用,推动加进入职文档 | OK |

---

## 5. 跟现有 [memory 原则] 对账

| 原则 | 本方案 |
|---|---|
| [event 只放事实不放派生字段] | unknown-key passthrough 是原样直通,不计算/不归一 |
| [gateway 不造业务子系统] | 不引入 tenant / RBAC / 审计面 |
| [TDD 流程严格先后] | P1 实施先列 7 条测试 → 写测试 → 实现 |
| [字段正交需经验验证] | knownUsageKeys 显式列举,新字段加入需明确移动到白名单 |
| [测出 bug 必须汇报] | unknown-key passthrough 命中时 debug log,提示新 vendor 字段 |
| [设计阶段不加 scope] | P1/P2/P3 边界清晰,不扩展 |
| [聚合表 YAGNI] | P2 catalog flag 是事实数据,不引入聚合 |
| [写 Redis 必须带 TTL] | 不涉及新 Redis 写入 |
| [日志禁止打 API key] | unknown-key 解码失败 warn-log 只含 key 名,不含 value |

---

## 6. 明确不做的事

- 不把基础三字段也塞进 token_extras(wire breaking,无收益)
- 不改 `if > 0` 守门为 `if >= 0`(零值无意义,污染事件)
- 不改 omitempty 为强制 emit 空 map(每事件浪费几十字节)
- gateway 端不给 vendor extras 做归一化(违反原样直通原则)
- gateway 不给已识别的"已知应缺失"上游主动报错(降级了用户体验)
- 不引入 per-tenant 的 vendor extras 强制策略
- 不触发上游代理供应商合规追溯

---

## 7. 实施顺序

1. **P1 先做**(纯 gateway 单仓 1-2 天)— 立即给所有 vendor 新字段提供 forward-compat
2. **P3 紧跟**(0.5 天)— 文档跟着 P1 一起发布,消费方读到的就是新行为
3. **P2 排期跨仓 sprint**(3 天)— 不阻塞 P1/P3,独立做

---

## 8. 一句话

**问题不在 gateway,在上游代理 + 我们 schema 没说清"缺失等于上游没返"**。P1 补 forward-compat unknown-key 通道(纯 gateway 1-2 天即可),P2 加 catalog 标注让消费方预知(跨仓 3 天),P3 文档把语义说清(0.5 天)。不动现有 if > 0 / omitempty 设计 — 它们是对的。
