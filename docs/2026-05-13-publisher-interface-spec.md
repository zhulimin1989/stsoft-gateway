# Publisher 接口规范 v2

**日期**：2026-05-13
**状态**：spec v2.0（替代 v1）
**适用范围**：`tokenplatform-control-server/internal/publisher`

---

## 一、定位

Publisher 是**网关数据面的唯一数据源**。control-server 内部任何模块要把状态变更推到 Redis 让网关看见，**只能**通过 publisher。

两点重要性质：

1. **与网关强一致**：publisher 的输入类型 = 网关读出的数据形态。publisher 拥有 `dataplane.*` 类型定义；网关侧 `internal/model` 与之保持镜像。任何字段变化都是同步动作。
2. **按网关数据的独立变化轴对外**：每个对外方法对应**一组"在业务上一起变更、在生命周期上一起失效"** 的数据。不组合多个独立维度，也不强行拆开本应原子写的多个 key。

Publisher 内部实现使用 Redis SET/HSET/SADD 原语 + outbox 持久化 + 重试投递；这些是**实现细节**，不对外暴露。

---

## 二、原子数据单元（从网关视角）

### 2.1 定义

**原子数据单元** = 网关在任一阶段读取时**作为整体使用**、且业务上**可独立修改**的最小数据。

**判定准则**：
1. **业务独立**：单元 A 的修改不应该强制要求修改单元 B（否则它们是一个单元的两部分）
2. **网关消费独立**：网关在某一处读取 A 时不需要同时拿到 B（否则它们是同一逻辑组合）
3. **变更频率独立**：A 和 B 的变更触发链路完全不同（否则可考虑合并）

### 2.2 10 个原子单元

| # | 原子单元 | Redis 类型 | Redis 形态 | 网关读取位置 |
|---|---|---|---|---|
| 1 | **KeyMeta** | Hash | `gw:keymeta` field=key_hash, value=KeyMeta JSON | KeyValidator + StatusChecker + ModelPermission + IPWhitelist + RPM/TPM/CC（auth chain 各步骤合用整体）|
| 2 | **KeyBalance** | Hash ×2 | 主表 `gw:key_balance` field=key_id, value=`"1"`/`"0"`；副表 `gw:key_balance_reason` field=key_id, value=拒因字符串 | BalanceGate（单 if 检查）|
| 3 | **RevokedKeys** | Set | `gw:revoked_keys` member=key_hash | KeyValidator 撤销反查（SISMEMBER）|
| 4 | **BlockedIPs** | Set | `gw:ip_blocklist` member=ip | IPBlocklistChecker（SISMEMBER）|
| 5 | **ModelCatalog**（per model）| Hash | `gw:model_catalog` field=model_id, value=ModelCatalogEntry JSON | Planner.normalize 模型名 |
| 6 | **ModelRoute**（per model）| Hash | `gw:routes` field=model_id, value=RouteConfig JSON | Planner.plan 路由 |
| 7 | **KeyPool**（per provider）| Hash | `gw:keypool` field=`provider_id`, value=KeyPoolConfig JSON | Planner 选 upstream key（先按 AllowedModels 过滤再 Priority/Weight）|
| 8 | **Provider**（per provider）| Hash | `gw:providers` field=provider_id, value=ProviderInfo JSON | adapter 装配 |
| 9 | **PlatformConfig** | String | `gw:platform:config` value=PlatformConfig JSON（整体替换）| 超时 / disclosure / 默认策略 |
| 10 | **ProviderOverride**（per scope）| Hash | `gw:routing:overrides` field=`provider_code\|base_url\|upstream_model`, value=OverrideEntry JSON | OverrideCache |

**Redis 类型分布统计**：Hash×8（主结构）+ Set×2（成员集合）+ String×1（单例 JSON）；本规范 V2 **不使用** List / Stream / ZSet / Sorted Set / HyperLogLog / Bitmap。

#### 2.2.0a 三类数据视角

按 **数据域 / 网关读取阶段 / 变更触发源** 三轴对 10 个单元分类：

##### A 类：用户准入数据（4 个）

| # | 单元 | 角色 |
|---|---|---|
| 1 | KeyMeta | 单用户 key 的完整准入档案 |
| 2 | KeyBalance | 单用户 key 的余额开关 |
| 3 | RevokedKeys | 被撤销的 key 集合 |
| 4 | BlockedIPs | 被封禁的来源 IP 集合 |

- **网关读取阶段**：auth chain 前 4 步（KeyValidator / StatusChecker / BalanceGate / IPBlocklistChecker / ModelPermissionChecker）必读
- **量级**：随平台用户 / 调用量增长，几十万 ~ 百万级条目；写频率高（KeyBalance 每笔扣减 / 充值都翻）
- **变更触发源**：portal-server（用户操作：创建 key / 充值 / 设置白名单）+ billing 服务（扣到 0 翻 flag）+ ops 紧急路径（封禁 IP）
- **特征**：粒度 = 一个用户 key（KeyMeta / KeyBalance）或一条 admission 黑名单 entry（Revoked / Blocked）；网关侧不做业务推理，纯查表

##### B 类：路由 / 上游凭证（4 个）

| # | 单元 | 角色 |
|---|---|---|
| 5 | ModelCatalog | 平台对外的逻辑模型清单 + 能力声明 |
| 6 | ModelRoute | 逻辑模型 → 候选 upstream（provider + 模型）映射 |
| 7 | KeyPool | 每个 provider 的上游 API key 池 |
| 8 | Provider | provider 接入信息（BaseURL / ApiType / AuthType）|

- **网关读取阶段**：路由阶段（Planner.normalize → plan → select → adapter 装配）必读
- **量级**：粒度 = 模型 / provider，量级千以下；写频率低（除非密钥轮换 / 新增 provider）
- **变更触发源**：ops-server（供应链运维：新增 provider / 上下线模型 / 调路由 / 轮换上游 key）
- **特征**：粒度 = 一个平台资源（一个模型 / 一个 provider / 一个 keypool）；4 个单元有强语义关联但**独立变更**（新增模型只动 ModelCatalog；调流量只动 ModelRoute；轮 key 只动 KeyPool）

##### C 类：平台级 / 运行时调控（2 个）

| # | 单元 | 角色 |
|---|---|---|
| 9 | PlatformConfig | 全平台默认参数（超时 / disclosure / 默认策略）|
| 10 | ProviderOverride | 运行时对特定 scope 的 override（紧急熔断 / pin / 权重调）|

- **网关读取阶段**：PlatformConfig 启动加载 + 全局背景；ProviderOverride 由 OverrideCache 在路由后置阶段读
- **量级**：PlatformConfig 单例；ProviderOverride 几十条
- **变更触发源**：ops-server（SRE 手动调）+ control-plane 自动化（budget monitor 自动熔断 = 自动新建 ProviderOverride）
- **特征**：变更敏感（一次 PlatformConfig 改影响整个平台；一次 override 写直接改变路由结果），但量极小

##### 三类对照总览

| 维度 | A 用户准入 | B 路由 / 凭证 | C 平台 / 运行时 |
|---|---|---|---|
| **数量级** | 百万级 | 千以下 | 个位 / 几十 |
| **写频率** | 极高（KeyBalance 每笔结算）| 低（业务节奏，天 ~ 周）| 中（C 极低 + 紧急路径偶发）|
| **典型触发** | portal-server / billing | ops-server / compiler | ops-server / budget monitor |
| **网关读取阶段** | auth chain | routing | global config / 路由后置 |
| **Redis 类型** | Hash×2 + Set×2 | Hash×4 | String×1 + Hash×1 |
| **粒度** | per-key / per-ip | per-model / per-provider | platform / per-scope override |
| **失效后果** | 单用户拒服务（小炸）| 模型路由全停（中炸）| 平台默认丢失 / 熔断失效（大炸）|

##### 这个分类的工程价值

- **写权限分桶**：A 类的写权限应该开给 portal-server + billing 服务；B 类应该只给 ops-server；C 类只给 ops-server 的 SRE 角色。publisher 不做 RBAC，但调用方层面可以按此约束
- **Bulk 接口设计**：A 类高频小条目（KeyBalance 已 bulk；KeyMeta 冷启动也 bulk）；B 类冷启动 bulk + 常态单条；C 类单条足够
- **监控告警**：A 类的 dead_letter 影响单用户（P3）；B 类 dead_letter 影响整模型（P1）；C 类 dead_letter 影响平台（P0）
- **缓存策略**：A 类网关侧 LRU per-key；B 类全表预热；C 类启动一次性加载
- **观测维度**：metrics 标签按 `category={user|routing|platform}` 切，看大盘一目了然

**为什么这个选型**：
- **Hash 占多数**：网关读取语义是"按 ID 查一条配置"，HGET 单 field 是 O(1) + 网络一次往返；同时 HGETALL 支持批量预热
- **Set 用于 admission 反查**：RevokedKeys / BlockedIPs 的查询是"该 member 在不在集合里"，SISMEMBER 是 O(1)
- **String 仅 PlatformConfig**：因为是全平台单例，整体写整体读最简单；无需 field 维度
- **不用 List / Stream**：网关数据面**不消费 stream**（gatewayevents 用 Stream 是另一条路，由 worker 消费，不是 publisher 单元 1-10 的职责）
- **不用 ZSet**：当前没有"按 score 排序取 Top N"的网关读取需求

**不在网关数据域的**（删除而不进 publisher）：
- ~~Tenant 投影~~：仅服务于 `TenantBucketChecker` 这一处。按"干净网关"原则，租户级公平桶不在网关职责范围。网关侧需要删除 `internal/auth/tenant_bucket_checker.go` + `internal/engine/tenant_bucket.go` + `internal/runtime/tenant_store.go`；publisher 不暴露 PublishTenant/DeleteTenant；contract 中 `gw:tenants` 整段移除。详 §二十三。

---

#### 2.2.0 用户 API Key 流转纪律（贯穿全部单元的硬约束）

用户 API Key（明文形如 `tk-xxx`）在整个平台中**只有两个时刻**允许以明文存在：

1. **创建时刻**：portal-server 生成并通过响应一次性返回给用户；同时计算 `key_hash = HMAC-SHA256(raw_key, secret)` 入 DB，明文**不入库**
2. **每次请求的 Ingress 头部**：网关从 `Authorization: Bearer tk-xxx` 解出 raw key

除此之外的所有路径——DB、Redis、内存缓存的 key（不是 value）、UsageEvent、ErrorEvent、日志、审计、metrics、追踪 span attribute、跨进程 RPC——**都不允许**出现 raw key 或 raw key 的可逆形式。

**网关侧的具体执行流**：

```
T0  ingress 解出 raw_key (string)                          ← 仅栈帧上短暂存在
T1  key_hash := HMAC-SHA256(raw_key, GATEWAY_HMAC_SECRET)  ← 一次性，结果即 gw:keymeta 的 hash field
T2  meta := lookup(gw:keymeta, key_hash)                   ← 命中即拿到完整 KeyMeta
T3  raw_key = ""（清零）                                    ← T3 之后栈上 / RequestContext 上不允许再有 raw_key
T4  后续 auth chain / rate limit / billing / observability  ← 一律只用 meta.KeyID（内部 UUID）
T5  事件 / 日志 / 审计                                       ← 用 meta.KeyID + meta.KeyHash（最多）
```

**约束矩阵**：

| 位置 | 允许出现 | 严禁出现 |
|---|---|---|
| `gw:keymeta` Hash field | `key_hash`（sha256/HMAC） | raw_key |
| `gw:keymeta` Hash value | `KeyID` / `KeyHash` / 业务字段 | raw_key |
| `gw:key_balance` Hash field | `KeyID`（内部 UUID）| raw_key / key_hash |
| `gw:key_balance_reason` field | `KeyID` | 同上 |
| `gw:revoked_keys` Set member | `key_hash`（撤销集合用 hash 反查）| raw_key |
| Runtime 限流 Key (`gw:rate:...`) | `KeyID` 作为 scope_id | raw_key / key_hash |
| `UsageEvent` / `ErrorEvent` | `key_id` 字段 | 严禁 `api_key` / `raw_key` / `key_hash` 字段 |
| HTTP 访问日志 | `key_id` | 严禁 Authorization header 原值 |
| 上游请求（发给 OpenAI / Anthropic）的 Header | 上游厂商的 API key（KMS 解密所得）| 严禁 用户的 `tk-xxx` |
| Audit log / DB outbox | `KeyID` 或 `key_hash` | 严禁 raw_key |

**KeyMeta 内嵌 `KeyHash` 字段的用意**：方便审计 trace 跨 DB 与 Redis 对账（同一条 key 在两边都用 `key_hash` 索引），不是给热路径用。热路径只用 `KeyID`。

**为什么 `KeyID` 而不是 `key_hash` 作下游标识**：
- `key_hash` 的安全语义是 "raw key 的指纹"；任何含 key_hash 的载荷如果泄漏，攻击者拿到 hash 可以做撞库 / rainbow table 攻击（即使 HMAC 有 secret，泄漏 hash 也会暴露 key 的存在性）
- `KeyID` 是平台内部 UUID，没有从 raw key 反推的可能性——对外发出（事件 / 日志）泄漏面更小
- `KeyID` 是稳定的；如果未来 `GATEWAY_HMAC_SECRET` 轮换，`key_hash` 会变但 `KeyID` 不变

**对 publisher 的约束**：

- publisher 接受 `*dataplane.KeyMeta`，其中 `KeyHash`（用作 `gw:keymeta` 的 field）+ `KeyID`（用作 `gw:key_balance` 的 field）都是已计算好的；publisher **不计算** `HMAC(raw_key)`，**不接收** raw key
- 所有跨单元的"翻 balance" / "加 revoked" 入参都是 `KeyID` 或 `KeyHash`，不是 raw key
- outbox payload 落库的 KeyMeta JSON 中含 `key_hash`，不含 raw key——已符合纪律

**验收**（除常规 grep 外）：

```bash
# 全仓库严禁出现 raw key 相关的字段命名
grep -rEn "raw_key|raw_api_key|RawKey|RawAPIKey|plaintext_api_key" \
    internal/ cmd/ pkg/ --include="*.go" \
    | grep -v "_test.go\|// "

# 严禁事件 / 日志载荷里出现 api_key 字段
grep -rEn '"api_key"|raw_api_key|"apikey"' \
    internal/observe internal/auth internal/dispatch \
    --include="*.go" \
    | grep -v _test.go
```

期望：两条都 0 命中。

---

#### 2.2.0.1 Publisher API 中 key 标识符的类型与参数形态

按 §2.2.0 的流转纪律，publisher 任何 key 相关方法**只接受两种 key 标识符**（外加业务对象 `*KeyMeta` 本身），且都用 typed wrapper 而非裸 `string`，让编译期就挡住"误把 KeyID 当 KeyHash 传"/"误把 raw_key 字符串传进去"等错误。

##### 类型定义（在 §四 辅助类型里展开）

```go
// KeyHash 是 HMAC-SHA256(raw_key, GATEWAY_HMAC_SECRET) 的小写 hex 编码（恒 64 字符）。
// 用途：
//   - gw:keymeta Hash 的 field name（单元 1）
//   - gw:revoked_keys Set 的 member（单元 3）
// 安全：是 raw_key 的"指纹"；泄漏的攻击面比 KeyID 大；除单元 1/3 的 publisher API 外不外传
type KeyHash string

// KeyID 是 key 的内部 UUID v4（DB 主键）。
// 用途：
//   - gw:key_balance / gw:key_balance_reason Hash 的 field name（单元 2）
//   - EffectivePolicy 在 scope="key" 时 ScopeID 的取值（决定 RPM/TPM/CC runtime key）
//   - UsageEvent / ErrorEvent 等所有事件的 key_id 字段
//   - 日志 / 审计的稳定标识
// 安全：与 raw_key 无可逆关系；可以放心进事件 / 日志
type KeyID string

// raw_key 不存在于 publisher 任何方法签名 / 数据类型 / 返回值
```

##### 各方法的参数形态

