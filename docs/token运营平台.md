# 企业级 Token 转发平台——进度汇报

> 汇报日期：2026-04-30  
> 涉及仓库：tokenplatform-gateway / tokenplatform-control-server / tokenplatform-control-frontend

---

## 一、项目概述

企业级 LLM Token 运营平台，提供统一的模型调用网关与管理控制面。

**核心价值**
- 企业统一接入 10 家主流模型厂商，屏蔽各厂商 API 差异
- 多租户 API Key 管理，支持限速、配额、权限精细控制
- 实时可观测：每次调用异步上报用量、成本、延迟等指标
- 高可用：多 Provider 自动 Fallback，熔断器保护，热配置更新

**整体架构**

```
用户/SDK
    │  Bearer tk-xxx
    ▼
CloudFlare（DDoS 防护）
    │
    ▼
AWS ALB（HTTPS 443，路径路由）
    ├── /v1/*  /v1beta/*  /health ──→ 网关（ECS Fargate :8080）
    ├── /portal/*                ──→ 控制面后端（ECS Fargate :80）
    └── /*                       ──→ 控制面前端（ECS Fargate :3000）
              │
              ▼
    Redis（配置热数据）  Kafka（事件流）  PostgreSQL（持久数据）
```

---

## 二、网关（tokenplatform-gateway）

### 完成状态：核心功能完整，可上线

### 2.1 支持厂商

| 厂商 | 协议类型 |
|------|---------|
| OpenAI | OpenAI 标准 |
| DeepSeek / Kimi / Doubao / Hunyuan / Qwen | OpenAI 兼容 |
| Azure OpenAI | 特殊 URL + api-key 头 |
| Anthropic | Messages API |
| Gemini | generateContent API |
| 智谱（ZhipuAI） | OpenAI body + JWT HS256 鉴权 |

### 2.2 对外接口

| 接口 | 协议 | 说明 |
|------|------|------|
| `POST /v1/chat/completions` | OpenAI | 流式 / 非流式 |
| `POST /v1/messages` | Anthropic | 流式 / 非流式 |
| `POST /v1beta/models/{model}:generateContent` | Gemini | 流式 / 非流式 |
| `POST /v1/embeddings` | OpenAI | 向量接口 |
| `GET /v1/models` | OpenAI | 可用模型列表 |
| `GET /live` | 内部 | 存活探针 |
| `GET /ready` | 内部 | 就绪探针（支持滚动发布） |

### 2.3 八层主链路

```
① 协议接入（OpenAI / Anthropic / Gemini 三种入站格式统一解析）
        ↓
② 鉴权准入链（10 个检查器，顺序执行）
   PreAuth IP 限速 → 平台 RPM 保护 → IP 黑名单 → 防滥用检测
   → Key 验证（SHA256 hash）→ 状态/过期/IP 白名单/模型权限/防护栏
   → 用户级 RPM/TPM/并发限速 → 幂等检查 → 配额预扣
        ↓
③ 路由决策（优先级/权重/延迟优先，支持 Fallback 降级模型）
        ↓
④ 供应商级流控（模型全局 RPM/TPM，上游 Key 级 RPM/TPM，供应商并发）
        ↓
⑤ 请求适配转发（各厂商 Adapter 转换格式，SSE 流式透传）
        ↓
⑥ 响应处理（Token 计量，Quota 精算，格式标准化）
        ↓
⑦ 观测采集（UsageEvent / ErrorEvent 异步 Kafka 投递，不占热路径）
        ↓
⑧ 后台运行时（配置订阅 Pub/Sub，健康状态机，TTL 拉取，Key 冷却）
```

### 2.4 测试覆盖

| 类型 | 数量 | 覆盖场景 |
|------|------|---------|
| 单元测试 | 50+ | 各模块独立逻辑 |
| E2E 集成测试 | 12 个测试文件 | 流式、Fallback、限速、跨协议、熔断、Embedding |
| 验收脚本 | 6 个迭代脚本 | Health → 转发 → 鉴权 → 路由 → 响应 → 全链路 |

---

## 三、控制面后端（tokenplatform-control-server）

### 完成状态：主要功能完整，可上线

### 3.1 数据域

| 模块 | 职责 |
|------|------|
| supply（供应侧） | Provider 注册、账号管理、上游 API Key（KMS 加密存储）、路由配置 |
| product（产品侧） | 逻辑模型定义、路由策略、Fallback 策略、套餐管理 |
| sales（销售侧） | Workspace、用户 API Key 发放、Entitlement、配额策略 |
| quota | 限速策略、用量配额、对账 |
| user | 登录认证（JWT）、权限 |
| security | 紧急 Key 吊销、安全策略推送 |

### 3.2 API 层

| 层 | 路径前缀 | 使用方 |
|----|---------|--------|
| Portal BFF | `/portal/api/v1/` | 租户控制台（登录、Keys、模型、Provider、用量、配额、余额、充值） |
| Ops API | `/ops/api/v1/` | 运营后台（租户管理、套餐、Provider、逻辑模型） |
| Open Platform | `/open/api/v1/` | 外部系统接入（Workspace CRUD、Key 管理） |

### 3.3 数据面同步机制

