# MSK 多 VPC + SASL/SCRAM 下的 Go Kafka 可靠收发方案

> 日期：2026-05-15
> 范围：`tokenplatform-gateway` 当前 Kafka 状态说明，以及 Go 连接 Amazon MSK 进行可靠生产/消费的落地方案
> 目标：在 `Amazon MSK + multi-VPC private connectivity + SASL/SCRAM + TLS` 场景下，实现“业务上不丢消息、发送有确认、消费有确认”

---

## 0. 一句话结论

- 当前网关**已经有 Kafka 生产链路和 L2 outbox 兜底**，可靠性骨架是存在的。
- 但当前实现**还不能直接连接** `Amazon MSK multi-VPC private connectivity + SASL/SCRAM`，因为代码里只有明文 TCP 连接，没有 TLS / SCRAM 配置能力。
- 如果业务要求“消息持久化不能丢”，正确目标不是“绝对零重复”，而是：
  - **不静默丢失**
  - **发送端收到 broker 确认**
  - **消费端只有在本地落库成功后才提交 offset**
  - **允许重复投递，但必须靠幂等去重消化重复**
- 端到端推荐语义应是：**at-least-once + producer confirm + consumer manual commit + outbox/inbox + 幂等落库**。

---

## 1. 当前仓库 Kafka 情况说明

## 1.1 已有能力

当前网关仓库已经具备以下 Kafka 生产能力：

- 通过 `KAFKA_BROKERS` 激活 Kafka emitter，见 `config/gateway.yaml` 与 `cmd/gateway/wire_observe.go`
- 事件分为 5 个 topic：
  - `gateway.usage_events`
  - `gateway.error_events`
  - `gateway.process_events`
  - `gateway.request_events`
  - `gateway.ops_events`
- 使用 `segmentio/kafka-go`
- 默认 `async: false`，即同步发送，发送失败能返回给调用方
- 默认 `RequiredAcks = all`，生产成功要求 ISR broker 确认
- 发送失败后可以降级写入 PostgreSQL outbox
- 有独立 outbox worker 把失败消息回放到 Kafka

## 1.2 关键代码现状

### 启用方式

- `config/gateway.yaml`：Kafka 只暴露了 `brokers/topic/batch/async`
- `cmd/gateway/wire_observe.go`：只有 `KAFKA_BROKERS` 非空才启用 Kafka
- 若 broker 未配置，直接回退成 `LogEmitter`

### 生产可靠性

- `internal/observe/kafka_emitter.go`
  - 默认 `RequiredAcks = kafka.RequireAll`
  - 默认 `MaxAttempts = 5`
  - 默认 `WriteTimeout = 200ms`
  - `Async = false`
  - 失败后调用 `fallback.Insert(...)` 写入 outbox

### 持久化兜底

- `internal/outbox/writer.go`
  - Kafka 发送失败后，payload 会落到 `gw_event_outbox`
- `internal/outbox/worker.go`
  - 通过 `FOR UPDATE SKIP LOCKED` 抢占 pending 行
  - 失败后指数退避重试
  - 达到最大尝试次数后标记 `dead_letter`
- `internal/observe/kafka_replayer.go`
  - 使用同一套 `kafka.Writer` 进行回放，避免 live path 与 replay path 配置漂移

## 1.3 当前实现的优点

- 已有 **L1 Kafka / L2 Outbox** 双层可靠性
- `acks=all + async=false` 的默认方向正确
- 已经有 `gw_kafka_send_total`、`gw_outbox_inserts_total`、`gw_outbox_dead_letter_total` 等指标，便于告警
- 同租户按 key 哈希进同 partition，便于消费端保持租户内顺序

## 1.4 当前实现的缺口

当前代码还**不能直接用于** `Amazon MSK multi-VPC private connectivity + SASL/SCRAM`，原因如下：

- `internal/infra/config.go` 的 Kafka 配置没有：
  - `tls_enabled`
  - `sasl_mechanism`
  - `sasl_username`
  - `sasl_password`