| 单元 | 方法 | 标识符参数 | 业务对象 |
|---|---|---|---|
| 1 KeyMeta | `PublishKey` / `PublishKeyBulk` | — | `*KeyMeta`（内含 `KeyHash` + `KeyID`，由调用方填好）|
| 1 KeyMeta | `DeleteKey` / `DeleteKeyBulk` | `KeyHash` / `[]KeyHash` | — |
| 2 KeyBalance | `SetKeyBalance` | `KeyID` | `hasBalance bool` + `reason string` |
| 2 KeyBalance | `SetKeyBalanceBulk` | `[]KeyBalanceItem`（内含 `KeyID`）| `reason string` |
| 2 KeyBalance | `DeleteKeyBalance` | `KeyID` | — |
| 3 RevokedKeys | `AddRevokedKey` / `RemoveRevokedKey` | `KeyHash` | — |
| 3 RevokedKeys | `AddRevokedKeysBulk` / `RemoveRevokedKeysBulk` / `PublishRevokedKeys` | `[]KeyHash` | — |

**为什么 KeyMeta ops 用 KeyHash 而不是 KeyID**：因为 `gw:keymeta` Hash 的 field 必须是 KeyHash（网关只持有用户传上来的 raw_key 算出的 KeyHash 去查表，它没有 KeyID）。换言之 **KeyHash 是网关侧定位 KeyMeta 的唯一钥匙**。

**为什么 KeyBalance ops 用 KeyID 而不是 KeyHash**：
- BalanceGate 在 auth chain 中位于 KeyValidator **之后**，那时已经拿到 KeyMeta，手上就是 `meta.KeyID`
- KeyID 在事件 / 日志中频繁出现；用同一 ID 串起 admission 与 balance 决策、便于事故 trace
- 如果 `GATEWAY_HMAC_SECRET` 轮换，KeyHash 会改变但 KeyID 不变；用 KeyID 索引 balance 表，secret rotate 不需要重建 `gw:key_balance`

##### KeyMeta 入参的强校验（防御式）

publisher 收到 `*KeyMeta` 时**必须**校验：

```go
func (p *publisherImpl) PublishKey(ctx context.Context, meta *KeyMeta) (BatchID, error) {
    switch {
    case meta == nil:
        return uuid.Nil, fmt.Errorf("%w: meta nil", ErrInvalidArgument)
    case meta.KeyID == "":
        return uuid.Nil, fmt.Errorf("%w: KeyID empty", ErrInvalidArgument)
    case meta.KeyHash == "":
        return uuid.Nil, fmt.Errorf("%w: KeyHash empty", ErrInvalidArgument)

    // 防御 1：明显的 raw_key 形态绝对不能放进 KeyHash 字段
    case strings.HasPrefix(string(meta.KeyHash), "tk-"),
         strings.HasPrefix(string(meta.KeyHash), "sk-"):
        return uuid.Nil, fmt.Errorf("%w: KeyHash looks like a raw API key", ErrInvalidArgument)

    // 防御 2：HMAC-SHA256 hex 长度恒为 64
    case len(meta.KeyHash) != 64:
        return uuid.Nil, fmt.Errorf("%w: KeyHash must be 64-hex (got len=%d)", ErrInvalidArgument, len(meta.KeyHash))

    // 防御 3：UUID 形态
    case !isUUIDv4(string(meta.KeyID)):
        return uuid.Nil, fmt.Errorf("%w: KeyID not a UUID v4", ErrInvalidArgument)
    }
    // ...
}
```

`DeleteKey(ctx, h KeyHash)` / `AddRevokedKey(ctx, h KeyHash)` 同样做 "tk-/sk- 前缀拒绝" + "64-hex 校验"；`SetKeyBalance(ctx, id KeyID, ...)` 做 UUID v4 校验。

##### 业务侧调用约定

调用方在 control-server 内只有这两个地方可能同时拿到 `(KeyID, KeyHash)`：

1. **创建 key**（portal `POST /portal/api/v1/keys`）：
   - portal-server 生成 raw_key（一次性 32 字节随机 → "tk-" + base62）
   - 算 `KeyHash = HMAC-SHA256(raw_key, secret)`
   - DB INSERT (KeyID UUID, KeyHash, ...其他字段)
   - **响应**给用户 raw_key（仅这一次）
   - raw_key 局部变量 = ""
   - 触发 compiler → 编译完整 KeyMeta → `publisher.PublishKey(ctx, meta)`，meta 含 KeyID + KeyHash

2. **常规变更**（renewal / 改 alias / 改 allowed_models 等）：
   - 从 DB 读 `(KeyID, KeyHash, ...)` 重新编译
   - 走 publisher
   - raw_key 完全不出现

3. **撤销**：
   - 从 DB 读 `(KeyID, KeyHash)`
   - `publisher.AddRevokedKey(ctx, KeyHash)` + `publisher.DeleteKey(ctx, KeyHash)` + `publisher.DeleteKeyBalance(ctx, KeyID)`
   - 不需要 raw_key

##### 调用方义务（再次强调）

- **永远不要**把 raw_key 透传给 publisher 的任何方法
- **永远不要**把 KeyID 转成 KeyHash 或反过来（语义不同，且 KeyID 无法算出 KeyHash）
- 如果代码里出现 `string` 类型的 key 标识符变量，linter / code review 应当要求显式注明 `KeyID` 或 `KeyHash`
- 测试 fixture 里出现的"假" KeyHash 必须满足 64-hex 形态（用 `strings.Repeat("a", 64)` 之类）；否则 publisher 在 dev 环境就会拒

---

#### 2.2.1 单元 1：KeyMeta 详细字段

`gw:keymeta` Hash 每个 field（key_hash）的 value 是 KeyMeta JSON：

```go
type KeyMeta struct {
    SchemaVersion      int      `json:"schema_version"`         // 当前 = 2
    Revision           int64    `json:"revision"`               // 单调递增 unix 微秒；反序写保护（§二十五）
    KeyID              string   `json:"key_id"`                 // 内部 UUID；用作 gw:key_balance / gw:key_balance_reason 的 field
    KeyHash            string   `json:"key_hash"`               // HMAC-SHA256(raw_key)，gw:keymeta 的 hash field（也内嵌一份便于审计对账）
    Alias              string   `json:"alias,omitempty"`        // 人类可读名

    // —— 唯一的业务维度承载：data-driven map，仅用于观测 / 事件 ——
    // control-plane 编译时填入 {"workspace_id":..., "tenant_id":..., "app_id":..., "department":..., "cost_center":...} 等。
    // 网关侧零业务语义——只透传到 UsageEvent / ErrorEvent，不参与任何 admission / 限流决策。
    // 顶层不再有 WorkspaceID / WorkspaceAncestors / TenantID / AppID 等 typed 字段（V2 strip，详见下文）。
    ScopeAttrs         map[string]string `json:"scope_attrs,omitempty"`

    // —— admission 准入 ——
    Status             string   `json:"status"`                // active / suspended / expired / revoked
    ExpiresAt          int64    `json:"expires_at"`            // unix 秒；0 = 永不过期
    IPWhitelist        []string `json:"ip_whitelist"`          // 空 = 不限
    AllowedModels      []string `json:"allowed_models"`        // 空 = 全模型；非空 = 仅这些
    SSEConcurrency     int      `json:"sse_concurrency,omitempty"`

    // —— 配额（V2 唯一三轴：RPM / TPM / CC）——
    // Policies 是网关消费的**唯一**限流契约。每条 EffectivePolicy 已携带 (Scope, ScopeID, Metric, Period*, LimitValue)；
    // 网关用 (Scope, ScopeID, Metric, PeriodID, RuntimeKeys.*) 拼 Redis runtime key 做 incr/check——
    // 完全不需要知道 ScopeID 背后是 workspace 还是 tenant 还是 app，控制面已展开好了。
    //
    // 父 workspace 的策略 / tenant 级限流（如果业务上有）由 control-plane 在编译时**展开**为多条 EffectivePolicy 追加进数组；
    // 网关遍历执行，不持有任何"父子层级"语义。
    Policies           []EffectivePolicy `json:"policies,omitempty"`

    // —— 单调用上限（token 维度，干净网关用 token 不用钱）——
    MaxTokensPerCall   int64    `json:"max_tokens_per_call,omitempty"`

    // —— 内容护栏 ——
    Guardrails         *GuardrailPolicy  `json:"guardrails,omitempty"`
}

type EffectivePolicy struct {
    Version         int               // schema 版本
    PolicyID        string
    PolicyType      string            // "rate" / "concurrency"
    ControlSemantic string            // "hard_cutoff" / "settle_only"
    Metric          string            // "rpm" | "tpm" | "cc"
    Scope           string            // "key" | "workspace" | "tenant"
    ScopeID         string            // 真实 scope id，写进 runtime key
    PeriodKind      string            // "minute" / "month" / ""
    PeriodID        string            // "2026-05-13T1413" / "2026-05" / ""
    Window          string            // "60s" 等（rate 类型用）
    LimitValue      int64
    Unlimited       bool
    EnforcementMode string            // "enforce" / "shadow"
    Conditions      PolicyConditions  // models / providers / protocols / call_types / 有效期窗口
    RuntimeKeys     PolicyRuntimeKeys // family + 各种 suffix（pending / settled / count / lease / meta）
    Meta            map[string]string
}

type GuardrailPolicy struct {
    MaxMessages  int   // request body messages 数上限
    MaxMaxTokens int   // request 中 max_tokens 字段上限
    AllowTools   *bool // nil = 默认允许；false = 拒
    AllowVision  *bool
}
```

**V2 strip（不进干净网关 KeyMeta，V3 删字段）**：

| 字段 | 为什么 strip | 等价 V2 落地 |
|---|---|---|
| `BalanceLowWaterMicroUSD` / `MaxCostPerCallMicroUSD` / `ModelPrices` / `TariffVersion` | 钱相关；干净网关不做结算 | 全部收口到单元 2 `gw:key_balance` 单一 bool；钱的判断在 billing 服务里做完再翻 flag |
| `AllowanceBindings` | V1 过渡字段，让网关 MGET N 个 allow flag | V2 等价为单元 2 单一 `gw:key_balance` bool；控制面做完聚合再翻一次 |
| `WorkspaceID` | 顶层 typed 重复 | 进 `ScopeAttrs["workspace_id"]`；限流走 EffectivePolicy.ScopeID |
| `WorkspaceAncestors` | "父子层级"是控制面概念 | 父策略在控制面编译时**展开**为额外的 EffectivePolicy 追加进 `Policies`；网关零层级语义 |
| `TenantID` | 仅观测用 | 进 `ScopeAttrs["tenant_id"]` |
| `AppID` | 仅观测用 | 进 `ScopeAttrs["app_id"]` |
| `PolicyIDs` / `EntitlementID` / `KeyType` / `ParentKeyID` / `ResourceBindings` | 控制面建模字段，网关无消费点 | 留在控制面 DB；不进 dataplane |

**剥后的 KeyMeta 字段集**（清单）：

```
SchemaVersion, KeyID, KeyHash, Alias,        ← 标识 / 审计
ScopeAttrs,                                   ← 唯一业务维度承载（map）
Status, ExpiresAt, IPWhitelist,               ← admission 准入
AllowedModels, SSEConcurrency,                ← 路由 / 流式约束
Policies, MaxTokensPerCall, Guardrails        ← 配额 + 单调用上限 + 内容护栏
```

共 12 个字段，全部**功能必需**——没有任何字段是"为了让网关知道业务结构"才存在的。

#### 2.2.2 单元 2：KeyBalance 详细字段

KeyBalance 不是结构体，是**两个 hash**协同：

```
gw:key_balance        Hash field=key_id value="1" | "0"      （唯一被 BalanceGate 读取）
gw:key_balance_reason Hash field=key_id value="<reason str>" （value="0" 时记录的拒因；可选副表）
```

reason 取值（控制面写入，网关只 echo 给 deny 响应）：
- `"balance_depleted"` — 余额耗尽
- `"key_spend_limit_exhausted"` — 配额耗尽（用户日预算 / 月预算等）
- `"workspace_budget_exhausted"` — workspace 级别预算耗尽
- `"manual_freeze"` — 运维手动冻结
- `""` — 余额充足时（HasBalance=true）不写

#### 2.2.3 单元 3：RevokedKeys 详细字段

```
gw:revoked_keys  Redis Set
member: key_hash（sha256 hex，与 gw:keymeta 的 hash field 一致）
```

**纯 Set**，无 value。KeyValidator 用 SISMEMBER 反查。

#### 2.2.4 单元 4：BlockedIPs 详细字段

```
gw:ip_blocklist  Redis Set
member: IPv4/IPv6 字符串（例 "192.0.2.1"、"2001:db8::1"）
```

未来加 CIDR 段需新增另一个 Set（不能在同一 Set 里混类型）；本规范 V2 仅支持精确 IP。

#### 2.2.5 单元 5：ModelCatalog 详细字段

```go
type ModelCatalogEntry struct {
    ModelID       string   `json:"model_id"`        // 逻辑模型名（gpt-4o）
    DisplayName   string   `json:"display_name"`    // 展示名（/v1/models 返回）
    Capabilities  []string `json:"capabilities"`    // ["chat","vision","tools","embedding"]
    ContextWindow int      `json:"context_window"`  // 上下文窗口 token 数
    MaxOutput     int      `json:"max_output"`      // 输出上限 token 数
    OwnedBy       string   `json:"owned_by"`        // "openai" / "anthropic" / 平台自有
}
```

网关用途：
- 模型名规范化（`gpt-4o` → catalog 命中 → owned_by=openai → 默认走 openai）
- Capabilities 校验（vision 请求但模型不支持 → 拒）
- `/v1/models` 端点返回

#### 2.2.6 单元 6：ModelRoute 详细字段

```go
type RouteConfig struct {
    ModelID          string            `json:"model_id"`
    Providers        []RouteEntry      `json:"providers"`                // 多 provider 候选，按 Priority+Weight 选
    FallbackModel    string            `json:"fallback_model,omitempty"` // 主模型 503 时尝试这个
    ProviderStrategy string            `json:"provider_strategy"`        // 选 provider 算法："weighted_capacity" / "fixed_priority"；空 = 用 PlatformConfig.DefaultProviderStrategy
    DefaultPolicy    RoutePolicyConfig `json:"default_policy,omitempty"`
}

type RouteEntry struct {
    ProviderID     string           `json:"provider_id"`         // 关联单元 8 Provider；和 UpstreamModel 一起拼单元 7 KeyPool 的 field
    UpstreamModel  string           `json:"upstream_model"`      // 上游真实模型名（如 azure 部署名）；用作 gw:keypool field 第二段
    Priority       int              `json:"priority"`            // 数字越小越先
    Weight         int              `json:"weight"`              // weighted_capacity 用
    Status         string           `json:"status"`              // "healthy" / "degraded" / "circuit_open"
    APIVersion     string           `json:"api_version,omitempty"` // azure "2024-02-15-preview" 等
    Adapter        string           `json:"adapter,omitempty"`    // 显式 adapter 覆盖
    Tags           []string         `json:"tags,omitempty"`
    ComplianceTags []string         `json:"compliance_tags,omitempty"`
    Compliance     CompliancePolicy `json:"compliance,omitempty"`
}

// 注：RouteEntry 不再有 AccountID 字段。
// 原因：route 决策语义是"用哪家 provider 跑这个模型"，account 是 billing / 控制面概念，干净网关零消费。
// 一个 (provider, upstream_model) 对应**一个** KeyPool，池内 N 把 key 来自哪些 account 网关不关心、不携带、不外发。

type RoutePolicyConfig struct {
    PreferredProviders   []string         // 满足这些 provider 时优先
    RequiredCapabilities []string         // 候选必须有这些 capability
    RequiredParams       []string         // 候选 provider 必须支持的参数（如 "tools"）
    ComplianceTags       []string
    Compliance           CompliancePolicy
}

type CompliancePolicy struct {
    Region            string  // 例 "eu-west" / "us-east"
    ZeroDataRetention *bool   // 要求上游 ZDR
    NoTraining        *bool   // 要求上游不训练
}
```

#### 2.2.7 单元 7：KeyPool 详细字段