```
控制面变更（UI/API）
      │
      ▼
领域事件（进程内 channel）
      │
      ▼
FanoutHandler → compilation_jobs 表
      │
      ▼
CompilationWorker（轮询 100ms）
      │
      ├── KeyMeta 编译 → gw:keymeta Redis Hash
      ├── Routes 编译 → gw:routes Redis Hash
      ├── KeyPool 编译 → gw:keypool Redis Hash
      └── ModelCatalog 编译 → gw:model_catalog Redis Hash
                                    │
                                    ▼
                              网关 Pub/Sub 订阅实时感知（< 5s 生效）
```

### 3.4 网关事件消费

```
网关调用事件 → Kafka（gateway.request_events / gateway.ops_events）
                    │
                    ▼
             GatewayEventConsumer（Kafka → DB）
                    │
                    ├── gateway_request_events 表（用量、延迟、Token、错误）
                    └── gateway_ops_events 表（运营事件）
```

### 3.5 数据库

- 13 张核心表，全部由 goose 管理迁移版本
- 启动自动建库（`ensureDatabase`），无需手动操作
- 迁移在程序启动时自动执行

---

## 四、控制面前端（tokenplatform-control-frontend）

### 完成状态：UI 框架完整，功能联调中

### 4.1 已实现页面

| 页面 | 功能 |
|------|------|
| Dashboard | 总览数据、快速入口 |
| API Keys | Key 列表、创建/吊销、权限配置 |
| Models | 可用模型列表、能力标签 |
| Providers | Provider 管理、API Key 凭证 |
| Routing | 路由规则、Fallback 配置 |
| Quota | 配额策略管理 |
| Usage | 用量统计、Token 消耗 |
| Monitor | 实时监控 |
| Balance | 余额查看 |
| Credits | 充值记录 |
| Settings | 账户设置 |
| Activity | 操作日志 |

### 4.2 技术栈

- Next.js 15（App Router，standalone 模式）
- Ant Design 5
- 后端接口通过 `/api/*` 代理到 control-server

---

## 五、部署架构（AWS）

### 5.1 基础设施

```
CloudFlare
    │ HTTPS 443
    ▼
ALB（公有子网，alb-sg）
    │ 路径路由
    ├── /v1/* /v1beta/* /health → ECS Service: gateway（私有子网，ecs-sg）
    ├── /portal/*               → ECS Service: control-server（私有子网，ecs-sg）
    └── /*（默认）              → ECS Service: control-front（私有子网，ecs-sg）
                                        │
                        ┌───────────────┤
                        ▼               ▼
              ElastiCache Redis    MSK Kafka
              RDS PostgreSQL       （均在 middleware-sg 私有子网）
```

### 5.2 IAM 设计

| 角色/用户 | 用途 | 权限范围 |
|-----------|------|---------|
| `cicd-deploy` IAM User | GitHub Actions 推镜像/更新服务 | ECR push + ECS update（最小权限） |
| `ecsTaskExecutionRole` | Fargate 拉镜像、写日志、读 Secrets | AWS 托管策略 + Secrets Manager 读 |
| `gateway-task-role` | 网关容器运行时 | KMS decrypt |
| `control-server-task-role` | 控制面容器运行时 | KMS decrypt |
| `control-front-task-role` | 前端容器运行时 | 无（仅调用内部 ALB） |

### 5.3 配置分层

| 类型 | 存放位置 |
|------|---------|
| API Key（HMAC）、JWT Secret、Admin Secret | AWS Secrets Manager → ECS secrets 注入 |
| Redis 地址、Kafka 地址、KMS Key ID | ECS Task Definition 环境变量 |
| 端口、超时、Topic 名、平台默认值 | 配置文件（打进镜像） |

### 5.4 CI/CD

- 触发：`git push main`
- 流程：GitHub Actions → docker build（编译在 Docker 内）→ ECR push → ECS force-new-deployment
- 三个服务独立工作流，可并行发布
- 所需 GitHub Secrets：`AWS_ACCESS_KEY_ID`、`AWS_SECRET_ACCESS_KEY`

---

## 六、待完成事项

### 近期（上线前）

| 项目 | 说明 |
|------|------|
| 三服务重新构建推 ECR | 本轮代码改动需重新打镜像 |
| ECS Task Definition 更新 | 补全环境变量（REDIS_ADDR、KAFKA_BROKERS 等） |
| 生产 DB 初始化 | 首次部署前确认 RDS 连通，程序启动自动建库建表 |
| Redis 种子数据 | 执行 `seed_redis.py` 写入初始模型/Provider 数据 |
| 前后端接口联调验证 | Portal 各功能页面与 control-server 接口对齐 |

### 中期（Phase 1）

| 项目 | 说明 |
|------|------|
| 用量报表完善 | Kafka 事件已入库，报表 API 和前端图表待完善 |
| Key alias 前端展示 | 后端已支持，前端 UI 待集成 |
| Prometheus / CloudWatch 指标 | 可观测增强 |
| 审计日志 | 操作记录落库 |

### 远期（Phase 2）

- 多区域部署 / 灾备
- OpenTelemetry 全链路追踪
- BYOK（用户自带 API Key）
- 图像生成 / 语音接口
- Rerank 接口

---

## 七、关键数字

| 指标 | 数值 |
|------|------|
| 网关源文件 | 116 个 Go 文件 |
| 控制面后端源文件 | 38 个 Go 文件 |
| 前端页面 | 12 个功能页面 |
| 支持模型厂商 | 10 家 |
| 数据库迁移文件 | 13 个 |
| E2E 测试文件 | 12 个 |
| 鉴权链检查器 | 10 个 |
| 对外 API 接口 | 5 个（chat/messages/gemini/embeddings/models） |
