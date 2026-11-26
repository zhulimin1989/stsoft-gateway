# Go 性能与退化 Harness 方案

结论：性能压测、退化压测、阈值校验、报告输出统一采用 Go。

这样做的原因不是“语言统一看起来更整洁”，而是为了让压测工具链也满足网关内核的工程标准：

- 和主项目同语言，开发、调试、review、CI 统一
- 可直接复用网关里的请求模型、协议适配、鉴权头、报告结构
- 更容易接入 `pprof`、`runtime/metrics`、自定义 trace、细粒度断言
- 后续要做集群压测控制器、退化注入编排、分布式报告聚合时，不会被脚本生态割裂

代价也明确：

- 需要自己维护 arrival-rate、混合 workload、直方图/分位数、报告格式
- 像 `k6` 那种现成 DSL 和现成图表不会白拿
- OS 级故障注入最终仍可能调用 `tc`、`iptables`、容器编排命令，但入口与编排仍由 Go 负责

## 1. 目录约定

- `scripts/perf/cmd/perfrunner`
  - 主压测入口，负责场景执行、报告输出
- `scripts/perf/cmd/assertthresholds`
  - 阈值校验入口，给本地回归和 CI 用
- `scripts/perf/cmd/redisdelay`
  - Redis 网络延迟注入入口，内部封装 `tc`
- `scripts/perf/pkg/loadgen`
  - 场景定义、HTTP 执行、统计汇总、报告读写
- `scripts/perf/requests`
  - 请求体样例
- `scripts/perf/report`
  - 报告目录约定

## 2. 场景映射

- `S1`：非流式固定 RPS 基线
- `S2`：热 key / 热租户
- `S3`：流式基线
- `S4`：chat non-stream + stream + embeddings 混合负载
- `S5`：fallback 压测
- `S6`：配置热更新压测
- `S7`：Redis 退化压测
- `S8`：长稳压测

当前实现是第一版 Go skeleton，已经具备：

- 固定速率发压
- 多 workload 并发执行
- `summary.json`、`env.txt`、`notes.txt` 输出
- 基础成功率、状态码、P50/P95/P99、TTFB 统计
- 基础阈值校验

当前还未补齐的高标准项：

- 更精准的 pacer，替代 `ticker` 级固定速率
- HDR Histogram 或等价高精度分位数结构
- 分布式多节点压测控制
- 原生 profiling 采集与自动归档
- 配置热更新、上游故障、Redis 抖动的更强编排能力

## 3. 使用方式

运行场景：

```bash
go run ./scripts/perf/cmd/perfrunner \
  -scenario S1 \
  -base-url http://127.0.0.1:8080 \
  -auth-token tk-demo \
  -duration 10m \
  -rate 200
```

CI 直接调用包装脚本：

```bash
SCENARIO=S1 \
BASE_URL=http://127.0.0.1:8080 \
AUTH_TOKEN=tk-demo \
scripts/perf/run_ci_scenario.sh
```

校验阈值：

```bash
go run ./scripts/perf/cmd/assertthresholds \
  -report scripts/perf/report/runs/2026-04-23/S1/120000/summary.json \
  -profile baseline
```

注入 Redis 延迟：

```bash
go run ./scripts/perf/cmd/redisdelay \
  -action apply \
  -device eth0 \
  -delay 100ms
```

清理 Redis 延迟：

```bash
go run ./scripts/perf/cmd/redisdelay \
  -action clear \
  -device eth0
```

## 4. 与“高标准商业网关内核”的关系

统一 Go 之后，性能和退化链路不再是外围脚本，而是内核工程的一部分。

这意味着后续开发要继续往下面收敛：

- 压测请求体与协议适配层共享模型定义，避免双份语义漂移
- 压测报告字段与线上观测字段统一，便于直接对照
- 退化注入入口做接口抽象，不把 `tc`、Redis、mock provider 写死在场景代码里
- 阈值校验纳入 CI，重构 Executor / Responder / postProcess 链时必须回归