```go
type KeyPoolConfig struct {
    ProviderID string         `json:"provider_id"`  // 与 hash field 一致；一个 provider 一个 pool
    Strategy   string         `json:"strategy"`     // "fixed_priority" / "weighted_capacity"；空则用 PlatformConfig.DefaultKeyPoolStrategy
    Keys       []KeyPoolEntry `json:"keys"`         // 该 provider 名下所有可用 key 的聚合（跨 account / 跨模型范围）
}

type KeyPoolEntry struct {
    KeyID         string   `json:"key_id"`                    // 上游 key 的内部 UUID（写进 UsageEvent.upstream_key_id）
    Alias         string   `json:"alias,omitempty"`           // 备注

    // —— 该 key 可调用的 model 范围 ——
    // 空数组 = **不限**（该 provider 的所有 model 都能跑，最常见的场景）
    // 非空 = 仅这些 upstream_model 名能跑（少数 enterprise 限制 key 用）
    // 不会有 "0 个 model 可调"的 key——空数组语义即"全开"，无需特殊标记
    AllowedModels []string `json:"allowed_models,omitempty"`

    Ciphertext    string   `json:"ciphertext"`                // KMS 加密后的上游 API key（原 dataplane 字段误名 Plaintext，V2 改名）
    Priority      int      `json:"priority"`
    Weight        int      `json:"weight"`
    RPMLimit      int      `json:"rpm_limit"`                 // 上游 key 的速率约束（供应商级流控用，跨 model 合计）
    TPMLimit      int      `json:"tpm_limit"`
    Status        string   `json:"status"`                    // "healthy" / "rate_limited" / "circuit_open"
}
```

**field 命名约定**：仅 `provider_id`（例 `openai`、`anthropic`、`azure`）。一个 provider 命中**唯一**一个 KeyPool。

**网关 selector 算法**（伪码）：

```
fn select_upstream_key(provider_id, target_upstream_model):
    pool := HGET gw:keypool field=provider_id
    candidates := [
        entry for entry in pool.Keys
        if entry.Status == "healthy"
           AND (len(entry.AllowedModels) == 0  // 不限
                OR target_upstream_model ∈ entry.AllowedModels)
    ]
    return strategy.pick(candidates)  // fixed_priority / weighted_capacity
```

**为什么这样设计**（vs 早期 `provider:model` 双段 field）：

| 维度 | 早期 (provider, model) 双段 | V2 仅 provider |
|---|---|---|
| 同把 key 跨 N 模型 | 复制 N 份进 N 个池 | 单条 entry，AllowedModels 留空即可 |
| 改 key 的 model 范围 | 改 N 个池的 entries | 改一条 entry 的 AllowedModels |
| 限模型 key（如 embedding-only） | 自然 | 自然——AllowedModels=["text-embedding-3-large", ...] |
| selector 复杂度 | O(1) 取池 + 内部选 | O(1) 取池 + O(N) 过滤再选（N 小，可忽略） |
| 配置存储量 | 大（笛卡尔积复制） | 小 |
| 业务真值映射 | 失真（一把 key 强行拆 N 份）| 准确 |

**为什么不在 KeyPool 顶层带 account**：account 是 billing / 控制面概念，干净网关零消费。

- Route 不需要枚举 account（RouteEntry 已无 AccountID）
- KeyPool field 不带 account（一个 provider 唯一一个池子）
- KeyPoolEntry 也不带 account（事件层只用 `upstream_key_id`）
- 新增 / 下线一个 account 只动该 provider KeyPool 的 Keys 数组，不动 Route
- selector 完全不知道 account 概念，只在 Priority/Weight + AllowedModels 维度筛选

**控制面侧的 account 还在哪**：keys 表 + provider_accounts 表（PG），与 key_id 关联。任何报表 / 计费需要 account 维度时，控制面用 `UsageEvent.upstream_key_id` JOIN 反查。

#### 2.2.8 单元 8：Provider 详细字段

```go
type ProviderInfo struct {
    ID       string `json:"id"`           // UUID；gw:providers hash field
    Code     string `json:"code,omitempty"` // canonical 小写代码（"openai" / "anthropic" / "azure" / "zhipu" / "deepseek" / ...）

    // —— 协议契约（决定网关用哪个 adapter / 协议转换 / SSE 格式）——
    // 与 Code 解耦：deepseek/kimi/doubao/hunyuan/qwen 都是 ApiType="openai_compat"；
    // 网关侧 adapter 装配只看 ApiType，不再用 Code 做硬编码 if/switch。
    ApiType  string `json:"api_type"`     // 见下方枚举

    Name     string `json:"name"`         // 展示名（"OpenAI"、"Anthropic"）
    BaseURL  string `json:"base_url"`     // 例 "https://api.openai.com/v1"

    // —— 鉴权契约（决定网关怎么把上游 key 拼到请求里）——
    AuthType string `json:"auth_type"`    // 见下方枚举

    Status   string `json:"status"`       // "active" / "maintenance" / "disabled"
}
```

**ApiType 枚举**（V2 已知值，可扩展）：

| 值 | 含义 | 包含 provider |
|---|---|---|
| `openai_compat` | OpenAI Chat Completions API 形态（请求/响应 body + SSE 形态都一致）| openai / deepseek / kimi / doubao / hunyuan / qwen / zhipu（body 兼容）|
| `azure_openai` | Azure 特殊 URL 模板（`/openai/deployments/{deploy}/chat/completions?api-version=...`）+ body 兼容 OpenAI | azure |
| `anthropic_messages` | Anthropic Messages API（`/v1/messages`，body / SSE 格式不同）| anthropic |
| `gemini_generate` | Gemini `generateContent` / `streamGenerateContent` | gemini |

**AuthType 枚举**：

| 值 | 含义 | 网关如何拼 |
|---|---|---|
| `bearer` | `Authorization: Bearer <key>` | 标准 OAuth 风格 |
| `api_key_header` | `x-api-key: <key>`（或 Azure 的 `api-key: <key>`）| 自定义 header 名走 `AuthHeaderName` 字段（如需细分时新增）|
| `jwt_hs256` | 用 key（含 id+secret）签 HS256 JWT，放 `Authorization: Bearer <jwt>` | zhipu |
| `google_oauth2` | Google AccessToken（短期凭证，gateway 侧需要 refresh）| gemini |

**ApiType 与 AuthType 是正交的**——例如 `azure_openai` 用 `api_key_header`（`api-key:`），`gemini_generate` 用 `google_oauth2` 或 `api_key_header`（视部署），同一 ApiType 可有多种 AuthType。把它们分成两个字段比合成一个 `protocol_dialect` 单字段更准、扩展性更好。

**和 RouteEntry.Adapter 的关系**：
- `ProviderInfo.ApiType` = 默认值（网关装 adapter 优先看这里）
- `RouteEntry.Adapter` = 覆盖项（特殊路由可以指定异常 adapter，例如某条路由要走自研代理层）
- 90% 场景只填 ApiType 即可，Adapter 留空

#### 2.2.9 单元 9：PlatformConfig 详细字段

```go
type PlatformConfig struct {
    // —— 平台级配额（与 KeyMeta.Policies 不同；这是全平台合计上限）——
    PlatformRPM            int    `json:"platform_rpm"`
    PlatformCC             int    `json:"platform_cc"`

    // —— 两层选择算法的全平台兜底 ——
    DefaultProviderStrategy string            `json:"default_provider_strategy"`            // 路由阶段：选 provider 算法兜底（route 没填 ProviderStrategy 时用）
    DefaultKeyPoolStrategy  string            `json:"default_keypool_strategy,omitempty"`   // 凭证池阶段：选 key 算法兜底
    DefaultRoutePolicy      RoutePolicyConfig `json:"default_route_policy,omitempty"`       // （拟 strip，见 §2.2.9 讨论）

    // —— 超时 ——
    DefaultTimeout         int    `json:"default_timeout_ms"`         // 总体上限
    StreamTimeout          int    `json:"stream_timeout_ms"`          // SSE 总时长
    FirstTokenTimeout      int    `json:"first_token_timeout_ms"`     // TTFB 上限
    AttemptTimeoutMs       int    `json:"attempt_timeout_ms"`         // 单次尝试

    // —— 请求约束 ——
    MaxBodySize            int    `json:"max_body_size"`              // 请求体 bytes 上限
    MaxFallbackDepth       int    `json:"max_fallback_depth"`         // 0 = 禁 fallback；N = 主+N 个候选

    // —— 模型级限流参数（可选）——
    ModelLimits            json.RawMessage   `json:"model_limits,omitempty"`

    // —— 信息披露（响应里露多少上游信息）——
    DisclosurePolicy       DisclosurePolicy  `json:"disclosure_policy,omitempty"`
}

type DisclosurePolicy struct {
    Mode      string               `json:"mode,omitempty"`        // "anonymized" / "debug" / "transparent" / "custom"
    Overrides *DisclosureOverrides `json:"overrides,omitempty"`   // 仅 Mode="custom" 用
}

type DisclosureOverrides struct {
    ExposeProviderName           *bool
    ExposeProviderAccount        *bool
    ExposeUpstreamStatus         *bool
    ExposeUpstreamRawBody        *bool
    ExposeActualModel            *bool
    PassThroughSystemFingerprint *bool
    ModelFieldStrategy           string  // "echo_upstream" / "echo_logical" / "redact"
}
```

**V2 strip（不进干净 PlatformConfig）**：
- `DefaultMarkup` — billing 字段，干净网关不结算
- `ProviderBudgetPolicies` — 控制面用 budget monitor 推 ProviderOverride（单元 10）即可
- `ExposeActualModelHeader` — deprecated 字段，迁移到 DisclosurePolicy.Mode

#### 2.2.10 单元 10：ProviderOverride 详细字段

```go
type OverrideEntry struct {
    Action         string         `json:"action"`              // "disable" | "pin" | "weight_boost" | "weight_reduce"
    Param          map[string]any `json:"param,omitempty"`     // action-dependent：
                                                                //   disable: 无
                                                                //   pin:     {"target_scope": "<scope_key>"}
                                                                //   weight_*: {"factor": 1.5}
    EffectiveFrom  int64          `json:"effective_from"`      // unix 秒
    EffectiveUntil *int64         `json:"effective_until,omitempty"` // unix 秒；nil = 永久
    Reason         string         `json:"reason,omitempty"`    // 例 "budget_exhausted_auto" / "sre_manual"
    CreatedBy      string         `json:"created_by,omitempty"` // "system:budget_monitor" / "user:<id>"
    CreatedAt      int64          `json:"created_at,omitempty"` // unix 秒
}
```

hash field 形态：`<provider_code>|<base_url>|<upstream_model>`（用 `|` 分隔，匹配 gateway 侧 OverrideCache 的解析逻辑）。

网关用途：
- `disable` → 该 scope 从候选列表里直接剔除
- `pin` → 强制走 target_scope 指定的另一个 scope（用于流量切走 / 灰度）
- `weight_*` → 暂时调整该 scope 的 weight（在线灰度 / 阶梯接量）

### 2.3 一个方法 = 一个单元的一次更新（核心原则）

publisher 每个对外方法**只**操作一个原子单元。**禁止**：
- 一个方法写入两个不同单元的 Redis key（例：PublishKey 同时初始化 KeyBalance）
- 一个方法跨单元做"原子保证"（业务侧需要的多单元协调，由调用方按顺序组合方法实现）

业务复合操作（如"撤销一个 key"涉及 KeyMeta 删除 + KeyBalance 删除 + RevokedKeys 加入）由**调用方组合多次 publisher 调用**完成；不在 publisher 接口层做合并。

理由：
- 接口的语义清晰可推断（看方法名就知道动了哪个单元）
- 单元各自演化版本号、各自独立兼容
- 调用方对每个单元单独决定"何时调"、避免误更新
- 跨单元的瞬时不一致**对网关无害**（每个单元由独立 checker 读取，gateway 不假设跨单元强一致）

### 2.4 Bulk 变体（同一原子单元的批量更新）

Bulk 不是新的"轴"——它**仍然只动一个原子单元**，只是把对同一单元的 N 次更新合并成一次 outbox batch（同一 BatchID，seq_in_batch 顺序）。**禁止**：

- 跨单元的批量（例：一个 `PublishAll(meta, catalog, route)` 同时写 3 个单元）→ 仍要拆 3 次调用
- 半批量（例：bulk 里掺杂全量替换 + 增量增删）→ 拆两个方法表达

**判定要不要加 Bulk 变体**：

| 触发条件 | 是否加 Bulk | 理由 |
|---|---|---|
| 业务上**常态高频**就是批量到达 | ✅ 必须 | 单条 N 次调 = N 次 PG INSERT + N 次 PUBLISH 风暴 |
| 数据结构是 **Set**（SADD/SREM 天然支持多成员）| ✅ 必须 | Redis 原生支持多成员；不加是浪费 |
| **冷启动 / 全量 rebuild** 路径 | ✅ 建议加 | 启动时 1k+ key/route 一次性灌入，调用方循环 = 1k 次同步 API |
| 业务上是**单条决策、单条到达** | ❌ 不加 | 加了反而绕调用方语义 |
| 单例（全平台一份）| ❌ 不可能 | 不存在批量概念 |

### 2.5 各单元的 Bulk 矩阵

| 单元 | Bulk 接口 | 状态 | 理由 |
|---|---|---|---|
| 1 KeyMeta | `PublishKeyBulk` + `DeleteKeyBulk` | **加** | 冷启动 rebuild / portal 批量导入 N 个 key |
| 2 KeyBalance | `SetKeyBalanceBulk` | ✅ 已有 | topup / freeze 一笔操作影响 tenant 名下 N 个 key |
| 3 RevokedKeys（Set）| `AddRevokedKeysBulk` / `RemoveRevokedKeysBulk` / `PublishRevokedKeys`（全量）| 全量已有，**加增量 Bulk** | 一次撤销一批 key（合规事件批量处置）；Set 天然支持多成员 |
| 4 BlockedIPs（Set）| `AddBlockedIPsBulk` / `RemoveBlockedIPsBulk` / `PublishBlockedIPs`（全量）| 全量已有，**加增量 Bulk** | 攻击源段批量封禁一次封 N 个 IP；Set 天然支持多成员 |
| 5 ModelCatalog | `PublishModelCatalogBulk` | **加** | 冷启动 / 新增一批模型 |
| 6 ModelRoute | `PublishModelRouteBulk` | **加** | 冷启动 / Provider 切换影响多模型 |
| 7 KeyPool | `PublishKeyPoolBulk` | **加** | 冷启动 / 批量调凭证 |
| 8 Provider | `PublishProviderBulk` | 可选 | provider 数 < 20，循环调也行；先不加 |
| 9 PlatformConfig | — | ❌ 单例 | 不存在批量 |
| 10 ProviderOverride | `PublishProviderOverrideBulk` / `DeleteProviderOverrideBulk` | **加** | 紧急熔断一次封 N 个 scope |

**约束**：

- 每个 Bulk 调用 `len(items)` 上限 1000；超过返 `ErrInvalidArgument`
- Bulk 内**部分失败不可能**——同一 PG INSERT 多行原子；要么全入 outbox，要么 `ErrOutboxUnavailable`
- Bulk 投递到 Redis 时**逐行执行**，任一行失败 → 整个 batch failed → 退避重试整批（不部分 deliver）
- Bulk 仅发**一条** notify（不是 N 条），消息体携带受影响的 ID 列表或 `full_reload` 提示——根据单元决定（详 §五）

### 2.6 网关侧的跨单元状态不一致容忍

按上述原则，调用方序贯调用多次 publisher 后，gateway 可能短暂看到："KeyMeta 已删除但 RevokedKeys 还没加入"。这种瞬态对 admission 无安全影响——auth chain 从 KeyValidator 开始，找不到 keymeta 就 `invalid_api_key`；之后才会查 RevokedKeys。删除顺序不影响"拒掉"的结果。

类似分析适用于其他跨单元组合（详 §五各方法 "网关侧瞬态影响" 段落）。

**Bulk 内部不存在瞬态**：因为 Bulk 仍是单单元更新，且同一 outbox batch 顺序 deliver；Redis 看到的是逐行写入但**仅最后才发一条 notify**，gateway 收到 notify 时 N 行已全部落地。