- `internal/observe/kafka_emitter.go` 当前用的是：
  - `kafka.TCP(cfg.Brokers...)`
  - 没有 `Transport{TLS:..., SASL:...}`
- 因此当前实现只适合：
  - 明文 TCP Kafka
  - 或完全不需要 SASL/TLS 的内网场景

## 1.5 当前仓库对“不能丢”的实际语义

当前仓库更接近：

- **发送侧 at-least-once**
- **Kafka 不可用时落 PG outbox**
- **最终补发**

但它还不是完整的端到端“不丢账”方案，因为还缺：

- MSK SCRAM/TLS 连接能力
- 消费侧手动提交 offset 的规范实现文档
- 消费侧幂等落库/inbox 方案

---

## 2. 这次目标应该怎么定义

“消息持久化不能丢，发送和消费都需要确认”建议统一定义为：

### 2.1 发送确认

生产者只有在满足以下条件时，才认为消息发送成功：

- Kafka 返回成功
- `acks=all`
- topic 的 `min.insync.replicas` 条件满足

否则：

- 不能当成功
- 必须写入本地 outbox 或直接返回失败

### 2.2 消费确认

消费者只有在满足以下条件时，才提交 offset：

- 消息已经被业务代码处理完
- 本地事务已经提交成功
- 幂等记录已经落库成功

否则：

- 不提交 offset
- 等待 Kafka 重新投递

### 2.3 “不能丢”不是“不能重复”

在 Kafka + PostgreSQL 这样的跨系统架构中，最稳妥的目标不是“exactly once 到业务结果”，而是：

- **至少一次送达**
- **业务幂等**
- **重复可接受**
- **丢失不可接受**

最常见的关键窗口是：

1. 消费者业务事务已提交
2. 但提交 Kafka offset 前进程崩溃

这时消息会被重复消费。  
所以必须依赖幂等去重，而不是幻想“只消费一次”。

---

## 3. Amazon MSK + multi-VPC + SCRAM 的基础要求

## 3.1 网络与 bootstrap 地址

如果使用 `Amazon MSK multi-VPC private connectivity`，生产者和消费者都应该使用：

- `bootstrapBrokerStringVpcConnectivitySaslScram`

而不是普通的：

- `BootstrapBrokerStringSaslScram`

也不是普通 TLS 地址。

原因是 multi-VPC private connectivity 返回的是**VPC connectivity 专用 broker 地址**。

## 3.2 SCRAM 与 TLS

MSK 启用 `SASL/SCRAM` 后，client-broker 流量会启用 TLS。  
因此 Go 客户端必须配置：

- TLS
- SCRAM-SHA-512

不能继续按明文 TCP 来连。

## 3.3 MSK SCRAM secret 约束

SCRAM 凭据通常保存在 AWS Secrets Manager，常见约束包括：

- secret 名字以 `AmazonMSK_` 开头
- 不能使用 Secrets Manager 默认 KMS key
- MSK 仅支持 `SCRAM-SHA-512`

## 3.4 ACL

如果采用 SCRAM，topic/consumer-group 的授权要通过 Kafka ACL 管理。  
至少要分别给：

- producer principal
- consumer principal / consumer group

配置最小权限。

---

## 4. 推荐的端到端可靠性设计

## 4.1 发送侧

推荐链路：

```text
业务事件生成
  -> Kafka sync produce (acks=all)
      -> 成功：返回
      -> 失败：写 PG outbox
          -> worker 后台重试回放 Kafka
              -> 超过预算：dead_letter + 告警
```

发送侧的核心原则：

- `acks=all`
- `async=false`
- topic `replication.factor=3`
- topic `min.insync.replicas>=2`
- producer 重试有限次
- producer 最终失败必须落本地 outbox
- 消息必须带稳定业务主键，如：
  - `event_id`
  - `request_id`
  - `tenant_id`

## 4.2 消费侧

推荐链路：

```text
FetchMessage
  -> 开启本地 DB 事务
      -> 幂等去重（insert processed_event / inbox）
      -> 执行业务落库
      -> 提交本地事务
  -> CommitMessages
```

