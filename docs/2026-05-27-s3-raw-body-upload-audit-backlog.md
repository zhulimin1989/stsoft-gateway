# RawBodyEvent S3 上传代码审计 — 待办

**审计日期**: 2026-05-27
**触发**: 用户提出"网关中 raw body event 上传 S3 代码是否 ok,没真测过"
**先决结论**: **热路径 100% 跟 S3 隔离**(Capture 用 `select-default` 非阻塞,S3 PutObject 跑在独立 uploadPool worker,handler goroutine 永不卡)。本文档记录的全部问题都不影响主链路 SLO,只影响**观测完整性 / 配错可发现性 / capture pool 利用率**。

**当前状态**: 不修。先放着,等真有生产案例触发再回来挑优先级。

---

## P0 — 启动期 / 致命静默错配

### P0-1. 启动期无 S3 连通性检查
- **路径**: `cmd/gateway/wire_observe.go:246-254`
- **现象**: `NewS3RawBodyStore` 只调 `awsconfig.LoadDefaultConfig()`,**不**尝试 `HeadBucket` / `PutObject` 测试 marker
- **后果**: bucket 名字写错 / region 写错 / IAM 缺权限 / KMS key 没 grant **要等第一个 raw body 大 payload 触发上传才发现**。一直到那时为止,所有大 payload 都堆 `failed:*` 标记,运营完全不知道 S3 没配对
- **修法雏形**: 启动期 `HeadBucket` 一次,失败 fatal(或 warn + 进 degraded 模式标记)

### P0-2. Context 超时可能绕过 SDK 内部重试
- **路径**: `internal/observe/raw_body_emitter.go:165-167`, `:405-410`
- **现象**: 单次 PutObject 用 `context.WithTimeout(context.Background(), timeout)` 包,**但** AWS SDK Go v2 PutObject 内部还有重试栈(指数退避 + jitter),设的 timeout 可能在 SDK 内部第二次重试时才生效
- **后果**: `put_timeout_ms=30ms` 实际可能让 upload worker 卡 100ms+;不影响 handler,但降低 capture pool 吞吐,极端情况导致更多 ingestCh drop
- **修法雏形**: AWS Config 设 `RetryMaxAttempts=0`(或 `NopRetryer`),把重试上移到 worker 层重新入队;ctx timeout 改 child of parent shutdown ctx

---

## P1 — 错误语义 / 多 part 上传兼容性

### P1-3. SDK error 分类漏覆盖
- **路径**: `internal/observe/raw_body_emitter.go:437-461`
- **现象**: 只识别 `BadDigest` / `AccessDenied` 等少数 ErrorCode,其他 SDK error(`BucketNotFound` / `BucketAlreadyOwnedByYou` / `InvalidBucketName` / `NoSuchBucket` / `RequestTimeout` / `SlowDown` 等)统一掉进 `failed:s3_put_failed` 通用桶
- **后果**: 消费者看 `failed:s3_put_failed` 不知道是**永久错误**(bucket 不存在 → 不该重试,应告警)还是**瞬时错误**(SlowDown → 可重试)
- **修法雏形**: 引入 AWS SDK v2 的 `smithy.APIError` 类型断言 + 标准 ErrorCode 映射表,常见永久错误单独分类

### P1-4. Checksum 跟 multipart upload 的兼容性未测
- **路径**: `internal/observe/raw_body_store_s3.go:133-136`
- **现象**: 发了 `ChecksumSHA256` 让 S3 服务端校验。但 test 只验证了本地参数拼接(`TestS3RawBodyStore_SendsChecksumSHA256`),**没测真 S3 multipart upload 场景**(payload 大于 SDK 默认分片阈值 5MB)
- **后果**: 万一 S3 multipart 场景下 checksum 返回 ETag 而不是 SHA256 → 假性 `upload_checksum_mismatch` 误报
- **修法雏形**: 加 LocalStack/MinIO 集成测试覆盖 multipart 路径