---

## 三、Go 接口（完整）

```go
package publisher

import (
    "context"

    "github.com/google/uuid"
    "github.com/tokenplatform/control-server/internal/dataplane"
)

// Publisher 是网关数据面的唯一数据源。
//
// 严格遵守：一个方法 = 一个原子单元的一次更新（§2.3）。
// 跨单元的业务操作（撤销 key、新建 key 时初始化 balance）由调用方组合多次调用。
//
// 通用语义：
//   - 同步返回 BatchID（含成功入 outbox 即可，Redis 是否已写不影响返回）
//   - 唯一硬错误是 ErrOutboxUnavailable（PG 写不进，调用方决定是否中止上游 tx）
//   - Redis / pub/sub 失败由 publisher 后台 retry worker 兜底
type Publisher interface {
    // ── 单元 1：KeyMeta（用 KeyHash 作标识，KeyMeta 入参内含 KeyHash+KeyID）──
    PublishKey(ctx context.Context, meta *dataplane.KeyMeta) (BatchID, error)
    PublishKeyBulk(ctx context.Context, metas []*dataplane.KeyMeta) (BatchID, error)
    DeleteKey(ctx context.Context, h KeyHash) (BatchID, error)
    DeleteKeyBulk(ctx context.Context, hashes []KeyHash) (BatchID, error)

    // ── 单元 2：KeyBalance（用 KeyID 作标识；revision 防反序写）────────
    SetKeyBalance(ctx context.Context, id KeyID, hasBalance bool, reason string, revision int64) (BatchID, error)
    SetKeyBalanceBulk(ctx context.Context, items []KeyBalanceItem, reason string) (BatchID, error)
    DeleteKeyBalance(ctx context.Context, id KeyID) (BatchID, error)

    // ── 单元 3：RevokedKeys 集合（用 KeyHash 作 member）──────────────
    AddRevokedKey(ctx context.Context, h KeyHash) (BatchID, error)
    AddRevokedKeysBulk(ctx context.Context, hashes []KeyHash) (BatchID, error)     // 增量加入多个
    RemoveRevokedKey(ctx context.Context, h KeyHash) (BatchID, error)
    RemoveRevokedKeysBulk(ctx context.Context, hashes []KeyHash) (BatchID, error)  // 增量移除多个
    PublishRevokedKeys(ctx context.Context, hashes []KeyHash) (BatchID, error)     // 全量覆盖（rebuild / reset）

    // ── 单元 4：BlockedIPs 集合 ────────────────────────────────────────
    AddBlockedIP(ctx context.Context, ip string) (BatchID, error)
    AddBlockedIPsBulk(ctx context.Context, ips []string) (BatchID, error)            // 增量加入多个
    RemoveBlockedIP(ctx context.Context, ip string) (BatchID, error)
    RemoveBlockedIPsBulk(ctx context.Context, ips []string) (BatchID, error)         // 增量移除多个
    PublishBlockedIPs(ctx context.Context, ips []string) (BatchID, error)            // 全量覆盖

    // ── 单元 5：ModelCatalog ───────────────────────────────────────────
    PublishModelCatalog(ctx context.Context, modelID string, entry *dataplane.ModelCatalogEntry) (BatchID, error)
    PublishModelCatalogBulk(ctx context.Context, items []ModelCatalogItem) (BatchID, error)
    DeleteModelCatalog(ctx context.Context, modelID string) (BatchID, error)

    // ── 单元 6：ModelRoute ─────────────────────────────────────────────
    PublishModelRoute(ctx context.Context, modelID string, route *dataplane.RouteConfig) (BatchID, error)
    PublishModelRouteBulk(ctx context.Context, items []ModelRouteItem) (BatchID, error)
    DeleteModelRoute(ctx context.Context, modelID string) (BatchID, error)

    // ── 单元 7：KeyPool（per provider）─────────────────────────────────
    PublishKeyPool(ctx context.Context, providerID string, pool *dataplane.KeyPoolConfig) (BatchID, error)
    PublishKeyPoolBulk(ctx context.Context, items []KeyPoolItem) (BatchID, error)
    DeleteKeyPool(ctx context.Context, providerID string) (BatchID, error)

    // ── 单元 8：Provider ───────────────────────────────────────────────
    PublishProvider(ctx context.Context, providerID string, info *dataplane.ProviderInfo) (BatchID, error)
    DeleteProvider(ctx context.Context, providerID string) (BatchID, error)

    // ── 单元 9：PlatformConfig ─────────────────────────────────────────
    PublishPlatformConfig(ctx context.Context, cfg *dataplane.PlatformConfig) (BatchID, error)

    // ── 单元 10：ProviderOverride ──────────────────────────────────────
    PublishProviderOverride(ctx context.Context, scope string, override *dataplane.ProviderOverride) (BatchID, error)
    PublishProviderOverrideBulk(ctx context.Context, items []ProviderOverrideItem) (BatchID, error)
    DeleteProviderOverride(ctx context.Context, scope string) (BatchID, error)
    DeleteProviderOverrideBulk(ctx context.Context, scopes []string) (BatchID, error)

    // ── 运维 ──────────────────────────────────────────────────────────
    Replay(ctx context.Context, req ReplayRequest) (ReplayResult, error)
}

// BatchID 一次方法调用产生的 outbox 批次 ID，用于精准回放与监控查询。
type BatchID = uuid.UUID
```

---

## 四、辅助类型

```go
// KeyHash 是 HMAC-SHA256(raw_key, GATEWAY_HMAC_SECRET) 的小写 hex 编码（恒 64 字符）。
// gw:keymeta 的 hash field、gw:revoked_keys 的 Set member。
// 是 raw_key 的指纹——泄漏面比 KeyID 大，仅在 publisher 单元 1/3 的 API 中出现。
type KeyHash string

// KeyID 是 key 的内部 UUID v4（DB 主键）。
// gw:key_balance / gw:key_balance_reason 的 hash field；事件 / 日志 / 审计的稳定标识。
// 与 raw_key 无可逆关系。
type KeyID string

// raw_key（"tk-..."）不存在于本包任何方法签名 / 类型 / 返回值。

// KeyBalanceItem 批量翻 balance flag 时用，例：topup 后某 tenant 下所有 key 一起翻 "1"。
// Revision 用于反序写保护（§二十五）：每项独立携带，批量同源 topup 通常共用一个 revision，
// 但允许不同——publisher 落 Redis 时 per-key 比较。
type KeyBalanceItem struct {
    KeyID      KeyID
    HasBalance bool
    Revision   int64
}

// ModelCatalogItem / ModelRouteItem / KeyPoolItem / ProviderOverrideItem
// 各单元 Bulk 调用的元素类型——都形如 (业务 ID, 该 ID 对应的完整对象)。
type ModelCatalogItem struct {
    ModelID string
    Entry   *dataplane.ModelCatalogEntry
}

type ModelRouteItem struct {
    ModelID string
    Route   *dataplane.RouteConfig
}

type KeyPoolItem struct {
    ProviderID string
    Pool       *dataplane.KeyPoolConfig
}

type ProviderOverrideItem struct {
    Scope    string
    Override *dataplane.ProviderOverride
}

// Bulk 通用约束
const MaxBulkItems = 1000

// ReplayRequest / ReplayResult / ReplayStatus 与 v1 相同（见 §九）

// 错误
var (
    ErrOutboxUnavailable    = errors.New("publisher: outbox persistence failed")
    ErrInvalidArgument      = errors.New("publisher: invalid argument")
    ErrReplayConflict       = errors.New("publisher: replay must specify batch_id OR time range, not both")
    ErrReplayLimitExceeded  = errors.New("publisher: replay limit exceeds maximum")
)
```

---

## 五、各方法详解

### 5.1 `PublishKey` / `DeleteKey`（单元 1：KeyMeta）

写一条 KeyMeta（或删除）并通知 gateway invalidate LRU。**只**操作 `gw:keymeta`，不动 KeyBalance / RevokedKeys。

```go
PublishKey(ctx, meta *dataplane.KeyMeta) (BatchID, error)
DeleteKey(ctx, h KeyHash)              (BatchID, error)
```

| 入参 | 说明 |
|---|---|
| `meta` | 编译完整的 KeyMeta；要求 `meta.KeyHash`（64-hex）/ `meta.KeyID`（UUID v4）非空 + 拒前缀 "tk-/sk-" |
| `h` | gw:keymeta 的 hash field（HMAC-SHA256 hex），同上校验 |

**PublishKey 内部操作**：
1. HSET `gw:keymeta` field=`meta.KeyHash` value=JSON(meta)
2. PUBLISH `gw:config:update` message=`{"version":2,"type":"key_update","key_hash":"...","key_id":"...","revision":...}`

**DeleteKey 内部操作**：
1. HDEL `gw:keymeta` field=keyHash
2. PUBLISH `gw:config:update` message=`{"version":2,"type":"key_delete","key_hash":"..."}`

**调用方**：`internal/provisioning/compiler/keymeta.go`（CompileKeyMeta）

**典型组合（新建 key）**：

```go
// 业务侧 tx 内顺序调（同一 tx 见 §十七）：
publisher.PublishKey(ctx, meta, publisher.WithTx(tx))                  // 1. 写 KeyMeta
publisher.SetKeyBalance(ctx, meta.KeyID, true, "", publisher.WithTx(tx)) // 2. 初始化 balance
// 业务侧 Commit；publisher worker 接管投递
```

**典型组合（撤销 key）**：

```go
publisher.AddRevokedKey(ctx, keyHash, publisher.WithTx(tx))  // 1. 加入撤销集合
publisher.DeleteKey(ctx, keyHash, publisher.WithTx(tx))      // 2. 删 KeyMeta
publisher.DeleteKeyBalance(ctx, keyID, publisher.WithTx(tx)) // 3. 删 balance
```

**网关侧瞬态影响**：上述组合执行期间，网关可能依次看到"keymeta 仍在 + 撤销集合已加"或"keymeta 已删 + 撤销集合还没加"。两种瞬态都拒（KeyValidator 在前），无 admission 风险。

---

### 5.2 `PublishKeyBulk` / `DeleteKeyBulk`（单元 1 批量）

```go
PublishKeyBulk(ctx, metas []*dataplane.KeyMeta) (BatchID, error)
DeleteKeyBulk(ctx, keyHashes []string)         (BatchID, error)
```

**内部操作**：
- `PublishKeyBulk`：N 行 HSET `gw:keymeta`（seq 0..N-1）+ 1 条 PUBLISH `gw:config:update` message=`{"version":2,"type":"key_update_bulk","count":N,"revision":...}`
- `DeleteKeyBulk`：N 行 HDEL `gw:keymeta`（seq 0..N-1）+ 1 条 PUBLISH `key_delete_bulk`

**通知策略**：bulk 不在 message 里塞 N 个 key_hash（消息过大）；gateway 收到 `key_update_bulk` 后直接 invalidate 整个 LRU（cheaper than per-key invalidate at this scale）。

**调用方**：
- `internal/provisioning/compiler/keymeta.go::CompileAllKeys`（冷启动 rebuild）
- `api/portal/keys/batch_import_handler.go`（管理员批量导入）

---

### 5.3 `SetKeyBalance`

翻单个 key 的余额 bool。

```go
SetKeyBalance(ctx, id KeyID, hasBalance bool, reason string) (BatchID, error)
```

| 入参 | 说明 |
|---|---|
| `id` | KeyID（UUID v4）——gw:key_balance 的 field；publisher 做 UUID 形态校验 |
| `hasBalance` | true → "1"；false → "0" |
| `reason` | hasBalance=false 时记录的 deny 原因，例 `"balance_depleted"` / `"key_spend_limit_exhausted"`；hasBalance=true 时该字段忽略 |

**内部操作**：
- 当 `hasBalance == true`：
  1. HSET `gw:key_balance` field=keyID value=`"1"`
  2. HDEL `gw:key_balance_reason` field=keyID（清理之前的 deny reason）
  3. PUBLISH `gw:key_balance:update` message=`{"key_id":"...","value":"1"}`
- 当 `hasBalance == false`：
  1. HSET `gw:key_balance_reason` field=keyID value=reason
  2. HSET `gw:key_balance` field=keyID value=`"0"`
  3. PUBLISH `gw:key_balance:update` message=`{"key_id":"...","value":"0","reason":"..."}`

**调用方**：`internal/billing/consumer/service.go` 扣减后翻转

---

### 5.4 `SetKeyBalanceBulk`

批量翻多个 key 的 balance flag——topup 路径下 tenant 名下 N 个 key 一起翻 "1"。

```go
SetKeyBalanceBulk(ctx, items []KeyBalanceItem, reason string) (BatchID, error)
```

| 入参 | 说明 |
|---|---|
| `items` | 一组 (keyID, hasBalance) |
| `reason` | 对所有 hasBalance=false 的项生效 |

**内部操作**：
- 一次 outbox batch 内多个 HSET（按 items 顺序）+ 一条 PUBLISH

**调用方**：`internal/billing/balance_service.go::Topup`（topup 完成后翻该 tenant 下所有 key）

---

### 5.5 `PublishModelCatalog` / `DeleteModelCatalog` / `PublishModelCatalogBulk`（单元 5：ModelCatalog）

```go
PublishModelCatalog(ctx, modelID string, entry *dataplane.ModelCatalogEntry) (BatchID, error)
PublishModelCatalogBulk(ctx, items []ModelCatalogItem) (BatchID, error)
DeleteModelCatalog(ctx, modelID string) (BatchID, error)
```

**内部操作**：
- 单条：HSET / HDEL `gw:model_catalog` field=modelID + PUBLISH `gw:config:update` message=`{"version":2,"type":"model_catalog_update","model_id":"...","revision":...}`
- Bulk：N 行 HSET 同一 batch + 1 条 PUBLISH `model_catalog_update_bulk` message=`{"count":N}`（gateway 收到后整表 reload）

**调用方**：`internal/provisioning/compiler/model_catalog.go`（冷启动用 Bulk，单条变更用单调用）

---

### 5.6 `PublishModelRoute` / `DeleteModelRoute` / `PublishModelRouteBulk`（单元 6：ModelRoute）

```go
PublishModelRoute(ctx, modelID string, route *dataplane.RouteConfig) (BatchID, error)
PublishModelRouteBulk(ctx, items []ModelRouteItem) (BatchID, error)
DeleteModelRoute(ctx, modelID string) (BatchID, error)
```

**内部操作**：
- 单条：HSET / HDEL `gw:routes` field=modelID + PUBLISH `gw:config:update` message=`{"version":2,"type":"model_route_update","model_id":"...","revision":...}`
- Bulk：N 行 HSET + 1 条 PUBLISH `model_route_update_bulk`

**调用方**：`internal/provisioning/compiler/routes.go`

**典型组合（新建模型）**：

```go
publisher.PublishModelCatalog(ctx, modelID, catalog, publisher.WithTx(tx))
publisher.PublishModelRoute(ctx, modelID, route, publisher.WithTx(tx))
// 多 key pool 调用（每个 scope 一次）：
for _, pool := range pools {
    publisher.PublishKeyPool(ctx, pool.Scope, pool, publisher.WithTx(tx))
}
```

**网关侧瞬态影响**：
- 先 PublishModelCatalog 再 PublishModelRoute：网关能解析模型名但路由表暂时为空 → planner 返回 no_route，gateway 返 503/404；瞬态秒级，业务上可接受
- 反向先 PublishModelRoute 再 PublishModelCatalog：网关找不到模型名归一规则 → 直接拒；瞬态同上
- 调用顺序由调用方按业务偏好选择（推荐先 catalog 再 route，便于 "新模型 50x 可见"）

---

### 5.7 `PublishKeyPool` / `PublishKeyPoolBulk` / `DeleteKeyPool`

```go
PublishKeyPool(ctx, providerID string, pool *dataplane.KeyPoolConfig) (BatchID, error)
PublishKeyPoolBulk(ctx, items []KeyPoolItem) (BatchID, error)
DeleteKeyPool(ctx, providerID string) (BatchID, error)
```