消费侧的核心原则：

- 关闭自动提交
- 不使用 `ReadMessage`
- 使用 `FetchMessage + CommitMessages`
- 只有本地事务提交成功后才 commit offset
- 用 inbox / processed_events 表保证幂等

## 4.3 为什么需要 inbox / processed_events

因为“业务成功但 offset 未提交”会导致重复消费。  
如果没有去重表，就会：

- 重复记账
- 重复扣额度
- 重复写下游

所以消费端必须为每条消息保存一个稳定唯一键，例如：

- `event_id`
- 没有 `event_id` 时可退化成 `request_id + topic + partition + offset`

更推荐直接使用业务级 `event_id`。

---

## 5. Go 生产者实现方案

下述示例基于当前仓库已使用的 `segmentio/kafka-go`，目标是：

- 连接 `MSK multi-VPC private connectivity`
- 使用 `SASL/SCRAM-SHA-512 + TLS`
- 同步发送
- broker 确认后才算成功

## 5.1 推荐配置

```go
type ProducerConfig struct {
    BrokersCSV   string
    Topic        string
    Username     string
    Password     string
    BatchSize    int
    BatchTimeout time.Duration
    WriteTimeout time.Duration
}
```

其中：

- `BrokersCSV` 应填 `bootstrapBrokerStringVpcConnectivitySaslScram`
- `Username/Password` 来自关联到 MSK 的 SCRAM secret

## 5.2 Go 生产者示例

```go
package main

import (
    "context"
    "crypto/tls"
    "encoding/json"
    "fmt"
    "strings"
    "time"

    "github.com/segmentio/kafka-go"
    "github.com/segmentio/kafka-go/sasl/scram"
)

type Event struct {
    EventID   string    `json:"event_id"`
    RequestID string    `json:"request_id"`
    TenantID  string    `json:"tenant_id"`
    Kind      string    `json:"kind"`
    CreatedAt time.Time `json:"created_at"`
}

type ProducerConfig struct {
    BrokersCSV   string
    Topic        string
    Username     string
    Password     string
    BatchSize    int
    BatchTimeout time.Duration
    WriteTimeout time.Duration
}

func NewWriter(cfg ProducerConfig) (*kafka.Writer, error) {
    mech, err := scram.Mechanism(scram.SHA512, cfg.Username, cfg.Password)
    if err != nil {
        return nil, fmt.Errorf("build scram mechanism: %w", err)
    }

    transport := &kafka.Transport{
        TLS: &tls.Config{
            MinVersion: tls.VersionTLS12,
        },
        SASL: mech,
    }

    w := &kafka.Writer{
        Addr:         kafka.TCP(strings.Split(cfg.BrokersCSV, ",")...),
        Topic:        cfg.Topic,
        Balancer:     &kafka.Hash{},
        RequiredAcks: kafka.RequireAll,
        Async:        false,
        BatchSize:    cfg.BatchSize,
        BatchTimeout: cfg.BatchTimeout,
        MaxAttempts:  5,
        WriteTimeout: cfg.WriteTimeout,
        Compression:  kafka.Snappy,
        Transport:    transport,
    }
    return w, nil
}

func SendEvent(ctx context.Context, w *kafka.Writer, evt Event) error {
    payload, err := json.Marshal(evt)
    if err != nil {
        return fmt.Errorf("marshal event: %w", err)
    }

    key := evt.TenantID
    if key == "" {
        key = evt.RequestID
    }
    if key == "" {
        key = evt.EventID
    }

    sendCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
    defer cancel()

    err = w.WriteMessages(sendCtx, kafka.Message{
        Key:   []byte(key),
        Value: payload,
        Time:  time.Now(),
        Headers: []kafka.Header{
            {Key: "event_id", Value: []byte(evt.EventID)},
            {Key: "request_id", Value: []byte(evt.RequestID)},
        },
    })
    if err != nil {
        return fmt.Errorf("write kafka message: %w", err)
    }
    return nil
}
```

## 5.3 生产者“不能丢”的正确做法

