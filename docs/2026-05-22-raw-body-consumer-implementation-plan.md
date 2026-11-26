# RawBody Consumer 实施计划

> 状态：Ready for review
> 日期：2026-05-22
> 范围：raw body 消费端（Ingest Worker + PG + S3）
> 依赖主文档：
> - `docs/2026-05-22-event-system-master-design.md` §9.6 / §9.7
> - `docs/2026-05-21-raw-body-capture-design.md` §15.1

---

## 1. 目标

本计划只回答一个问题：

**消费方要按什么顺序把 `gw.raw_body` 从“能收消息”落成“可生产入库、可回查、可监控”的系统。**

不覆盖：

- 取回 API
- 报表 / 分析查询
- 审批 / RBAC / 合规治理

---

## 2. 最终形态

目标架构：

```text
Kafka(gw.raw_body)
   -> Ingest Worker
      -> PostgreSQL(raw_body_events metadata + inline payload)
      -> S3(external payload)
      -> DLQ / metrics / alert
```

最终 contract：

- 去重主键：`event_id`
- inline：落 PG `payload_inline`
- external：PG 存 URI + 元数据，正文在对象存储
- `failed:<reason>`：表示 external 上传失败，不可取回
- `RequestEvent.raw_body_refs.payload_uri`：允许乐观引用，消费方必须容忍 404

---

## 3. 模块拆分

建议消费方按 6 个模块拆：

### 3.1 `internal/rawbody/consumer`

职责：

- 订阅 `gw.raw_body`
- decode `RawBodyEvent`
- 控制 ack / retry / DLQ

输入：

- Kafka message

输出：

- `ingest.Service.Ingest(ctx, event)`

### 3.2 `internal/rawbody/ingest`

职责：

- 串联去重、payload 校验、PG 落库
- 封装 ingest 主流程

输入：

- `RawBodyEvent`

输出：

- 成功 / retryable error / terminal error

### 3.3 `internal/rawbody/store`

职责：

- PG 表写入
- `event_id` 去重判断
- request_id / event_id 查询基础能力

关键接口：

- `Exists(eventID string) (bool, error)`
- `Insert(event RawBodyEvent, payloadInline []byte) error`

### 3.4 `internal/rawbody/objectstore`

职责：

- external payload 取回
- checksum 校验
- 404 / permission / timeout 归类

关键接口：

- `Fetch(uri string) ([]byte, error)`

### 3.5 `internal/rawbody/frames`

职责：

- SSE 拼帧工具
- 按 `(request_id, capture_kind, attempt_index, frame_seq)` 排序和完整性校验

说明：

- 这个模块 Phase 1 不一定对 ingest 阻塞，但建议先把 library 做出来，避免后面分析链重复造轮子

### 3.6 `internal/rawbody/metrics`

职责：

- consumer lag
- DLQ count
- ingest latency
- checksum mismatch
- failed URI count

---

## 4. 数据库与对象存储边界

## 4.1 PostgreSQL 存什么

- `event_id`
- `request_id`
- `capture_kind`
- `attempt_index`
- `captured_at`
- `payload_storage`
- `payload_inline`（仅 inline）
- `payload_uri`（仅 external）
- `payload_size_bytes`
- `payload_sha256`
- `truncated`
- `headers`
- `content_type`
- `content_encoding`
- `scrub_summary`
- `frame_seq`
- `is_final`
- `stream_end_reason`
- 7 个 mirror 便利字段

以 master `§9.7.4` 为准。

## 4.2 S3 存什么

- 仅 external payload 正文
- inline 不进 S3

## 4.3 失败对象怎么表示

- external payload 获取失败或 gateway 已标失败时：
  - `payload_uri = failed:<reason>`
  - 仍允许元数据入 PG
  - 不允许任何“自动当成真实对象地址继续抓取”的逻辑

---

## 5. 开发顺序

### Phase 1：先把 contract 跑通

1. 建 Kafka consumer
2. 引入 `RawBodyEvent` schema decoder
3. 建 PG `raw_body_events` 表
4. 实现 `event_id` 去重
5. 实现 inline 入库
6. 实现 external 元数据入库

通过标准：

- inline / external 各至少 1 条消息可成功入库

### Phase 2：补可靠性与异常路径

1. retry / backoff
2. DLQ
3. `failed:<reason>` 分支
4. checksum mismatch 告警
5. 404 容忍逻辑

通过标准：

- external 不存在 / 失败 URI / checksum 错误都可稳定分类

### Phase 3：补运维与容量

1. PG 分区 + TTL
2. S3 lifecycle
3. lag 监控
4. ingest latency 监控
5. 回放 / 排障 runbook

通过标准：

- 生产前 checklist 可全绿

### Phase 4：补数据可用性

1. SSE 拼帧工具
2. by request_id / by event_id 查询工具
3. 最小取回脚本

说明：

- 这阶段仍不等于正式取回 API，只是让排障和验证不需要手工拼 SQL + S3

---

## 6. 测试清单

### 6.1 单测

- `event_id` 去重
- inline 入库
- external 入库
- `payload_uri=failed:<reason>` 处理
- external 404 容忍
- checksum mismatch
- SSE frame 排序
- truncated 语义

### 6.2 集成测试

- Kafka -> consumer -> PG
- Kafka -> consumer -> external URI verify -> PG
- retry -> DLQ
- PG 分区存在性

### 6.3 e2e

- gateway 发 inline -> consumer 入库成功
- gateway 发 external -> consumer 校验成功
- gateway 发 failed URI -> consumer 正确落失败态
- gateway 发 SSE 多帧 -> consumer 可按 frame_seq 重建

---

## 7. 任务拆分建议

建议按 4 个人并行：

### Worker A：Kafka + ingest 主链

负责：

- consumer
- decoder
- ingest service
- ack / retry / DLQ

### Worker B：PG schema + store

负责：

- 表结构
- 索引
- 分区
- TTL
- 去重查询

### Worker C：object store + checksum

负责：

- S3 client
- checksum verify
- failed URI 分支
- 404 / IAM / timeout 分类

### Worker D：测试 + 监控

负责：

- 单测
- 集成测
- lag / mismatch / DLQ 指标
- e2e 验证脚本

---

## 8. 生产前完成定义

满足以下条件，才算消费端 ready：

- [ ] `gw.raw_body` topic / ACL / retention 就绪
- [ ] `raw_body_events` 表 / 索引 / 分区就绪
- [ ] 去重逻辑通过测试
- [ ] inline / external / truncated / failed URI 四路径验证通过
- [ ] 404 容忍逻辑验证通过
- [ ] checksum mismatch 告警接通
- [ ] DLQ 可观测
- [ ] 至少一轮 gateway -> Kafka -> consumer -> PG/S3 e2e 通过

---

## 9. 一句话

先把 **“收下来、存对、去重、能告警”** 做扎实，再考虑取回 API 和分析面；否则只是把 raw body 从 gateway 转移到了消费端继续失控。
