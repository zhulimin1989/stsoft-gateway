# 网络链路优化与智能路由方案

## 0. 文档信息

- Status: Active
- Version: v1.0
- Scope: 定义生产部署中"用户 → 网关 → 上游平台"全链路的加速策略与智能路由决策点；面向当前 AWS us-east-1 单区域 + Cloudflare 接入的部署形态，并规划多区域扩展路径
- Audience: SRE、网关 Owner、部署架构决策者
- Related:
  - `IMGATEWAY_V3_ARCHITECTURE.md`
  - `OBSERVABILITY_PROD_READINESS.md`

---

## 1. 心智模型：请求的 4 段网络链路

任何"加速"或"智能路由"的讨论，必须先明确**在哪一段做**。一个用户请求穿越的链路：

```
[1] 用户                              (家庭/移动网络)
       │
       ▼
[A] First Mile        ← 用户 → CF 边缘
       │
       ▼
[2] Cloudflare 边缘 POP
       │
       ▼
[B] Middle Mile       ← CF 边缘 → AWS Origin（最容易优化也最被忽视）
       │
       ▼
[3] AWS ALB
       │
       ▼
[C] Inter-Region      ← 多区域之后才出现
       │
       ▼
[4] ECS gateway 容器
       │
       ▼
[D] Upstream Mile     ← gateway → AI 平台（token 网关特有）
       │
       ▼
[5] OpenAI / Anthropic / 等上游
```

- **加速** = 让 A/B/C/D 每段更快或更稳
- **智能路由** = 在每段交叉点上动态选择"最优"分支

后续章节按段展开。

---

## 2. First Mile [A]：用户到 CF 边缘

### 现状（已具备）

- Cloudflare Anycast 网络：300+ 城市 POP，BGP 自动路由用户到网络拓扑最近的 POP
- 这一段几乎没有可调，CF 自己优化得很好

### 可启用的优化（免费、立即生效）

| 项 | CF 配置位置 | 收益 |
|---|---|---|
| HTTP/3 (QUIC) | Network → HTTP/3 | 移动/弱网用户握手延迟显著降低，无 head-of-line blocking |
| 0-RTT TLS 1.3 Resumption | SSL/TLS → Edge Certificates | 回头客接近零握手延迟 |
| Brotli 压缩 | Speed → Optimization | 文本响应体积减小 15-20% |
| Early Hints (HTTP 103) | Speed → Optimization | 浏览器可提前 preload |
| IPv6 | Network → IPv6 Compatibility | 部分用户路径更短 |

预期对国外用户首屏体感改善 **100-300ms**。

### 不建议开启的项

- **Rocket Loader**：会异步加载 JS，对动态 API 接口/SPA 应用造成副作用
- **Auto Minify HTML/JS**：可能干扰 build 产物的 source map
- **Mirage / Polish**：图像优化，对纯 API 网关无意义

---

## 3. Middle Mile [B]：CF 边缘到 AWS Origin ⭐ 重点

### 问题：默认 BGP 不是最优路径

CF 边缘 → us-east-1 ALB 默认走**公网 BGP**。BGP 选路按"AS 跳数最少"，**不是按延迟最短**。亚洲用户走 CF 香港 POP 回源 us-east-1，可能绕路经过几个国家运营商，比最优路径慢 **30-60%**。

### 方案 1：Cloudflare Argo Smart Routing（强烈推荐）

CF 用自有 backbone 实时测量全球互联网每对节点间延迟，回源走 CF backbone，不走公网。

- **价格**：$5/月起 + $0.10/GB 透传流量
- **收益**：CF 官方数据 30% TTFB 改善；实际对 us-east-1 origin + 亚洲用户测得 **80-150ms** TTFB 降低
- **启用**：CF Dashboard → Traffic → Argo Smart Routing → 开
- **优先级**：**Tier 1，应立即开启**

对 SSE 网关场景特别值——第一个字节的延迟决定用户对"响应快不快"的主观判断。

### 方案 2：Cloudflare Tunnel（cloudflared）

