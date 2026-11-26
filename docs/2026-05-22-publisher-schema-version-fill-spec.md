# Publisher 端 SchemaVersion 填充跨仓 Spec

**日期**:2026-05-22
**目标仓**:`tokenplatform-publisher`
**关联 gateway commit**:`362fe1e feat(configsync): 7 配置域统一补 SchemaVersion 字段`
**关联评审**:`docs/2026-05-22-publisher-gateway-upgrade-compatibility-review.md` P0-2 / P1-3
**类型**:跨仓 followup,需 publisher 仓 PR 配合

---

## 1. 背景

Gateway 仓 Wave A(commit `362fe1e`)给 7 个配置域统一加了 `SchemaVersion int` 字段:

| 域 | 起始版本常量 | gateway 文件 |
|---|---|---|
| `ModelCatalogEntry` | `ModelCatalogEntrySchemaVersion = 1` | `internal/configsync/schema_versions.go` |
| `RouteConfig` | `RouteConfigSchemaVersion = 1` | 同上 |
| `ProviderInfo` | `ProviderInfoSchemaVersion = 1` | 同上 |
| `KeyPoolMeta` | `KeyPoolMetaSchemaVersion = 1` | 同上 |
| `KeyPoolEntry` | `KeyPoolEntrySchemaVersion = 1` | 同上 |
| `PlatformConfig` | `PlatformConfigSchemaVersion = 1` | 同上 |
| `SecurityPolicy` | `SecurityPolicySchemaVersion = 1` | 同上 |

字段是 `json:"schema_version,omitempty"` —— gateway 当前不强求 wire 上一定有它,**publisher 不填也不会破**。这就是这份 spec 的契机:**publisher 是真值源,必须填**,否则将来 schema bump 时 gateway 没法区分 "v1 数据" 和 "v0 历史数据"。

**为什么必须 publisher 来填,不让 gateway 默认补**:
- Gateway 是数据面 reader,默认补 = 它在伪造版本号,等于丢失版本信息
- 真值在控制面,publisher 写时打的版本号才是权威的
- 跟现有 `fillKeyMetaDefaults()`(publisher 仓 `internal/publisher/impl.go:1072` 已在做的 KeyMeta `schema_version` 填充)一个模式

---

## 2. publisher 端需要做什么

### 2.1 对每个域加 fill*Defaults 函数

参考现有 `fillKeyMetaDefaults()` 模式(publisher 仓 `internal/publisher/impl.go:1072-1095`),在每个 `Publish*` / `Publish*Bulk` 函数最开头调:

```go
func (s *Impl) PublishModelCatalog(ctx context.Context, msg UpdateMessage, entry dataplane.ModelCatalogEntry) (int64, error) {
    fillModelCatalogEntryDefaults(&entry)  // ← 这里
    // ... 其余 commitWithRevision 链路不变
}

func fillModelCatalogEntryDefaults(e *dataplane.ModelCatalogEntry) {
    if e.SchemaVersion == 0 {
        e.SchemaVersion = CurrentModelCatalogEntrySchemaVersion
    }
    // ... 其它默认值
}
```

### 2.2 7 个域常量需要的 publisher 端镜像

publisher 仓 `internal/publisher/impl.go` 加常量(数值必须跟 gateway 端 `internal/configsync/schema_versions.go` 完全一致,**永远同步**):

```go
const (
    CurrentModelCatalogEntrySchemaVersion = 1
    CurrentRouteConfigSchemaVersion       = 1
    CurrentProviderInfoSchemaVersion      = 1
    CurrentKeyPoolMetaSchemaVersion       = 1
    CurrentKeyPoolEntrySchemaVersion      = 1
    CurrentPlatformConfigSchemaVersion    = 1
    CurrentSecurityPolicySchemaVersion    = 1
)
```

注释里**必须**写明 "同步 gateway-side `internal/configsync/schema_versions.go`",跟 `CurrentKeyMetaSchemaVersion` 现有注释一个风格。

### 2.3 需要修改的 publisher 公共 API

按 publisher 仓 `internal/publisher/impl.go` 现有 `commitWithRevision` 调用清单,以下方法需要加 `fill*Defaults`:

| Publisher 方法 | 涉及域 | 填充函数 |
|---|---|---|
| `PublishModelCatalog` / `PublishModelCatalogBulk` | ModelCatalogEntry | `fillModelCatalogEntryDefaults` |
| `PublishModelRoute` / `PublishModelRouteBulk` | RouteConfig | `fillRouteConfigDefaults` |
| `PublishProvider` | ProviderInfo | `fillProviderInfoDefaults` |
| `PublishKeyPool` / `PublishKeyPoolBulk` | KeyPoolMeta(整体)+ KeyPoolEntry(每条) | `fillKeyPoolMetaDefaults` + `fillKeyPoolEntryDefaults` |
| `PublishKeyPoolEntry` / `PublishKeyPoolEntryBulk` | KeyPoolEntry | `fillKeyPoolEntryDefaults` |
| `PublishPlatformConfig` | PlatformConfig | `fillPlatformConfigDefaults` |
| `PublishRevokedKeys` / `AddRevokedKey` / `RemoveRevokedKey` / `Bulk` 系列 | SecurityPolicy | 见下 §2.4 |
| `PublishBlockedIPs` / `AddBlockedIP` / `RemoveBlockedIP` / `Bulk` 系列 | SecurityPolicy | 见下 §2.4 |

### 2.4 SecurityPolicy 特殊处理

`gw:revoked_keys` 和 `gw:ip_blocklist` 是 Redis Set 数据结构(member 是单个 key_hash / IP),**不是整体 JSON**。

