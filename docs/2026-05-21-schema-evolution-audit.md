# 网关数据演化(schema evolution)准备度审计

> **状态**:审计报告,Ready for review
> **范围**:gateway data plane — 对外发布 event / 配置数据(Redis) / 用户 Key 与厂商 Key
> **日期**:2026-05-21
> **方法**:对照当前代码(`internal/model` / `internal/configsync` / `internal/observe`)逐字段核对版本号、UnmarshalJSON shim、删除路径、严格模式、Key 流转纪律
> **目的**:回答"未来 schema 改动会不会静默破坏下游" — 不是要立刻全改,是把缺口列出来让以后改的人知道在哪扎口子

---

## 1. 背景

近期已经发生的几次 breaking-edge 改动:

- **BUG-16(2026-05-21)**:UsageEvent 把 6 个 canonical 顶层字段(`cache_hit_tokens` / `cache_write_tokens` / `cache_miss_tokens` / `reasoning_tokens` / `audio_input_tokens` / `audio_output_tokens`)删掉,折进 `TokenExtras map[string]int64`。下游 hardcode 读这些字段的消费方会**静默**读不到。
- **PR-22AN.1(2026-05-20)**:`ProviderInfo.api_type string` 改成 `ApiTypes []string`,跨仓需要 publisher / gateway lockstep。靠 `UnmarshalJSON` shim 兜住升级窗口。
- **T48(2026-05-16)**:`PlatformConfig.ModelLimits` / `ExposeActualModelHeader` 删除,publisher 先停写、gateway 删字段、靠 Go json 默认忽略未知字段。
- **T52(2026-05-15)**:KeyMeta 删 `key_hash` / `key_type` / `parent_key_id` / `policy_ids` / `allowance_bindings` 五个字段,同上路径。

这几次都侥幸 ok(下游没踩到),但**机制是"靠惯性",不是"靠设计"**。本文审计现状,把"哪些升级路径已铺好、哪些还在裸奔"列清楚。

---

## 2. 现状逐类盘点

### 2.1 对外发布 event

| Event | 文件 / 行 | Version 字段 | reader 是否消费 | 评级 |
|---|---|---|---|---|
| `RequestEvent` | `model/request_events.go:11` | ✅ `Version = "v1"` 顶层字段 | ❌ 只写不读,纯标签 | 🟡 半残 |
| `OpsEvent` | `model/request_events.go:248` | ✅ `Version` | ❌ 同上 | 🟡 半残 |
| `UsageEvent` | `model/events.go:66` | ❌ 无 | — | 🔴 裸奔 |
| `ErrorEvent` | `model/events.go:277` | ❌ 无 | — | 🔴 裸奔 |
| `ProcessEvent` | `model/events.go:20` | ❌ 无 | — | 🔴 裸奔 |

**核心问题**:最常被消费的三个 event 没有任何版本字段。所有升级靠"加字段 omitempty + Go json 默认忽略未知字段"两条惯性。BUG-16 那次 canonical 字段下沉到 map 就是个反向证据 — **没版本字段时消费方区分不出"我读的是 pre-BUG16 还是 post-BUG16"**。

**字段重复成本**:`ErrorEvent` 在 `events.go:309-327` 明确注释"与 UsageEvent 对齐",把 UpstreamURL / Provider / LatencyMs / RetryAfterMs / FallbackCount / RerouteCount / PlansExhausted / MatrixSkippedCount / CBSkippedCount 等 12 个字段又写一遍。任何升级双写;漏一边消费方 join 后字段就一半数据。

**开放扩展容器**:6 个 map 容器分散在各 event:
- `Attributes map[string]any` — top-level 任意键
- `Labels map[string]string` — 业务维度(rc.ScopeAttrs mirror)
- `Metadata map[string]string` — 用户传入 KV
- `Tags []string` — 用户传入标签
- `TokenExtras map[string]int64` — vendor-specific token 计数
- `VendorExtras map[string]string` — vendor metadata

比版本号更激进:不定字段全塞 map。但 map key **wire 层无强制**,canonical ↔ map 之间的边界自己也在迁移(BUG-16 是反向迁移),没有信号告诉消费方"这字段从顶层去 map 里找"。

### 2.2 配置数据(Redis-loaded)

