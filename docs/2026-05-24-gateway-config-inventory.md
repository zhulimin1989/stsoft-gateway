# 网关配置盘点

> 日期：2026-05-24
> 范围：tokenplatform-gateway HEAD = `7dbe43f`
> 用途：上线前 deployment checklist 的配置部分基线 + 新人快速理解全部 knobs

---

## 1. 配置总览

| 维度 | 数量 |
|---|---|
| YAML 静态配置文件 | 4 份 |
| YAML 顶层 section | 13 |
| YAML leaf 配置项 | 115 |
| YAML `${VAR}` 引用 env 变量 | 13 |
| 代码直接 `os.Getenv` 引用的 env 变量 | 30 |
| **独立 env 变量总数** | **43** |

---

## 2. YAML 静态配置

### 2.1 配置文件清单（按部署环境）

| 文件 | 用途 |
|---|---|
| `config/gateway.yaml` | 生产默认（269 行，13 section / 112 leaf） |
| `config/gateway.local.yaml` | 本地开发 |
| `config/gateway.mock.yaml` | mock 测试（mockllm 上游 + 简化连接）|
| `config/gateway.wsl.yaml` | WSL 环境 |

通过环境变量 `GATEWAY_CONFIG=<path>` 选择加载哪份；不设默认 `./config/gateway.yaml`。

### 2.2 顶层 section（13）

| section | 含义 |
|---|---|
| `log_level` | slog 级别 (debug/info/warn/error) |
| `server` | HTTP 端口 + 超时 + max header / admin_port |
| `redis` | Redis 连接 + 每调用 timeout |
| `postgres` | L2 outbox + migration DSN |
| `events` | 事件后端 backend / raw_body 采集 + 外存配置 |
| `kafka` | broker + SASL/SCRAM + topics + batch |
| `kms` | 上游 key 加解密（AWS KMS 或本地 HMAC）|
| `upstream` | 默认上游 timeout + base_url |
| `limits` | 入站 body size + local QPS |
| `provider_cc` | provider 并发公平分配（min_per_key 等）|
| `auth` | HMAC + pre-auth IP rate / abuse / idempotency |
| `circuit_breaker` | 3 层 scoped CB（key_route / provider_model / provider_endpoint）|
| `platform` | 平台默认策略（rpm/cc/strategy/超时/重试预算/route_policy/disclosure_mode）|

### 2.3 yaml 中以 `${VAR}` 形式引用的 env（13 个，都是凭据 / 连接信息或安全开关）

| 变量 | 用途 | 必填性 |
|---|---|---|
| `HMAC_SECRET` | 用户 API Key HMAC 签名密钥（跟 control-server 对齐）| **生产必填**，启动 fatal |
| `KMS_KEY_ID` | AWS KMS Key ID（上游 key 加解密）| KMS 二选一 |
| `KMS_HMAC_SECRET` | 本地 KMS HMAC mode（替代 AWS）| KMS 二选一 |
| `REDIS_ADDR` | Redis 地址 | **必填** |
| `REDIS_PASSWORD` | Redis AUTH 密码 | Redis 启 AUTH 时必填 |
| `POSTGRES_DSN` | PG DSN（L2 outbox + 启动 migration）| 生产必填，缺失则 outbox 关闭 |
| `KAFKA_BROKERS` | Kafka brokers 逗号分隔列表 | 生产必填，缺失则事件降级 LogEmitter |
| `KAFKA_MODE` | `plaintext` / `secure` (SASL_SSL+SCRAM) | 看 Kafka 部署 |
| `KAFKA_USERNAME` | SASL SCRAM 用户名 | mode=secure 时必填 |
| `KAFKA_PASSWORD` | SASL SCRAM 密码 | mode=secure 时必填 |
| `KAFKA_USAGE_HMAC_REQUIRED` | UsageEvent 签名配置启动硬闸（不是签名开关） | 生产目标值 `true`；`false` + 完整 key pair 仍会签名，只有 key pair 同时为空才保持 unsigned |
| `KAFKA_USAGE_HMAC_KEY_ID` | UsageEvent 签名密钥标识 | 与 secret 必须成对配置；仅限 `[A-Za-z0-9._-]`，长度 1–64 |
| `KAFKA_USAGE_HMAC_SECRET` | UsageEvent HMAC-SHA256 专用密钥 | 与 key id 必须成对配置；32–4096 UTF-8 bytes，首尾空白报错且不做 trim；不得复用 `HMAC_SECRET` / `KMS_HMAC_SECRET` |

