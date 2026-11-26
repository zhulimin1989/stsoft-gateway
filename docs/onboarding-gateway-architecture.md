# 网关架构与新人上手指南

最后更新:2026-06-03

本文给新人一份"在一周内摸清网关实现"的导览:它是什么、八层主链路怎么走、实现了哪些功能、五个设计支柱、以及一条由浅入深的阅读路线。结构性描述均对应当前真实代码(binding 路由重构 + `internal/upstream/protocol/` 分层重构之后)。

> 配套阅读:`CLAUDE.md`(项目宪法/约定)、`docs/` 下按日期的设计文档(解释"为什么这么改")。

## 1. 一句话定位

企业级 LLM Token 平台的**网关数据面**:

> 把任意客户端协议(OpenAI / Anthropic / Gemini)的模型请求,经鉴权、路由、限流后适配转发给任意上游厂商,再把响应映射回客户端协议,并把整个过程的事实异步吐成事件。

关键约束:
- **不直连 PostgreSQL**。配置真值在控制面(PG),热数据同步到 Redis,网关从 Redis 加载 + Pub/Sub 热更新。
- **协议=数据,不是厂商=代码**。新增厂商/模型尽量走配置,不改转发代码。
- **不静默**:不支持的能力显式拒、被改/丢的字段留证据、失败有明确事件。

## 2. 八层主链路(请求进 → 出)

理解整个系统的骨架。一个请求顺序穿过这八层:

```
                         客户端 (OpenAI / Anthropic / Gemini 协议)
                                        │
   ┌────────────────────────────────────▼─────────────────────────────────────┐
   │ 1. 协议接入      internal/ingress      HTTP server / 3 协议解码 /            │
   │                                       提取 RoutingHints / 写 EndpointApiType │
   ├────────────────────────────────────▼─────────────────────────────────────┤
   │ 2. 鉴权准入      internal/auth         Chain 责任链:验 Key(HMAC)/ 配额 /   │
   │                                       用户级限流(RPM/TPM/并发)             │
   ├────────────────────────────────────▼─────────────────────────────────────┤
   │ 3. 路由决策      internal/routing      Planner: filter → selector →          │
   │                                       binding 解析 → 四层能力准入            │
   ├────────────────────────────────────▼─────────────────────────────────────┤
   │ 4. 供应商流控    internal/providerctl  GateChain 责任链:供应商级限流 / 熔断  │
   ├────────────────────────────────────▼─────────────────────────────────────┤
   │ 5. 请求适配转发  internal/upstream     选 adapter / 装 URL·auth·header /      │
   │                 + internal/convert    协议体转换 / HTTP 发送(含 SSE)        │
   ├────────────────────────────────────▼─────────────────────────────────────┤
   │ 6. 响应处理      internal/response     格式化回客户端协议 / token 计量 /      │
   │                                       配额结算 / SSE 转换                    │
   ├────────────────────────────────────▼─────────────────────────────────────┤
   │ 7. 观测采集      internal/observe      异步吐 UsageEvent / RawBodyEvent /     │
   │                                       FieldDisposition / ErrorEvent          │
   ├────────────────────────────────────▼─────────────────────────────────────┤
   │ 8. 后台运行时    internal/runtime      配置订阅热更 / 健康状态机 /            │
   │                                       PoolKey auth 降级 / TTL 拉取            │
   └────────────────────────────────────────────────────────────────────────────┘
```

**中枢 = `internal/dispatch/dispatch.go`(Dispatcher)**:它调 routing 出 plan、过 providerctl gate、调 transport 转发、交 responder 处理、最后 postProcess 异步发事件。**想理解全局,先读这一个文件。**

### 每层关键入口文件

| 层 | 包 | 入口文件 |
|---|---|---|
| 1 协议接入 | `ingress` | `server.go`、`decoder_registry.go` |
| 2 鉴权准入 | `auth` | `checker.go`(`Chain` 类型) |
| 3 路由决策 | `routing` | `planner.go`、`binding_resolver.go`、`capability_admission.go` |
| 4 供应商流控 | `providerctl` | `gate.go`、`combined_gate.go` |
| 5 请求适配转发 | `upstream` + `convert` | `transport.go`、`sse_transport.go`、`protocol/{chat,embed,rerank}/`、`convert/{openai,anthropic,gemini}.go` |
| 6 响应处理 | `response` | `responder.go`、`usage_extractor.go`、`sse_converter.go` |
| 7 观测采集 | `observe` | `raw_body_capture.go`、`emitter.go`(BufferedEmitter) |
| 8 后台运行时 | `runtime` | `config_subscriber.go`、`auth_health.go` |
| 中枢 | `dispatch` | `dispatch.go`、`executor.go` |

