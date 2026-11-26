# 三服务部署 Runbook：gateway / publisher / rawbody-consumer

> 日期：2026-05-25
> 适用对象：`tokenplatform-gateway` + `tokenplatform-publisher` + `tokenplatform-rawbody-consumer` 联合上线
> 配套文档：
> - 总纲（思考框架）：`docs/关键文档/企业级Token转发网关上线Checklist_2026-05-22.md`
> - 双仓兼容评审：`docs/2026-05-22-publisher-gateway-upgrade-compatibility-review.md`（如存在）
> - 本文档定位：**执行细表 + 环境变量速查 + 部署架构图**

---

## 1. 部署架构图

```
                         ┌────────────────────────────────────────────────────┐
                         │                 CONTROL PLANE                       │
                         │                                                     │
                         │  ┌───────────┐  Bearer    ┌──────────────────┐    │
                         │  │ user-svc  │───────────▶│                  │    │
                         │  │ billing   │───────────▶│   publisher      │    │
                         │  │ admin     │───────────▶│  (HTTP API +     │    │
                         │  │ sre       │───────────▶│   PG outbox +    │    │
                         │  └───────────┘            │   worker)        │    │
                         │                           │  :80 / :8081     │    │
                         │                           └────────┬─────────┘    │
                         │                                    │              │
                         │                       ┌────────────┴─────────┐    │
                         │                       │                      │    │
                         │                       ▼                      ▼    │
                         │                ┌──────────────┐      ┌────────────┴┐
                         │                │ PostgreSQL   │      │   Redis 7   │
                         │                │ (publisher_  │      │   gw:* keys │
                         │                │  outbox)     │      │  Pub/Sub:   │
                         │                │              │      │  gw:config  │
                         │                └──────────────┘      │  :update    │
                         │                                      │  gw:security│
                         │                                      │  :update    │
                         └────────────────────────────────────── └─────┬───────┘
                                                                       │ subscribe
   ┌─────────────────┐                                                 │ + read
   │  外部客户 SDK   │                                                 │ on hit
   │  (OpenAI /      │                                                 │
   │  Anthropic /    │                  ALB / API Gateway              │
   │  Gemini SDK)    │──── HTTPS ──────────┬───────────────────────────┤
   └─────────────────┘                     │                           │
                                           ▼                           │
                         ┌─────────────────────────────────────┐       │
                         │             DATA PLANE              │       │
                         │  ┌──────────────────────────────┐   │       │
                         │  │  tokenplatform-gateway       │◀──┼───────┘
                         │  │  (N replicas, stateless)     │   │
                         │  │  :80 ingress / :8081 admin   │   │
                         │  │                              │   │
                         │  │  /v1/chat/completions        │   │
                         │  │  /v1/messages                │   │
                         │  │  /v1beta/models/*            │   │
                         │  │  /v1/embeddings, /v1/models  │   │
                         │  │  /health /live /ready        │   │
                         │  │  /metrics (loopback only)    │   │
                         │  └──────┬───────────────────────┘   │
                         │         │                            │
                         │         │ async emit                 │
                         │         ▼                            │
                         │  ┌──────────────┐  ┌──────────────┐  │
                         │  │   Kafka      │  │ PG outbox    │  │
                         │  │ usage_events │  │ (L2 fallback │  │
                         │  │ request_     │  │  自有 DB)    │  │
                         │  │  events      │  └──────────────┘  │
                         │  │ ops_events   │                    │
                         │  │ gw.raw_body  │──────┐             │
                         │  └────┬─────────┘      │             │
                         └───────┼────────────────┼─────────────┘
                                 │                │
                                 │                ▼
                                 │   ┌──────────────────────────┐
                                 │   │ tokenplatform-           │
                                 │   │   rawbody-consumer       │
                                 │   │ (N replicas, stateless)  │
                                 │   │ :8080 /healthz /readyz   │
                                 │   │                          │
                                 │   │ Kafka group:             │
                                 │   │  rawbody-ingest          │
                                 │   └──────┬───────────────────┘
                                 │          │
                                 │          ▼
                                 │   ┌──────────────┐
                                 │   │  PG (raw_    │
                                 │   │  body_events │
                                 │   │  分区表)     │
                                 │   └──────────────┘
                                 │          ▲
                                 │          │ payload>256KB
                                 │          │
                                 ▼          │
                         ┌──────────────────┴───┐
                         │  外部消费者          │
                         │  - billing svc       │
                         │  - 数据分析          │
                         │  - audit             │
                         │                      │
                         │  S3 (raw body 大对象)│
                         └──────────────────────┘

                         ┌──────────────┐
                         │  AWS KMS     │◀── gateway/publisher 启动时解密 keypool
                         └──────────────┘
```