机制（`internal/infra/config.go:566-578`）：yaml 解析前用正则 `\$\{(\w+)\}` 一次性展开。**未设置的 env 解析为空字符串**（非保留 `${VAR}` 字面值）；空字符串安全性由各字段单独 post-load 校验（`HMAC_SECRET` 等空值会 fatal）。

---

## 3. 代码直接 `os.Getenv` 引用的 env（30 个）

按功能分类：

### 3.1 启动 / 部署元信息（4）

| 变量 | 用途 |
|---|---|
| `GATEWAY_CONFIG` | yaml 路径（默认 `./config/gateway.yaml`）|
| `GATEWAY_ENV` | 环境名（dev / staging / prod）—— 影响 mock 禁用、debug 路径 |
| `GATEWAY_REGION` | 进程 region 标识 → event.Decision.Region |
| `GATEWAY_STARTUP_TIMEOUT_SEC` | 启动各组件初始化 timeout |

### 3.2 日志（3）

| 变量 | 用途 |
|---|---|
| `LOG_LEVEL` | 覆盖 yaml `log_level` |
| `LOG_FORMAT` | text / json |
| `GATEWAY_LOG_BUFFER` | log buffered IO 字节数 |

### 3.3 节点身份（1）

| 变量 | 用途 |
|---|---|
| `NODE_ID` | 多实例标识（auth_health Redis marker 用、事件溯源用）|

### 3.4 安全凭据（1）

| 变量 | 用途 |
|---|---|
| `GATEWAY_ADMIN_SECRET` | admin debug 接口鉴权 token |

### 3.5 RawBody 采集（覆盖 yaml）（8）

| 变量 | 用途 |
|---|---|
| `GATEWAY_RAW_BODY_CAPTURE_ENABLED` | 是否采集 raw body（含用户内容）|
| `GATEWAY_RAW_BODY_EVENT_ENABLED` | 是否 emit RawBodyEvent 到 Kafka |
| `GATEWAY_RAW_BODY_EXTERNAL_DIR` | 本地文件外存目录（dev fallback）|
| `GATEWAY_RAW_BODY_S3_BUCKET` | S3 桶名（生产）|
| `GATEWAY_RAW_BODY_S3_REGION` | S3 区域 |
| `GATEWAY_RAW_BODY_S3_PREFIX` | key 前缀 |
| `GATEWAY_RAW_BODY_S3_SSE_MODE` | `""` / `AES256` / `aws:kms` |
| `GATEWAY_RAW_BODY_S3_KMS_KEY_ID` | sse_mode=aws:kms 时的 KMS key |

S3 桶 > 本地目录 > "failed:external_storage_unwired" 占位（三段式 fallback）。

### 3.6 事件后端（1）

| 变量 | 用途 |
|---|---|
| `GATEWAY_EVENT_BACKEND` | 覆盖 yaml `events.backend`：`kafka` / `redis_streams` |

注：`redis_streams` 后端在 Phase 7B 已删除（2026-05-24），目前实际行为是落回 `LogEmitter`。

### 3.7 性能 / 行为开关（3）

| 变量 | 用途 |
|---|---|
| `GATEWAY_DISPATCH_FAST_PATH` | 同协议零拷贝转发开关（默认 on；`0/false/no/off` 关闭）|
| `GATEWAY_EMIT_RECORDER_CAP` | event 录制器内存上限 |
| `GATEWAY_LATENCY_SHADOW_MODE` | 路由延迟 shadow 模式 |

### 3.8 协议严格模式（1）

| 变量 | 用途 |
|---|---|
| `GATEWAY_RESPONSES_MODE_HEADER_STRICT` | legacy `X-Gateway-Responses-Mode` header 是否拒绝 |

注:`GATEWAY_RESPONSES_COMPATIBLE_STRICT` 已于 2026-05-26 移除,Compatible 路径下真 stateful 字段(`previous_response_id`/`store`/`truncation`)永久 400 `responses_native_required`。

### 3.9 dev / 兼容兜底（6）

| 变量 | 用途 |
|---|---|
| `GATEWAY_LOOPBACK_TRUST_FORWARDED` | 本机 loopback 信任 `X-Forwarded-*` |
| `GATEWAY_FLUSH_ON_START` | 启动时刷一次缓存 |
| `GATEWAY_ALLOW_PLAINTEXT_KEYS` | KMS 全空时是否允许明文 PoolKey（仅 dev）|
| `GATEWAY_MOCK_ENABLED` | mockllm 集成开关 |
| `GATEWAY_MOCK_MODE` | mock 行为模式 |
| `GATEWAY_MOCK_FORBID_IN_PROD` | prod 禁用 mock（默认行为）|

### 3.10 admindebug（4）