不止加速，也是**最强的源站隐藏方式**。

```
传统反代:
  CF 边缘 ─[公网]─> ALB 公网 IP（暴露）

Tunnel:
  ALB 后跑一个 cloudflared 进程
  cloudflared 主动建长连接到 CF 边缘
  请求来时复用这条长连接进入
```

- **收益**：
  - 源站完全不开公网端口（理想的"源站锁死"）
  - 长连接复用，第一个请求即免握手
  - 配合 Argo 后 middle mile 接近极限
- **代价**：
  - 需要部署 cloudflared（ECS sidecar 或独立 task）
  - 协议兼容性需验证（HTTP/2、WebSocket、SSE 均支持；gRPC 部分支持）
- **优先级**：Tier 3，等架构稳定后再上

### 方案 3：AWS Global Accelerator —— 与 CF 互斥

AWS 自家 Anycast 方案：用户流量进 AWS 边缘 → AWS backbone → ALB。

**与 CF 是替代关系，不要叠加使用**。理由：
- GA 月费 $18 + $0.025/GB，比 Argo 贵
- 不提供 WAF / Bot 防护 / 缓存 / 7 层路由能力
- 仅在"完全不需要 CF 7 层能力"的纯 TCP/UDP 场景下优于 CF

**决策**：既然已选 Cloudflare，**不再叠加 Global Accelerator**。

---

## 4. Inter-Region [C]：多区域内部互联（未来）

加 EU / APAC region 之后，跨区域内部通信（如 EU gateway 查 us-east-1 中央 quota DB）。

### 关键原则

**跨区域不走公网**。AWS 内部 backbone 比公网快 30-50% 且稳定。

### 各场景方案

| 场景 | 方案 |
|---|---|
| 跨区域 DB 写（control plane） | Aurora Global Database，内部专线复制，< 1s |
| 跨区域 API 调用 | VPC Peering（点对点）或 Transit Gateway（星状） |
| 多区域间事件广播（如 key 失效） | SNS Cross-Region 或 EventBridge Global Endpoints |
| 跨区域日志聚合 | CloudWatch Logs Cross-Account/Region，或自建 Kafka |

### 反模式

- 多区域 gateway 直接通过公网 HTTP 调中央服务 → 延迟不稳定
- 跨区域用 Redis Cluster 跨区共享状态 → 网络分区时数据可能丢失

---

## 5. Upstream Mile [D]：网关到 AI 平台 ⭐ token 网关特有

这是普通 SaaS 没有的一段。EU gateway 调 OpenAI（us-east-1）跨大西洋 ~80ms RTT。

### 首字节延迟构成（示例）

```
用户 ─30ms─> CF edge ─60ms(Argo)─> us-east-1 ALB ─5ms─> ECS gateway
                                                            │
                                                            ▼ 80ms(若 gateway 在 EU)
                                                       上游平台 ─1s─> 首字节
合计首字节: 30 + 60 + 5 + 80 + 1000 = 1175ms
```

若 gateway 部署在 us-east-1，省掉 80ms 跨大西洋。

### 策略 1：网关优先部署在"最接近上游"的区域

听起来违反直觉——网关应该靠近用户。但实际上**靠近上游的收益更大**：

- 用户 → 网关：被 CF 加速了（Argo）
- 网关 → 上游：你只能自己想办法

> **结论：优先把 gateway 部署在 us-east-1（靠近 OpenAI / Anthropic 等北美上游），靠 CF 解决用户接入延迟。再做"按用户接入区域"分布式 gateway 是边际收益。**

这正是当前架构——是正确的选择。

### 策略 2：上游连接池预热（必做）

上游平台支持 HTTP/2 keep-alive，但默认情况下：
- 第一次连接需要 TCP 握手 + TLS 握手 + 实际请求 = **3 RTT**
- 复用 keep-alive 连接 = **0.5 RTT**

对 80ms RTT 的跨区域链路，**单这一项节省 ~200ms 首字节延迟**。