### 数据/控制面分离要点

- **写路径**：上游 client → ALB → gateway → 上游 LLM provider；gateway 异步 emit → Kafka → 下游消费方
- **配置路径**：调用服务 → publisher → PG outbox → worker → Redis（`gw:*` hash + Pub/Sub revision++）→ 所有 gateway 实例订阅 reload
- **关键不变量**：
  - gateway **不**直连业务 PG（仅自有 outbox DB）
  - gateway **不**直连 KMS 控制面（仅运行时解密）
  - gateway **不**写 publisher 拥有的 `gw:*` key（除 `GATEWAY_FLUSH_ON_START` 一次性清理）
- **三个服务都是无状态横向扩展**，状态全部在 PG（3 套独立 DB）+ Redis + Kafka + S3

---

## 2. 环境变量分服务速查

### 2.1 tokenplatform-gateway（数据面）

#### 必填（生产）

| 变量 | 用途 |
|---|---|
| `REDIS_ADDR` | Redis 地址。gateway 启动读 `gw:*` 配置 + 订阅 Pub/Sub |
| `HMAC_SECRET` | 用户 API Key HMAC-SHA256 哈希密钥。**必须与 publisher 字节对齐**，错配 = 全部 key 鉴权失败 |
| `KAFKA_BROKERS` | Kafka broker 列表。生产空 = 退化 LogEmitter（仅日志），不允许 |
| `KAFKA_USAGE_HMAC_REQUIRED` | UsageEvent 签名配置启动硬闸，不是签名开关；生产设为 `true`，`false` + 完整 key pair 仍会签名 |
| `KAFKA_USAGE_HMAC_KEY_ID` / `KAFKA_USAGE_HMAC_SECRET` | 必须成对配置的专用签名材料；不得复用用户鉴权或 KMS secret |
| `KMS_KEY_ID` **或** `KMS_HMAC_SECRET` | 上游 vendor API Key 解密；两者都空 + 非 dev 模式 = 启动 fatal |
| `POSTGRES_DSN` | gateway 自有 outbox DB（L2 可靠性，Kafka 不可用时 fallback） |
| `GATEWAY_ADMIN_SECRET` | `/control/*` 和 `/admindebug/*` Bearer token；未设则这些端点 503 |

#### 可选（有默认）

| 变量 | 默认 | 用途 |
|---|---|---|
| `GATEWAY_CONFIG` | `config/gateway.yaml` | 静态配置文件路径 |
| `KMS_REGION` | `us-east-1` | AWS KMS 区域 |
| `KAFKA_MODE` | `plaintext` | `secure` 时启用 SASL_SSL + SCRAM-SHA-512（MSK） |
| `KAFKA_USERNAME` / `KAFKA_PASSWORD` | — | 仅 `mode=secure` 读 |
| `REDIS_PASSWORD` | — | Redis AUTH（若启用） |
| `LOG_LEVEL` | `debug` | slog 级别（生产建议 `info`） |
| `LOG_FORMAT` | `json` | `json` 或 `console` |
| `NODE_ID` | hostname | 日志上下文标识 |
| `GATEWAY_ENV` | `production` | 环境标签 |

#### 开关类（feature flag，**生产前必须明确状态**）