| 变量 | 用途 |
|---|---|
| `GATEWAY_DEBUG_UI` | admin debug UI 启用 |
| `GATEWAY_DEBUG_ALLOW_WRITES` | UI 是否允许写操作 |
| `GATEWAY_DEBUG_PUBLISHER_URL` | UI 跳转 publisher 地址 |
| `GATEWAY_DEBUG_PUBLISHER_TOKEN` | UI 调用 publisher 凭据 |
| `GATEWAY_DEBUG_PUBLISHER_PG_DSN` | UI 直查 publisher PG（高敏感，不该在 prod 设）|

### 3.11 mockllm 进程（1）

| 变量 | 用途 |
|---|---|
| `MOCKLLM_PORT` | mockllm 进程监听端口 |

---

## 4. 生产部署最小 env 集（启动可用）

```bash
# === 必填（缺一启动 fatal）===
HMAC_SECRET=<32+ bytes>             # 跟 control-server 对齐
REDIS_ADDR=redis.prod.internal:6379

# KMS 二选一（都缺启动 fatal，除非 GATEWAY_ALLOW_PLAINTEXT_KEYS=true）
KMS_KEY_ID=<aws-kms-key-arn>        # 走 AWS KMS（生产推荐）
# 或
KMS_HMAC_SECRET=<32+ bytes>         # 走本地 HMAC（跨 VPC 测试）

# === 强烈推荐（缺失静默降级）===
POSTGRES_DSN=postgres://...         # 缺 → L2 outbox 关闭，Kafka 失败丢事件
KAFKA_BROKERS=msk1.aws.amazon:9092,msk2.aws.amazon:9092
KAFKA_MODE=secure                   # MSK 多 VPC 私有连接
KAFKA_USERNAME=<scram-user>
KAFKA_PASSWORD=<scram-pwd>
KAFKA_USAGE_HMAC_REQUIRED=true      # 生产配置硬闸；false + 完整 key pair 仍会签名
KAFKA_USAGE_HMAC_KEY_ID=usage-prod-a
KAFKA_USAGE_HMAC_SECRET=<dedicated-32+-byte-secret>
REDIS_PASSWORD=<redis-pwd>          # Redis AUTH 启用时

# === 部署可选 ===
GATEWAY_CONFIG=/etc/gateway/gateway.yaml  # 默认 ./config/gateway.yaml
GATEWAY_ENV=prod
GATEWAY_REGION=us-east-1
NODE_ID=$HOSTNAME                   # 多实例时填，便于事件溯源
GATEWAY_ADMIN_SECRET=<random>       # admin debug 接口启用
LOG_LEVEL=info                      # 默认 debug（yaml）；prod 降为 info 节省日志

# === RawBody（按需）===
GATEWAY_RAW_BODY_CAPTURE_ENABLED=true
GATEWAY_RAW_BODY_EVENT_ENABLED=true
GATEWAY_RAW_BODY_S3_BUCKET=gateway-raw-body-prod
GATEWAY_RAW_BODY_S3_REGION=us-east-1
GATEWAY_RAW_BODY_S3_SSE_MODE=AES256
```

完整 deployment checklist：`docs/2026-05-22-publisher-gateway-deployment-checklist.md`（未 track 在 working tree）。

---

## 5. 配置变更 / 演化纪律

1. **yaml 字段增删** → 必须改 `internal/infra/config.go` Config struct + 跑 `go test ./internal/infra/...` 校验默认值
2. **env 变量增加** → 必须在本文档 §3 / §4 补条目；prod 部署需在 deploy yaml 同步
3. **`${VAR}` 跟代码 `os.Getenv` 双向覆盖关系** → 在字段注释里写清楚谁优先（当前规则：yaml 加载完后代码 `os.Getenv` 可覆盖；空字符串等同未设置）
4. **凭据类 env**（HMAC_SECRET / KMS_HMAC_SECRET / KAFKA_PASSWORD / REDIS_PASSWORD 等）禁止落 yaml 字面量，必须走 `${VAR}` + 部署期注入

---

## 附录 A — 快速查询命令

```bash
# yaml leaf 字段数
grep -E '^\s+[a-z_]+:' config/gateway.yaml | grep -v '^\s*#' | wc -l

# yaml 中所有 ${VAR}
grep -oE '\$\{[A-Z_]+\}' config/gateway.yaml | sort -u

# 代码中所有 os.Getenv
grep -rn 'os\.Getenv\|os\.LookupEnv' --include='*.go' cmd/ internal/ \
  | grep -v _test.go \
  | grep -oE 'os\.(Getenv|LookupEnv)\("[A-Z_]+"' \
  | awk -F'"' '{print $2}' | sort -u
```