仅靠 `WriteMessages` 成功还不够，业务上要进一步区分两类场景：

### 场景 A：消息只是旁路观测事件

例如审计、埋点、请求明细。

可采用：

- 先尝试 Kafka
- 失败后写 PG outbox
- 后台 worker 补发

这也是当前网关现有设计方向。

### 场景 B：消息是业务主事实

例如：

- 余额扣减事实
- 订单创建事实
- 对账主流水

推荐使用 **Transactional Outbox**：

1. 业务事务提交时，同时把消息写入本地 DB outbox
2. 独立 relay 读取 outbox 并发送到 Kafka
3. 发送成功后将 outbox 行标记 delivered

这样即使应用在“业务已提交但 Kafka 还没发出”时崩溃，也不会丢消息。

换句话说：

- 当前网关已有的是“**发送失败时落 outbox**”
- 更强的一致性方案是“**业务事务内先写 outbox，再异步发 Kafka**”

如果你的消息是账务主事实，推荐后者。

---

## 6. Go 消费者实现方案

消费端如果要求“消费需要确认、落库不能丢”，不要使用自动提交。

## 6.1 错误示例

错误做法：

- 使用 `ReadMessage`
- 或业务处理前提前 commit

这样会出现：

- offset 已提交
- 但本地事务还没成功
- 进程崩溃后消息无法再补回

这是真正的“丢消息”。

## 6.2 正确的读取模式

```go
package main

import (
    "context"
    "crypto/tls"
    "database/sql"
    "encoding/json"
    "fmt"
    "strings"
    "time"

    "github.com/segmentio/kafka-go"
    "github.com/segmentio/kafka-go/sasl/scram"
)

type ConsumerConfig struct {
    BrokersCSV string
    Topic      string
    GroupID    string
    Username   string
    Password   string
}

type Event struct {
    EventID   string    `json:"event_id"`
    RequestID string    `json:"request_id"`
    TenantID  string    `json:"tenant_id"`
    Kind      string    `json:"kind"`
    CreatedAt time.Time `json:"created_at"`
}

func NewReader(cfg ConsumerConfig) (*kafka.Reader, error) {
    mech, err := scram.Mechanism(scram.SHA512, cfg.Username, cfg.Password)
    if err != nil {
        return nil, fmt.Errorf("build scram mechanism: %w", err)
    }

    dialer := &kafka.Dialer{
        Timeout:       10 * time.Second,
        DualStack:     true,
        TLS:           &tls.Config{MinVersion: tls.VersionTLS12},
        SASLMechanism: mech,
    }

    r := kafka.NewReader(kafka.ReaderConfig{
        Brokers:        strings.Split(cfg.BrokersCSV, ","),
        GroupID:        cfg.GroupID,
        Topic:          cfg.Topic,
        Dialer:         dialer,
        MinBytes:       1,
        MaxBytes:       10e6,
        CommitInterval: 0,
    })
    return r, nil
}

func ConsumeLoop(ctx context.Context, db *sql.DB, r *kafka.Reader) error {
    for {
        msg, err := r.FetchMessage(ctx)
        if err != nil {
            return fmt.Errorf("fetch message: %w", err)
        }

        if err := handleMessageTx(ctx, db, msg); err != nil {
            // 不 commit，让 Kafka 之后重投
            continue
        }

        if err := r.CommitMessages(ctx, msg); err != nil {
            return fmt.Errorf("commit message: %w", err)
        }
    }
}

func handleMessageTx(ctx context.Context, db *sql.DB, msg kafka.Message) error {
    var evt Event
    if err := json.Unmarshal(msg.Value, &evt); err != nil {
        return fmt.Errorf("unmarshal event: %w", err)
    }

    tx, err := db.BeginTx(ctx, nil)
    if err != nil {
        return err
    }
    defer tx.Rollback()

    // 1) 幂等登记：已处理过则直接视为成功
    res, err := tx.ExecContext(ctx, `
        INSERT INTO processed_events (consumer_name, event_id, topic, partition)
        VALUES ($1, $2, $3, $4)
        ON CONFLICT DO NOTHING
    `, "billing-consumer", evt.EventID, msg.Topic, msg.Partition)
    if err != nil {
        return fmt.Errorf("insert processed_events: %w", err)
    }

    rows, err := res.RowsAffected()
    if err != nil {
        return fmt.Errorf("rows affected: %w", err)
    }
    if rows == 0 {
        // 已处理过，直接提交事务并允许 commit offset
        return tx.Commit()
    }

    // 2) 执行业务写入
    _, err = tx.ExecContext(ctx, `
        INSERT INTO billing_ledger (event_id, request_id, tenant_id, kind, created_at)
        VALUES ($1, $2, $3, $4, $5)
    `, evt.EventID, evt.RequestID, evt.TenantID, evt.Kind, evt.CreatedAt)
    if err != nil {
        return fmt.Errorf("insert business row: %w", err)
    }

    // 3) 本地事务提交成功后，外层才会 commit offset
    if err := tx.Commit(); err != nil {
        return fmt.Errorf("commit db tx: %w", err)
    }
    return nil
}
```