| 变量 | 默认 | 风险 |
|---|---|---|
| `GATEWAY_DISPATCH_FAST_PATH` | ON | 关 = 同协议透传退化 → P95 显著升高 |
| `GATEWAY_RESPONSES_MODE_HEADER_STRICT` | OFF | ON 时遗留 `X-Gateway-Responses-Mode` header → 400 |
| `GATEWAY_LATENCY_SHADOW_MODE` | `off` | `sample`/`enforce` 时必须设 `GATEWAY_REGION` |
| `GATEWAY_RAW_BODY_CAPTURE_ENABLED` | false | 捕获请求体（**含用户内容**，开启需走法务/合规） |
| `GATEWAY_RAW_BODY_EVENT_ENABLED` | false | 发 RawBodyEvent 到 Kafka `gw.raw_body` |
| `GATEWAY_EVENT_BACKEND` | `kafka` | `redis_streams` 仅用于 local dev |

#### Raw body 外存（payload >256KB 才用到）

| 变量 | 用途 |
|---|---|
| `GATEWAY_RAW_BODY_S3_BUCKET` | 大 payload 存 S3 桶名 |
| `GATEWAY_RAW_BODY_S3_REGION` | S3 region（空走 AWS_REGION / IMDS） |
| `GATEWAY_RAW_BODY_S3_SSE_MODE` | `AES256` 或 `aws:kms` |
| `GATEWAY_RAW_BODY_S3_KMS_KEY_ID` | 仅 `sse_mode=aws:kms` |

#### 严禁生产启用

| 变量 | 风险 |
|---|---|
| `GATEWAY_ALLOW_PLAINTEXT_KEYS=true` | 允许明文上游 API Key，**生产禁用** |
| `GATEWAY_FLUSH_ON_START=true` | 启动清空所有 `gw:*` Redis key，**仅首次部署**，启动后立即移除该 env |
| `GATEWAY_LOOPBACK_TRUST_FORWARDED=true` | 让 `/metrics` `/debug/pprof` 信任 `X-Forwarded-For`，需配合 ALB 严格头过滤 |

---

### 2.2 tokenplatform-publisher（控制面写入网关）

**职责**：网关 Redis（`gw:*` 命名空间）的**唯一写入者**。调用方（user/billing/admin/sre）通过 HTTP API 提交写请求 → 落 PG `publisher_outbox` → worker 异步重试投递到 Redis + INCR revision + PUBLISH 通知 gateway。

#### 必填（生产）

| 变量 | 用途 |
|---|---|
| `PG_DSN` | publisher 自有 PG，存 `publisher_outbox`（重试/审计） |
| `REDIS_ADDR` | 目标 Redis（**与 gateway 同一实例**），写 `gw:*` |
| `CALLERS_JSON` | Bearer token → service identity 映射，JSON 串。形如 `{"billing": {"namespace": "billing", "tokens": ["tok_xxx"]}}` |
| `REDIS_PASSWORD` | Redis AUTH |

#### 可选

| 变量 | 默认 | 用途 |
|---|---|---|
| `HTTP_PORT` | 80 | HTTP 监听 |

#### 静态配置（`config/publisher.cfg`，INI 格式）

| 段 | 字段 | 用途 |
|---|---|---|
| `[http]` | `port` | 同上 |
| `[pg]` | `dsn` | 同上 |
| `[redis]` | `addr/password/db` | 同上 |
| `[worker]` | `scan_interval_ms=1000` | 扫描周期 |
| `[worker]` | `batch_per_tick=100` | 每轮处理上限 |
| `[worker]` | `max_attempts=12` | 投递重试上限（OpIncr/OpPublish） |
| `[worker]` | `base_delay_ms=1000` / `max_delay_ms=60000` | 指数退避 |
| `[worker]` | `delivered_retain_hours=168` | 已送达 7 天后清理 |
| `[worker]` | `dead_letter_retain_hours=720` | 死信 30 天后清理 |
| `[caller:xxx]` | `namespace` / `tokens` | service → namespace（URL 前缀必须匹配） |