| 入参 | 说明 |
|---|---|
| `providerID` | gw:keypool 的 hash field（例 `"openai"` / `"azure"`）；一个 provider 唯一一个池 |
| `pool` | 凭证池配置（含跨 account 聚合的所有 key 列表 + 每把 key 的 AllowedModels）|
| `items` | (providerID, pool) 列表，例：冷启动时 ops 一次推所有 provider 的池 |

**内部操作**：
- 单条：HSET / HDEL `gw:keypool` + PUBLISH `gw:config:update` message=`{"type":"keypool_update","provider_id":"..."}`
- Bulk：N 行 HSET + 1 条 PUBLISH `keypool_update_bulk`

**调用方**：`internal/provisioning/compiler/keypool.go`（按 provider 维度组装一个 pool 推一次）

---

### 5.8 `PublishProvider` / `DeleteProvider`

```go
PublishProvider(ctx, providerID string, info *dataplane.ProviderInfo) (BatchID, error)
DeleteProvider(ctx, providerID string) (BatchID, error)
```

**内部操作**：HSET / HDEL `gw:providers` + PUBLISH `gw:config:update` (`full_reload`，因为 provider 改动可影响多路由)

**调用方**：`internal/provisioning/compiler/provider.go`

---

### 5.9 `PublishPlatformConfig`

```go
PublishPlatformConfig(ctx, cfg *dataplane.PlatformConfig) (BatchID, error)
```

**内部操作**：SET `gw:platform:config` + PUBLISH `gw:config:update` (`platform_update`)

---

### 5.10 RevokedKeys / BlockedIPs（单元 3 + 单元 4，两个独立集合）

```go
// 单元 3
AddRevokedKey(ctx, h KeyHash) (BatchID, error)
AddRevokedKeysBulk(ctx, hashes []KeyHash) (BatchID, error)
RemoveRevokedKey(ctx, h KeyHash) (BatchID, error)
RemoveRevokedKeysBulk(ctx, hashes []KeyHash) (BatchID, error)
PublishRevokedKeys(ctx, hashes []KeyHash) (BatchID, error)  // 全量覆盖

// 单元 4
AddBlockedIP(ctx, ip string) (BatchID, error)
AddBlockedIPsBulk(ctx, ips []string) (BatchID, error)
RemoveBlockedIP(ctx, ip string) (BatchID, error)
RemoveBlockedIPsBulk(ctx, ips []string) (BatchID, error)
PublishBlockedIPs(ctx, ips []string) (BatchID, error)         // 全量覆盖
```

**KeyHash 校验**：单元 3 全部入参做 64-hex + "tk-/sk-" 前缀拒绝；任一违反 → `ErrInvalidArgument`。

**单元 3 内部操作**：
- `AddRevokedKey`：SADD `gw:revoked_keys` member=keyHash + PUBLISH `gw:security:update` message=`{"version":2,"type":"revoked_key_added","key_hash":"..."}`
- `AddRevokedKeysBulk`：单条 SADD `gw:revoked_keys` 带多 member（Redis 原生支持） + PUBLISH `revoked_keys_added_bulk` message=`{"count":N}`
- `RemoveRevokedKey`：SREM + PUBLISH `revoked_key_removed`
- `RemoveRevokedKeysBulk`：单条 SREM 带多 member + PUBLISH `revoked_keys_removed_bulk`
- `PublishRevokedKeys`：DEL `gw:revoked_keys` + SADD * + PUBLISH `revoked_keys_replaced`

**单元 4 内部操作**：同上结构，针对 `gw:ip_blocklist`。

**调用方**：
- compiler 在 key 状态变 revoked 时 → `AddRevokedKey`（同时 DeleteKey + DeleteKeyBalance，见 5.1）
- 合规事件批量处置一批 key → `AddRevokedKeysBulk`
- ops 紧急封 IP → `AddBlockedIP` / 攻击源段批封 → `AddBlockedIPsBulk`
- 平台重置 / 初始化 → `PublishRevokedKeys` / `PublishBlockedIPs`

**Bulk 通知体积**：增量 Bulk 的 message 体内**不**带 N 个 member 列表，只带 `count` + `op` 元信息；gateway 收到后直接重 SMEMBERS 拉取最新 Set（Set 数据量本身小，几 ms 完成）。

---

### 5.11 `PublishProviderOverride` / `DeleteProviderOverride` / Bulk 变体

```go
PublishProviderOverride(ctx, scope string, override *dataplane.ProviderOverride) (BatchID, error)
PublishProviderOverrideBulk(ctx, items []ProviderOverrideItem) (BatchID, error)
DeleteProviderOverride(ctx, scope string) (BatchID, error)
DeleteProviderOverrideBulk(ctx, scopes []string) (BatchID, error)
```

| 入参 | 说明 |
|---|---|
| `scope` | provider / provider_model / provider_account 等三元组拼成的 hash field |
| `override` | 含 status / param / effective_from / effective_until / created_by / reason |
| `items` / `scopes` | 一次操作多个 scope（紧急熔断一批 / 限时窗口集体解除）|

**内部操作**：
- 单条：HSET / HDEL `gw:routing:overrides` + PUBLISH `gw:config:update`（`override_update`）
- Bulk：N 行 HSET / HDEL + 1 条 PUBLISH `override_update_bulk`

**调用方**：`internal/provisioning/supply/provider_override_service.go` / `override_controller.go`（替代它们当前的直接 Redis 写）

---

### 5.12 `Replay`

```go
Replay(ctx, req ReplayRequest) (ReplayResult, error)

type ReplayRequest struct {
    BatchID *BatchID
    Since   *time.Time
    Until   *time.Time
    Status  ReplayStatus  // pending / failed / undelivered / all
    Limit   int           // 默认 100，最大 10000
    DryRun  bool
}

type ReplayResult struct {
    Attempted int
    Succeeded int
    Failed    int
    BatchIDs  []BatchID
}

type ReplayStatus string
const (
    ReplayPending     ReplayStatus = "pending"
    ReplayFailed      ReplayStatus = "failed"
    ReplayUndelivered ReplayStatus = "undelivered"  // pending+failed，默认
    ReplayAll         ReplayStatus = "all"
)
```

**两种模式**：
- `BatchID` 非空 → 精准重投这一批
- `Since` / `Until` → 扫窗口下符合 status 的所有 batch
- 二者互斥

**调用方**：ops API 紧急路径 / 故障演练 / 灾备恢复

---

## 六、Outbox 表

publisher 同步路径只做**一件事：INSERT outbox**。Redis 写由后台 worker 读 outbox 异步执行。

```sql
-- migrations/0NN_publisher_outbox.sql
-- +goose Up
CREATE TABLE publisher_outbox (
    id              BIGSERIAL   PRIMARY KEY,
    batch_id        UUID        NOT NULL,
    seq_in_batch    INT         NOT NULL DEFAULT 0,
    op              VARCHAR(16) NOT NULL CHECK (op IN
                      ('set','setnx','hset','hsetnx','sadd','srem','del','hdel','publish')),
    redis_key       TEXT,                                 -- NULL when op=publish
    redis_field     TEXT,                                 -- 仅 hset/hsetnx/hdel
    redis_member    TEXT,                                 -- 仅 sadd/srem
    payload         BYTEA,                                -- 序列化后的 value / publish message
    ttl_seconds     INT         NOT NULL DEFAULT 0,
    notify_channel  TEXT,                                 -- 当本行附带 notify 时填
    notify_message  JSONB,
    method_name     VARCHAR(32) NOT NULL,                 -- 'PublishKey' / 'SetKeyBalance' / ... 便于审计
    status          VARCHAR(16) NOT NULL DEFAULT 'pending'
                      CHECK (status IN ('pending','delivered','failed','dead_letter')),
    attempt_count   INT         NOT NULL DEFAULT 0,
    last_error      TEXT,
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    delivered_at    TIMESTAMPTZ
);

CREATE INDEX idx_publisher_outbox_due
    ON publisher_outbox (next_attempt_at)
    WHERE status IN ('pending','failed');

CREATE INDEX idx_publisher_outbox_batch
    ON publisher_outbox (batch_id);

CREATE INDEX idx_publisher_outbox_created_at
    ON publisher_outbox (created_at, status);

-- +goose Down
DROP TABLE IF EXISTS publisher_outbox;
```

**`method_name` 是必填**——便于审计"哪条 API 调用产生了这行"。Replay 故障时按 method_name 过滤排查。

### 状态机

```
pending ──投递成功──→ delivered
   │
   │ Redis/Publish 失败
   ↓
failed ──退避到时──→（重试）──成功──→ delivered
   │                              │
   │ attempt_count > max         失败
   ↓                              ↓
dead_letter（告警）           （继续 retry）
```

### 保留策略

- `delivered` 行保留 7 天
- `dead_letter` 行保留 30 天 + 告警
- 后台 cleanup 任务 DELETE 过期行

---

## 七、Delivery 语义

| 维度 | 保证 |
|---|---|
| 同方法调用内多 op | 严格按 `seq_in_batch` 顺序 |
| op 与 notify | notify 在所有 op 之后；任一 op 失败 → notify 不发 |
| 跨方法调用 | 无顺序保证（调用方有依赖必须放同一方法） |
| 投递语义 | At-least-once；publisher 所有方法的 Redis 写都幂等（HSET / SET / HSETNX / SADD / HDEL / DEL 自带幂等性）|

---

## 八、内部实现示意（不对外暴露）

```go
// publisherImpl.go（仅供参考，外部代码不应依赖此结构）

type publisherImpl struct {
    redis redisclient.Client  // 仅 publisher 持有
    db    *sqlx.DB             // outbox 存储
    cfg   Config
    worker *retryWorker
}

func (p *publisherImpl) PublishKey(ctx context.Context, meta *dataplane.KeyMeta) (BatchID, error) {
    if err := validateKeyMeta(meta); err != nil {
        return uuid.Nil, err  // ErrInvalidArgument: nil / 空字段 / "tk-/sk-" 前缀 / 非 64-hex / 非 UUID v4
    }
    data, err := json.Marshal(meta)
    if err != nil {
        return uuid.Nil, fmt.Errorf("publisher: marshal KeyMeta: %w", err)
    }
    batchID := uuid.New()
    // 注意：PublishKey 只动单元 1 (gw:keymeta)；不动 gw:key_balance（按 §2.3 一方法一单元）
    rows := []outboxRow{
        {Seq: 0, Op: "hset", Key: "gw:keymeta", Field: string(meta.KeyHash), Payload: data},
        {Seq: 1, Op: "publish",
            NotifyChannel: "gw:config:update",
            NotifyMessage: marshalUpdateMsg("key_update", map[string]any{
                "key_hash": string(meta.KeyHash),  // 通知里只带 hash + id，绝不带 raw_key
                "key_id":   string(meta.KeyID),
            }),
        },
    }
    if err := p.insertBatch(ctx, batchID, "PublishKey", rows); err != nil {
        return batchID, fmt.Errorf("%w: %v", ErrOutboxUnavailable, err)
    }
    p.worker.kick(batchID)
    return batchID, nil
}

// 类似地实现其他业务方法 ...

// 后台 worker
func (w *retryWorker) tick(ctx context.Context) {
    rows := w.fetchDue(ctx, w.cfg.BatchPerTick)
    for _, batch := range groupByBatchID(rows) {
        w.deliverBatch(ctx, batch)
    }
}

func (w *retryWorker) deliverBatch(ctx context.Context, rows []outboxRow) {
    for _, row := range rows {
        if row.Op == "publish" {
            if err := w.redis.Publish(ctx, row.NotifyChannel, row.NotifyMessage); err != nil {
                w.markFailed(row.BatchID, err); return
            }
            continue
        }
        if err := w.runRedisOp(ctx, row); err != nil {
            w.markFailed(row.BatchID, err); return
        }
    }
    w.markDelivered(rows[0].BatchID)
}
```

**重点**：业务方法构造 outbox 行的逻辑在 publisher 内部；调用方完全看不见 Redis key 字符串、字段顺序、序列化格式。

---

## 九、配置

```go
type Config struct {
    ScanInterval       time.Duration // worker 扫描周期，默认 1s
    BatchPerTick       int           // 每次扫描最大 batch 数，默认 100
    MaxAttempts        int           // 转 dead_letter 的失败阈值，默认 12
    BaseDelay          time.Duration // 退避起始，默认 1s
    MaxDelay           time.Duration // 退避上限，默认 60s
    DeliveredRetention time.Duration // delivered 保留期，默认 7d
    DeadLetterAlert    func(BatchID, MethodName string, err error)
}
```

---

## 十、可观测

```
publisher_outbox_pending_count{method}     gauge
publisher_outbox_dead_letter_total{method} counter
publisher_outbox_age_seconds{method}       histogram  -- created_at 到 delivered_at
publisher_method_duration_seconds{method}  histogram  -- 同步 API 路径耗时
publisher_redis_op_errors_total{op}        counter
publisher_replay_total{source}             counter
```

### SLO

| 指标 | 目标 |
|---|---|
| 同步 API p99 延迟 | < 20ms（仅一次 PG INSERT batch） |
| End-to-end deliver p99（健康路径） | < 500ms |
| 最早 pending 行的滞留时长 | < 30s |
| Dead-letter 率 | < 0.01% / 日 |

---

## 十一、调用者契约

### 11.1 谁可以调

| 调用方 | 用什么方法 |
|---|---|
| `internal/provisioning/compiler/keymeta.go` | `PublishKey` / `RevokeKey` |
| `internal/provisioning/compiler/routes.go` / `model_topology.go` | `PublishModelTopology` / `DeleteModelTopology` |
| `internal/provisioning/compiler/keypool.go` | `PublishKeyPool` / `DeleteKeyPool` |
| `internal/provisioning/compiler/provider.go` | `PublishProvider` / `DeleteProvider` |
| `internal/provisioning/compiler/platform_config.go` | `PublishPlatformConfig` |
| `internal/billing/consumer/service.go::flipAllowanceForDeduction` | `SetKeyBalance` |
| `internal/billing/balance_service.go::Topup` | `SetKeyBalanceBulk`（tenant 下所有 key 翻 "1"） |
| `internal/provisioning/supply/provider_override_service.go` | `PublishProviderOverride` / `DeleteProviderOverride` |
| `api/ops/*` 紧急运维 | `RevokeKey` / `AddRevokedKey` / `AddBlockedIP` / `Replay` |

### 11.2 谁**不**调

- gateway 数据面任何代码——只读 Redis
- control-server 内部运维流（`gw:ops:rebuild_queue` 等）——内部 message bus，不污染 gateway-facing API

### 11.3 调用者义务

- 调用方拥有完整业务对象（`*dataplane.KeyMeta` / `*dataplane.RouteConfig` / ...）
- 不直接构造 Redis key 字符串、不做 JSON marshal、不写 pub/sub 消息——这是 publisher 内部职责
- 收到 `ErrOutboxUnavailable` 时**必须**中止上游 DB 事务（业务侧改完 DB 但 publisher 没记 outbox = 数据漂移）
- 不应该绕开 publisher 直接 `redisclient.Client.Set` / `.HSet`

---

## 十二、迁移路径

### 第一阶段：新接口实现（不动调用方）

1. 加 migration `publisher_outbox`
2. 实现 10 个原子单元 × {单条 + Bulk + Delete}（共约 25 个业务方法）+ Replay + outbox + retry worker
3. 现有 `Write*` 接口保留为 thin wrapper：内部直接调新业务方法

### 第二阶段：调用方逐个改造（按下表顺序）

| # | 调用方文件 | 改动 |
|---|---|---|
| 1 | `internal/billing/allowance/redis_writer.go` | **删除整个 package**，调用方改调 `publisher.SetKeyBalance` |
| 2 | `internal/provisioning/supply/provider_override_service.go` | 改调 `publisher.PublishProviderOverride` |
| 3 | `internal/provisioning/compiler/*_compiler.go` | 把 `pub.WriteKeyMeta(...)` 改为 `pub.PublishKey(...)` 等业务方法 |
| 4 | `internal/billing/balance_service.go::Topup` | 新增 `pub.SetKeyBalanceBulk` 调用，修 topup 死锁 |