## 6.3 推荐的去重表

```sql
CREATE TABLE processed_events (
    consumer_name text        NOT NULL,
    event_id      text        NOT NULL,
    topic         text        NOT NULL,
    partition     integer     NOT NULL,
    processed_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (consumer_name, event_id)
);
```

如果某些消息没有稳定 `event_id`，则应改为：

- 先在生产端补齐 `event_id`
- 不建议长期依赖 `topic + partition + offset` 当业务幂等键

因为 offset 是传输层标识，不是业务主键。

## 6.4 消费确认的严格顺序

正确顺序必须是：

1. `FetchMessage`
2. 本地事务内幂等检查
3. 本地事务内业务落库
4. 提交本地事务
5. `CommitMessages`

不能改成：

1. `FetchMessage`
2. `CommitMessages`
3. 再做业务处理

后者一旦业务失败，就是不可恢复的数据丢失。

---

## 7. 生产与消费两侧的“确认”到底是什么

## 7.1 发送确认

发送确认不是“消息已经从 socket 发出去”，而是：

- Kafka broker 已返回成功
- 且 `acks=all`
- 且 `min.insync.replicas` 满足

这是生产侧的确认。

## 7.2 消费确认

消费确认也不是“程序读到了消息”，而是：

- 本地事务成功
- 幂等记录成功
- offset 提交成功

这是消费侧的确认。

## 7.3 两侧都确认后，仍可能重复

即使这样，仍可能出现重复：

- 业务事务成功
- 但 `CommitMessages` 请求超时
- 进程退出

重启后 Kafka 可能再次投递这条消息。  
因此“消费确认”解决的是**不丢**，不是**不重**。

---

## 8. 推荐的 Kafka / MSK 参数基线

## 8.1 Topic / Cluster

- `replication.factor = 3`
- `min.insync.replicas = 2`
- 禁用无控制的自动建 topic
- 对账务/审计类 topic 使用足够长的保留时间

## 8.2 Producer

- `acks = all`
- `async = false`
- `maxAttempts = 5` 或更高
- `writeTimeout` 不要过短
- key 保持稳定：
  - 同租户顺序要求高时用 `tenant_id`
  - 否则至少保证同一业务实体稳定 key

## 8.3 Consumer

- `CommitInterval = 0`，显式同步提交
- 使用 `FetchMessage + CommitMessages`
- 业务写入必须放事务
- 必须有幂等表 / inbox 表

---

## 9. 对当前网关的具体建议

## 9.1 立即可保留的部分

这些现有设计是正确的，可以保留：

- `BufferedEmitter`
- `acks=all`
- `async=false`
- Kafka 失败写 outbox
- outbox worker 回放
- 失败指标与 dead_letter 指标

## 9.2 必须新增的部分

为了接入 `MSK multi-VPC + SCRAM`，建议补这些配置：