| 类型 | 文件 / 行 | 演化机制 | 评级 |
|---|---|---|---|
| `ProviderInfo` | `configsync/types.go:94 / :170` | ✅ UnmarshalJSON shim(legacy `api_type` 单值 promote 成 `ApiTypes=[api_type]`)+ `Revision` 字段 + `AuthType` 删除走 json default ignore | 🟢 范式标杆 |
| `KeyMeta` | `model/keymeta.go:39 / :73` | ✅ UnmarshalJSON 接受 legacy `effective_policies` 与 new `policies` 双写 + `SchemaVersion int` 字段 | 🟢 良好 |
| `EffectivePolicy` | `model/policy.go:40 / :84` | ✅ 硬阈值 `Validate()` 拒收非 `PolicySchemaVersion=2` | 🟢 全仓唯一严格 |
| `RouteConfig` | `configsync/types.go:31` | `Revision` 字段存在**仅观测用**,不做 stale-skip;字段删除靠 Go json 默认忽略 | 🟡 通过侥幸 |
| `ModelCatalogEntry` | `configsync/types.go:11` | 同上 | 🟡 通过侥幸 |
| `PlatformConfig` | `configsync/types.go:315` | 同上 | 🟡 通过侥幸 |
| `KeyPoolMeta` | `configsync/types.go:280` | 有 `Revision`,字段删除靠默默 ignore | 🟡 通过侥幸 |
| `KeyPoolEntry` | `configsync/types.go:288` | **漏 `Revision` 字段**(对比 KeyPoolMeta 有),其他同 | 🟠 不齐 |
| `SecurityPolicy` | `configsync/types.go:545` | 仅 `UpdatedAt` 时间戳,无 schema version,无 shim | 🟡 通过侥幸 |
| `PolicySchemaVersion` 全局 | `model/policy.go:8` | 硬常量 = 2,bump 需全仓库代码改动 | 🟡 缺中间过渡形态 |

**系统性观察**:全仓 grep `DisallowUnknownFields` / `UnknownFields` 零命中 —
**没有任何地方启用 json 严格解码**。意味着:

- Publisher 误写 json key(拼写)→ gateway 静默读不到,无 alarm
- 字段类型变更(string → int)→ 该 record 反序列化失败,**单条失败不全局告警**
- **改语义保留同名字段** = 灾难场景,无任何保护

PR-22AN.1 那个 UnmarshalJSON shim + 一次性 ratchet 不回写旧字段的范式很好,**但只在一处真实现**;其他字段删除都靠跨仓发布顺序而非代码自保护。

### 2.3 用户 Key / 厂商 Key

| 维度 | 现状 | 文件 | 评级 |
|---|---|---|---|
| Raw key 不上 wire | `Plaintext string \`json:"-"\`` | `configsync/types.go:291` | 🟢 |
| Key 类型 typed wrapper | ❌ memory `[feedback_user_key_lifecycle]` 要求 KeyHash / KeyID typed,实际全是 `string`,编译期防不住把 Plaintext 当 KeyID 用 | 全仓 | 🔴 |
| Key hash 算法升级 phase | ❌ `computeSHA256` 写死,没有 algorithm version 字段,SHA-256 → SHA-3 / BLAKE3 无平滑路径 | `configsync/keymeta_builder.go:74` | 🔴 |
| KMS rotation phase | ❌ `KeyPoolEntry.Ciphertext` **不带 KMS key version hint**。rotation 期间 publisher 必须一次性重灌全量;期间 gateway 拿到旧密文 / 旧 CMK 已 disable → 大批解密失败,无 fallback | `configsync/types.go:292` | 🔴 |
| KMS 重试 | ✅ `kms_retry.go` 已有 | `configsync/kms_retry.go` | 🟢 |
| Key 状态机 | `Status: active / suspended / revoked / cooling` string 枚举,新状态无 version,加值时旧消费方走 default | `model/keymeta.go:120-124` | 🟡 |

---

## 3. 系统性风险(按严重度)

### R1 — Event 版本号空白 + canonical/map 迁移无信号(🔴 高)

UsageEvent / ErrorEvent / ProcessEvent 没 Version,canonical 字段又在跟 map 容器之间来回迁移(BUG-16)。下次类似的 breaking 改动**一定会有消费方踩坑**且无法识别。

### R2 — Event 字段双写双维护(🟠 中)

ErrorEvent ↔ UsageEvent 12 个字段重复。注释明示"对齐",意味着每次升级都要双写,漏一边就 join 缺字段。修一次相当于改两次。

### R3 — 配置层无严格模式(🟠 中)