### 第三阶段：清理

- 删 `Publisher` interface 上的 `Write* / Delete*` 旧方法（保留过渡完成）
- 删 `internal/billing/allowance/` 整个 package（其逻辑已合并到 `publisher.SetKeyBalance`）
- 删 `internal/billing/allowance/writer.go` 的 SetNX 原语（不再用）

---

## 十三、验收红线

| ID | 命令 / 标准 | 期望 |
|---|---|---|
| INV-P1 | `grep -rEn "redisclient\.Client" internal/ \| grep -v "internal/publisher\|consumer_redis\|_test"` | 0 命中（除 consumer_redis 走 stream 那一处） |
| INV-P2 | `grep -rEn '"gw:[a-z]' internal/ \| grep -v "internal/publisher\|/_test\|/contracts/"` | 仅剩内部运维流（`gw:ops:*`） |
| INV-P3 | `Publisher` interface 仅含业务方法 + Replay；无 Set/HSet 等原语 | code review |
| INV-P4 | outbox 表 pending+failed 行 24h 内全部 delivered 或 dead_letter | 监控指标 |
| INV-P5 | 同步 API 路径不含 Redis 调用（仅 PG INSERT） | code review + 压测 |
| INV-P6 | `internal/billing/allowance/` package 已删 | 文件不存在 |

---

## 十四、Open Questions

1. **Outbox 是否独立 DB 实例**：当下混在主库；架构图拆 billing/portal/ops 分库时 publisher_outbox 跟谁走？建议跟 portal/billing 同库（写入是 billing/portal 触发）。
2. **Hot-path 优化**：`SetKeyBalance` 在大流量场景每秒数千次 INSERT；考虑 `pgx.CopyFrom` 批量写 + 同步 buffer 小批合并。
3. **多 region**：每 region 一个 publisher 实例 + 各自 outbox + 各自 Redis；control-server 应用层 fanout 到多个 publisher。
4. **dataplane 类型 owner**：publisher 是否变成 `dataplane.*` 类型的唯一定义者？建议是——gateway 侧 `internal/model` 改为引用 / 镜像 publisher 的 `dataplane.*`，让 schema 演化单向流动。

---

## 十六、Schema 与 API 版本控制

**核心问题**：publisher 与 gateway 是两个独立进程、各自迭代发布。任何字段增删、消息形态调整都会引发跨版本兼容问题。本节定义四类版本号 + 它们的演化规则。

### 16.1 四类版本号

| 版本类型 | 字段位置 | 谁决定 | 谁验证 |
|---|---|---|---|
| **Payload schema version** | 每个 `dataplane.*` 类型上的 `SchemaVersion int` 字段（例：`KeyMeta.SchemaVersion`）| publisher 端写入；gateway 端读取时校验 | gateway `internal/configsync` 校验 |
| **Notification envelope version** | pub/sub message JSON 顶层 `"version": int` 字段 | publisher 决定 | gateway subscriber 分支处理 |
| **Publisher Go API version** | Go 接口签名 / 方法集 | publisher 仓库 | go.mod 语义化版本 + 编译期检查 |
| **Outbox row payload version** | outbox 表新增列 `schema_version INT NOT NULL` | publisher 写入时打印 | retry worker / Replay 读取时识别 |

### 16.2 三类兼容性规则

| 规则 | 含义 | 实施 |
|---|---|---|
| **Forward 兼容**（gateway 兼容更新的 publisher）| publisher 加字段 → 老 gateway 必须忽略未知字段 | Go `json.Decode` 默认行为；测试用例显式 cover |
| **Backward 兼容**（publisher 兼容更旧的 gateway）| 字段在过渡期内继续 emit；废弃字段保留 N 个版本周期 | `// Deprecated: use X (since vN)` 注释 + 监控覆盖率 |
| **Breaking change**（破坏式变更）| 字段重命名 / 类型改变 / 必填变更 | 必须走 §16.4 的 dual-write + cutover protocol |

### 16.3 字段演化决策表

| 变更类型 | 是否破坏 | 实施 |
|---|---|---|
| 加 optional 字段（带 `omitempty`） | ❌ | 直接加；bump SchemaVersion patch（1.0 → 1.1） |
| 加 required 字段 | ✅ | 走 dual-write protocol |
| 删字段 | ⚠️ 看用法 | 调用方还在写就是 backward 破坏，等所有调用方移除后才能删 |
| 改字段类型（int → string） | ✅ | 走 dual-write |
| 重命名字段 | ✅ | 走 dual-write |
| 改字段语义（同名同类型但含义变） | ✅ 隐式破坏 | 必须重命名 + dual-write |
| 加方法 | ❌ | 直接加 |
| 删方法 | ✅ | 标 Deprecated → 30 天观察 → 删 |
| 改方法签名 | ✅ | 加 V2 后缀新方法 → 调用方迁移 → 删旧 |

### 16.4 破坏式变更 protocol

每次破坏式变更走以下 5 步，最少 7 天观察窗口：

```
T0    publisher 加新字段 / 新方法 / 新通知 type，同时保留旧
      publisher 写两份：旧字段 + 新字段；发两条通知：旧 type + 新 type
T0+1d gateway 升级到能读两种 schema 的版本
T0+3d 监控 gateway log，确认所有节点已升级，新 schema 路径流量 = 总流量
T0+7d publisher 停写旧字段 / 停发旧通知
T0+8d publisher 删旧字段代码 + bump SchemaVersion major（1.x → 2.0）
```

**不可跳步**——尤其 T0+3d 监控是 hard gate。

### 16.5 Payload schema version 字段

```go
// 所有 dataplane.* 类型必须有这个字段
type KeyMeta struct {
    SchemaVersion int `json:"schema_version"`  // 当前 = 2（V1 是 1，V2 加 HasBalance 后变 2）
    // ...
}
```

**publisher 写入时**：`meta.SchemaVersion = CurrentKeyMetaSchemaVersion`（常量）

**gateway 读取时**：
```go
const MinSupportedKeyMetaSchemaVersion = 2
const MaxSupportedKeyMetaSchemaVersion = 3

if meta.SchemaVersion < MinSupportedKeyMetaSchemaVersion {
    return errors.New("keymeta schema too old; cluster needs publisher upgrade")
}
if meta.SchemaVersion > MaxSupportedKeyMetaSchemaVersion {
    slog.Warn("keymeta schema newer than this gateway expects; reading optional fields only",
        "got", meta.SchemaVersion, "max_known", MaxSupportedKeyMetaSchemaVersion)
    // 仍继续，依靠 JSON forward compat
}
```

### 16.6 Notification envelope version

```json
{
    "version": 2,
    "type": "key_update",
    "key_hash": "abc...",
    "key_id": "...",
    "revision": 42
}
```

| envelope version | 兼容范围 |
|---|---|
| `version` 缺失 / = 1 | 老 publisher 发的；gateway 老逻辑（仅 type + 业务字段）|
| `version` = 2 | 加了 revision / 加了 enriched fields |
| `version` = 3+ | publisher 升级后；gateway 未升时按 v2 解析（向下兼容） |

**调用方**（即 publisher 内部的方法实现）按 method_name 选择最新 envelope version 写入；retry worker 不修改既存 outbox 行的 envelope（保持发出时的语义）。

### 16.7 Publisher Go API 版本

- `internal/publisher` 是 internal package，无独立 go.mod；版本随 control-server 主模块走
- 加方法：不需要任何版本动作
- 改方法签名：加 V2 后缀方法，老方法标 `// Deprecated: use FooV2`
- 删方法：先标 deprecated 30 天 + linter 配置警告，无新调用后删

### 16.8 Outbox payload version

```sql
ALTER TABLE publisher_outbox ADD COLUMN schema_version INT NOT NULL DEFAULT 1;
ALTER TABLE publisher_outbox ADD COLUMN envelope_version INT NOT NULL DEFAULT 1;
```

| 字段 | 含义 |
|---|---|
| `schema_version` | payload 序列化时的 dataplane schema version |
| `envelope_version` | notify_message 的 envelope version |

**Replay 行为**：
- 默认按行存储的 version 原样投递（payload bytes verbatim）
- gateway 仍能解析（forward compat）；新字段缺失就缺失
- 若运维需要 "升级老 outbox 行的 schema 再 Replay"，提供工具 `publisher-replay --upgrade-payload`，读取行 → 反序列化为最新版 dataplane 类型 → 重序列化（仅同 major version 内可做；跨 major 拒绝）

### 16.9 Dataplane 类型同步机制

publisher 持有 `internal/dataplane/*` 类型；gateway 端 `internal/model/*` 与之保持镜像。同步方案三选一：

| 方案 | 优 | 劣 |
|---|---|---|
| **A. 共享 Go module**（提取 `dataplane` 到独立 module，两边 import） | 编译期强制一致；任何字段改动两边同时感知 | 改一处要发 module 版本号；流程重 |
| **B. 镜像 + 契约测试**（手工同步代码 + `schema_contract_test.go` 校验 JSON schema 一致） | 简单；当前已有 schema_contract_test 基础设施 | 易漂移；漏改一边只能测试触发 |
| **C. Code-gen**（从单一 IDL / proto 生成两边代码） | 一致性最强；自动化 | 引入额外构建步骤；调试痛 |

**当前选 B**（既有 schema_contract_test 在跑）；如果未来 type 数量翻倍考虑切 A。

### 16.10 滚动升级场景矩阵

| 场景 | 安全 | 不安全 | 应对 |
|---|---|---|---|
| publisher 先升级，加 optional 字段 | ✅ | — | gateway forward compat 自动处理 |
| publisher 先升级，加 required 字段 | — | ❌ | 走 §16.4 dual-write |
| publisher 先升级，删字段 | ✅（gateway 仍读老字段 = 缺失 → 用默认）| — | 删字段前确认无 gateway 在读 |
| gateway 先升级，期望新字段 | — | ❌（老 publisher 没发） | gateway 必须 fallback：新字段缺失 = 老逻辑 |
| gateway 先升级，停读老字段 | ✅ | — | 老 publisher 继续发也无害 |
| 集群内 gateway 多版本混跑 | ⚠️ 取决于变更类型 | breaking 变更下不安全 | breaking 变更窗口期禁止滚动重启过半 |

### 16.11 验收：契约测试红线

```go
// internal/observe/schema_contract_test.go 需扩展覆盖：
// - 每个 dataplane.* 类型生成的 JSON schema 与 contracts/*.schema.json fixture 一致
// - 兼容性矩阵：用旧 schema fixture 反序列化新版 dataplane.* 类型，必须成功（forward compat）
// - 用新 schema fixture 反序列化旧版 dataplane.* 类型，必须成功（backward compat 同 major 内）
```

| ID | 检查 |
|---|---|
| INV-V1 | 每个 `dataplane.*` 类型有 `SchemaVersion int` 字段 |
| INV-V2 | 每个 notify message 有 `"version"` 顶层字段 |
| INV-V3 | publisher 不直接发 Redis Op 之外的破坏式变更（必须走 §16.4 protocol）|
| INV-V4 | 7 天观察窗口内不允许 publisher 和 gateway 同时 breaking change |
| INV-V5 | 当 outbox 含跨 major version 行时，Replay 默认拒绝（除非 `--allow-cross-version`）|

---

## 十七、调用方事务集成

**问题**：调用方（例 `compiler.CompileKeyMeta`）在一个 PG 事务里改完业务表后调 `publisher.PublishKey`。如何保证"业务变更和 outbox 入队"原子？

### 17.1 选择：同事务 vs 独立事务

| 方案 | 优 | 劣 |
|---|---|---|
| **A. 同事务**（publisher 接受 `*sqlx.Tx` 参数，INSERT outbox 走调用方 tx）| 业务表写 + outbox 写真正原子；崩溃恢复语义干净 | publisher 跟调用方共享连接池负载；接口签名要变 |
| B. 独立事务（publisher 自己开 tx）| 接口简洁 | 业务 commit 后 publisher INSERT 失败 = 业务变更未广播；需补偿 |
| C. 业务侧 outbox（业务表写 + 业务侧 outbox 表写同 tx，再由 worker 转 publisher） | 强一致 + 解耦 | 多一层 outbox |

**选 A**。理由：

- compiler / billing consumer 等核心调用方本来就在事务里
- publisher 加 `WithTx(tx *sqlx.Tx)` 选项；不传则用自己的连接

### 17.2 接口扩展

```go
type Publisher interface {
    PublishKey(ctx context.Context, meta *dataplane.KeyMeta, opts ...Option) (BatchID, error)
    // ...
}

type Option func(*opts)

// WithTx 让 publisher 复用调用方的事务做 outbox INSERT。
// 用法：业务先在 tx 里写业务表 → 同 tx 调 publisher.PublishKey(WithTx(tx)) → 业务 Commit。
// commit 失败 = 业务 + outbox 都回滚；commit 成功 = outbox 已落，worker 接管投递。
func WithTx(tx *sqlx.Tx) Option {
    return func(o *opts) { o.tx = tx }
}
```

### 17.3 不显式传 tx 时的语义

- publisher 自己 `db.Begin → INSERT → Commit`
- 用于不在事务里的简单路径（topup balance flip / ops 紧急封禁等）

### 17.4 调用方约定

调用方必须在 **业务 tx commit 之前** 完成 publisher 调用；commit 失败时 publisher 写入自动跟随回滚。**禁止**：

- 业务 commit 之后才调 publisher（破坏原子）
- 业务 tx 还没 commit 但 publisher 用独立 tx 写 outbox（破坏一致）

---

## 十八、幂等与去重

### 18.1 调用方重复调用

publisher 默认**不**做调用层去重——同一 KeyMeta 调用两次 PublishKey 产生两个 batch，两次 Redis 写。Redis HSET 幂等 = 结果一致，但 notify 发两次（subscriber 多 invalidate 一次）。

通常这不是问题；如果调用方需要去重（例：worker 误重启重发同一编译任务），有两种途径：

#### 18.1.1 调用方层 dedup（推荐）

调用方持有"已编译"标记（例：`compilation_jobs` 表的 `delivered_at`），自己判断是否需要再调。

#### 18.1.2 Publisher 层可选 dedup key

```go
type Option func(*opts)

// WithDedupKey 24 小时内重复 dedup_key 的调用直接返回上一次的 BatchID，
// 不再产生新 outbox 行。
func WithDedupKey(key string) Option { ... }
```

用法：

```go
publisher.PublishKey(ctx, meta, WithDedupKey("keymeta:"+keyHash+":"+revStr))
```

实现：outbox 表加 unique index `(dedup_key)`（partial，where dedup_key IS NOT NULL）；INSERT ON CONFLICT DO NOTHING RETURNING batch_id。

### 18.2 Outbox 内部去重

retry worker 用 `FOR UPDATE SKIP LOCKED`，多实例并行不会重投同一行。**但**网络层重复（client 收到 publish ACK 后断连、server 重连后认为没发） publisher 不感知——依赖订阅端幂等（gateway 配置/keymeta 的 reload 本身幂等）。

---

## 十九、高频路径合并（coalescing）

`SetKeyBalance` 在生产可能每秒数千次（每笔扣减都触发）。同一 keyID 短时间内反复 "1"→"0"→"1" 翻转应该合并最终态写入，避免 outbox 膨胀 + 通知风暴。

### 19.1 合并窗口（可选优化）

```go
type Config struct {
    // ... 既有字段
    CoalesceWindow time.Duration  // 默认 0 = 不合并；常见值 100ms
    CoalesceMethods []string      // 默认 ["SetKeyBalance"]
}
```

- 启用时：publisher 内存维护 per-keyID buffer，CoalesceWindow 内的同一 keyID 翻转**仅最后一次落 outbox**
- 中间状态不落库、不通知
- 关闭时（默认）：每次调用都落 outbox

### 19.2 合并风险

- 中间状态丢失 → BI 报表无法看到 "key 在 X 时刻一度被拒"（影响极小，BI 看趋势不看瞬时）
- 进程崩溃 buffer 丢 → at-least-once 退化为 at-most-once 在该窗口内 → 用最终态校准（下一笔扣减立即翻正确）

