package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/tokenplatform/gateway/internal/infra"
	"github.com/tokenplatform/gateway/internal/observe"
	"github.com/tokenplatform/gateway/internal/outbox"
)

// connectOutbox establishes the L2 PG client used by the outbox writer.
//
//   - postgres.dsn empty           ⇒ explicit dev/test choice: L1-only,
//     info log, return nil
//   - postgres.dsn set but errors  ⇒ fatal — misconfigured / unreachable
//     PG is loud, not silent-downgrade. (Old behavior swallowed the error
//     and continued in L1-only, which masked deployment issues.)
//   - postgres.dsn set and connects ⇒ "postgres connected" info log
func connectOutbox(ctx context.Context, cfg *infra.Config) (infra.PostgresClient, outbox.Writer) {
	slog.Info("postgres connecting", "max_conns", cfg.Postgres.MaxConns)
	pg, err := infra.NewPostgresClient(ctx, cfg.Postgres)
	if err != nil {
		if errors.Is(err, infra.ErrPostgresDisabled) {
			slog.Info("postgres disabled (postgres.dsn empty) — running L1-only")
			return nil, nil
		}
		fatal("postgres connect failed: %v", err)
	}
	writer := outbox.NewPGWriter(pg)
	slog.Info("postgres connected",
		"max_conns", cfg.Postgres.MaxConns,
		"min_conns", cfg.Postgres.MinConns,
	)
	return pg, writer
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// mustBuildEmitter returns the CompositeEmitter joining the BufferedEmitter
// (usage / request / ops pipeline) and the standalone RawBodyEmitter (raw
// body capture subsystem), plus a handle to the *KafkaEmitter when one was
// built (nil otherwise). The kafka handle is exposed so the outbox
// retry worker can re-use the same kafka.Writer pool for replays
// without parallel-instantiating a second one with different
// durability config.
//
// 2026-05-25: raw body extracted from BufferedEmitter into its own
// subsystem (2026-05-25-raw-body-100pct-capture-design.md §3.1 Move 1+2).
// The two pipelines have independent channel capacity, worker pools,
// and failure isolation; sharing them previously let raw body saturation
// cascade-evict billing events. CompositeEmitter joins them so the
// existing observe.EventEmitter wiring point sees a single object.
func mustBuildEmitter(cfg *infra.Config, redis infra.RedisClient, outboxWriter outbox.Writer) (*observe.CompositeEmitter, *observe.KafkaEmitter) {
	var inner observe.EventEmitter = observe.NewLogEmitter()
	var kafkaEmitter *observe.KafkaEmitter
	rawBodyStore, rawBodyWorkers, rawBodyPutTimeout := buildRawBodyStore(cfg)

	// 2026-05-26 — Redis Streams backend restored as a first-class peer
	// of Kafka. Phase 7B (2026-05-24) had retired it together with the
	// ErrorEvent / ProcessEvent cleanup; deployments that already run a
	// Redis cluster + don't want to provision Kafka now opt in via
	// events.backend=redis_streams. Wire shape: per-kind streams
	// (gateway.usage_events / .request_events / .ops_events / gw.raw_body)
	// with `body` field carrying JSON-marshalled event — matches the
	// consumer's redisstream Source payload probe order.
	if cfg.Events.Backend == "redis_streams" {
		if redis == nil {
			fatal("events.backend=redis_streams requires a redis client; check redis.addr config")
		}
		usageStream := firstNonEmpty(cfg.Kafka.UsageTopic, "gateway.usage_events")
		requestStream := firstNonEmpty(cfg.Kafka.RequestTopic, "gateway.request_events")
		opsStream := firstNonEmpty(cfg.Kafka.OpsTopic, "gateway.ops_events")
		rawBodyStream := firstNonEmpty(cfg.Kafka.RawBodyTopic, "gw.raw_body")
		rsEmitter := observe.NewRedisStreamEmitter(observe.RedisStreamEmitterConfig{
			Client:        redis,
			UsageStream:   usageStream,
			RequestStream: requestStream,
			OpsStream:     opsStream,
			RawBodyStream: rawBodyStream,
			StreamsMaxLen: cfg.Events.StreamsMaxLen,
		})
		inner = rsEmitter
		slog.Info("redis streams emitter wired",
			"usage_stream", usageStream,
			"request_stream", requestStream,
			"ops_stream", opsStream,
			"raw_body_stream", rawBodyStream,
			"streams_max_len", cfg.Events.StreamsMaxLen,
		)
		// PR-2/3/4 raw body knobs apply regardless of backend.
		applyRawBodyKnobs(cfg)
		return wrapAndRegisterEmitterFull(inner, rawBodyStore, rawBodyWorkers, rawBodyPutTimeout, false), nil
	}

	rawBrokers := cfg.Kafka.Brokers
	if strings.HasPrefix(rawBrokers, "${") {
		rawBrokers = "" // unresolved env placeholder
	}
	kafkaBrokers := splitComma(rawBrokers)
	if len(kafkaBrokers) > 0 {
		usageTopic := cfg.Kafka.UsageTopic
		if usageTopic == "" {
			usageTopic = getEnvOrDefault("KAFKA_USAGE_TOPIC", "gateway.usage_events")
		}
		// Audit Phase 7B (2026-05-24): error_topic / process_topic retired
		// (ErrorEvent / ProcessEvent removed).
		requestTopic := cfg.Kafka.RequestTopic
		if requestTopic == "" {
			requestTopic = getEnvOrDefault("KAFKA_REQUEST_TOPIC", "gateway.request_events")
		}
		opsTopic := cfg.Kafka.OpsTopic
		if opsTopic == "" {
			opsTopic = getEnvOrDefault("KAFKA_OPS_TOPIC", "gateway.ops_events")
		}
		rawBodyTopic := cfg.Kafka.RawBodyTopic
		if rawBodyTopic == "" {
			rawBodyTopic = getEnvOrDefault("KAFKA_RAW_BODY_TOPIC", "gw.raw_body")
		}
		batchSize := cfg.Kafka.BatchSize
		if batchSize <= 0 {
			batchSize = 100
		}
		batchMs := cfg.Kafka.BatchMs
		if batchMs <= 0 {
			batchMs = 10
		}
		kafkaCfg := observe.KafkaConfig{
			// Mode + SCRAM credentials select the network-layer security
			// profile. Empty / "plaintext" is the historical behaviour
			// (bare TCP); "secure" requires SASL_SSL + SCRAM-SHA-512 + TLS.
			// 2026-05-16: introduced for跨 VPC MSK 对接，一行 yaml 切回。
			Mode:     cfg.Kafka.Mode,
			Username: cfg.Kafka.Username,
			Password: cfg.Kafka.Password,
			// AliKafka 只支持 SCRAM-SHA-256;MSK 默认 SHA-512。空=512。
			SASLMechanism:     getEnvOrDefault("KAFKA_SASL_MECHANISM", ""),
			Brokers:           kafkaBrokers,
			UsageTopic:        usageTopic,
			RequestTopic:      requestTopic,
			OpsTopic:          opsTopic,
			RawBodyTopic:      rawBodyTopic,
			UsageHMACRequired: cfg.Kafka.UsageHMACRequired,
			UsageHMACKeyID:    cfg.Kafka.UsageHMACKeyID,
			UsageHMACSecret:   cfg.Kafka.UsageHMACSecret,
			BatchSize:         batchSize,
			BatchTimeout:      batchMs,
			// Async sourced directly from config. Default in gateway.yaml
			// is false: RequestEvent/UsageEvent feed billing and must use
			// sync writes so write failures surface to the BufferedEmitter
			// drain goroutine (which can then escalate to outbox / dead
			// letter). Fire-and-forget defeats the whole purpose of having
			// at-least-once event delivery.
			Async: cfg.Kafka.Async,
			// AliKafka broker 证书 CN=AliKafka 无 FQDN SAN,标准主机名校验必失败;
			// 置 true 跳过主机名校验(仍校 CA 链,CA 由 SSL_CERT_FILE 提供)。仅 Mode=secure 生效。
			TLSSkipHostnameVerify: strings.EqualFold(getEnvOrDefault("KAFKA_TLS_SKIP_HOSTNAME_VERIFY", "false"), "true"),
		}
		// Writers are lazy, so authenticate with the exact TLS/SASL transport
		// and validate usage-topic metadata + leaders before serving traffic.
		slog.Info("kafka connecting", "brokers", strings.Join(kafkaBrokers, ","), "mode", kafkaCfg.Mode)
		probeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := observe.ProbeKafkaUsageTopic(probeCtx, kafkaCfg); err != nil {
			cancel()
			fatal("kafka usage topic probe failed: %v", err)
		}
		cancel()

		ke := observe.NewKafkaEmitter(kafkaCfg)
		if outboxWriter != nil {
			ke.SetFallback(outboxWriter)
		}
		inner = ke
		kafkaEmitter = ke
		slog.Info("kafka connected",
			"brokers", strings.Join(kafkaBrokers, ","),
			"usage_topic", kafkaCfg.UsageTopic,
			"request_topic", kafkaCfg.RequestTopic,
			"ops_topic", kafkaCfg.OpsTopic,
			"raw_body_topic", kafkaCfg.RawBodyTopic,
			"outbox_fallback", outboxWriter != nil,
		)
	} else {
		slog.Info("kafka not configured, using log emitter (set KAFKA_BROKERS for production)")
	}
	applyRawBodyKnobs(cfg)
	return wrapAndRegisterEmitterFull(inner, rawBodyStore, rawBodyWorkers, rawBodyPutTimeout, billingReliabilityRequired(cfg)), kafkaEmitter
}

// applyRawBodyKnobs installs the raw-body inline threshold + SSE Hybrid
// mode + per-side buffer cap. Extracted so both the Kafka and the
// redis_streams branches of mustBuildEmitter can call it without
// duplicating the slog logic.
func applyRawBodyKnobs(cfg *infra.Config) {
	if cfg.Events.RawBodyInlineBytes > 0 {
		observe.SetRawBodyInlineThreshold(cfg.Events.RawBodyInlineBytes)
		slog.Info("raw body inline threshold",
			"bytes", cfg.Events.RawBodyInlineBytes,
			"source", "events.raw_body_inline_bytes / GATEWAY_RAW_BODY_INLINE_BYTES")
	} else {
		slog.Info("raw body inline threshold",
			"bytes", observe.DefaultRawBodyInlineBytes,
			"source", "package default")
	}
	if cfg.Events.RawBodySSEMode != "" {
		observe.SetSSEMode(cfg.Events.RawBodySSEMode)
		slog.Info("raw body sse mode",
			"mode", cfg.Events.RawBodySSEMode,
			"source", "events.raw_body_sse_mode / GATEWAY_RAW_BODY_SSE_MODE")
	} else {
		slog.Info("raw body sse mode",
			"mode", observe.DefaultSSEMode,
			"source", "package default")
	}
	if cfg.Events.RawBodySSEMaxBytesPerSide > 0 {
		observe.SetSSEMaxBytesPerSide(cfg.Events.RawBodySSEMaxBytesPerSide)
	}
}

// buildRawBodyStore chooses the external-storage backend for >256KB raw-body
// payloads. Selection order:
//
//  1. S3 — raw_body_external_s3.bucket (or env GATEWAY_RAW_BODY_S3_BUCKET) set
//     ⇒ S3RawBodyStore; load fails fatally so misconfiguration is loud at
//     boot rather than at first capture
//  2. File — raw_body_external_dir set ⇒ FileRawBodyStore (legacy / local dev)
//  3. nil — external-sized payloads get PayloadURI="failed:external_storage_unwired"
//     so the downstream consumer can distinguish "disabled" from "upload error"
//
// Returns (store, workers, put_timeout). When workers / timeout are unset in
// config, sensible defaults differ per backend (S3 wants more parallelism +
// bounded ctx; File is single-worker and unbounded).
func buildRawBodyStore(cfg *infra.Config) (observe.RawBodyStore, int, time.Duration) {
	s3Cfg := cfg.Events.RawBodyExternalS3
	drain := cfg.Events.RawBodyDrain
	workers := drain.Workers
	timeout := time.Duration(drain.PutTimeout) * time.Millisecond
	if s3Cfg.Bucket != "" {
		store, err := observe.NewS3RawBodyStore(context.Background(), observe.S3RawBodyStoreConfig{
			Bucket:   s3Cfg.Bucket,
			Region:   s3Cfg.Region,
			Prefix:   s3Cfg.Prefix,
			SSEMode:  observe.S3SSEMode(s3Cfg.SSEMode),
			KMSKeyID: s3Cfg.KMSKeyID,
		})
		if err != nil {
			fatal("raw_body s3 store init: %v", err)
		}
		if workers <= 0 {
			workers = 4
		}
		if timeout <= 0 {
			timeout = 5 * time.Second
		}
		slog.Info("raw body external store: s3",
			"bucket", s3Cfg.Bucket,
			"region", s3Cfg.Region,
			"prefix", s3Cfg.Prefix,
			"sse_mode", s3Cfg.SSEMode,
			"workers", workers,
			"put_timeout", timeout,
		)
		return store, workers, timeout
	}
	if cfg.Events.RawBodyExternalDir != "" {
		if workers <= 0 {
			workers = 1
		}
		slog.Info("raw body external store: file",
			"dir", cfg.Events.RawBodyExternalDir,
			"workers", workers,
		)
		return observe.NewFileRawBodyStore(cfg.Events.RawBodyExternalDir), workers, timeout
	}
	if workers <= 0 {
		workers = 1
	}
	return nil, workers, timeout
}

// wrapAndRegisterEmitterFull wraps inner in:
//   - a BufferedEmitter (capacity 10000) handling usage / request / ops
//   - a standalone RawBodyEmitter handling raw body capture, with its own
//     200K ingest channel and 16-worker process pool + 32-worker S3 upload
//     pool (defaults in observe.NewRawBodyEmitter; can be tuned via
//     events.raw_body_capacity / events.raw_body_process_workers /
//     events.raw_body_upload_workers in a future PR-3 once those config
//     knobs land)
//
// Both subsystems' DroppedCount feeds the existing Prometheus dropped-counter
// surface so SREs can alert on overflow per subsystem.
func wrapAndRegisterEmitterFull(inner observe.EventEmitter, store observe.RawBodyStore, workers int, putTimeout time.Duration, synchronousUsage bool) *observe.CompositeEmitter {
	be := observe.NewBufferedEmitterFull(observe.BufferedEmitterConfig{
		Inner:            inner,
		Capacity:         10000,
		SynchronousUsage: synchronousUsage,
	})
	observe.RegisterDroppedCounter(
		"gw_event_emitter_dropped_total",
		"Cumulative count of telemetry events dropped due to buffered emitter overflow.",
		"buffered_emitter",
		be,
	)
	rb := observe.NewRawBodyEmitter(observe.RawBodyEmitterConfig{
		Inner:         inner,
		Store:         store,
		UploadWorkers: workers,
		PutTimeout:    putTimeout,
	})
	observe.RegisterDroppedCounter(
		"gw_raw_body_emitter_dropped_total",
		"Cumulative count of raw body captures dropped due to ingest queue saturation.",
		"raw_body_emitter",
		rb,
	)
	return observe.NewCompositeEmitter(be, rb)
}