没有 DisallowUnknownFields,publisher 误写 key 不报错。改语义保留同名字段无防护。当前安全靠"publisher 没出过错"。

### R4 — KMS rotation 无 phase 设计(🔴 高)

`Ciphertext` 不带 KMS key version。CMK rotation 期间网关解密失败大概率。**生产真做 rotation 时这个会爆**。

### R5 — Key 类型缺 typed wrapper(🟠 中)

memory 写了纪律,代码里没强制。Plaintext / KeyID / KeyHash 都是 string,任何一个手滑把 Plaintext 写进 log/event,编译器看不出。

### R6 — UnmarshalJSON shim 范式只在两处实现(🟡 低-中)

ProviderInfo / KeyMeta 各一处。其他 7+ 配置结构靠"publisher 先停写、gateway 删字段、json 默默 ignore"的发布顺序。下次拍错顺序就破。

### R7 — Revision 字段半残(🟡 低)

ModelCatalogEntry / RouteConfig / ProviderInfo / KeyPoolMeta / PlatformConfig 都有 Revision 字段,**当前都只用于 admindebug 展示**,不做 stale-skip。KeyPoolEntry 还漏没加。要么真用要么删,留着像设计完成的样子最有误导性。

### R8 — KeyHash 算法 / Key Status 枚举无版本(🟡 低)

需要时无平滑升级路径。当前不紧急但未来要 SHA-3 / 加 Status 时会卡。

---

## 4. 行动清单

按"是否阻塞未来某次升级"排:

### P0 — 不补未来一定踩坑

| ID | 任务 | 改动量 | 文件 |
|---|---|---|---|
| P0-1 | UsageEvent / ErrorEvent / ProcessEvent 加 `Version string` 顶层字段,builder 赋值 const(eventVersion = "v1");消费方暂不读,但从今天起 wire 上有 | ~30 行 | `model/events.go` + `observe/event_builders.go` |
| P0-2 | `KeyPoolEntry` 加 `KMSKeyVersion string` / `Algorithm string` 字段,configsync KMS 解密读 KeyVersion 路由到对应 KMS client;rotation 期间支持 dual-decrypt(按版本路由,失败回落到老版本最多 1 次)| ~80 行 | `configsync/types.go` + `infra/kms_*.go` |
| P0-3 | publisher writer schema test 加 `DisallowUnknownFields` 模式跑一遍,publisher 测试发现 key 拼错立刻 fail。production 解码保持宽容,不动 hot path | ~20 行测试 | `configsync/publisher_schema_test.go` |

### P1 — 当前能拖,但维护成本一直在涨

| ID | 任务 | 改动量 | 文件 |
|---|---|---|---|
| P1-1 | 抽 `RoutingDecisionFacts` / `UpstreamAttemptFacts` 子 struct,UsageEvent / ErrorEvent 都嵌入,消除 12 字段双写 | ~100 行 + 测试调整 | `model/events.go` 拆分,event_builders 同步 |
| P1-2 | 写 `docs/event-schema-evolution.md` 规约:canonical → map 迁移必须保留 1 个 minor version 的 dual-write 期 + version+1。本仓最近 BUG-16 应回填补 dual-write | ~1 文档 + BUG-16 补 dual-write 代码 ~30 行 | `docs/` + `response/usage_extractor.go` |
| P1-3 | 引入 typed wrappers `type KeyID string` / `type KeyHash string` / `type KeyPlaintext string`,emit 函数签名只接受 KeyID/KeyHash,编译期堵 Plaintext 漏写 | ~150 行 + 全仓 refactor | `model/keys.go` 新建,改 emit 函数签名 |
| P1-4 | `Revision` 字段真正用上:configsync 加载时按 (key, revision) 做 LRU 缓存 stale-skip;`KeyPoolEntry` 补 `Revision` 字段对齐 | ~50 行 | `configsync/catalog_loader.go` |

### P2 — 收尾 / nice-to-have

| ID | 任务 | 改动量 |
|---|---|---|
| P2-1 | Key Status 改 typed enum + `Valid()` 校验,publisher 写不识别值时硬失败而非 silently default | ~20 行 |
| P2-2 | `computeSHA256` 改 `computeKeyHash(algorithm, raw)`,KeyMeta 加 `HashAlgorithm string`,默认 sha256;读时按字段路由 | ~30 行 |
| P2-3 | `SecurityPolicy` 加 `SchemaVersion` + `Revision` 字段对齐其他配置 | ~5 行 |
| P2-4 | `PolicySchemaVersion = 2` 硬阈值松一档:接受 [2,3] 期间,验证函数走 v2 解释;publisher bump 到 3 时不直接拒,留过渡窗 | ~15 行 |