实现要点：
- **持久化 TCP 连接**：每个 upstream 维护 10-50 个 keep-alive 连接
- **连接预热**：服务启动时即建立连接，不要等第一个请求触发
- **idle 监控**：定期心跳确认连接没被对方关闭
- **错误隔离**：连接级故障不传染到其他连接

各 runtime 推荐写法：

| Runtime | 推荐 client | 关键配置 |
|---|---|---|
| Node.js | `undici` | `new Agent({ keepAliveTimeout: 60_000, keepAliveMaxTimeout: 600_000, connections: 50 })` |
| Go | `net/http` | `Transport{MaxIdleConnsPerHost: 50, IdleConnTimeout: 90 * time.Second, ForceAttemptHTTP2: true}` |
| Python | `httpx` | `Limits(max_keepalive_connections=50, keepalive_expiry=90)` |

### 策略 3：Cloudflare Workers AI Gateway（备选）

CF 提供专门给 token 转发场景的产品：
- 在 CF 边缘代理对 OpenAI / Anthropic / Replicate 等的请求
- 自动缓存（同 prompt 同模型可命中）
- 自动重试 / 速率限制
- 统一日志

**考量**：
- 引入 CF 这层依赖
- 缓存行为可能不符合计费场景（不能复用别人的答案）
- 自己控制 vs 现成方案的取舍

**优先级**：先了解，**暂不上**。

---

## 6. 协议层优化（横穿所有段）

### HTTP/3 (QUIC) 端到端的可行性

```
用户 ──HTTP/3──> CF ──HTTP/2──> ALB ──HTTP/1.1 或 HTTP/2──> ECS
       ✓                ✓                ⚠（视应用而定）
```

- CF → 用户：默认开 HTTP/3 ✓
- CF → ALB：HTTP/2 ✓
- ALB → ECS：取决于容器内 web framework；默认很多框架只跑 HTTP/1.1

**建议**：确认容器内 server 支持 HTTP/2 over TLS（或 h2c）。若仍 HTTP/1.1，**SSE 没有 multiplexing**——一个用户开多个 SSE 流就需要多个 TCP 连接。

### TCP 拥塞控制（BBR）

Linux 默认 CUBIC，对长距离高带宽链路效率不高。Fargate 不能改 kernel 参数。

**升级路径**：
- 等真正出现 SSE 长流式性能瓶颈再考虑
- 若 ROI 合理，迁移到 EC2 自管，开 BBR

**优先级**：Tier 4，远期评估。

### ALB ↔ ECS 长连接

- ALB 与后端默认有 keep-alive，但 idle timeout 偏短
- 容器内 server 的 `keep-alive timeout` 调到 **65s**（略大于 ALB 的 60s 默认 idle），避免 race condition 导致连接被半关闭

---

## 7. 智能路由的决策点

加速是"让每段更快"，智能路由是"在分叉口选最优分支"。

### 决策 1：用户来自哪个区 → 走哪个 origin

**工具**：Cloudflare Load Balancing + Steering Policy

```yaml
Pools:
  - us-east-1 (ALB us)
  - eu-west-1 (ALB eu)
  - ap-northeast-1 (ALB apac)

Load Balancer:
  Steering Mode: Latency Steering   # CF 实时测量自动选
  Fallback Pool: us-east-1
  Health Check:
    Type: HTTPS
    Path: /health
    Interval: 30s
    Threshold: 3 consecutive failures
```

**比静态 Geo Routing 优**：CF 按每个 POP 实测的延迟决策，不是按地理位置硬分。有时 EU 用户走 US POP 反而更快（中间链路特殊）。

### 决策 2：某上游平台慢/挂了 → 失败转移

这是**业务层智能路由**，不是网络层。

- 在网关代码内维护每个 upstream（OpenAI / Anthropic / etc.）的健康度（rolling window 的 latency / error rate）
- 路由策略：
  - 用户允许的 model 集合内，找健康度最高的 vendor
  - 用户指定具体 model 时，找该 model 的等价替代
- 配合**熔断器**：连续失败达阈值自动 trip，半开探测