#### 路由命名空间

- `/user/api/v1/*` ← user-service
- `/billing/api/v1/*` ← billing-service
- `/admin/api/v1/*` ← admin-service
- `/sre/api/v1/*` ← sre-oncall
- 公开：`/healthz` `/livez` `/readyz` `/metrics`

---

### 2.3 tokenplatform-rawbody-consumer（请求体事件账本）

**职责**：从 Kafka `gw.raw_body` 消费 RawBodyEvent，dedupe 后把**事件元数据**入自有 PG `raw_body_events` 分区表（含 `payload_uri` 指针）。失败入 `gw.raw_body.dlq`。

**payload 落库规则**：
- `payload_storage=inline`（小 body，<256KB） — 解码 base64 + 验 SHA256 + payload 字节直接写 PG `payload_inline` BYTEA。
- `payload_storage=external`（>256KB，存 S3） — **仅落元数据 + `payload_uri`**，payload 字节**不**入 PG。真正消费 payload（审计/重放/RAG/法务）由下游使用方按 URI 自取。Payload 完整性在 **gateway 上传时**由 S3 server-side `ChecksumSHA256` 校验，consumer 不再 fetch & rehash。
- `payload_storage=dropped` — 仅记 failure_reason。

`payload_uri` 失败语义（gateway 端写入，consumer 透传到 PG `failure_reason` 列）：
- `failed:upload_checksum_mismatch` — S3 拒绝 PutObject（checksum 不匹配 / 数据被篡改）
- `failed:s3_access_denied` — IAM / 桶策略阻断
- `failed:s3_put_timeout` — 上传超时或 ctx 取消
- `failed:s3_put_failed` — 其它（dial 错 / 5xx / 通用）
- `failed:external_storage_unwired` — gateway 没接 S3 但收到 external-sized payload（配置 bug）

#### 必填（生产）

| 变量 | 用途 |
|---|---|
| `DATABASE_URL` | consumer 自有 PG（`raw_body_events` 分区表） |
| `KAFKA_BROKERS` | 与 gateway 同一 Kafka 集群 |

#### 可选（有默认）

| 变量 | 默认 | 用途 |
|---|---|---|
| `RAWBODY_SOURCE` | `redis`（**生产改 kafka**） | 消费源 |
| `RAWBODY_TOPIC` | `gw.raw_body` | 主 topic（**必须与 gateway `kafka.raw_body_topic` 一致**） |
| `RAWBODY_DLQ_TOPIC` | `gw.raw_body.dlq` | 失败入 DLQ |
| `RAWBODY_GROUP_ID` | `rawbody-ingest` | 消费组（多实例共享） |
| `RAWBODY_CONSUMER_NAME` | hostname | Redis 消费者名 |
| `KAFKA_MIN_BYTES` / `KAFKA_MAX_BYTES` | 1 / 10MB | 拉取 batch 大小 |
| `RAWBODY_STORE` | `postgres` | `memory` 仅测试 |
| `RAWBODY_OBJECT_FETCHER` | `multi` | 大 payload 拉取器：`multi`(file/http) 或 `s3` |
| `MIGRATIONS_PATH` | `migrations` | SQL 迁移目录 |
| `HTTP_ADDR` | `:8080` | `/healthz` `/readyz` `/metrics` |
| `SHUTDOWN_TIMEOUT` | `10s` | 优雅关闭 |
| `REDIS_URL` / `REDIS_STREAM` / `REDIS_DLQ_STREAM` | — | 仅 `source=redis` 时使用 |

---

## 3. 上线 Checklist（按部署顺序）

### 阶段 0：环境准备（T-3）

- [ ] PG 实例 3 套（publisher / gateway-outbox / rawbody-consumer）— **不要共用 schema**
- [ ] Redis 7 实例（gateway + publisher 共享，单实例或集群）
- [ ] Kafka 集群 + topic 创建：
  - `gateway.usage_events`
  - `gateway.request_events`
  - `gateway.ops_events`
  - `gw.raw_body`
  - `gw.raw_body.dlq`