**建议 V1 关闭合并**，监控 `publisher_outbox_pending_count{method=SetKeyBalance}` 增长曲线，达阈值再启用。

---

## 二十、跨 Region 部署

### 20.1 拓扑

```
Region A:                    Region B:
  ops-server                   ops-server (备 / 区域路由)
  portal-server                portal-server
  billing/consumer             billing/consumer
       │                              │
       ↓                              ↓
  publisher-A                   publisher-B
       │                              │
       ↓                              ↓
   redis-A                        redis-B
       │                              │
       ↓                              ↓
   gateway-A                     gateway-B
```

### 20.2 关键设计

| 项 | 选择 |
|---|---|
| publisher 实例数 | 每 region 1 个 |
| Outbox 表 | 每 region 一份，**不**跨 region 共享 |
| Redis | 每 region 独立（不做主从跨 WAN） |
| 数据写入 fanout | 应用层每 region 各调一次 publisher；不靠 Redis 复制 |
| 跨 region 一致性 | 最终一致；publisher 互不感知 |

### 20.3 接口形态

publisher 接口不变；上层封装 `MultiRegionPublisher`：

```go
type MultiRegionPublisher struct {
    regions map[string]Publisher  // region_code → publisher
}

func (m *MultiRegionPublisher) PublishKey(ctx, meta, opts...) ([]BatchID, error) {
    // 并发对所有 region 调；任一 region 失败 → 收集错误但不阻塞其他 region
    // 返回每个 region 的 BatchID
}
```

**全失败**才返错；部分失败 → 失败 region 的 outbox 没记 = 业务侧需中止 tx（同 §17 协议）。

### 20.4 Replay 跨 region

每 region 独立 Replay；不存在 "跨 region replay" 概念。

---

## 二十一、错误分类与重试策略

publisher 内部对不同错误采取不同处理：

| 错误类型 | 来源 | 处理 |
|---|---|---|
| **outbox INSERT 失败** | PG | 同步返 `ErrOutboxUnavailable`；调用方决定中止 tx |
| **Redis 网络超时** | redisclient | retry worker 退避重试，attempt_count++ |
| **Redis 集群不可达** | redisclient | 同上 |
| **Redis WRONGTYPE** | redisclient | **直接进 dead_letter**——key 被错误数据污染，retry 无意义；告警人工介入 |
| **Redis OOM (`OOM command not allowed`)** | redisclient | 退避重试（容量恢复后会成功）|
| **pub/sub 网络错误** | redisclient | 退避重试 |
| **pub/sub channel 没订阅者** | Redis 返回 0 | 不算错；记 metric `publisher_notify_no_subscriber_total` |
| **outbox row payload corruption** | （理论上不可能）| 进 dead_letter；告警 |
| **schema version 反序列化失败** | publisher 反序列化老 outbox 行时 | dead_letter；标 `last_error="schema_version_mismatch"` |

### 21.1 退避算法

```
backoff(n) = min(BaseDelay * 2^(n-1), MaxDelay) * jitter(0.8 ~ 1.2)
```

- BaseDelay 默认 1s，MaxDelay 默认 60s
- 12 次尝试覆盖约 15 分钟；超过转 dead_letter
- jitter 防止 Redis 恢复瞬间所有失败 batch 同时打满

### 21.2 Dead-letter 告警钩子

```go
type Config struct {
    DeadLetterAlert func(batchID BatchID, methodName string, lastErr string)
}
```

调用方注册自己的告警通道（Sentry / 钉钉 / PagerDuty）。

---

## 二十二、隐私 / 保留 / 审计

### 22.1 outbox payload 敏感性

`PublishKey` 的 KeyMeta 含 `KeyHash` （sha256，不可逆）+ `Alias` + `AllowedModels` 等。**不**含原始 API key 明文。

`PublishKeyPool` 的 KeyPoolConfig 含 **encrypted** provider API key（KMS 密文）。outbox 落库可接受（密文 + key id 不进库）。

### 22.2 保留窗口

| 表分类 | 保留 |
|---|---|
| `status=delivered` outbox 行 | 默认 7 天，可调 |
| `status=dead_letter` outbox 行 | 默认 30 天；人工处理后手动删 |
| publisher metric / audit log | 90 天 |

### 22.3 审计字段（在 outbox 行）

`method_name` + `created_at` + `batch_id` 已足以审计"何时何调用方推送了什么"。如需更细，可加 `caller_trace_id`：

```sql
ALTER TABLE publisher_outbox ADD COLUMN caller_trace_id TEXT;  -- 可选
```

调用方传 `WithTraceID("...")` 透传到 outbox。

---

## 二十三、网关侧 Tenant / Workspace 业务字段清理清单

按 §2.2 "不在网关数据域" 和 §2.2.1 "V2 strip" ，网关侧 V2 上线前必须删掉以下代码：

### 23.1 Tenant 相关（仅服务于已删除的 TenantBucketChecker）

| # | 文件 | 动作 |
|---|---|---|
| 1 | `internal/auth/tenant_bucket_checker.go` | 删 |
| 2 | `internal/auth/tenant_bucket_checker_test.go` | 删 |
| 3 | `internal/engine/tenant_bucket.go` | 删 |
| 4 | `internal/engine/tenant_bucket_test.go` | 删 |
| 5 | `internal/runtime/tenant_store.go` | 删 |
| 6 | `internal/runtime/tenant_store_test.go` | 删 |
| 7 | `internal/model/tenant.go`（如有）| 删 |
| 8 | `internal/configsync/contracts.go` 的 `KeyTenants` 常量 / `gw:tenants` 引用 | 删 |
| 9 | `cmd/gateway/main.go` 的 TenantBucketChecker 装配（auth chain wiring） | 删 |

### 23.1a 网关零 AccountID 化

按 §2.2.7 ，account 是 billing / 控制面概念，干净网关任何路径都不应消费：

| # | 位置 | 动作 |
|---|---|---|
| 1 | `internal/model.PoolKey.AccountID`（及任何 dataplane.KeyPoolEntry / KeyPoolConfig 上的 AccountID 字段） | 删 |
| 2 | `internal/dispatch/executor.go` 写入 `rc.AccountID` 的逻辑 | 删 |
| 3 | `internal/model.RequestContext.AccountID` 字段 | 删 |
| 4 | `internal/observe.UsageEvent.AccountID` / `account_id` JSON 字段 | 删；下游消费方改用 `upstream_key_id` 反查控制面 |
| 5 | `internal/auth/*` / `internal/dispatch/*` / `internal/routing/*` 任何 account 相关引用 | 删 |
| 6 | KeyPool field 拼接函数（从 `provider:account:model` 改为 `provider:upstream_model`）| 改 |

验收：

```bash
grep -rEn "\b[Aa]ccount[_]?[Ii][Dd]\b|\baccount_id\b" \
    internal/ cmd/ --include="*.go" | grep -v _test.go
# 期望：0 命中
```

下游分析（BI / 报表）需要 account 维度时：从 `UsageEvent.upstream_key_id` JOIN 控制面 `keys` 表 + `provider_accounts` 表反查。

### 23.2 KeyMeta 顶层业务字段（V2 收口到 ScopeAttrs）

| # | 当前字段（gateway internal/model.KeyMeta） | 动作 |
|---|---|---|
| 1 | `WorkspaceID string` | 删；读取者改读 `ScopeAttrs["workspace_id"]` |
| 2 | `WorkspaceAncestors []string` | 删；父策略由控制面编译展开为多条 `Policies` 条目 |
| 3 | `TenantID string` | 删；读取者改读 `ScopeAttrs["tenant_id"]` |
| 4 | `AppID string` | 删；读取者改读 `ScopeAttrs["app_id"]` |
| 5 | `PolicyIDs []string` / `EntitlementID string` / `KeyType string` / `ParentKeyID string` / `ResourceBindings []ResourceBinding` | 删（如果网关代码有引用） |

读取迁移影响的代码（grep 摸底）：
- `internal/auth/*` —— policy/rate checker 取 ScopeID 改从 `EffectivePolicy.ScopeID` 取，不再从 `meta.WorkspaceID` 取
- `internal/observe/*` —— `BuildUsageEvent` 把 `event.workspace_id = meta.ScopeAttrs["workspace_id"]` 等改为 map 取值；事件 schema 保持平面字段（事件层依旧暴露 `workspace_id` 列以供下游分析）
- `internal/dispatch/*` —— 上下文传递剥掉这些字段

### 23.3 验收

```bash
grep -rEn "tenant_bucket|TenantBucket|tenantStore|TenantStore|gw:tenants" internal/ cmd/
# 期望：0 命中

grep -rEn "\bmeta\.(WorkspaceID|WorkspaceAncestors|TenantID|AppID|PolicyIDs|EntitlementID|KeyType|ParentKeyID|ResourceBindings)\b" internal/ cmd/
# 期望：0 命中
```

### 23.4 业务功能去向（不丢功能）

| 原功能 | V2 等价实现 |
|---|---|
| **租户级 RPM/CC 公平桶**（TenantBucketChecker）| 移到 control-server 的预算分配：按 tenant 切配额、耗尽则批量翻该 tenant 名下所有 key 的 `gw:key_balance` 为 `"0"`；不进网关数据面 |
| **Workspace 级 RPM/TPM/CC 限流** | control-plane 给该 workspace 下每个 key 编译时追加一条 `EffectivePolicy{Scope:"workspace", ScopeID:"<workspace_uuid>", ...}`；网关侧无新代码 |
| **父 workspace 策略下放** | 控制面在编译时**展开**：给子 workspace 下的 key 追加每一层 ancestor 的 EffectivePolicy；网关零层级语义 |
| **观测维度 (tenant_id / workspace_id / app_id / department / cost_center)** | 控制面写进 `KeyMeta.ScopeAttrs`；BuildUsageEvent 从 ScopeAttrs 平面化到事件字段 |

---

## 二十五、顺序保证与反序写保护

### 25.1 保证 / 不保证矩阵

| 场景 | 保证 | 说明 |
|---|---|---|
| 同 batch 内 op 间 | ✅ seq_in_batch 严格 | 见 §七 |
| 同 batch op vs notify | ✅ notify 最后 | 见 §七 |
| **同一原子单元跨 batch** | ✅ **revision-gated**（本节）| 写入前比较 `Revision`，仅在不会回退时落 |
| 跨原子单元跨 batch | ❌ 不保证 | 网关容忍瞬态，见 §2.6 |
| Bulk 内部 N 行 | ✅ seq_in_batch | 见 §2.4 |
| 跨 region | ❌ 不保证 | 每 region 独立 outbox，见 §20 |

### 25.2 反序写保护机制

每个**含 value JSON 的原子单元** —— KeyMeta / ModelCatalog / ModelRoute / KeyPool / Provider / PlatformConfig / ProviderOverride —— 的 dataplane payload 必含 `Revision int64` 字段（控制面写入时单调递增，例 unix 微秒）：

```go
type KeyMeta struct {
    SchemaVersion int   `json:"schema_version"`
    Revision      int64 `json:"revision"`        // 单调递增；publisher / gateway 用它做反序写保护
    // ... 其他字段
}
// ModelCatalogEntry / RouteConfig / KeyPoolConfig / ProviderInfo / PlatformConfig / OverrideEntry 同样新增 Revision
```

publisher 落 Redis 时不用裸 `HSET` ，统一用 `HSetIfJSONRevisionGTE`：

```go
// pkg/redisclient.Client 已有：
// 仅当 hash field 中现存 JSON 的 .revision <= 入参 revision 才写
HSetIfJSONRevisionGTE(ctx, key, field, value string, revision int64) (bool, error)
```

返回 `false` 表示"现存值更新，本次跳过"——publisher worker 把该 outbox 行标 `delivered` 并加 metric `publisher_revision_skipped_total`（不算失败，是正常的反序保护）。

### 25.3 KeyBalance 的特殊处理

KeyBalance value 是裸 `"0"` / `"1"` ，没 JSON 能塞 revision。改用 Lua CAS 脚本：

```lua
-- SetKeyBalanceWithRevision(key, field, value, revision)
local key_rev = key .. ":revision"  -- 副表 gw:key_balance:revision
local cur = tonumber(redis.call('HGET', key_rev, ARGV[1])) or 0
local incoming = tonumber(ARGV[3])
if incoming < cur then
    return 0  -- 跳过（老 batch）
end
redis.call('HSET', KEYS[1], ARGV[1], ARGV[2])     -- gw:key_balance
redis.call('HSET', key_rev, ARGV[1], ARGV[3])      -- gw:key_balance:revision
return 1
```

`SetKeyBalance` / `SetKeyBalanceBulk` 入参新增 `revision int64`，由调用方（billing consumer / balance service）按 unix 微秒生成。

修订接口签名：

```go
SetKeyBalance(ctx, id KeyID, hasBalance bool, reason string, revision int64) (BatchID, error)
SetKeyBalanceBulk(ctx, items []KeyBalanceItem, reason string) (BatchID, error)

type KeyBalanceItem struct {
    KeyID      KeyID
    HasBalance bool
    Revision   int64  // 每项独立 revision；批量 topup 通常同一 revision，扣减各自一个
}
```

### 25.4 Set 类单元（RevokedKeys / BlockedIPs）

SADD / SREM 自身**幂等且无序敏感**——一次 SADD 同一 member 写 N 次 = 1 次效果；SADD 后 SREM 与 SREM 后 SADD 顺序无关只看时间点（"最终是否在 Set 里"）。所以这两个单元**不需要 revision**。

风险点：`AddRevokedKey(h)` 失败重试与 `RemoveRevokedKey(h)` 新发交错——会出现"应该被剔除的 key 又回到撤销集合"或反之。规避：

- ops API 层不允许 add + remove 同 key 在 24h 内并发（人工双向操作罕见，DB 层加业务锁即可）
- 自动化路径（compiler 批量重建）使用 `PublishRevokedKeys`（全量覆盖）而非增量 add/remove，自然抹平所有中间态

### 25.5 Revision 字段的生成规则（控制面契约）

| 单元 | Revision 来源 |
|---|---|
| KeyMeta | DB `keys.updated_at_micros`（每次更新自增）|
| KeyBalance | unix 微秒（topup / deduction 发生时间）|
| ModelCatalog / ModelRoute / KeyPool / Provider / PlatformConfig | 各对应 DB 表 `updated_at_micros` |
| ProviderOverride | 对应 `provider_override.updated_at` 微秒化 |

**绝对禁止**用 `time.Now().Unix()`（秒级）做 revision——同一秒内多次更新会撞，导致后者被识别为"非新"跳过。

### 25.6 Pub/Sub Notify 的顺序

Redis Pub/Sub 在单 channel + 单 publisher 进程下保序，但本规范**不依赖** notify 顺序：

- notify 仅作 "可能有更新" 的 cache-invalidate 提示
- 网关收到 notify → 重读 Redis 拿最新值；真值由 Redis 数据本身定义，notify 错过 / 重复 / 乱序都无害
- 这是 Pub/Sub 通常的 best-effort 用法

如果 publisher 进程崩溃后重启，丢失中间窗口的 notify？依赖网关的兜底 polling（每 N 秒全量 reload，详 `internal/runtime`）。

### 25.7 验收红线（补）

| ID | 检查 |
|---|---|
| INV-O1 | `KeyMeta` / `RouteConfig` / `KeyPoolConfig` / `ProviderInfo` / `PlatformConfig` / `OverrideEntry` 类型 struct 含 `Revision int64` 字段 |
| INV-O2 | publisher 所有 HSET-class op 走 `HSetIfJSONRevisionGTE`（grep 无裸 HSET 出现于 publisher 包外）|
| INV-O3 | `SetKeyBalance` 系列方法签名带 `revision int64` 或 `KeyBalanceItem.Revision` |
| INV-O4 | `publisher_revision_skipped_total{method}` metric 暴露（监控反序写发生频率）|
| INV-O5 | Revision 取值统一 unix 微秒（grep 调用方无 `time.Now().Unix()` 充当 Revision 的用法）|

---

## 二十四、数据模型字段词典

