package configsync

// Redis key 规范。
// 所有 Hash 类型：启动用 HGETALL 批量加载，增量用 HGET/HSET/HDEL。
// 所有 String 类型：启动用 GET，更新用 SET。
// 控制面写入，网关只读。
const (
	// gw:keymeta — Hash
	// field = key_hash (SHA256 of client API key)
	// value = JSON(KeyMeta)
	// 热路径：每请求 HGET（LRU miss 时回源）
	KeyKeymeta = "gw:keymeta"

	// gw:tenants removed (publisher V2 spec §23.1 — tenant projection no
	// longer materialized on the gateway side; tenant-level fairness moved
	// to control-plane budget allocation flipping per-key gw:key_balance).

	// gw:model_catalog — Hash
	// field = logical_model_id (如 "gpt-4o", "claude-3-5-sonnet")
	// value = JSON(ModelCatalogEntry) — 模型元信息（capabilities, context_window, max_output 等）
	// 启动：HGETALL 预热
	KeyModelCatalog = "gw:model_catalog"

	// gw:routes — Hash
	// field = logical_model_id
	// value = JSON(RouteConfig) — 该模型的路由配置（可用 Provider 列表、权重、优先级、Fallback）
	// 启动：HGETALL
	KeyRoutes = "gw:routes"

	// gw:providers — Hash
	// field = provider_id (如 "openai", "anthropic", "deepseek")
	// value = JSON(ProviderInfo) — Provider 基础信息（base_url, auth_type, status）
	// 启动：HGETALL
	KeyProviders = "gw:providers"

	// gw:keypool:{provider_id} — Hash, one per provider
	// field = key_id
	// value = JSON(KeyPoolEntry) — 单条上游 key 的运行时元数据
	// 启动：先 SCAN 找出 gw:keypool:* 所有 key,再每个 HGETALL
	// 增量:HSET/HDEL gw:keypool:{provider_id} {key_id}
	// 拆分原因:每条 key 独立生命周期(启停/限流/优先级),整池 JSON 模型导致
	// 单条变更要 R-M-W 整池,引发 caller 端 lost-update。publisher V2 改为
	// per-entry HASH 字段,跟 gw:keymeta 形态对齐。
	KeyKeyPoolPrefix = "gw:keypool:"

	// gw:keypool_meta — Hash
	// field = provider_id
	// value = JSON(KeyPoolMeta) — 池级元数据(Strategy + Revision)
	// 启动：HGETALL
	// 增量:HSET gw:keypool_meta {provider_id}
	KeyKeyPoolMeta = "gw:keypool_meta"

	// gw:platform:config — String
	// value = JSON(PlatformConfig) — 平台全局参数（限额、默认路由策略、默认 markup 等）
	// 启动：GET
	KeyPlatformConfig = "gw:platform:config"

	// gw:product_policies — Hash
	// field = product_id
	// value = JSON(ProductRuntimePolicy) — product-level route_graph policy.
	// Startup uses HGETALL; hot reload refreshes the whole hash so
	// route_graph reference validation can be applied atomically.
	KeyProductPolicies = "gw:product_policies"

	// gw:revoked_keys — Set
	// member = key_hash (64-hex)
	// Publisher SADD/SREM 个别 hash；网关 SMEMBERS 整个 Set 装入 SecurityPolicy.RevokedKeys。
	// 增量通过独立高优 Pub/Sub 通道 gw:security:update。
	// 取代旧 gw:security:policy String JSON 单整片读路径（T44 切换 2026-05-15）。
	KeyRevokedKeys = "gw:revoked_keys"

	// gw:ip_blocklist — Set
	// member = IP / CIDR string
	// 同上：Publisher SADD/SREM，网关 SMEMBERS。
	KeyIPBlocklist = "gw:ip_blocklist"

	// gw:security:policy — String (deprecated, T50 一并删除)
	// 旧版本的 SecurityPolicy 整片 JSON：{revoked_keys[], blocked_ips[], updated_at}。
	// Publisher V2 已切到 gw:revoked_keys + gw:ip_blocklist 两个 Set；T44 起 gateway
	// 不再读这个 String key。保留常量是为了 T50 双写期 / 旧节点回滚兜底。
	KeySecurityPolicy = "gw:security:policy"

	// 低频配置 revision 水位。控制面每次提交对应配置域时单调递增。
	KeyTopologyRevision   = "gw:config:rev:topology"   // model_catalog + routes + providers
	KeyCredentialRevision = "gw:config:rev:credential" // keypool
	KeyPlatformRevision   = "gw:config:rev:platform"   // platform config
	KeySecurityRevision   = "gw:config:rev:security"   // security policy

	// Pub/Sub 频道
	ChannelConfigUpdate   = "gw:config:update"   // 常规配置更新通知
	ChannelSecurityUpdate = "gw:security:update" // 安全策略高优通道（P0 级别）
)

// KeyPoolKey assembles "gw:keypool:{provider_id}" — the Redis Hash that
// holds every key entry for one provider, keyed by key_id.
func KeyPoolKey(providerID string) string {
	return KeyKeyPoolPrefix + providerID
}