- [ ] AWS KMS Key + IAM 角色（gateway / publisher 都要解密上游 vendor key）
- [ ] S3 bucket（若启用大 payload）+ 生命周期策略
- [ ] HMAC secret 生成 — 一份共用，分发到 gateway 和 publisher（走 Secret Manager 注入）

### 阶段 1：publisher 先上（控制面）

- [ ] PG 迁移到最新（`migrations/0004_actor_id.up.sql`）
- [ ] env 全配齐：`PG_DSN` / `REDIS_ADDR` / `CALLERS_JSON` / `REDIS_PASSWORD`
- [ ] `CALLERS_JSON` 含所有调用方 token（user/billing/admin/sre）
- [ ] `/readyz` 返回 200
- [ ] 用 admin token 写一条 model_catalog 测试，验证：
  - Redis `gw:model_catalog` hash 出现
  - `gw:config:rev:topology` INCR
  - Pub/Sub `gw:config:update` 收到消息

### 阶段 2：rawbody-consumer 上（下游消费方先就位，避免 topic 堆积）

- [ ] PG 迁移到最新
- [ ] env：`DATABASE_URL` / `KAFKA_BROKERS` / `RAWBODY_SOURCE=kafka`
- [ ] topic `gw.raw_body` + `gw.raw_body.dlq` 已创建（gateway 还没开 raw body 开关，consumer 先空跑无害）
- [ ] `/readyz` 200 + DB ping ok
- [ ] 消费组 `rawbody-ingest` 在 Kafka 端可见，lag = 0

### 阶段 3：gateway 上（最后上线）

- [ ] gateway-outbox PG 已创建（启动会自动跑 migration）
- [ ] **首次部署**设 `GATEWAY_FLUSH_ON_START=true`（清空遗留 `gw:*` key），启动成功后**立即从 env 移除**重启
- [ ] env 必填齐：`REDIS_ADDR` / `HMAC_SECRET`（**与 publisher 一致**）/ `KAFKA_BROKERS` / `KAFKA_USAGE_HMAC_REQUIRED=true` / `KAFKA_USAGE_HMAC_KEY_ID` / `KAFKA_USAGE_HMAC_SECRET` / `KMS_KEY_ID` / `POSTGRES_DSN` / `GATEWAY_ADMIN_SECRET`
- [ ] `KAFKA_MODE=secure` 时确认 `KAFKA_USERNAME/PASSWORD` 走 Secret Manager 注入
- [ ] feature flag 显式声明：
  - `GATEWAY_DISPATCH_FAST_PATH=true`
  - raw body 相关默认全关
- [ ] `/ready` 200（要 catalog + keypool 都加载非空才开）
- [ ] `/health` `/live` 200
- [ ] 跑 smoke：1 个 openai 主力模型 + 1 个 anthropic + 1 个 gemini，非流式 + SSE 各一发
- [ ] 验证 publisher kill keypool entry → gateway 30s 内感知（看 `gw:config:rev:credential` 是否 INCR）
- [ ] 验证 Kafka 收到 1 条 UsageEvent + 1 条 RequestEvent，可按 request_id join
- [ ] `/metrics` 仅 loopback / 内网可达，外网 403

### 阶段 4：开 raw body（独立灰度）

- [ ] gateway env 加：
  - `GATEWAY_RAW_BODY_EVENT_ENABLED=true`
  - `GATEWAY_RAW_BODY_CAPTURE_ENABLED=true`
- [ ] 验证 rawbody-consumer 的 lag 正常消费
- [ ] PG `raw_body_events` 有行写入
- [ ] SHA256 校验失败率监控（应该 0）

### 阶段 5：观察窗口

- [ ] T+30min：5xx / p99 / fallback 率无异常
- [ ] T+1d：每个主力 provider 跑过真实流量
- [ ] T+7d：内存稳定、Redis 无异常 key 增长