**约定**：`[控制]` = 字段值会驱动网关运行时分支；`[值]` = 标识 / 计数 / 时间戳 / 字符串这类纯数据，列名即明意。

### 24.1 KeyMeta

| 字段 | 类别 | 含义 |
|---|---|---|
| `SchemaVersion` | [值] | schema 版本号 |
| `KeyID` | [值] | 内部 UUID v4 |
| `KeyHash` | [值] | HMAC-SHA256 hex |
| `Alias` | [值] | 展示名 |
| `ScopeAttrs` | [值] | map，观测维度透传（workspace_id/tenant_id/app_id/...）|
| **`Status`** | [控制] | 控制 admission：`"active"` → 通过 StatusChecker；`"suspended"` → 拒 `api_key_suspended`；`"expired"` → 拒 `api_key_expired`；`"revoked"` → 拒 `api_key_revoked` |
| `ExpiresAt` | [值] | unix 秒；StatusChecker 用 `now > ExpiresAt` 判过期；0 = 永不 |
| `IPWhitelist` | [值] | 空=不限；非空=IPWhitelistChecker 必含 client IP |
| `AllowedModels` | [值] | 空=全模型；非空=ModelPermissionChecker 必含请求模型 |
| `SSEConcurrency` | [值] | 该 key 同时存活的 SSE 流上限；0=不限 |
| `Policies` | [值] | EffectivePolicy 数组，限流契约 |
| `MaxTokensPerCall` | [值] | 单次请求 token 上限；0=不限 |
| `Guardrails` | [值] | 嵌套 GuardrailPolicy |

### 24.2 EffectivePolicy

| 字段 | 类别 | 含义 |
|---|---|---|
| `Version` / `PolicyID` | [值] | schema 版本 + 控制面策略 ID |
| **`PolicyType`** | [控制] | `"rate"` → 走 FixedWindow（RPM/TPM）；`"concurrency"` → 走并发计数锁 |
| **`ControlSemantic`** | [控制] | `"hard_cutoff"` → 超限直接拒；`"settle_only"` → 不拒，只记数后续结算（control_semantic 仅二态，参 memory）|
| `SubjectSide` | [值] | "user" / "supply"（标识该 policy 属准入侧还是供应商侧）|
| **`Metric`** | [控制] | `"rpm"` → 计请求数；`"tpm"` → 计 token 数；`"cc"` → 计并发占用 |
| **`Scope`** | [控制] | 决定 runtime key 的 scope 段：`"key"` / `"workspace"` / `"tenant"` / `"provider"` / `"provider_account"` 等；网关只用字符串拼 key，不做语义判别 |
| `ScopeID` | [值] | 对应 Scope 的真实 ID，写进 runtime key |
| **`PeriodKind`** | [控制] | `"minute"` → period_id 按分钟切；`"hour"` / `"day"` / `"month"` 类推；`""` → 无周期（concurrency 类不需要）|
| `PeriodID` | [值] | 控制面预先算好的 period 字符串（"2026-05-13T1413" / "2026-05" 等）|
| `Window` | [值] | rate 类窗口字符串（"60s" 等）|
| `LimitValue` | [值] | 阈值 int64 |
| `Unlimited` | [控制] | true → 该条 policy 旁路（不检查不计数）|
| **`EnforcementMode`** | [控制] | `"enforce"` → 超限真拒；`"shadow"` → 只记不拒（灰度新规则用）|
| `Conditions` | [值] | 嵌套 PolicyConditions |
| `RuntimeKeys` | [值] | 嵌套 PolicyRuntimeKeys |
| `Meta` | [值] | map，自由元信息 |

### 24.3 PolicyConditions

| 字段 | 类别 | 含义 |
|---|---|---|
| `Models` / `Providers` / `Protocols` / `CallTypes` | [值] | 各自白名单数组；空 = 不限维度；非空 = 当请求维度落在白名单内才命中本条 policy |
| `EffectiveFrom` / `EffectiveTo` | [值] | RFC3339 时间窗；窗口外该 policy 视为未命中 |

### 24.4 PolicyRuntimeKeys

| 字段 | 类别 | 含义 |
|---|---|---|
| `Family` | [值] | runtime key 前缀（例 `"gw:rate"`）|
| `PendingSuffix` / `SettledSuffix` / `CountSuffix` / `LeaseSuffix` / `MetaSuffix` | [值] | 各阶段子键后缀字符串；网关只做字符串拼接 |

### 24.5 GuardrailPolicy

| 字段 | 类别 | 含义 |
|---|---|---|
| `MaxMessages` | [值] | 请求 body messages 数上限；0=不限 |
| `MaxMaxTokens` | [值] | 请求 `max_tokens` 字段允许的最大值；0=不限 |
| **`AllowTools`** | [控制] | `nil` → 用默认（允许）；`*true` → 显式允许；`*false` → 请求带 `tools` 字段则拒 |
| **`AllowVision`** | [控制] | 同上，针对 vision 内容（image_url 等）|

### 24.6 KeyBalance（双 Hash，无 struct）

| Hash | 字段 | 类别 | 含义 |
|---|---|---|---|
| `gw:key_balance` | value | [控制] | `"1"` → BalanceGate 放行；`"0"` → 拒（403）|
| `gw:key_balance_reason` | value | [值] | 拒因字符串：`"balance_depleted"` / `"key_spend_limit_exhausted"` / `"workspace_budget_exhausted"` / `"manual_freeze"`；echo 到 deny response |

### 24.7 ModelCatalogEntry

| 字段 | 类别 | 含义 |
|---|---|---|
| `ModelID` | [值] | 逻辑模型名（"gpt-4o"）|
| `DisplayName` | [值] | UI / `/v1/models` 展示名 |
| **`Capabilities`** | [控制] | 数组：`"chat"` / `"vision"` / `"tools"` / `"embedding"` / `"streaming"` 等；Planner 用请求内容反推 required → 与本数组求交不为空才候选 |
| `ContextWindow` | [值] | 上下文窗口 token 数 |
| `MaxOutput` | [值] | 输出上限 token 数 |
| `OwnedBy` | [值] | `/v1/models` 的 owner 字段 |

### 24.8 RouteConfig

| 字段 | 类别 | 含义 |
|---|---|---|
| `ModelID` | [值] | 逻辑模型名 |
| `Providers` | [值] | RouteEntry 数组（候选 upstream）|
| `FallbackModel` | [控制] | 非空 + 主模型全候选 503 → Planner 用 FallbackModel 重新 plan 一轮；空 = 不 fallback |
| **`ProviderStrategy`** | [控制] | 选 provider 算法：`"weighted_capacity"` → 按 Weight 加权随机；`"fixed_priority"` → 按 Priority 升序固定挑；空 → 用 PlatformConfig.DefaultProviderStrategy 兜底 |
| `DefaultPolicy` | [值] | 嵌套 RoutePolicyConfig |

### 24.9 RouteEntry

| 字段 | 类别 | 含义 |
|---|---|---|
| `ProviderID` | [值] | 关联 Provider |
| `UpstreamModel` | [值] | 上游真实模型名（azure 用 deployment 名）|
| `Priority` | [值] | 数字越小越先（fixed_priority 用）|
| `Weight` | [值] | 加权（weighted_capacity 用）|
| **`Status`** | [控制] | `"healthy"` → 候选；`"degraded"` → 候选但权重打折（实现可选）；`"circuit_open"` → 直接剔除（熔断中）|
| `APIVersion` | [值] | 例 azure `"2024-02-15-preview"`，adapter 拼 URL 用 |
| `Adapter` | [控制] | 非空 = 覆盖 ProviderInfo.ApiType 推导出的默认 adapter；空 = 走默认 |
| `Tags` | [值] | 自由标签数组 |
| `ComplianceTags` | [值] | 合规标签（与 RoutePolicyConfig 求交用）|
| `Compliance` | [值] | 嵌套 CompliancePolicy |

### 24.10 RoutePolicyConfig

| 字段 | 类别 | 含义 |
|---|---|---|
| `PreferredProviders` | [控制] | 候选中如有这些 provider，优先级提高 |
| `RequiredCapabilities` | [控制] | 候选 ProviderInfo 必须声明这些 capability，否则剔除 |
| `RequiredParams` | [控制] | 候选 provider 必须支持这些请求参数（如 `"tools"`），否则剔除 |
| `ComplianceTags` | [控制] | 候选 RouteEntry.ComplianceTags 必须包含全部，否则剔除 |
| `Compliance` | [控制] | 嵌套 CompliancePolicy 必须匹配 |

### 24.11 CompliancePolicy

| 字段 | 类别 | 含义 |
|---|---|---|
| `Region` | [控制] | 非空 → 候选 RouteEntry 必须声明同 region；空 → 不限 |
| **`ZeroDataRetention`** | [控制] | `nil` → 不限；`*true` → 候选必须声明 ZDR；`*false` → 候选必须非 ZDR（极少见） |
| **`NoTraining`** | [控制] | 同上，针对 "上游不拿请求做训练" |

### 24.12 KeyPoolConfig

| 字段 | 类别 | 含义 |
|---|---|---|
| `ProviderID` | [值] | 一个 provider 唯一一个池 |
| **`Strategy`** | [控制] | 池内 key 选：`"fixed_priority"` → 按 Priority；`"weighted_capacity"` → 按 Weight；`""` → 用 PlatformConfig.DefaultKeyPoolStrategy 兜底 |
| `Keys` | [值] | KeyPoolEntry 数组 |

### 24.13 KeyPoolEntry

| 字段 | 类别 | 含义 |
|---|---|---|
| `KeyID` | [值] | 上游 key 内部 UUID（写进事件）|
| `Alias` | [值] | 备注 |
| **`AllowedModels`** | [控制] | 空 = 该 key 可调该 provider 任意模型；非空 = 必须包含目标 upstream_model 才作候选 |
| `Ciphertext` | [值] | KMS 加密后的上游 API key |
| `Priority` | [值] | fixed_priority 算法用 |
| `Weight` | [值] | weighted_capacity 算法用 |
| `RPMLimit` | [值] | 上游 key 的 RPM 约束（供应商级流控）|
| `TPMLimit` | [值] | 同上 TPM |
| **`Status`** | [控制] | `"healthy"` → 候选；`"rate_limited"` → 临时剔除（等冷却定时器恢复）；`"circuit_open"` → 长期剔除（熔断器开启）|

### 24.14 ProviderInfo

| 字段 | 类别 | 含义 |
|---|---|---|
| `ID` | [值] | UUID（gw:providers field）|
| `Code` | [值] | canonical 小写代码（"openai"），日志 / 展示用 |
| **`ApiType`** | [控制] | 选 adapter：`"openai_compat"` → OpenAI adapter；`"azure_openai"` → Azure adapter（URL 模板）；`"anthropic_messages"` → Anthropic adapter；`"gemini_generate"` → Gemini adapter |
| `Name` | [值] | 展示名 |
| `BaseURL` | [值] | adapter 拼请求 URL 用 |
| **`AuthType`** | [控制] | 拼鉴权头：`"bearer"` → `Authorization: Bearer X`；`"api_key_header"` → `x-api-key` / `api-key`；`"jwt_hs256"` → 签 HS256 JWT；`"google_oauth2"` → 短期 access token |
| **`Status`** | [控制] | `"active"` → 可用；`"maintenance"` → 软下线（Planner 一般不选，仅 ops 紧急路由能落到）；`"disabled"` → 全平台禁用 |

### 24.15 PlatformConfig

| 字段 | 类别 | 含义 |
|---|---|---|
| `PlatformRPM` | [值] | 全平台 RPM 上限 |
| `PlatformCC` | [值] | 全平台并发上限 |
| **`DefaultProviderStrategy`** | [控制] | RouteConfig.ProviderStrategy 为空时兜底（选 provider 算法）——同 24.8 |
| **`DefaultKeyPoolStrategy`** | [控制] | KeyPoolConfig.Strategy 为空时兜底（选 key 算法）——同 24.12 |
| `DefaultRoutePolicy` | [值] | （拟 strip，见上一节讨论；保留中）RoutePolicyConfig，路由策略全平台兜底 |
| `DefaultTimeout` | [值] | 总超时 ms |
| `StreamTimeout` | [值] | SSE 总时长 ms |
| `FirstTokenTimeout` | [值] | TTFB 上限 ms |
| `AttemptTimeoutMs` | [值] | 单次尝试超时 ms |
| `MaxBodySize` | [值] | 请求 body 上限 bytes |
| `MaxFallbackDepth` | [控制] | 0 → 禁 fallback；N → 主 + N 个候选；超过深度 = 直接返主链 503 |
| `ModelLimits` | [值] | json.RawMessage，per-model 限流参数（少用）|
| `DisclosurePolicy` | [值] | 嵌套 |

### 24.16 DisclosurePolicy

| 字段 | 类别 | 含义 |
|---|---|---|
| **`Mode`** | [控制] | `"anonymized"`（默认）→ 全隐藏上游身份（防客户算 markup）；`"debug"` → 全透明（SRE/dev）；`"transparent"` → OpenRouter 风（语义分裂位）；`"custom"` → 用 Overrides 逐字段控制；空字符串按默认 `"anonymized"` 处理 |
| `Overrides` | [值] | 嵌套；仅 Mode=`"custom"` 时生效 |

### 24.17 DisclosureOverrides（仅 Mode="custom"）

| 字段 | 类别 | 含义 |
|---|---|---|
| **`ExposeProviderName`** | [控制] | `nil` → 用预设；`*true` → 响应 header 露 provider name；`*false` → 不露 |
| **`ExposeProviderAccount`** | [控制] | 同上，露不露 provider account ID |
| **`ExposeUpstreamStatus`** | [控制] | 同上，露不露 upstream 真实 HTTP status |
| **`ExposeUpstreamRawBody`** | [控制] | 同上，错误时露不露上游原始 body |
| **`ExposeActualModel`** | [控制] | 同上，露不露 fallback 后真正服务请求的模型 |
| **`PassThroughSystemFingerprint`** | [控制] | 同上，OpenAI 风的 system_fingerprint 透不透 |
| **`ModelFieldStrategy`** | [控制] | 响应 body 的 `model` 字段策略：`"echo_upstream"` → 填上游真名；`"echo_logical"` → 填用户请求的逻辑名；`"redact"` → 隐藏 |

### 24.18 OverrideEntry

| 字段 | 类别 | 含义 |
|---|---|---|
| **`Action`** | [控制] | `"disable"` → 该 scope 从候选剔除；`"pin"` → 强制走 Param.target_scope 指定的另一 scope；`"weight_boost"` → 候选权重 × Param.factor（>1）；`"weight_reduce"` → 候选权重 × Param.factor（<1）|
| `Param` | [值] | action-dependent map：disable 时空；pin 时 `{"target_scope":"..."}`；weight_* 时 `{"factor":1.5}` |
| `EffectiveFrom` | [值] | unix 秒，生效起点 |
| `EffectiveUntil` | [值] | unix 秒；nil = 永久生效直到 publisher 删除 |
| `Reason` | [值] | 触发理由文本 |
| `CreatedBy` | [值] | 触发者（`"system:budget_monitor"` / `"user:<id>"`）|
| `CreatedAt` | [值] | unix 秒，创建时间 |

---

## 十五、关键差异（vs spec v1）

| v1 | v2（本版）|
|---|---|
| 4 个原语方法（Set/SetBatch/Publish/Replay）| 10 原子单元 × {单条 + Bulk + Delete}（≈25 业务方法）+ Replay |
| 调用方传 Redis key 字符串 + 序列化好的 bytes | 调用方传 `*dataplane.KeyMeta` 等领域对象 |
| publisher 不感知业务 | publisher 持有 gateway 数据形态契约 |
| 调用方做 JSON marshal | publisher 做 JSON marshal |
| 调用方构造 notify message | publisher 构造（按方法语义统一）|
| KeyBalance 用 OpHSetNX 暴露给调用方 | 用 `PublishKey`（内部 HSETNX）和 `SetKeyBalance`（HSET 覆盖）两个语义不同的方法分别表达 |

V2 的核心改进：**调用方与 Redis key 形态完全解耦**；publisher 与 gateway 强一致地拥有数据形态契约。