---

## P2 — 设计漏洞 / 防御性

### P2-5. 同 request_id 重试场景的 object key 覆盖
- **路径**: `internal/observe/raw_body_store_s3.go:166-191`
- **现象**: object key = `{prefix}/{YYYY}/{MM}/{DD}/{request_id}/{capture_kind}-{attempt}-{sha8}.raw`。如果同 request_id 因为某种 capture 重试场景生成同 `attempt_index`,会覆盖之前的对象
- **后果**: 极端场景下丢上次的 capture
- **需先验证**: capture 路径(`raw_body_capture.go:526`)在重试时是否 actually 递增 attempt_index

### P2-6. Body reader 重试重读未防御
- **路径**: `internal/observe/raw_body_store_s3.go:126`
- **现象**: `bytes.NewReader(payload)` 实现了 `io.ReadSeeker`,SDK 内部重试时会 `Seek(0)` 重读 → 理论上 OK。但 test 未模拟 SDK 重试路径
- **后果**: 万一 SDK 行为变化导致 Seek 失败,发空 body 没有报警

### P2-7. IAM/credential 加载链无诊断
- **路径**: `internal/observe/raw_body_store_s3.go:94`
- **现象**: `awsconfig.LoadDefaultConfig()` 默认链 IMDS → env → profile,失败只返 generic error,日志不说明尝试了哪条链 / 缺哪个
- **后果**: 部署到非 EC2/ECS/EKS 环境时排障困难

### P2-8. 多 worker 并发 PutObject 共享 `*s3.Client`
- **路径**: `internal/observe/raw_body_emitter.go:173-176`
- **现象**: 32 个 upload worker 共享单一 client。AWS SDK Go v2 client 内部有 HTTP connection pool,理论上线程安全,但**未做并发 stress 测试**
- **后果**: 万一 SDK 内部某条路径不是 reentrant,会出现 race / 错误归因

### P2-9. S3 client 无 Close/Shutdown
- **路径**: `internal/observe/raw_body_store_s3.go:58-98`
- **现象**: `S3RawBodyStore` 无 `Close()` 方法
- **后果**: gateway graceful shutdown 时 HTTP pool 不显式 flush。SDK v2 通常依赖 transport 默认 cleanup,影响较小

---

## P3 — 测试覆盖

### P3-10. 全部测试基于 stub mock
- **路径**: `internal/observe/raw_body_store_s3_test.go` 全文
- **现象**: 仅参数拼接 + error 分类用 mock 验,**真 S3 SDK 行为没覆盖**(multipart, retry, timeout stack 都未实测)
- **修法雏形**: CI 跑 LocalStack/MinIO,补 E2E 覆盖

---

## 修复优先级建议(等真有生产案例再排)

| 顺序 | 项 | 触发条件 |
|---|---|---|
| 1 | P0-1 启动期连通性检查 | 一旦有"上线后才发现 S3 配错"的事故 |
| 2 | P1-3 error 分类扩展 | 一旦运维需要根据 `failed:*` 决定告警 / 重试 |
| 3 | P0-2 SDK 重试栈隔离 | 一旦 upload worker pool 利用率不达预期 |
| 4 | P3-10 真 S3 集成测试 | 跟 1-3 一起做时顺手补 |
| 5 | P1-4 / P2-* | 等具体场景触发 |

## 锁住的不变量(已验证,不在修复范围)

- **handler goroutine 永不调 S3** ✓(Capture select-default)
- **S3 失败 → 标记 URI + Kafka 仍转发,事件不丢** ✓
- **uploadCh 满 → process worker inline upload,backpressure 不传到 handler** ✓
- **S3 完全挂时,小 payload(<4KB inline)路径不受影响** ✓

主链路 SLO 不依赖 S3 健康状态。本文档所有项都是**观测完整性 / 可发现性**的改善,不是热路径修复。