```yaml
kafka:
  brokers: "${KAFKA_BROKERS}"
  usage_topic: "gateway.usage_events"
  error_topic: "gateway.error_events"
  process_topic: "gateway.process_events"
  request_topic: "gateway.request_events"
  ops_topic: "gateway.ops_events"
  batch_size: 100
  batch_ms: 10
  async: false
  tls_enabled: true
  sasl_mechanism: "SCRAM-SHA-512"
  sasl_username: "${KAFKA_SASL_USERNAME}"
  sasl_password: "${KAFKA_SASL_PASSWORD}"
```

对应代码上要补：

- `internal/infra/config.go`：新增 TLS/SASL 字段
- `cmd/gateway/wire_observe.go`：把新字段传给 `observe.KafkaConfig`
- `internal/observe/kafka_emitter.go`：构造带 `TLS + SASL/SCRAM` 的 `kafka.Transport`

## 9.3 当前网关与更强一致性方案的差别

当前网关是：

- **先发 Kafka**
- **失败再写 outbox**

更强的一致性方案是：

- **业务事务里先写 outbox**
- **后台 relay 发 Kafka**

如果 Kafka 里的消息承担的是：

- 计费主事实
- 余额主事实
- 不可重建审计事实

建议演进到后者。

---

## 10. 实施顺序建议

建议按下面顺序落地：

### 第 1 步：先打通 MSK SCRAM 连接

- 使用 `bootstrapBrokerStringVpcConnectivitySaslScram`
- 在 gateway 中补 TLS/SCRAM 连接能力
- 用最小测试 topic 验证生产成功

### 第 2 步：保留现有 outbox 兜底

- Kafka 写失败时落 `gw_event_outbox`
- 启动 worker 自动回放
- 配好告警

### 第 3 步：消费侧全部改成显式提交

- 禁止 `ReadMessage`
- 统一改成 `FetchMessage + CommitMessages`
- 统一补 `processed_events` 表

### 第 4 步：如果消息属于账务主事实，再演进为事务型 outbox

- 业务事务与 outbox 插入放一个 DB 事务
- relay 异步发 Kafka
- 彻底消除“业务成功但事件没写出”的窗口

---

## 11. 最终结论

针对“Go 连 Kafka 发消息、Go 连 Kafka 消费消息、消息持久化不能丢、发送和消费都需要确认”这个目标，建议最终标准定为：

- **MSK multi-VPC private connectivity**
- **SASL/SCRAM-SHA-512 + TLS**
- **Producer: `acks=all` + sync write + outbox fallback**
- **Consumer: `FetchMessage + manual commit + DB transaction + idempotency`**
- **端到端语义：at-least-once，不静默丢失，允许重复，靠幂等消化**

对当前仓库来说：

- **现有可靠性框架是可用的**
- **当前缺的是 MSK SCRAM/TLS 接入能力**
- **如果你要的是“业务上不能丢”，消费侧幂等与 offset 提交顺序必须和发送侧可靠性同等重要**

---

## 参考资料

- Amazon MSK: multi-VPC private connectivity  
  https://docs.aws.amazon.com/msk/latest/developerguide/aws-access-mult-vpc.html
- Amazon MSK: SASL/SCRAM authentication  
  https://docs.aws.amazon.com/msk/latest/developerguide/msk-password-howitworks.html
- Amazon MSK: connect with SCRAM  
  https://docs.aws.amazon.com/msk/latest/developerguide/msk-password-tutorial-connect.html
- Amazon MSK: set up SCRAM secret  
  https://docs.aws.amazon.com/msk/latest/developerguide/msk-password-tutorial.html
- Amazon MSK: bootstrap brokers API  
  https://docs.aws.amazon.com/msk/1.0/apireference/clusters-clusterarn-bootstrap-brokers.html
- `segmentio/kafka-go` package docs  
  https://pkg.go.dev/github.com/segmentio/kafka-go
- `segmentio/kafka-go` SCRAM docs  
  https://pkg.go.dev/github.com/segmentio/kafka-go/sasl/scram
- Apache Kafka broker/topic durability docs  
  https://kafka.apache.org/42/configuration/broker-configs/
  https://kafka.apache.org/40/configuration/topic-level-configs/
