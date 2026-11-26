# LLM SaaS 网关平台 · 压力测试方案

> 版本：v1.0 · 2026-04-21
> 测试工具：k6（主）+ Locust（辅）
> 目标系统：LLM SaaS 网关（Go 转发层 + Java 管理层 + PostgreSQL + Redis + Kafka）

---

## 目录

- [一、测试目标与范围](#一测试目标与范围)
- [二、测试环境](#二测试环境)
  - [2.1 网络拓扑](#21-网络拓扑)
  - [2.2 机器规格](#22-机器规格)
  - [2.3 软件版本](#23-软件版本)
  - [2.4 Provider Mock 配置](#24-provider-mock-配置)
- [三、梯度并发对比测试](#三梯度并发对比测试)
  - [3.1 梯度并发方案](#31-梯度并发方案)
  - [3.2 梯度并发结果记录表](#32-梯度并发结果记录表)
- [四、全局监控指标要求](#四全局监控指标要求)
  - [4.1 应用层指标（Go 网关）](#41-应用层指标go-网关)
  - [4.2 基础设施指标](#42-基础设施指标)
  - [4.3 各场景必须记录的资源指标](#43-各场景必须记录的资源指标)
- [五、测试中止条件](#五测试中止条件)
  - [5.1 硬性中止（立即停止）](#51-硬性中止立即停止)
  - [5.2 软性中止（暂停评估）](#52-软性中止暂停评估)
  - [5.3 中止后操作步骤](#53-中止后操作步骤)
- [六、详细测试场景](#六详细测试场景)
  - [场景 1：网关基准吞吐](#场景-1网关基准吞吐)
  - [场景 2：限流准确性](#场景-2限流准确性)
  - [场景 3：认证 Redis 缓存命中](#场景-3认证-redis-缓存命中)
  - [场景 4：SSE 流式并发连接](#场景-4sse-流式并发连接)
  - [场景 5：Fallback 切换延迟](#场景-5fallback-切换延迟)
  - [场景 6：余额扣减一致性](#场景-6余额扣减一致性)
  - [场景 7：Kafka 计量反压](#场景-7kafka-计量反压)
  - [场景 8：脉冲突发流量](#场景-8脉冲突发流量spike-test)
  - [场景 9：Token 消耗预估准确性](#场景-9token-消耗预估准确性)
- [七、执行顺序](#七执行顺序)
- [八、补充场景（基于 API 设计文档）](#八补充场景基于-api-设计文档)
  - [场景 10：控制层管理 API 性能](#场景-10控制层管理-api-性能)
  - [场景 11：配置热发布对网关请求的影响](#场景-11配置热发布对网关请求的影响)
  - [场景 12：幂等性并发验证](#场景-12幂等性并发验证)
  - [场景 13：集群线性扩展验证](#场景-13集群线性扩展验证)
  - [场景 14：滚动发布 SSE 摘流](#场景-14滚动发布-sse-摘流)
- [九、通过标准汇总](#九通过标准汇总)
- [十、风险观察点](#十风险观察点)
- [十一、测试报告模板](#十一测试报告模板)

---

## 一、测试目标与范围


| #   | 测试场景          | 核心验证目标                       | 涉及组件                                   |
| --- | ------------- | ---------------------------- | -------------------------------------- |
| 1   | 网关基准吞吐        | 正常负载下 QPS / P99 延迟 / 错误率     | Nginx → Go 网关 → Provider Mock          |
| 2   | 限流准确性         | RPM / TPM 超限时 429 响应正确率      | Redis 滑动窗口 + Go 限流中间件                  |
| 3   | 认证 Redis 缓存命中 | 高并发下 Virtual Key 认证耗时与缓存命中率  | Redis Auth Cache                       |
| 4   | SSE 流式并发连接    | 大量长连接下内存 / goroutine / FD 泄漏 | Go SSE 处理器 + Nginx 代理                  |
| 5   | Fallback 切换延迟 | 主 Provider 故障时切换耗时与成功率       | Go 路由层 + Fallback 策略                   |
| 6   | 余额扣减一致性       | 并发扣费下余额不负、不重复扣               | PostgreSQL 事务 + Redis 预扣               |
| 7   | Kafka 计量反压    | 高峰写入时 Kafka 积压与下游消费延迟        | Kafka + Java 计费消费者                     |
| 8   | 脉冲突发流量        | 瞬时流量 10× 峰值时系统恢复时间           | 全链路                                    |
| 9   | Token 消耗预估准确性 | 实际计费 Token 与客户端预估值的误差率       | Go 计量层 + PostgreSQL 费用记录 + Provider 回包 |


---

## 二、测试环境

### 2.1 网络拓扑

```
┌──────────────────────────────────────────────────────────────┐
│  压测机 (k6 + Locust)  →  Nginx LB  →  Go 网关集群 (3节点)  │
│                                  ↓                           │
│                          Provider Mock Server                 │
│                    (模拟 OpenAI / Anthropic 响应)             │
│                                                               │
│  依赖服务：Redis Cluster · PostgreSQL · Kafka · Qdrant        │
└──────────────────────────────────────────────────────────────┘
```

### 2.2 机器规格


| 角色                        | 数量       | CPU  | 内存    | 磁盘         | 网络   | 备注                      |
| ------------------------- | -------- | ---- | ----- | ---------- | ---- | ----------------------- |
| 压测机（k6 + Locust）          | 2        | 8 核  | 16 GB | 100 GB SSD | 万兆内网 | 两台叠加避免压测机自身成为瓶颈         |
| Nginx 负载均衡                | 1        | 4 核  | 8 GB  | 50 GB SSD  | 万兆内网 | worker_processes = auto |
| Go 网关节点                   | 3        | 16 核 | 32 GB | 100 GB SSD | 万兆内网 | GOMAXPROCS = 16         |
| Provider Mock Server      | 1        | 8 核  | 16 GB | 50 GB SSD  | 万兆内网 | 模拟多 Provider            |
| Redis Cluster             | 3主3从     | 4 核  | 16 GB | 100 GB SSD | 万兆内网 | maxmemory = 12 GB       |
| PostgreSQL                | 1主1从     | 16 核 | 64 GB | 500 GB SSD | 万兆内网 | max_connections = 500   |
| Kafka                     | 3 Broker | 8 核  | 32 GB | 1 TB SSD   | 万兆内网 | 3 副本，Topic 分区数 = 12     |
| 监控机（Prometheus + Grafana） | 1        | 4 核  | 8 GB  | 200 GB SSD | 万兆内网 | 采集间隔 15s                |


### 2.3 软件版本


| 组件         | 版本                       | 说明                                         |
| ---------- | ------------------------ | ------------------------------------------ |
| Go 网关      | Go 1.22                  | CGO_ENABLED=0，静态编译                         |
| Java 管理层   | JDK 21 + Spring Boot 3.2 | G1GC，Heap 16 GB                            |
| Nginx      | 1.25                     | 开启 keepalive，worker_connections = 65535    |
| Redis      | 7.2 Cluster              | appendonly no，maxmemory-policy allkeys-lru |
| PostgreSQL | 16                       | shared_buffers = 16 GB，work_mem = 64 MB    |
| Kafka      | 3.7                      | log.retention.hours = 24（压测环境）             |
| k6         | v0.51                    | 压测主工具                                      |
| Locust     | 2.24                     | 辅助工具，Python 3.11                           |
| Prometheus | 2.51                     | 15s 采集间隔                                   |
| Grafana    | 10.4                     | 实时看板                                       |


### 2.4 Provider Mock 配置

- 非流式响应：固定延迟 200ms，返回预设 JSON（含 usage.prompt_tokens / completion_tokens）
- 流式响应：每 50ms 推送一个 SSE chunk，共 20 个 chunk
- 故障模拟：支持按概率注入 500 / 超时 / 连接拒绝

---

## 三、梯度并发对比测试

> 在执行各场景前，**先跑梯度并发基准**，建立不同并发级别下的性能基线，用于后续场景的对比分析。

### 3.1 梯度并发方案

对非流式标准请求（场景 1 同款 payload）在以下 6 个并发级别下各跑 5 分钟稳定负载：


| 并发档位 | VUs  | 预计 QPS | 测试时长  | 说明    |
| ---- | ---- | ------ | ----- | ----- |
| L1   | 50   | ~50    | 5 min | 轻负载基线 |
| L2   | 100  | ~100   | 5 min | 正常负载  |
| L3   | 200  | ~200   | 5 min | 中等负载  |
| L4   | 500  | ~450   | 5 min | 高负载   |
| L5   | 800  | ~650   | 5 min | 压力负载  |
| L6   | 1000 | ~750   | 5 min | 极限负载  |


```javascript
// k6 梯度并发脚本
export const options = {
  scenarios: {
    gradient: {
      executor: 'ramping-vus',
      startVUs: 0,
      stages: [
        { duration: '1m',  target: 50   },  // 爬坡到 L1
        { duration: '5m',  target: 50   },  // L1 稳定
        { duration: '1m',  target: 100  },  // 爬坡到 L2
        { duration: '5m',  target: 100  },  // L2 稳定
        { duration: '1m',  target: 200  },  // 爬坡到 L3
        { duration: '5m',  target: 200  },  // L3 稳定
        { duration: '1m',  target: 500  },  // 爬坡到 L4
        { duration: '5m',  target: 500  },  // L4 稳定
        { duration: '1m',  target: 800  },  // 爬坡到 L5
        { duration: '5m',  target: 800  },  // L5 稳定
        { duration: '1m',  target: 1000 },  // 爬坡到 L6
        { duration: '5m',  target: 1000 },  // L6 稳定
        { duration: '2m',  target: 0    },  // 冷却
      ],
    },
  },
};
```

### 3.2 梯度并发结果记录表

> 每个并发档位稳定阶段结束时采样一次，填入下表。


| 并发（VUs） | 实测 QPS | P50 (ms) | P95 (ms) | P99 (ms) | 错误率 | CPU 均值 | CPU 峰值 | 内存均值 | 内存峰值 | goroutine 数 |
| ------- | ------ | -------- | -------- | -------- | --- | ------ | ------ | ---- | ---- | ----------- |
| 50      |        |          |          |          |     |        |        |      |      |             |
| 100     |        |          |          |          |     |        |        |      |      |             |
| 200     |        |          |          |          |     |        |        |      |      |             |
| 500     |        |          |          |          |     |        |        |      |      |             |
| 800     |        |          |          |          |     |        |        |      |      |             |
| 1000    |        |          |          |          |     |        |        |      |      |             |


> **分析要点：**
>
> - P99 开始显著抬升的拐点并发数 → 系统性能拐点
> - CPU 超过 70% 时对应的并发数 → CPU 瓶颈点
> - 错误率开始 > 0 时的并发数 → 系统承载上限
> - goroutine 数与并发数是否线性关系 → 是否存在 goroutine 泄漏迹象

---

## 四、全局监控指标要求

> 以下监控指标适用于**所有测试场景**，每个场景执行期间必须同步采集，不得仅看响应延迟。

### 4.1 应用层指标（Go 网关）


| 指标           | 采集方式                                   | 告警阈值          | 说明         |
| ------------ | -------------------------------------- | ------------- | ---------- |
| CPU 使用率      | Prometheus `process_cpu_seconds_total` | > 80% 持续 1min | 单节点 CPU    |
| 堆内存使用        | `go_memstats_heap_inuse_bytes`         | > 24 GB       | 32 GB 机器   |
| GC 停顿时间      | `go_gc_duration_seconds` P99           | > 100ms       | GC 压力      |
| goroutine 数量 | `go_goroutines`                        | > 100,000     | 协程泄漏风险     |
| 文件描述符        | `process_open_fds`                     | > 系统上限 80%    | FD 耗尽风险    |
| 活跃 HTTP 连接   | `nginx_connections_active`             | > 50,000      | Nginx 连接压力 |


**Prometheus 采集配置：**

```yaml
# prometheus.yml
scrape_configs:
  - job_name: 'gateway'
    static_configs:
      - targets: ['gateway-1:9090', 'gateway-2:9090', 'gateway-3:9090']
    scrape_interval: 15s
```

**Grafana 关键 PromQL：**

```promql
# CPU 使用率（每节点）
rate(process_cpu_seconds_total{job="gateway"}[1m]) * 100

# 堆内存使用趋势
go_memstats_heap_inuse_bytes{job="gateway"} / 1024 / 1024 / 1024

# GC 停顿 P99
histogram_quantile(0.99, rate(go_gc_duration_seconds_bucket[1m]))

# goroutine 数量趋势
go_goroutines{job="gateway"}

# 请求 P99 延迟
histogram_quantile(0.99, rate(http_request_duration_seconds_bucket[1m]))

# 错误率
rate(http_requests_total{status=~"5.."}[1m]) / rate(http_requests_total[1m])
```

### 4.2 基础设施指标


| 组件             | 指标           | 采集方式                                  | 告警阈值          |
| -------------- | ------------ | ------------------------------------- | ------------- |
| **主机 CPU**     | 系统 CPU 使用率   | `node_cpu_seconds_total`              | > 85% 持续 2min |
| **主机内存**       | 内存使用率        | `node_memory_MemAvailable_bytes`      | 可用内存 < 10%    |
| **主机磁盘 IO**    | 磁盘写入延迟       | `node_disk_write_time_seconds_total`  | P99 > 50ms    |
| **Redis**      | 命中率          | `redis_keyspace_hits / (hits+misses)` | < 90%         |
| **Redis**      | 内存使用率        | `redis_memory_used_bytes / maxmemory` | > 85%         |
| **Redis**      | 连接数          | `redis_connected_clients`             | > 5000        |
| **PostgreSQL** | 活跃连接数        | `pg_stat_activity count`              | > 400         |
| **PostgreSQL** | 事务等待锁时间      | `pg_locks` 等待数                        | > 50          |
| **PostgreSQL** | 慢查询数         | `pg_stat_statements`                  | 单次 > 500ms    |
| **Kafka**      | Consumer Lag | `kafka_consumer_group_lag`            | > 50,000      |
| **Kafka**      | Broker CPU   | 系统 CPU                                | > 70%         |
| **Kafka**      | 磁盘使用率        | `node_filesystem_avail_bytes`         | < 20% 剩余      |


**node_exporter PromQL（主机 CPU/内存）：**

```promql
# 主机 CPU 使用率（排除 idle）
100 - (avg by(instance)(rate(node_cpu_seconds_total{mode="idle"}[1m])) * 100)

# 主机内存使用率
(1 - node_memory_MemAvailable_bytes / node_memory_MemTotal_bytes) * 100

# PostgreSQL 活跃连接数
pg_stat_activity_count{state="active"}
```

### 4.3 各场景必须记录的资源指标


| 场景         | 额外重点监控指标                                   |
| ---------- | ------------------------------------------ |
| 1 基准吞吐     | 网关 CPU / 内存全程趋势，确认资源消耗与 QPS 线性关系           |
| 2 限流       | Redis CPU，确认高频 INCR 不导致 Redis 压力过大         |
| 3 认证缓存     | Redis 命中率 + PostgreSQL 连接数（应接近 0）          |
| 4 SSE 并发   | goroutine 数 + FD 数 + 堆内存（10分钟趋势图，检查泄漏）     |
| 5 Fallback | 切换时刻的网关 CPU 毛刺 + Redis 连接数变化               |
| 6 余额一致     | PostgreSQL 锁等待数 + 事务 TPS                   |
| 7 Kafka 反压 | Kafka Broker CPU + 磁盘 IO + Consumer Lag 趋势 |
| 8 脉冲突发     | 全链路 CPU / 内存峰值，PostgreSQL 连接池水位            |
| 9 Token 计量 | Kafka 写入速率 + PostgreSQL 插入 TPS             |


---

## 五、测试中止条件

> 压测过程中，出现以下任意一项，**立即停止当前场景**并保存现场数据，等待问题定位后再继续。

### 5.1 硬性中止（立即停止）


| 触发条件                                                    | 判断方式                                | 操作                |
| ------------------------------------------------------- | ----------------------------------- | ----------------- |
| 网关节点 OOM / 进程崩溃                                         | `systemctl status gateway` 报 failed | 立即停止，保留 core dump |
| 错误率持续 > 50% 超过 60s                                      | k6 实时指标 `http_req_failed > 0.5`     | 立即停止，检查日志         |
| PostgreSQL 连接池耗尽（`FATAL: sorry, too many clients`）      | PG 日志出现该错误                          | 立即停止，检查连接泄漏       |
| Redis 内存超过 maxmemory 触发大量 key 驱逐（evicted_keys > 1000/s） | `redis-cli info stats               | grep evicted`     |
| Kafka Broker 磁盘使用率 > 90%                                | `df -h` 检查 Kafka 数据目录               | 立即停止，清理日志         |
| 压测机 CPU > 95%（压测机自身成为瓶颈）                                | `top` / `htop` 查看 k6/Locust 进程      | 停止当前场景，降低并发后重测    |


### 5.2 软性中止（暂停评估）


| 触发条件                         | 判断方式                     | 操作                       |
| ---------------------------- | ------------------------ | ------------------------ |
| P99 延迟超过通过标准 3 倍以上           | k6 thresholds 报红         | 暂停，分析慢请求日志再决定是否继续        |
| goroutine 数量持续增长超过 10 万      | pprof goroutine 端点       | 暂停，采集 goroutine dump 后评估 |
| Kafka consumer lag 超过 100 万条 | consumer-groups describe | 暂停，等待消费者追平后继续            |
| 监控数据中断（Prometheus 采集失败）      | Grafana 出现 No Data       | 暂停，恢复监控后重测确保数据完整         |


### 5.3 中止后操作步骤

```bash
# 1. 立即停止 k6
pkill -SIGINT k6

# 2. 保存当前日志
kubectl logs -l app=gateway --since=30m > gateway_$(date +%Y%m%d_%H%M%S).log

# 3. 采集 pprof 快照
curl http://gateway:6060/debug/pprof/heap > heap_$(date +%Y%m%d_%H%M%S).prof
curl http://gateway:6060/debug/pprof/goroutine > goroutine_$(date +%Y%m%d_%H%M%S).prof

# 4. 记录 Prometheus 当前指标快照
curl http://prometheus:9090/api/v1/query?query=up > prometheus_snapshot.json

# 5. 通知相关人员，填写中止记录（原因 / 时间 / 现象）
```

---

## 六、详细测试场景

---

### 场景 1：网关基准吞吐

**目的：** 建立性能基线，确认正常负载下各层延迟分布。

```javascript
// k6 脚本
import http from 'k6/http';
import { check } from 'k6';

export const options = {
  stages: [
    { duration: '2m', target: 100 },   // 爬坡
    { duration: '5m', target: 500 },   // 稳定负载
    { duration: '2m', target: 0 },     // 冷却
  ],
  thresholds: {
    http_req_duration: ['p(99)<2000'],  // P99 < 2s
    http_req_failed: ['rate<0.01'],     // 错误率 < 1%
  },
};

export default function () {
  const res = http.post('http://gateway/v1/chat/completions', JSON.stringify({
    model: 'gpt-4o',
    messages: [{ role: 'user', content: '你好' }],
    stream: false,
  }), {
    headers: {
      'Content-Type': 'application/json',
      'Authorization': 'Bearer vk-test-standard-001',
    },
  });
  check(res, {
    'status 200': (r) => r.status === 200,
    'has usage': (r) => JSON.parse(r.body).usage !== undefined,
  });
}
```

**通过标准：** QPS ≥ 500，P99 ≤ 2000ms，错误率 ≤ 1%

---

### 场景 2：限流准确性

**目的：** 验证 Redis 滑动窗口限流的精确性，超限请求必须返回 429，合法请求不被误杀。

```javascript
export const options = {
  vus: 50,
  duration: '3m',
};

// 使用配置了 RPM=100 的 Virtual Key
export default function () {
  const res = http.post(GATEWAY_URL, PAYLOAD, {
    headers: { Authorization: 'Bearer vk-ratelimit-test' },
  });

  check(res, {
    'allowed or rejected': (r) => r.status === 200 || r.status === 429,
    'has retry-after on 429': (r) =>
      r.status !== 429 || r.headers['Retry-After'] !== undefined,
  });
}
```

**验证点：**

1. 每分钟内 200 响应次数不超过 RPM 上限（允许 ±2% 误差）
2. 429 响应中 `Retry-After` header 值合理（> 0）
3. 限流解除后（下一分钟窗口）请求正常恢复
4. 不同 Key 的限流计数器互不干扰

---

### 场景 3：认证 Redis 缓存命中

**目的：** 验证高并发下 Virtual Key 认证走 Redis 缓存路径，避免每次查 PostgreSQL。

```python
# Locust 脚本
from locust import HttpUser, task, between

class AuthCacheUser(HttpUser):
    wait_time = between(0.01, 0.05)

    @task
    def chat(self):
        with self.client.post("/v1/chat/completions",
            json={"model": "gpt-4o", "messages": [{"role": "user", "content": "你好"}]},
            headers={"Authorization": "Bearer vk-cache-test"},
            catch_response=True
        ) as resp:
            if resp.status_code == 200:
                resp.success()
```

**监控指标（压测过程中实时查看）：**

```bash
# Redis 命中率
redis-cli info stats | grep keyspace_hits
redis-cli info stats | grep keyspace_misses

# PostgreSQL QPS（应接近 0，全走缓存）
SELECT calls, query FROM pg_stat_statements
WHERE query LIKE '%virtual_keys%' ORDER BY calls DESC;
```

**通过标准：** Redis Auth Cache 命中率 ≥ 95%，认证耗时 P99 ≤ 5ms

---

### 场景 4：SSE 流式并发连接

**目的：** 验证大量并发长连接下无内存泄漏、goroutine 泄漏、FD 耗尽。

```javascript
export const options = {
  vus: 1000,          // 1000 个并发流式连接
  duration: '10m',
};

export default function () {
  const res = http.post(GATEWAY_URL, JSON.stringify({
    model: 'gpt-4o',
    messages: [{ role: 'user', content: '写一篇 500 字文章' }],
    stream: true,
  }), {
    headers: {
      'Authorization': 'Bearer vk-stream-test',
      'Accept': 'text/event-stream',
    },
    timeout: '60s',
  });

  check(res, {
    'stream ends with DONE': (r) => r.body.includes('[DONE]'),
    'status 200': (r) => r.status === 200,
  });
}
```

**监控（每 30s 采样）：**

```bash
# goroutine 数量
curl http://gateway:6060/debug/pprof/goroutine?debug=1 | head -5

# 文件描述符
ls /proc/$(pgrep gateway)/fd | wc -l

# 内存增长
curl http://gateway:9090/metrics | grep go_memstats_heap_alloc
```

**通过标准：**

- 10 分钟内 goroutine 数量无持续增长趋势
- FD 使用量 < 系统上限的 80%
- 内存无明显泄漏（±10% 波动范围内）
- TTFT P99 ≤ 1000ms

---

### 场景 5：Fallback 切换延迟

**目的：** 验证主 Provider 故障时，Fallback 切换是否在 SLA 内完成。

```javascript
// 分两阶段：正常 → 注入故障 → 恢复
export const options = {
  scenarios: {
    normal:       { executor: 'constant-vus', vus: 100, duration: '2m' },
    fault_inject: { executor: 'constant-vus', vus: 100, startTime: '2m', duration: '3m' },
    recovery:     { executor: 'constant-vus', vus: 100, startTime: '5m', duration: '2m' },
  },
};

// 故障注入（另一个终端执行）
// curl -X POST http://mock-server/admin/inject-fault \
//   -d '{"provider":"openai","type":"timeout","rate":1.0}'
```

**关键指标：**

- 故障注入后第一个成功响应的时间（切换延迟）≤ 3s
- Fallback 期间整体错误率 ≤ 5%
- `fallback_triggered=true` 的请求比例与故障注入率匹配
- 故障恢复后流量自动回切到主 Provider

---

### 场景 6：余额扣减一致性

**目的：** 在并发扣费场景下，验证不出现超扣、漏扣、负余额。

```python
import threading
import requests

# 设置账户初始余额 $10.00
# 并发 200 个线程同时发请求，每次预期消耗约 $0.05
# 预期：余额耗尽后请求被拒绝（402），总消耗不超过初始余额

def send_request(results):
    resp = requests.post(GATEWAY_URL, json=PAYLOAD,
                         headers={"Authorization": "Bearer vk-balance-test"})
    results.append(resp.status_code)

results = []
threads = [threading.Thread(target=send_request, args=(results,)) for _ in range(200)]
for t in threads: t.start()
for t in threads: t.join()

success = results.count(200)
rejected = results.count(402)
print(f"成功: {success}, 余额不足被拒: {rejected}")

# 查询数据库最终余额（应 >= 0）
# SELECT balance FROM accounts WHERE key_id = 'vk-balance-test'
```

**通过标准：**

- 最终余额 ≥ 0（无超扣）
- 成功请求数 × 单次费用 ≈ 初始余额（误差 ≤ 1%）
- 无死锁，无事务超时报错

---

### 场景 7：Kafka 计量反压

**目的：** 验证高峰写入时 Kafka 不丢消息，消费者延迟在可接受范围内。

```javascript
export const options = {
  scenarios: {
    burst: {
      executor: 'ramping-arrival-rate',
      startRate: 100,
      timeUnit: '1s',
      preAllocatedVUs: 500,
      stages: [
        { duration: '30s', target: 2000 },  // 快速打到 2000 rps
        { duration: '2m',  target: 2000 },  // 维持
        { duration: '30s', target: 0 },
      ],
    },
  },
};
```

**监控 Kafka lag：**

```bash
# 实时观察消费者积压
kafka-consumer-groups.sh --bootstrap-server kafka:9092 \
  --describe --group billing-consumer-group

# 期望：lag < 10000，且压测结束后 5min 内追平
```

**通过标准：**

- Kafka 消息无丢失（Producer acks=all）
- 峰值 lag ≤ 50,000 条
- 压测结束后 5 分钟内消费者追平（lag → 0）
- Java 消费者 GC 时间 ≤ 200ms/min

---

### 场景 8：脉冲突发流量（Spike Test）

**目的：** 模拟突发流量 10× 峰值，验证系统降级策略与恢复时间。

```javascript
export const options = {
  stages: [
    { duration: '1m',  target: 100 },   // 基线
    { duration: '10s', target: 1000 },  // 突刺：瞬间 10×
    { duration: '3m',  target: 1000 },  // 维持高压
    { duration: '10s', target: 100 },   // 回落
    { duration: '2m',  target: 100 },   // 观察恢复
  ],
};
```

**观察点：**

- 突刺期间限流 429 比例（保护后端）
- Go 网关 CPU / 内存峰值
- PostgreSQL 连接池是否耗尽（max_connections）
- 流量回落后 P99 恢复到基线水平的时间 ≤ 30s

---

### 场景 9：Token 消耗预估准确性

**目的：** 验证网关上报的 `prompt_tokens` / `completion_tokens` / `cached_tokens` 与 Provider 实际返回值一致，客户端预估值与实际计费误差在允许范围内。

**背景：**

不同模型使用不同的 Tokenizer（GPT 系列用 tiktoken，Claude 系列用自研 tokenizer），网关在请求前可基于客户端上报的预估值做预扣费，请求完成后用 Provider 返回的实际值结算差额。本场景验证：

1. 网关透传的 `usage` 字段与 Provider 实际返回值零误差
2. 预扣费金额与实际结算金额的差异在 ±5% 以内
3. 跨模型（不同 tokenizer）场景下计量准确性

```python
# Locust 脚本：Token 预估准确性测试
from locust import HttpUser, task, between
import tiktoken
import json

class TokenEstimationUser(HttpUser):
    wait_time = between(0.1, 0.5)

    def estimate_tokens(self, messages, model="gpt-4o"):
        """客户端预估 prompt_tokens（使用 tiktoken）"""
        enc = tiktoken.encoding_for_model(model)
        total = 0
        for msg in messages:
            total += 4  # 每条消息固定开销
            total += len(enc.encode(msg['content']))
        return total + 2  # 回复前缀

    @task(3)
    def test_short_prompt(self):
        """短文本：预估误差应 < 5%"""
        messages = [{"role": "user", "content": "用一句话解释量子纠缠"}]
        estimated = self.estimate_tokens(messages)

        with self.client.post("/v1/chat/completions",
            json={"model": "gpt-4o", "messages": messages, "stream": False},
            headers={
                "Authorization": "Bearer vk-token-test",
                "X-Estimated-Tokens": str(estimated),
            },
            catch_response=True
        ) as resp:
            if resp.status_code == 200:
                actual = resp.json()['usage']['prompt_tokens']
                error_rate = abs(actual - estimated) / actual
                if error_rate > 0.05:
                    resp.failure(f"Token估算误差过大: 估={estimated} 实={actual} 误差={error_rate:.2%}")
                else:
                    resp.success()

    @task(2)
    def test_long_context(self):
        """长上下文（message_count=10）：累积误差验证"""
        messages = [
            {"role": "system", "content": "你是一个专业的数据分析师，擅长解读复杂的数据报告。"},
        ] + [
            {"role": "user" if i % 2 == 0 else "assistant",
             "content": f"这是第{i//2+1}轮对话内容，包含一些业务数据分析的讨论。" * 5}
            for i in range(10)
        ] + [{"role": "user", "content": "请总结以上分析要点"}]

        with self.client.post("/v1/chat/completions",
            json={"model": "gpt-4o", "messages": messages, "stream": False},
            headers={"Authorization": "Bearer vk-token-test"},
            catch_response=True
        ) as resp:
            if resp.status_code == 200:
                usage = resp.json().get('usage', {})
                required_fields = ['prompt_tokens', 'completion_tokens', 'total_tokens']
                for field in required_fields:
                    if field not in usage:
                        resp.failure(f"缺少 usage 字段: {field}")
                        return
                if usage['total_tokens'] != usage['prompt_tokens'] + usage['completion_tokens']:
                    resp.failure(f"total_tokens 加和不一致: {usage}")
                    return
                resp.success()

    @task(1)
    def test_cross_model_consistency(self):
        """跨模型计量：同一 prompt 重复请求，token 数必须完全一致"""
        payload_base = {"messages": [{"role": "user", "content": "Hello, world! 你好世界。"}],
                        "stream": False}
        for model in ["gpt-4o", "gpt-4o-mini", "claude-3-5-sonnet"]:
            self.client.post("/v1/chat/completions",
                json={**payload_base, "model": model},
                headers={"Authorization": "Bearer vk-token-test"})
```

**k6 补充脚本（大并发下计量不丢失）：**

```javascript
import http from 'k6/http';
import { Counter } from 'k6/metrics';

const successRequests = new Counter('success_requests');

export const options = {
  scenarios: {
    token_metering: {
      executor: 'constant-arrival-rate',
      rate: 500,
      timeUnit: '1s',
      duration: '5m',
      preAllocatedVUs: 600,
    },
  },
};

export default function () {
  const res = http.post(GATEWAY_URL, JSON.stringify({
    model: 'gpt-4o',
    messages: [{ role: 'user', content: `压测消息 ${Date.now()}` }],
    stream: false,
  }), { headers: { Authorization: 'Bearer vk-token-test' } });

  if (res.status === 200) successRequests.add(1);
}

export function handleSummary(data) {
  // 压测结束后查询数据库记录数，与此处 success_requests 对比
  // 预期：DB 中 billing_records 条数 = 成功请求数（允许 Kafka 消费延迟 ±0.1%）
  console.log('成功请求数:', data.metrics.success_requests.values.count);
}
```

**Token 计量验证矩阵：**


| 验证维度                | 验证方法                                               | 通过标准                                |
| ------------------- | -------------------------------------------------- | ----------------------------------- |
| 网关上报 vs Provider 返回 | 对比响应中 `usage` 与 Mock Server 日志                     | 100% 一致，零误差                         |
| 客户端预估 vs 实际计费       | tiktoken 预估 vs 网关上报 prompt_tokens                  | 误差 ≤ 5%（短文本 ≤ 2%）                   |
| Cached Token 计量     | 相同 prompt 连续请求，第二次应有 cached_tokens                 | cached_tokens > 0 且 < prompt_tokens |
| 费用字段一致性             | `total_tokens = prompt_tokens + completion_tokens` | 100% 满足                             |
| 多模型 tokenizer 稳定性   | 同 prompt 同模型重复 100 次                               | 每次 token 数完全相同                      |
| 高并发下计量无丢失           | 2000 rps 下对比请求数 vs 计费记录数                           | 计费记录数 = 成功请求数                       |


---

## 七、执行顺序

```
【第0步】梯度并发基准（§3）— 建立各并发级别下的性能与资源水位基线
         ↓
【第1步】场景3（认证缓存）→ 场景1（基准）→ 场景2（限流）→ 场景9（Token计量）
         ↓
【第2步】场景4（SSE流式）→ 场景7（Kafka反压）→ 场景6（余额一致性）
         ↓
【第3步】场景5（Fallback）→ 场景8（脉冲突发）
```

> - 梯度并发基准必须在所有场景之前跑，结果作为后续场景的对比基线。
> - 每个场景结束后，检查 CPU / 内存是否回落到基线水平，再开始下一个。
> - 场景 8 脉冲测试放最后执行，避免影响其他场景的基线数据。

---

## 八、补充场景（基于 API 设计文档）

> 以下场景基于`控制层对外API详细设计-三章版.md`（52个接口）补充，覆盖原方案未涉及的控制层接口压测。

---

### 场景 10：控制层管理 API 性能

**目的：** 验证高并发下 Tenant Management API 和 Public Catalog API 的响应时间，重点覆盖用量查询、Key 管理、模型目录三类高频接口。

```javascript
import http from 'k6/http';
import { check } from 'k6';

const CONTROL_BASE = 'http://control-api';
const headers = { Authorization: 'Bearer at-test-admin-001' };

export const options = {
  scenarios: {
    usage_query:  { executor: 'constant-arrival-rate', rate: 100, timeUnit: '1s', duration: '5m', preAllocatedVUs: 150, exec: 'queryUsage' },
    log_query:    { executor: 'constant-arrival-rate', rate: 50,  timeUnit: '1s', duration: '5m', preAllocatedVUs: 80,  exec: 'queryLogs' },
    key_manage:   { executor: 'constant-arrival-rate', rate: 20,  timeUnit: '1s', duration: '5m', preAllocatedVUs: 30,  exec: 'manageKeys' },
    catalog_read: { executor: 'constant-arrival-rate', rate: 200, timeUnit: '1s', duration: '5m', preAllocatedVUs: 250, exec: 'readCatalog' },
  },
};

export function queryUsage() {
  const res = http.get(
    `${CONTROL_BASE}/v1/tenant/usage?start_at=2026-04-01T00:00:00Z&end_at=2026-04-21T00:00:00Z&group_by=model_name&page_size=50`,
    { headers }
  );
  check(res, { 'usage 200': (r) => r.status === 200, 'usage < 500ms': (r) => r.timings.duration < 500 });
}

export function queryLogs() {
  const res = http.get(`${CONTROL_BASE}/v1/tenant/logs?page_size=20`, { headers });
  check(res, { 'logs 200': (r) => r.status === 200, 'logs < 800ms': (r) => r.timings.duration < 800 });
}

export function manageKeys() {
  const res = http.post(`${CONTROL_BASE}/v1/tenant/api-keys`, JSON.stringify({
    name: `stress-key-${Date.now()}`,
    team_id: 'team-test-001',
    rpm_limit: 100,
    budget_cap_minor: 100000,
  }), { headers: { ...headers, 'Content-Type': 'application/json' } });
  check(res, { 'create key 201': (r) => r.status === 201 });
}

export function readCatalog() {
  // GET /v1/catalog/models 为公共接口，无需认证
  const res = http.get(`${CONTROL_BASE}/v1/catalog/models?page_size=20`);
  check(res, { 'catalog 200': (r) => r.status === 200, 'catalog < 100ms': (r) => r.timings.duration < 100 });
}
```

**通过标准：**


| 接口                         | P99 响应时间 | 错误率    |
| -------------------------- | -------- | ------ |
| `GET /v1/tenant/usage`     | ≤ 500ms  | < 0.5% |
| `GET /v1/tenant/logs`      | ≤ 800ms  | < 0.5% |
| `POST /v1/tenant/api-keys` | ≤ 300ms  | < 0.5% |
| `GET /v1/catalog/models`   | ≤ 100ms  | < 0.1% |


---

### 场景 11：配置热发布对网关请求的影响

**目的：** 验证运营人员执行 `POST /internal/ops/config-releases/{id}:activate` 时，网关热更新过程中推理请求不中断、延迟不抖动。

```python
import threading, requests, time

GATEWAY_URL = 'http://gateway/v1/chat/completions'
CONTROL_URL = 'http://control-api/internal/ops/config-releases'
INTERNAL_TOKEN = 'internal-jwt-test'
latencies = []
stop_flag = False

def send_inference():
    while not stop_flag:
        t0 = time.time()
        requests.post(GATEWAY_URL,
            json={"model": "gpt-4o", "messages": [{"role": "user", "content": "ping"}], "stream": False},
            headers={"Authorization": "Bearer vk-test-001"})
        latencies.append((time.time() - t0) * 1000)
        time.sleep(0.05)

def trigger_config_release():
    time.sleep(30)  # 30 秒后触发发布
    r = requests.post(CONTROL_URL,
        json={"description": "stress-test-release", "changes": [{"type": "routing_policy_update", "logical_model_id": "lm-gpt4o"}]},
        headers={"Authorization": f"Bearer {INTERNAL_TOKEN}"})
    release_id = r.json()['data']['release_id']
    # 激活（异步，返回 202）
    requests.post(f"{CONTROL_URL}/{release_id}:activate",
        headers={"Authorization": f"Bearer {INTERNAL_TOKEN}",
                 "Idempotency-Key": f"activate-{release_id}",
                 "X-Operator-Reason": "stress-test"})
    print(f"Config release activated at t=30s, release_id={release_id}")

threads = [threading.Thread(target=send_inference), threading.Thread(target=trigger_config_release)]
for t in threads: t.start()
time.sleep(90)
stop_flag = True
for t in threads: t.join()
# 分析 t=25~35s 窗口内的延迟变化（激活前后 5s 对比）
```

**通过标准：**

- 配置激活前后 10s 窗口内，P99 延迟波动 ≤ 50ms
- 推理请求错误率在激活期间 < 0.5%
- `activate` 接口（返回 202）响应时间 ≤ 200ms

---

### 场景 12：幂等性并发验证

**目的：** 验证带 `Idempotency-Key` 的写接口（订单创建、配置激活、账单导入）在高并发重复提交时，只产生一次副作用。

```javascript
import http from 'k6/http';
import { check } from 'k6';
import { uuidv4 } from 'https://jslib.k6.io/k6-utils/1.4.0/index.js';

export const options = { vus: 50, duration: '3m' };

export default function () {
  const idempotencyKey = uuidv4();  // 每个 VU 一个唯一 Key
  const payload = JSON.stringify({ amount_minor: 10000, currency: 'CNY' });

  // 同一 VU 用同一 Idempotency-Key 连续提交 5 次
  const results = [];
  for (let i = 0; i < 5; i++) {
    const res = http.post('http://control-api/v1/tenant/orders', payload, {
      headers: {
        'Authorization': 'Bearer at-test-001',
        'Content-Type': 'application/json',
        'Idempotency-Key': idempotencyKey,
      },
    });
    results.push({ status: res.status, order_id: res.json('data.order_id') });
  }

  const firstOrderId = results[0].order_id;
  check(results, {
    'all return same order_id': (r) => r.every(item => item.order_id === firstOrderId),
    'first is 201 rest are 200': (r) => r[0].status === 201 && r.slice(1).every(item => item.status === 200),
  });
}
```

**通过标准：**

- 相同 `Idempotency-Key` 重复提交：100% 返回相同 `order_id`
- 数据库中该 Key 对应订单数 = 1（无重复记录）
- 首次 201，后续重复均为 200

---

### 场景 13：集群线性扩展验证

**目的：** 验证从 1 节点扩展到 4 节点时，吞吐近似线性增长（扩展效率 ≥ 80%）。

```bash
for nodes in 1 2 4; do
    echo "=== 测试 ${nodes} 节点 ==="
    kubectl scale deployment gateway --replicas=${nodes}
    sleep 30  # 等待就绪
    k6 run --vus 500 --duration 5m \
      --summary-export "result_${nodes}nodes.json" \
      gateway_baseline.js
done
```

**结果记录表：**


| 节点数  | 实测 QPS | P99 (ms) | 错误率 | 扩展效率      |
| ---- | ------ | -------- | --- | --------- |
| 1 节点 |        |          |     | 基线 100%   |
| 2 节点 |        |          |     | 目标 ≥ 160% |
| 4 节点 |        |          |     | 目标 ≥ 320% |


> 扩展效率 = N节点QPS / (单节点QPS × N) × 100%，目标 ≥ 80%

---

### 场景 14：滚动发布 SSE 摘流

**目的：** 验证滚动升级（`kubectl rollout restart`）期间，正在进行的 SSE 流式连接不会大量异常中断（需配合 drain 机制）。

```javascript
export const options = { vus: 300, duration: '10m' };

export default function () {
  const res = http.post(GATEWAY_URL, JSON.stringify({
    model: 'gpt-4o',
    messages: [{ role: 'user', content: '写一篇500字文章' }],
    stream: true,
  }), { headers: { Authorization: 'Bearer vk-stream-001', Accept: 'text/event-stream' }, timeout: '120s' });

  check(res, {
    'graceful end with DONE': (r) => r.body.includes('[DONE]'),
    'no connection reset': (r) => !r.body.includes('connection reset'),
  });
}
// 压测开始 3 分钟后执行：kubectl rollout restart deployment/gateway
```

**通过标准：**

- 滚动发布期间 SSE 异常中断率 ≤ 1%
- 单节点 drain 完成时间 ≤ 30s

---

## 九、通过标准汇总

> 延迟指标分两类：**网关附加延迟**（基于 mock-fast 热路径场景）和**端到端延迟**（含上游 200ms mock 响应）。


| 场景             | 关键指标                | 通过阈值                                       | 说明                            |
| -------------- | ------------------- | ------------------------------------------ | ----------------------------- |
| 1 基准吞吐（网关附加延迟） | P99 网关自身开销          | **≤ 15ms**                                 | 基于 mock-fast 10ms 上游，对齐项目达标口径 |
| 1 基准吞吐（端到端）    | P99 含上游延迟 / 错误率     | P99 ≤ 500ms，错误率 **< 0.5%**                 |                               |
| 2 限流准确         | 429 超限精度            | 超限误差 ≤ 2%                                  |                               |
| 3 认证缓存         | Redis 命中率           | ≥ 95%                                      |                               |
| 4 SSE 并发（网关附加） | TTFT 附加延迟 P99       | **≤ 20ms**                                 | 对齐项目达标口径                      |
| 4 SSE 并发（资源）   | goroutine / FD / 内存 | 无泄漏，资源水位 CPU < 70%                         |                               |
| 5 Fallback     | 切换延迟                | ≤ 3s，Fallback 期错误率 ≤ 5%                    |                               |
| 6 余额一致         | 最终余额                | ≥ 0，超扣误差 ≤ 1%                              |                               |
| 7 Kafka 反压     | 消息积压 / 追平时间         | lag ≤ 50000，5min 内追平                       |                               |
| 8 脉冲突发         | 恢复时间                | P99 在 30s 内恢复基线                            |                               |
| 9 Token 计量     | 计量误差 / 记录完整性        | 网关 vs Provider 零误差，计费记录不丢失                 |                               |
| 10 控制层 API     | 各接口 P99             | usage ≤ 500ms，logs ≤ 800ms，catalog ≤ 100ms |                               |
| 11 配置热发布       | 发布期间延迟波动            | 激活前后 P99 波动 ≤ 50ms                         |                               |
| 12 幂等性         | 重复提交结果一致性           | 100% 返回相同 order_id，DB 无重复记录                |                               |
| 13 集群扩展        | 扩展效率                | 4 节点扩展效率 ≥ **80%**                         |                               |
| 14 滚动发布摘流      | SSE 中断率             | ≤ **1%**                                   | 对齐项目达标口径                      |


**一票否决项（对齐`网关性能专项压测设计.md`）：**

- 高压稳态下持续错误放大
- goroutine / fd 持续上涨且不回落
- 配置发布激活期间推理请求错误率 > 1%
- 滚动发布时 SSE 大量异常断流
- Fallback 触发后出现重试风暴

---

## 十、风险观察点

- **Kafka offset 提交失败** → 计量消息重复消费 → 重复计费（需幂等消费者）
- **Redis 主从切换瞬间** → 限流计数器暂时失效 → 短时间内限流失效
- **PostgreSQL 长事务** → 余额扣减行锁超时 → 请求报 503
- **goroutine 泄漏** → 内存持续增长 → 需 pprof 持续监控
- **Token 计量精度** → tiktoken 版本与 Provider 实际 tokenizer 存在差异 → 预估误差超标需更新客户端 tokenizer 版本
- **Cached Token 计费争议** → Provider 侧 cache 命中逻辑与网关上报不同步 → 需对账机制兜底

---

## 十一、测试报告模板

> 每次压测结束后，按以下模板填写报告，归档至项目文档目录。

---

### 测试报告

**报告编号：** PERF-202X-XXX
**测试日期：** YYYY-MM-DD
**测试人员：**
**审核人员：**
**报告版本：** v1.0

---

#### 7.1 测试概况


| 项目               | 内容                                   |
| ---------------- | ------------------------------------ |
| 测试目标             | （填写本次压测的核心目标，如"验证网关在 500 QPS 下的稳定性"） |
| 测试场景             | （填写本次执行的场景编号，如"场景 1、2、4"）            |
| 测试时长             | （总计耗时）                               |
| 测试环境             | 与方案 §2 一致 / 有差异（注明差异）                |
| Provider Mock 版本 | vX.X                                 |
| 网关版本             | Git Commit Hash: `xxxxxxx`           |
| 测试结论             | **通过 / 部分通过 / 未通过**                  |


---

#### 7.2 各场景测试结果


| 场景         | 并发 / 速率  | 持续时长   | QPS（实测） | P50 (ms) | P95 (ms) | P99 (ms) | 错误率 | 结论  |
| ---------- | -------- | ------ | ------- | -------- | -------- | -------- | --- | --- |
| 1 基准吞吐     | 500 VUs  | 9 min  |         |          |          |          |     | ✅/❌ |
| 2 限流准确     | 50 VUs   | 3 min  |         | —        | —        | —        |     | ✅/❌ |
| 3 认证缓存     | 200 VUs  | 5 min  |         |          |          |          |     | ✅/❌ |
| 4 SSE 并发   | 1000 VUs | 10 min |         | —        | —        | TTFT P99 |     | ✅/❌ |
| 5 Fallback | 100 VUs  | 7 min  |         |          |          |          |     | ✅/❌ |
| 6 余额一致     | 200 线程   | —      | —       | —        | —        | —        |     | ✅/❌ |
| 7 Kafka 反压 | 2000 rps | 3 min  |         |          |          |          |     | ✅/❌ |
| 8 脉冲突发     | 1000 VUs | 7 min  |         |          |          |          |     | ✅/❌ |
| 9 Token 计量 | 500 rps  | 5 min  |         |          |          |          |     | ✅/❌ |


---

#### 7.3 关键指标详情

**场景 1 — 网关基准吞吐**

```
实测 QPS：________  目标：≥ 500
P50 延迟：________ms
P95 延迟：________ms
P99 延迟：________ms  目标：≤ 2000ms
最大延迟：________ms
错误率：  ________%   目标：≤ 1%
错误分布：400（__次）/ 429（__次）/ 500（__次）/ 超时（__次）
```

**场景 2 — 限流准确性**

```
RPM 配置上限：100
实测每分钟 200 响应次数：________（目标：≤ 102）
429 响应中含 Retry-After 比例：________%（目标：100%）
超限误差：________%（目标：≤ 2%）
```

**场景 4 — SSE 流式并发**

```
峰值 goroutine 数：________（起始：________）
峰值 FD 使用数：________  系统上限：________
10min 末内存：________MB  起始：________MB  增长：________%
TTFT P50：________ms  P99：________ms（目标：≤ 1000ms）
```

**场景 6 — 余额扣减一致性**

```
初始余额：$________
成功请求数：________
被拒（402）请求数：________
最终余额（DB）：$________（目标：≥ 0）
超扣误差：________%（目标：≤ 1%）
```

**场景 7 — Kafka 计量反压**

```
峰值 consumer lag：________条（目标：≤ 50,000）
压测结束后追平耗时：________min（目标：≤ 5min）
消息丢失数：________条（目标：0）
Java 消费者最大 GC 停顿：________ms（目标：≤ 200ms/min）
```

**场景 9 — Token 计量准确性**

```
网关上报 vs Provider 返回一致率：________%（目标：100%）
客户端预估 vs 实际计费误差（短文本）：________%（目标：≤ 2%）
客户端预估 vs 实际计费误差（长上下文）：________%（目标：≤ 5%）
高并发下计费记录丢失数：________条（目标：0）
```

---

#### 7.4 资源水位（压测峰值）


| 节点               | CPU 峰值 | 内存峰值 | 网络带宽峰值 | 备注       |
| ---------------- | ------ | ---- | ------ | -------- |
| Go 网关（3节点均值）     | __%    | __GB | __Mbps |          |
| Nginx            | __%    | __GB | __Mbps |          |
| PostgreSQL       | __%    | __GB | __Mbps | 连接数峰值：__ |
| Redis Cluster    | __%    | __GB | __Mbps | 命中率：__%  |
| Kafka Broker（均值） | __%    | __GB | __Mbps |          |


---

#### 7.5 异常与中止记录


| 时间  | 场景  | 现象描述 | 是否触发中止条件 | 处理结果 |
| --- | --- | ---- | -------- | ---- |
|     |     |      | 是 / 否    |      |
|     |     |      | 是 / 否    |      |


> 无异常时填写：本次压测全程无异常，未触发任何中止条件。

---

#### 7.6 瓶颈与优化建议


| 优先级 | 瓶颈描述 | 影响场景 | 建议优化方案 | 预期收益 |
| --- | ---- | ---- | ------ | ---- |
| P0  |      |      |        |      |
| P1  |      |      |        |      |
| P2  |      |      |        |      |


> 无瓶颈时填写：各项指标均在目标范围内，暂无优化建议。

---

#### 7.7 结论与下一步

**总体结论：**

> （填写整体评价，如"9 个场景全部通过，系统在 500 QPS 下运行稳定，可支撑当前业务规模。建议在上线前针对 Kafka 反压场景进一步优化消费者并发数。"）

**遗留问题：**


| #   | 问题描述 | 责任人 | 计划解决时间 |
| --- | ---- | --- | ------ |
| 1   |      |     |        |


**下次压测计划：**

- 目标 QPS：（填写）
- 新增场景：（填写）
- 计划时间：（填写）

---

*本文档由研发团队维护，压测前请确认 Provider Mock Server 已就绪。*