## 3. 实现的功能

- **三入口协议**:`POST /v1/chat/completions`(OpenAI)、`/v1/messages`(Anthropic)、`/v1beta/models/{model}:generateContent`(Gemini),外加 `/v1/embeddings`、`/v1/messages/count_tokens`、`GET /v1/models`、`GET /health`。
- **多上游厂商**:openai / deepseek / kimi / doubao / hunyuan / qwen / azure / zhipu / anthropic / gemini / cohere(rerank)+ OpenAI Responses native。
- **跨协议适配**:客户端用 OpenAI 协议也能打到 Anthropic / Gemini 上游(请求 convert + 流式响应回映射)。
- **多 binding**:一个 provider 同时承载多个入口协议(典型 Zhipu:`glm` / `glm_coding` / `anthropic` 三入口共享上游 key)。
- **限流 / 配额**:RPM/TPM/并发两阶段执行(鉴权阶段用户级、路由后供应商级);硬配额走 Redis Lua 原子 check+reserve;配额双态(pending_reserved + settled_used)。
- **韧性**:熔断(ScopedCB,跟 5xx/429)、fallback、PoolKey 运行时 auth 降级(`runtime/auth_health`,跟 4xx auth 失败,与 CB 正交)。
- **安全**:用户调用 Key 只存 HMAC-SHA256 hash(不可逆);厂商 API Key 经 KMS 加密存储、运行时解密到进程内存;日志/事件脱敏(不打 bearer/key)。
- **全量证据**:RawBodyEvent(client_request / upstream_request / upstream_response / client_response 四类捕获,SSE 用 hybrid 聚合)、FieldDisposition(字段处置证据)、UsageEvent(对账三态 provider / estimated_tokenizer / estimated)。

## 4. 五个设计支柱

理解这五个,就懂了"为什么代码是这个形状":

1. **Binding 路由**(`bindingspec` + `routing`)——协议是数据不是代码。`ProviderInfo.ProtocolBindings[]` 声明每个 binding 的入站/出站协议、path、auth、translator;`BindingResolver` **fail-closed**:无可用 binding → 拒,歧义 binding → 拒。新厂商走配置不改码。
2. **四层能力准入**(`capabilityspec` + `capabilityprofile` + `routing.DecideBindingCapability`)——model / binding / policy / adapter 四层判定"这个请求要的能力上游撑不撑得住",不支持就**分层显式拒**(可解释卡在哪层),不静默放行。
3. **FieldDisposition 证据**(`fieldpolicy` + `model.FieldDisposition`)——任何请求/响应字段被 strip/translate/drop/reject/ignored 都留证据,保证"字段不静默丢"。请求侧在 convert 路径记录,响应侧在 usage/error/formatter/SSE 记录。
4. **事件驱动观测**(`observe`)——热路径只产**原始事实**事件,不在同步链路上做派生计算/聚合(派生与聚合是下游消费方的事)。BufferedEmitter ring buffer + 异步 drain,buffer 满 fallback 同步写不丢数据。
5. **热路径快照**(ModelCatalog / KeyPool 的 `atomic.Pointer`)——配置热更用快照原子切换,请求读快照零锁;revision-first 刷新避免抖动。

## 5. 配置数据流转

```
控制面(PG,真值) ──publisher──> Redis(热数据) ──configsync 加载──> 网关进程内快照
                                   │                                      ▲
                                   └────── Pub/Sub gw:*:update ───────────┘
                                          (runtime/config_subscriber 订阅热更)
```

- `configsync/`:从 Redis 加载 ModelCatalog / KeyPool / KeyMeta / ProviderInfo。
- `runtime/config_subscriber.go`:订阅 Redis Pub/Sub,revision-first 检测变化后重建快照。
- 网关**永不回写** Redis 配置真值;运行时状态(健康降级等)写带 TTL 的独立 key。

## 6. 新人上手路线(由浅入深,约一周)

### Day 1 — 跑起来 + 读骨架
```bash
docker compose up -d                                    # 启动 Redis
bash scripts/local/run-gateway.sh -b                    # 本地起网关(不 panic 即 OK)
bash scripts/integration_e2e/publisher_gateway_e2e.sh   # 看端到端闭环
```
读:`CLAUDE.md`(项目宪法)→ `cmd/gateway/main.go`(~250 行,看装配主干)→ `cmd/gateway/wire_*.go`(各组件怎么 wire)。