---

## 4. 常见踩坑（部署前 review）

1. **HMAC_SECRET 不一致**：gateway 与 publisher 必须字节对齐，差一个空格全部 key 鉴权失败 — 走 Secret Manager 统一注入。
2. **gateway 不写 `gw:*` key**：除非 `GATEWAY_FLUSH_ON_START` 一次性清理，否则 gateway 永远不应该写 publisher 命名空间。写 Redis 必须带 TTL。
3. **`KMS_KEY_ID` vs `KMS_HMAC_SECRET` 优先级**：两者都设时 KMS 赢，HMAC 被静默忽略 — 回归测试环境想用 HMAC 必须清空 `KMS_KEY_ID`。
4. **Kafka `mode=secure` 切换**：YAML 改一行 + 重启，但 SASL 凭证必须先在 MSK 端建好。
5. **rawbody-consumer 先于 gateway raw body 开关上**：否则 gateway 开了开关但 consumer 没起，Kafka topic `gw.raw_body` 会堆积。
6. **publisher 的 token 轮换**：`CALLERS_JSON` 里 tokens 是数组支持热轮换，但发布前要确认每个调用方都已升级到新 token。

---

## 5. 回滚原则

| 场景 | 动作 | 是否可逆 |
|---|---|---|
| gateway 代码回滚 | 仅可直接滚回仍支持 Usage HMAC v1 的稳定 SHA；回滚到 pre-HMAC 版本必须执行下一行的跨服务流程 | 可逆 |
| gateway 回滚到 pre-HMAC 版本 | 先 stop/drain Billing consumer，将全量 Billing 显式切为 HMAC `shadow` 并整体重启，再回滚 Gateway；恢复签名覆盖并确认旧 producer 为零后，才能在下一次 stop/drain 边界重回 `required` | 可逆，但必须跨服务编排 |
| gateway feature flag 误开 | env 改回默认 + 滚动重启 | 可逆 |
| publisher 写错数据 | 用 publisher API 反向写覆盖（不是删 Redis key） | 可逆 |
| Redis schema 变更（如 `api_type` → `api_types`） | 必须 lockstep；publisher 回滚 + gateway 回滚 | 半可逆 |
| PG migration（任一服务） | 走 down migration，**提前在 staging 演练过** | 视 migration 而定 |
| KMS 密钥轮换 | 新旧密钥并行解密窗口，**不可仅靠 rollback** | 不可逆，仅向前修 |
| Kafka topic schema 漂移（UsageEvent 字段） | 消费方先适配新旧两版，**不可硬切** | 半可逆 |

**立即回滚触发器**（任一满足）：
- 5xx 超过基线 3 倍并持续 5 分钟
- p99 超过基线 100% 并持续 5 分钟
- 持续 panic / crash loop
- Kafka 写失败且 outbox 持续堆积
- 主力 provider 成功率显著下降
- key revoke / auth / routing 出现安全级错误

---

## 6. 与其他文档的分工

| 文档 | 定位 |
|---|---|
| `docs/关键文档/企业级Token转发网关上线Checklist_2026-05-22.md` | **总纲**，思考框架 + 8 维度 + 发布等级 |
| `docs/2026-05-22-publisher-gateway-deployment-checklist.xlsx` | 双仓发布执行表（Excel） |
| `docs/2026-05-22-publisher-gateway-upgrade-compatibility-review.md` | schema / mixed-version 兼容评审 |
| `docs/首发排障日志Checklist_2026-05-08.md`（如存在） | 线上故障排查 |
| `docs/2026-05-18-multi-region-deployment-design.md`（如存在） | 多 region 发布架构 |
| **本文档** | **三服务执行细表**：架构图 + env 速查 + 部署顺序 |

使用顺序：

1. 先用总纲判断发布范围 / 等级 / 节奏
2. 再用本文档对照 env + 按阶段执行
3. 涉及 schema / mixed-version 先看兼容评审
4. 出故障切排障 checklist