但 gateway 在 `ReloadSecurity`(`internal/configsync/catalog_loader.go:659`)里把它们重组成一个 `SecurityPolicy{ RevokedKeys, BlockedIPs, SchemaVersion, Revision, UpdatedAt }` struct 给上层用。

所以 `SchemaVersion` / `Revision` 不进 Set member,而是:

**方案 A(推荐)**:publisher 写一个独立的 String key `gw:security:meta` 存这两个标量:
```json
{"schema_version": 1, "revision": 12345, "updated_at": 1716364800}
```
gateway `ReloadSecurity` 读这个 key 来填 SchemaVersion / Revision / UpdatedAt;读不到就视为 v0 历史数据(SchemaVersion=0)。

**方案 B(简化,先不做)**:暂时不在 publisher 侧填,SecurityPolicy 的 SchemaVersion 字段保留但永远为 0,等下次 schema bump 时再补。

**推荐方案 A** —— 跟其它域一致,UpdatedAt 也能从 unix-time 复用过来。

---

## 3. 跨仓发布顺序

**严格按照 gateway-first 顺序**:

1. ✅ **已完成**:gateway 端加 SchemaVersion 字段(omitempty);旧 wire 兼容读 = v0
2. **当前阶段**:gateway/publisher 都没强求 schema_version 在 wire 上,旧 publisher 写的 v0 wire 仍能用
3. **本 spec 落地后**:publisher 开始写 schema_version=1;新 publisher 写的 wire 带版本号,gateway 老版本继续兼容读(omitempty 加自动 decode 0 路径)
4. **未来某次 MAJOR bump 时**:某域 SchemaVersion 升 1 → 2 → gateway reader 加 version-route 分支(从 v0/v1/v2 三态各走对应 decoder);此时 publisher 端 const 必须先升,然后开始写 v2;gateway reader 必须先支持 v1 + v2 双读,再让 publisher 切

**绝对禁止**:publisher 不能先于 gateway 跑在带 v=N 的写入,因为 gateway 旧版本对未知 N 的 forward-compat 路径**目前还没有**(Wave B 待做)。

---

## 4. 验收测试期望

publisher 仓应该至少有以下 7 个测试用例(模式参考现有 `TestFillKeyMetaDefaults_FillsSchemaVersion`):

```go
func TestFillModelCatalogEntryDefaults_FillsSchemaVersion(t *testing.T) {
    e := dataplane.ModelCatalogEntry{ModelID: "m1"}
    fillModelCatalogEntryDefaults(&e)
    if e.SchemaVersion != CurrentModelCatalogEntrySchemaVersion {
        t.Errorf("expected SchemaVersion=%d, got %d", CurrentModelCatalogEntrySchemaVersion, e.SchemaVersion)
    }
}

func TestFillModelCatalogEntryDefaults_DoesNotOverrideCaller(t *testing.T) {
    e := dataplane.ModelCatalogEntry{ModelID: "m1", SchemaVersion: 999}
    fillModelCatalogEntryDefaults(&e)
    if e.SchemaVersion != 999 {
        t.Errorf("caller-provided SchemaVersion=999 must not be overwritten; got %d", e.SchemaVersion)
    }
}
```

7 个域各两条(共 14 用例),确保:
- 字段默认填到 current
- 调用方主动传值不被覆盖(为将来 MAJOR bump 期间 dual-emit 留口子)

---

## 5. publisher 仓 dataplane.* struct 同步

gateway 仓 `internal/configsync/types.go` 加的 `SchemaVersion int` 字段,publisher 仓 `internal/types/dataplane.go`(或等价路径)对应 struct 必须**同步加同名同类型字段**,json tag 完全一致(`json:"schema_version,omitempty"`)。

否则 publisher 序列化时字段会丢,gateway 反序列化全是 0。

---

## 6. 工作量估算

| 任务 | 工作量 |
|---|---|
| publisher 端常量定义 + 7 个 fill*Defaults 函数 | 0.5 人日 |
| dataplane.* struct 加字段 | 0.5 人日 |
| 14 个 fill 单测 | 0.5 人日 |
| SecurityPolicy meta key 方案 A 落地(`gw:security:meta` + ReloadSecurity 改) | **跨仓**;publisher 0.5 人日 + gateway 0.5 人日 |
| 跨仓 review + merge 等待 | 1-2 工作日 |
| **总计** | **2-3 工作日 + 跨仓协同** |

---

## 7. 验收 checklist

- [ ] publisher 仓 `dataplane.*` struct 加字段 + tag 跟 gateway 完全一致
- [ ] publisher 仓 7 个 `fill*Defaults` 函数到位
- [ ] publisher 仓 7 个 `Publish*` 方法在 commitWithRevision 之前调 fill
- [ ] 14 个 fill 单测覆盖默认填 + 不覆盖调用方
- [ ] SecurityPolicy `gw:security:meta` 方案 A 落地(publisher 写 + gateway 读)
- [ ] 跨仓 integration test:publisher 写 → 网关读 → SchemaVersion=1 真的能在 admindebug `/state/*` 看到
- [ ] publisher 仓 `internal/publisher/impl.go` 文件头部加 "同步 gateway-side `internal/configsync/schema_versions.go`" 注释
- [ ] CHANGELOG 标 "config schemas now carry explicit schema_version on the wire (all v1)"

---

## 8. 落地后的下一步(Wave B)

publisher 写带 SchemaVersion 后,gateway 才能进 Wave B(reader 端按 schema_version 路由 decoder + 对未知未来版本的 forward-compat 防御)。Wave B 只有在第一个真 MAJOR bump 时才有实际意义,**当前可以拖到那时再做**(YAGNI)。

---

**referenced from**: `docs/2026-05-22-publisher-gateway-upgrade-compatibility-review.md` §1.bis.5 Phase 1