### Day 2 — 追一个请求走完八层
以 `dispatch/dispatch.go` 为主线,顺调用链各往下看两层:ingress decode → auth chain → planner → gate → transport → responder → postProcess。
> 用 codegraph 最快:`codegraph_context task="一个 chat completions 请求如何被处理"`,或 `codegraph_trace from=Dispatch to=EmitUsage`,一次拿到入口 + 关键符号 + 代码,胜过盲目 grep。

### Day 3 — 协议适配
`convert/`(纯函数 `StandardToX`)+ `upstream/protocol/{chat,embed,rerank}/`(adapter:`protocol.BuildRequestTarget` 装 URL/auth/header)。对比读 `protocol/chat/openai.go` 与 `anthropic.go`,理解"协议适配"具体形态。

### Day 4 — 路由与能力
`routing/planner.go` + `binding_resolver.go` + `capability_admission.go`。理解 binding 怎么选、四层准入怎么拒。配套:`docs/2026-05-27-binding-based-routing-redesign.md`。

### Day 5 — 流式 + 观测
`response/sse_converter.go` + `streamsession/`(stateful SSE 解析,统一 StandardEvent + tool-call 生命周期)+ `observe/raw_body_capture.go`。理解跨协议流式回映射 + 事件如何发。配套:`docs/2026-06-01-rawbodyevent-sse-nonsse-implementation-analysis.md`。

### Day 6 — 配置与运行时
`configsync/`(加载 catalog/keypool)+ `runtime/config_subscriber.go`(热更)+ `runtime/auth_health.go`(PoolKey 降级)。理解配置真值流转。

### Day 7 — 用 admindebug 反向验证
起网关后打:
```
GET /admindebug/state/resolve_model?model=gpt-4o
```
它走和 planner 同一套解析,把 binding / 有效能力(EffectiveCapability)/ 字段处置 / reject 原因全 dump 出来,是**理解路由 + 能力最快的工具**。入口:`admindebug/handlers_resolve.go`。

### 贯穿始终的两个习惯
- **测试即文档**:测试文件比源文件还多。想懂某行为,先读它的 `_test.go`(尤其 `internal/e2e/`、`internal/conformance/`)。
- **docs/ 是设计史**:按日期的设计文档解释了每次重大改动的"为什么"。

## 7. 质量门禁(改代码前必知)

`CLAUDE.md`「完成的定义」要求:`make test`(`go test -race -count=1 ./...`)、`make lint`(golangci-lint 0 警告)、改动包级测试、触及主链路跑 e2e。其中 race / lint / conformance 三道硬门禁已接入 CI(`.github/workflows/ci.yml`):

- `make conformance-gate`(`go run ./cmd/conformance --release`)是**声明即信任**的拦截:某 binding/profile 声明了能力却无 fixture 证明 → 构建失败。
- 跨协议流式回映射这类回归,正是靠 conformance gate 在 CI 拦下。

## 8. 常用命令速查

```bash
make build    # go build -o bin/gateway ./cmd/gateway
make test     # go test -race -count=1 ./...
make lint     # golangci-lint run ./...
make run      # go run ./cmd/gateway
make conformance-gate   # 协议一致性 release gate

# 关键环境变量
GATEWAY_CONFIG=config/gateway.yaml   # 默认配置路径
GATEWAY_HMAC_SECRET                  # API Key 签名密钥(生产必须)
KMS_KEY_ID / KMS_REGION              # 厂商 Key KMS 加密(生产启用)
```

## 9. 一句话记住每个核心包

| 包 | 一句话 |
|---|---|
| `ingress` | 收 HTTP、解 3 协议、提取请求语义 |
| `auth` | 责任链鉴权 + 用户级流控 |
| `routing` | 选 provider/binding + 四层能力准入 |
| `providerctl` | 供应商级流控 + 熔断 |
| `bindingspec` | 协议行为/path/auth/translator 的数据表 |
| `capabilityspec`/`capabilityprofile` | 能力分类法 + provider 能力档案 |
| `convert` | StandardRequest ↔ 厂商 JSON 的纯函数 |
| `upstream` | adapter 装配 + HTTP 转发(含 SSE) |
| `streamsession` | stateful SSE 解析(统一事件 + tool 生命周期) |
| `response` | 响应映射回客户端协议 + 计量结算 |
| `observe` | 异步事实事件(Usage/RawBody/FieldDisposition) |
| `configsync` | 从 Redis 加载配置到进程快照 |
| `runtime` | 配置热更 + 健康/降级状态机 |
| `dispatch` | 串联以上所有层的中枢 |
| `admindebug` | 运维 dry-run / 状态查询接口 |