### 决策 3：基于用户特征的路由

在 CF Workers 中边缘执行（< 5ms 延迟）：
- 付费用户 → 高优先级队列 / 大模型 / 更高 SLA
- 免费用户 → 低优先级队列 / 中等模型
- 企业用户 → 专属 fleet（甚至独立 region）

决策信号通常从 JWT 或 API Key 元数据获取。

### 决策 4：金丝雀发布 / 灰度

CF Load Balancing 支持 **Weighted Steering**：

```
pool-v1: 95% 权重（生产版本）
pool-v2: 5% 权重（新版本）
```

逐步把 5% → 25% → 100%，监控 v2 错误率。**比 ECS rolling update 的灰度控制粒度细得多**。

---

## 8. 落地清单（按优先级 / ROI 排序）

### Tier 1：今天就做（免费 / 极低成本，立即生效）

- [ ] CF → Speed / Network / SSL：HTTP/2、HTTP/3、0-RTT、Brotli、IPv6 全开
- [ ] CF Page Rules：`/portal*` 设 Cache Level: Bypass，避免误缓存动态 API
- [ ] CF SSL/TLS 模式：**Full (strict)**，禁用 Flexible（明文回源是大忌）
- [ ] ALB Security Group：入口规则只放 [Cloudflare IP 段](https://www.cloudflare.com/ips-v4/)，关闭 `0.0.0.0/0`
- [ ] ALB Listener idle_timeout：调到 **3600s**（覆盖长 SSE 流）

### Tier 2：花点钱 / 改点代码，收益明显

- [ ] **Cloudflare Argo Smart Routing**（$5/月 + GB 流量费）—— **最重要的单一优化**
- [ ] **上游连接池 + Keep-Alive**：网关代码层改造，一天工作量；预期节省 200ms 首字节
- [ ] **上游熔断器 + Timeout**：用现成库（resilience4j / hystrix-go / opossum），每 upstream 独立熔断
- [ ] **ECS task `stopTimeout: 120`**，配合 SIGTERM handler + `/health` 转 503（SSE graceful drain）
- [ ] **Target Group `deregistration_delay.timeout_seconds: 600`**

### Tier 3：架构层改动（多区域扩展时再做）

- [ ] CF Load Balancing + Latency Steering（多 origin）
- [ ] CF Tunnel（cloudflared）替换 ALB 公网入口
- [ ] 跨区域 VPC Peering / Transit Gateway
- [ ] Aurora Global Database / DynamoDB Global Tables（数据层）
- [ ] ECR Cross-Region Replication（镜像分发）

### Tier 4：高级优化（大流量后评估）

- [ ] CF Workers 做边缘业务路由（按 JWT / API Key）
- [ ] CF AI Gateway 中转上游
- [ ] NLB 替换 ALB（纯 TCP 性能榨取）
- [ ] EC2 + BBR 替换 Fargate（拥塞控制优化）

---

## 9. 验证方法

光开了不算数，要能验证收益。

### Argo Smart Routing 是否生效

**前置**：CF Dashboard → Analytics → Traffic → 找到 Argo Analytics 区段

| 指标 | 含义 |
|---|---|
| Median TTFB Improvement | 平均首字节改善百分比 |
| Tiered Cache Hit | Argo 缓存命中 |
| Smart Routing Hops | 实际经过的 CF backbone 跳数 |

**自测**：用 `curl -w` 测真实用户路径上的 TTFB：

```bash
curl -w "@curl-format.txt" -o /dev/null -s https://opentoken.io/health
# curl-format.txt 内容:
#  time_namelookup:  %{time_namelookup}\n
#  time_connect:     %{time_connect}\n
#  time_appconnect:  %{time_appconnect}\n
#  time_starttransfer: %{time_starttransfer}\n
#  time_total:       %{time_total}\n
```

开 Argo 前后各做 N=20 次取中位数对比 `time_starttransfer`。

### 上游连接池是否生效

网关代码层 metric 必备：

- `upstream_connection_pool_size{upstream="openai"}` —— 当前活跃连接数
- `upstream_connection_reuse_total` —— 连接复用次数
- `upstream_connection_new_total` —— 新建连接次数（应远小于 reuse）
- `upstream_request_duration_seconds{stage="tls_handshake"}` —— 握手耗时（复用时应为 0）

复用率 = `reuse / (reuse + new) > 95%` 才算正常工作。

### SSE Graceful Drain 是否生效

部署一次新版本，观察：

- `gateway_active_sse_connections` 在 `stopTimeout` 内是否降为 0
- 用户端 EventSource 是否触发 `error` 后 30s 内成功 reconnect
- 没有用户端报告"对话突然中断"

---

## 10. 决策记录（ADR）

### ADR-001：选 Cloudflare 而非 AWS Global Accelerator + CloudFront

- **背景**：两套方案都能做全球加速
- **决策**：用 Cloudflare 全套（DNS + CDN + Anycast + WAF）
- **理由**：
  1. CF 在亚洲 POP 比 AWS CloudFront 更密集
  2. CF 流量出口免费，AWS egress $0.09/GB（成本差距显著）
  3. CF 一站式（DNS/CDN/WAF/Anycast/Tunnel），AWS 需多产品组合
  4. Argo Smart Routing 在中美/中欧链路上实测优于 AWS Cross-Region 加速
- **代价**：依赖 CF 单点；CF 边缘到 AWS 仍走公网（除非上 Tunnel）

### ADR-002：当前 gateway 留在 us-east-1，暂不多区域

- **背景**：用户全球分布，但 99% 时间花在"网关 → 上游 AI 平台"
- **决策**：单区域 us-east-1，靠 CF 解决用户接入延迟
- **理由**：上游 AI 平台（OpenAI / Anthropic）实际在 us-east，gateway 靠近上游收益 > 靠近用户
- **触发再评估的条件**：
  - EU/APAC 用户投诉延迟超过 20% 占比
  - 上游平台开始提供 EU / APAC region 的 endpoint
  - 上游计算延迟降到 < 200ms，使首字节延迟中网络段占比显著上升

### ADR-003：不引入 CF AI Gateway

- **背景**：CF 提供专门的 token 转发中间层
- **决策**：暂不使用
- **理由**：
  1. 计费场景不能用 CF 缓存共享答案
  2. 引入 CF 业务层依赖，影响协议演进自由度
  3. 我们网关本身就是同类产品，自建可控
- **保留再评估窗口**：若 CF 提供"per-tenant 缓存"等针对 SaaS 场景的功能，重新评估

---

## 附录 A：术语速查

| 术语 | 解释 |
|---|---|
| Anycast | 同一 IP 在多地宣告，BGP 自动路由到最近节点 |
| Argo | CF 自有 backbone 路由产品，绕开公网 BGP |
| TTFB | Time To First Byte，首字节耗时 |
| Middle Mile | CDN 边缘到源站之间的网络段 |
| BBR | Google 提出的 TCP 拥塞控制算法，对长肥管道优于 CUBIC |
| 0-RTT | TLS 1.3 特性，复用 PSK 时握手 0 RTT |
| QUIC | HTTP/3 底层协议，基于 UDP，无 head-of-line blocking |
| Steering | CF Load Balancing 的路由策略（geo / latency / random / weighted） |

## 附录 B：CF 常用诊断命令

```bash
# 看 CF 给当前请求走的 POP
curl -sI https://opentoken.io/health | grep -i 'cf-ray\|cf-cache-status'
# CF-RAY 格式: <ray-id>-<POP-code>，例如 8a3f...-LAX

# 看回源是否走 Argo
curl -sI https://opentoken.io/health | grep -i 'cf-argo'

# 看完整时间分解
curl -w "DNS: %{time_namelookup}\nTCP: %{time_connect}\nTLS: %{time_appconnect}\nTTFB: %{time_starttransfer}\nTotal: %{time_total}\n" -o /dev/null -s https://opentoken.io/health
```