---

## 5. 版本号规约草案(配合 P0-1 + P1-2 用)

设计 P0-1 时同步落一份规约,避免 "Version 字段加了但没人知道怎么 bump":

```
Event Version 字段语义:
  vMAJOR.MINOR   (字符串,例如 "v1" / "v1.2" / "v2")

  MINOR bump = 加字段(omitempty)+ 加 map key + canonical 字段下沉 map(必带 dual-write 1 个 MINOR)
  MAJOR bump = 删字段(canonical 真删不再 dual-write)+ 字段类型变更 + 字段语义变更

升级规约:
  - canonical → map 迁移必经 dual-write phase:连续 1 个 MINOR 期间字段同时出现在 canonical 顶层 + map 里,
    第 MINOR+2 删 canonical;期间消费方收到的就是两份相同数据,自由选择读哪份
  - canonical 字段类型变更不允许;要变只能新加同名加后缀的新字段(如 latency_ms_v2)+ MAJOR bump
  - 字段语义变更不允许;要变就 MAJOR + 加版本说明
  - publisher 发的 Version 永远是当前代码版本;reader 按 Version 路由解码器(允许 reader 多版本共存)

Config Schema 同样规约:
  - 配置类(KeyMeta / EffectivePolicy / PlatformConfig 等)的 SchemaVersion int
  - 验证函数硬阈值接受 [CURRENT-1, CURRENT] 两版,bump 时先发 CURRENT+1 (accept N, N+1),再发只 accept N+1
```

---

## 6. 显式不做(避免 scope creep)

- ❌ Event schema registry(中心化注册表):YAGNI,memory `[feedback_aggregation_yagni]`
- ❌ ProtoBuf / Avro 等 schema-first 工具切换:gateway 仓现有 json + Go struct 已经 ok,切换成本远大于收益
- ❌ 自动 schema migration 工具(reader 自动从 v1 升 v2):consumer 端自己负责,gateway 只保证"按版本号路由解码器"
- ❌ Backwards-incompat 字段保留期超过 1 个 MINOR:版本号是给升级用的,不是给"永远保留"用的
- ❌ 复活 OBSOLETE content-audit / 业务子系统:memory `[feedback_gateway_no_business_subsystem]`

---

## 7. 给 reviewer 的快速 checklist

实施 P0/P1 时,每个 PR 跑一遍:

- [ ] event 加字段:是否带 `omitempty`,是否更新 builder
- [ ] event 删 / 改字段:是否 MAJOR bump 了 Version,是否经过 dual-write phase
- [ ] 配置加字段:是否同步在 publisher 仓加(grep 出 publisher repo 的对应字段)
- [ ] 配置删字段:gateway 端只删 struct 字段是不够的,publisher 也得停写;两个 PR 必须 lockstep 时间窗口 ≥ 1 个 release
- [ ] Key 流转:新代码涉及 Plaintext / KeyID / KeyHash,函数签名是否用 typed wrapper
- [ ] 严格模式:publisher schema test 是否新字段也覆盖 DisallowUnknownFields

---

## 8. 跟现有 memory 原则对账

| memory 原则 | 本审计是否符合 / 强化 |
|---|---|
| [事件只放事实不放派生字段] | ✅ 强化 — Version 字段是事实(当前 wire 版本号),不是派生 |
| [字段正交需经验验证] | ✅ 强化 — 字段重复(R2)正是经验上的不正交,本审计直接列出来 |
| [用户 Key 流转纪律] | ✅ 强化 — P1-3 把 memory 里的规则落到编译期 |
| [设计阶段不加 scope] | ✅ §6 显式不做清单 |
| [聚合表 YAGNI] | ✅ 不提中心化 schema registry |
| [gateway 不造业务子系统] | ✅ 不引入业务/合规/治理面 |
| [独立任务用 subagent] | — 实施时 P0-1/P0-2/P0-3 是三个独立任务,可并行派 agent |

---

## 9. 一句话

**event 没 version、KMS 没 rotation hint、Key 类型没 typed wrapper** — 这三个是会真踩坑的。其他都是维护成本问题,可以慢慢推。
